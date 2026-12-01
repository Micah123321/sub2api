import { randomInt, randomUUID } from 'node:crypto'
import { MAX_TRIAL_CONCURRENCY } from '../shared/free-trial.js'
import type { FastifyInstance, FastifyReply } from 'fastify'
import { z } from 'zod'
import type { Account, AccountFilters, BulkAccountUpdatePayload, PaginatedResponse, RandomProxyBindResult } from '../shared/types.js'
import { codexPlan } from './account-inspection.js'
import { accountListCache } from './account-list-cache.js'
import { currentSession, requireAdmin } from './auth.js'
import { config } from './config.js'
import { audit, createJob, getJob, getJobDetail, listJobs, listJobsPage, requestCancel, resetFailedItems, resumeJobWithSession } from './database.js'
import { publishJob, subscribeJob } from './events.js'
import { abortJob, enqueueJob, isJobRunning } from './job-runner.js'
import { upstream, UpstreamError } from './upstream.js'
import { getOperatingPricing } from './operating-pricing.js'
import { cancelTrialScan, exportTrialTokens, getTrialScan, latestTrialScan, startTrialScan, stopTrialScans } from './free-trial-scans.js'

const filtersSchema = z.object({ platform: z.string().max(64).optional(), type: z.string().max(64).optional(), status: z.string().max(32).optional(), group: z.string().max(64).optional(), proxy: z.enum(['none']).optional(), codex_plan: z.string().max(64).optional(), search: z.string().max(200).optional() })
const accountSnapshotSchema = z.object({ id: z.number().int().positive(), name: z.string().max(300), platform: z.string().max(64), type: z.string().max(64), status: z.enum(['active', 'inactive', 'error', 'rate_limited']).default('active'), schedulable: z.boolean().default(true), proxy_id: z.number().int().positive().nullable().optional() })
const selectionSchema = z.object({ accounts: z.array(accountSnapshotSchema).max(10000).optional(), account_ids: z.array(z.number().int().positive()).max(10000).optional(), select_all: z.boolean().default(false), filters: filtersSchema.optional() })
const createJobSchema = selectionSchema.extend({ concurrency: z.number().int().min(1).optional() })
const trialScanSchema = selectionSchema.extend({ plan: z.enum(['plus', 'team']).default('plus'), concurrency: z.number().int().min(1).max(MAX_TRIAL_CONCURRENCY).optional() })
const bulkUpdateFieldsSchema = z.object({
  name: z.string().max(300).optional(), proxy_id: z.number().int().min(0).nullable().optional(), concurrency: z.number().int().min(1).optional(), priority: z.number().int().optional(),
  rate_multiplier: z.number().min(0).optional(), load_factor: z.number().int().min(0).nullable().optional(), status: z.enum(['active', 'inactive', 'error']).optional(), schedulable: z.boolean().optional(),
  group_ids: z.array(z.number().int().positive()).optional(), credentials: z.record(z.string(), z.unknown()).optional(), extra: z.record(z.string(), z.unknown()).optional(),
  upstream_billing_probe_enabled: z.boolean().optional(), confirm_mixed_channel_risk: z.boolean().optional()
}).strict()
const bulkUpdateSchema = selectionSchema.extend({ updates: bulkUpdateFieldsSchema })

function accountParams(query: Record<string, unknown>): URLSearchParams {
  const allowed = ['page', 'page_size', 'platform', 'type', 'status', 'group', 'search', 'sort_by', 'sort_order']
  const params = new URLSearchParams()
  for (const key of allowed) {
    const value = query[key]
    if (typeof value === 'string' && value.trim()) params.set(key, value.trim())
  }
  params.set('lite', 'true')
  return params
}

function hasLocalAccountFilters(filters: AccountFilters = {}): boolean {
  return filters.proxy === 'none' || Boolean(filters.codex_plan)
}

function applyLocalAccountFilters(accounts: Account[], filters: AccountFilters = {}): Account[] {
  let result = accounts
  if (filters.proxy === 'none') result = result.filter((account) => !hasProxy(account))
  if (filters.codex_plan) {
    const expected = filters.codex_plan.trim().toLowerCase()
    result = result.filter((account) => codexPlan(account) === expected)
  }
  return result
}

function upstreamBulkFilters(filters: AccountFilters = {}): AccountFilters {
  const { proxy: _proxy, codex_plan: _codexPlan, ...rest } = filters
  return Object.fromEntries(Object.entries(rest).filter(([, value]) => value !== undefined && value !== '')) as AccountFilters
}

async function resolveAllAccounts(sessionHash: string, filters: AccountFilters = {}, sort: Record<string, unknown> = {}): Promise<Account[]> {
  const result: Account[] = []
  let page = 1
  let pages = 1
  do {
    const params = accountParams({ ...filters, ...sort, page: String(page), page_size: '100' })
    const response = await upstream.listAccounts(sessionHash, params)
    result.push(...response.items)
    pages = response.pages
    if (!Number.isSafeInteger(pages) || pages < 0 || pages > 1000 || result.length > 100000) throw new Error('账号读取超过上限，请缩小筛选范围')
    page += 1
    if (!hasLocalAccountFilters(filters) && result.length > 10000) throw new Error('筛选结果超过 10000 个账号，请缩小范围')
  } while (page <= pages)
  const filtered = applyLocalAccountFilters(result, filters)
  if (filtered.length > 10000) throw new Error('筛选结果超过 10000 个账号，请缩小范围')
  return filtered
}

async function listAccounts(sessionHash: string, query: Record<string, unknown>): Promise<PaginatedResponse<Account>> {
  const filters = filtersSchema.parse(query)
  const requestedPage = Number(query.page)
  const requestedSize = Number(query.page_size)
  const page = Number.isSafeInteger(requestedPage) && requestedPage > 0 ? requestedPage : 1
  const pageSize = Number.isSafeInteger(requestedSize) && requestedSize > 0 ? Math.min(500, requestedSize) : 20
  if (!hasLocalAccountFilters(filters)) return upstream.listAccounts(sessionHash, accountParams({ ...query, page: String(page), page_size: String(pageSize) }))
  const sort = { sort_by: query.sort_by, sort_order: query.sort_order }
  const cacheParams = accountParams({ ...filters, ...sort })
  if (filters.proxy) cacheParams.set('proxy', filters.proxy)
  if (filters.codex_plan) cacheParams.set('codex_plan', filters.codex_plan.trim().toLowerCase())
  const accounts = await accountListCache.get(sessionHash, cacheParams, () => resolveAllAccounts(sessionHash, filters, sort))
  const pages = Math.max(1, Math.ceil(accounts.length / pageSize))
  const currentPage = Math.min(page, pages)
  const start = (currentPage - 1) * pageSize
  return { items: accounts.slice(start, start + pageSize), total: accounts.length, page: currentPage, page_size: pageSize, pages }
}

function uniqueAccounts(source: Account[]): Account[] {
  return Array.from(new Map(source.map((account) => [account.id, account])).values())
}

const hasProxy = (account: Account) => typeof account.proxy_id === 'number' && account.proxy_id > 0


function cleanObject<T extends Record<string, unknown>>(source: T): T {
  return Object.fromEntries(Object.entries(source).filter(([, value]) => value !== undefined)) as T
}

async function buildBulkUpdatePayload(sessionHash: string, body: z.infer<typeof bulkUpdateSchema>): Promise<BulkAccountUpdatePayload> {
  const updates = cleanObject(body.updates as Record<string, unknown>) as BulkAccountUpdatePayload
  if (Object.keys(updates).length === 0) throw new UpstreamError('至少选择一个要更新的字段', 400, 'NO_UPDATE_FIELDS')
  if (body.select_all) {
    const filters = body.filters ?? {}
    if (hasLocalAccountFilters(filters)) {
      const accounts = await resolveAllAccounts(sessionHash, filters)
      if (accounts.length === 0) throw new UpstreamError('当前筛选结果没有账号', 400, 'NO_ACCOUNTS')
      return { ...updates, account_ids: accounts.map((account) => account.id) }
    }
    return { ...updates, filters: upstreamBulkFilters(filters) }
  }
  const accountIds = body.account_ids?.length ? body.account_ids : body.accounts?.map((account) => account.id) ?? []
  const uniqueIds = Array.from(new Set(accountIds))
  if (uniqueIds.length === 0) throw new UpstreamError('至少选择一个账号', 400, 'NO_ACCOUNTS')
  return { ...updates, account_ids: uniqueIds }
}

async function bindRandomProxies(sessionHash: string, accounts: Account[]): Promise<RandomProxyBindResult> {
  const unique = uniqueAccounts(accounts)
  const targets = unique.filter((account) => !hasProxy(account))
  const result: RandomProxyBindResult = { total: unique.length, target_count: targets.length, bound_count: 0, skipped_count: unique.length - targets.length, failed_count: 0, failures: [] }
  if (targets.length === 0) return result
  const proxies = (await upstream.listActiveProxies(sessionHash)).filter((proxy) => proxy.status === 'active')
  if (proxies.length === 0) throw new UpstreamError('没有可用的活跃代理', 409, 'NO_ACTIVE_PROXIES')

  for (let index = 0; index < targets.length; index += 5) {
    const batch = targets.slice(index, index + 5)
    await Promise.all(batch.map(async (account) => {
      const proxy = proxies[randomInt(proxies.length)]!
      try {
        await upstream.updateAccountProxy(sessionHash, account.id, proxy.id)
        result.bound_count += 1
      } catch (error) {
        if (error instanceof UpstreamError && (error.status === 401 || error.code === 'AUTH_REQUIRED')) throw error
        result.failed_count += 1
        if (result.failures.length < 50) result.failures.push({ account_id: account.id, account_name: account.name, message: error instanceof Error ? error.message : '代理绑定失败' })
      }
    }))
  }
  return result
}

export function csvCell(value: unknown): string {
  const raw = value === null || value === undefined ? '' : String(value)
  const text = /^[=+\-@\t\r]/.test(raw) ? "'" + raw : raw
  return '"' + text.replace(/"/g, '""') + '"'
}

export async function registerApiRoutes(app: FastifyInstance): Promise<void> {
  app.get('/api/operating-pricing', { preHandler: requireAdmin }, async request => getOperatingPricing(currentSession(request)!.idHash))
  app.get('/api/accounts', { preHandler: requireAdmin }, async (request) => {
    const session = currentSession(request)!
    return listAccounts(session.idHash, request.query as Record<string, unknown>)
  })

  app.post('/api/accounts/random-proxy-bind', { preHandler: requireAdmin }, async (request, reply) => {
    const session = currentSession(request)!
    const body = selectionSchema.parse(request.body)
    const source = body.select_all ? await resolveAllAccounts(session.idHash, body.filters) : (body.accounts ?? [])
    const accounts = uniqueAccounts(source)
    if (accounts.length === 0) return reply.code(400).send({ error: { code: 'NO_ACCOUNTS', message: '至少选择一个账号' } })
    accountListCache.invalidate()
    let result: RandomProxyBindResult
    try { result = await bindRandomProxies(session.idHash, accounts) }
    finally { accountListCache.invalidate() }
    audit(session.user.id, 'accounts.random_proxy_bind', undefined, { ...result, select_all: body.select_all })
    return result
  })

  app.post('/api/accounts/trial-scans', { preHandler: requireAdmin }, async (request, reply) => {
    const session = currentSession(request)!
    const body = trialScanSchema.parse(request.body)
    const ids = body.select_all ? (await resolveAllAccounts(session.idHash, body.filters)).map(account => account.id) : (body.account_ids ?? body.accounts?.map(account => account.id) ?? [])
    reply.header('Cache-Control', 'private, no-store')
    return reply.code(202).send(startTrialScan(session.idHash, session.user.id, ids, body.concurrency, body.plan))
  })
  app.get('/api/trial-scans/config', { preHandler: requireAdmin }, async (_request, reply) => {
    reply.header('Cache-Control', 'private, no-store')
    return { default_concurrency: Math.min(config.FREE_TRIAL_CONCURRENCY, config.FREE_TRIAL_MAX_CONCURRENCY), max_concurrency: config.FREE_TRIAL_MAX_CONCURRENCY }
  })
  app.get('/api/trial-scans/latest', { preHandler: requireAdmin }, async (request, reply) => {
    reply.header('Cache-Control', 'private, no-store')
    return latestTrialScan(currentSession(request)!.user.id)
  })
  app.get('/api/trial-scans/:id', { preHandler: requireAdmin }, async (request, reply) => {
    reply.header('Cache-Control', 'private, no-store')
    return getTrialScan((request.params as { id: string }).id, currentSession(request)!.user.id)
  })
  app.post('/api/trial-scans/:id/cancel', { preHandler: requireAdmin }, async (request, reply) => {
    reply.header('Cache-Control', 'private, no-store')
    return cancelTrialScan((request.params as { id: string }).id, currentSession(request)!.user.id)
  })
  app.post('/api/trial-scans/:id/export-tokens', { preHandler: requireAdmin }, async (request, reply) => {
    reply.header('Cache-Control', 'private, no-store')
    return exportTrialTokens((request.params as { id: string }).id, currentSession(request)!.user.id)
  })
  app.addHook('onClose', stopTrialScans)

  app.post('/api/accounts/export-tokens', { preHandler: requireAdmin }, async (request, reply) => {
    const session = currentSession(request)!
    const body = selectionSchema.parse(request.body)
    const source = body.select_all ? await resolveAllAccounts(session.idHash, body.filters) : (body.accounts ?? [])
    const accounts = uniqueAccounts(source)
    if (accounts.length === 0) return reply.code(400).send({ error: { code: 'NO_ACCOUNTS', message: '至少选择一个账号' } })
    const exported = await upstream.exportAccountData(session.idHash, accounts.map((account) => account.id))
    const tokens: string[] = []
    const missing: string[] = []
    for (const item of exported.accounts) {
      const token = item.credentials?.access_token
      if (typeof token === 'string' && token.trim()) tokens.push(token.trim())
      else missing.push(item.name)
    }
    audit(session.user.id, 'accounts.export_tokens', undefined, { requested: accounts.length, exported: tokens.length, missing: missing.length, select_all: body.select_all })
    return { tokens, missing, total: accounts.length }
  })

  app.post('/api/accounts/bulk-update', { preHandler: requireAdmin }, async (request) => {
    const session = currentSession(request)!
    const body = bulkUpdateSchema.parse(request.body)
    const payload = await buildBulkUpdatePayload(session.idHash, body)
    accountListCache.invalidate()
    let result: Awaited<ReturnType<typeof upstream.bulkUpdateAccounts>>
    try { result = await upstream.bulkUpdateAccounts(session.idHash, payload) }
    finally { accountListCache.invalidate() }
    audit(session.user.id, 'accounts.bulk_update', undefined, { select_all: body.select_all, account_count: payload.account_ids?.length, filters: payload.filters, fields: Object.keys(body.updates), success: result.success, failed: result.failed })
    return result
  })

  app.post('/api/test-jobs', { preHandler: requireAdmin }, async (request, reply) => {
    const session = currentSession(request)!
    const body = createJobSchema.parse(request.body)
    const concurrency = Math.min(body.concurrency ?? 5, config.MAX_TEST_CONCURRENCY)
    const source = body.select_all ? await resolveAllAccounts(session.idHash, body.filters) : (body.accounts ?? [])
    const accounts = uniqueAccounts(source)
    if (accounts.length === 0) return reply.code(400).send({ error: { code: 'NO_ACCOUNTS', message: '至少选择一个账号' } })
    const id = randomUUID()
    const job = createJob({ id, sessionHash: session.idHash, createdBy: session.user.id, concurrency, accounts, filters: body.filters })
    audit(session.user.id, 'test_job.create', id, { account_count: accounts.length, concurrency, select_all: body.select_all })
    enqueueJob(id)
    return reply.code(201).send(job)
  })

  app.get('/api/test-jobs', { preHandler: requireAdmin }, async (request) => {
    const owner = currentSession(request)!.user.id
    const query = request.query as Record<string, unknown>
    if (query.page === undefined && query.page_size === undefined) return listJobs(owner)
    return listJobsPage(owner, { page: Number(query.page), page_size: Number(query.page_size) })
  })
  app.get('/api/test-jobs/:id', { preHandler: requireAdmin }, async (request, reply) => {
    const query = request.query as Record<string, unknown>
    const paginated = ['page', 'page_size', 'filter'].some(key => query[key] !== undefined)
    const rawFilter = query.filter === 'failed' ? 'other_failed' : query.filter
    const filter = z.enum(['all', 'success', 'account_invalid', 'rate_limit_active', 'other_failed', 'pending', 'cancelled', 'done']).optional().parse(rawFilter)
    const detail = getJobDetail((request.params as { id: string }).id, currentSession(request)!.user.id, paginated ? { page: Number(query.page), page_size: Number(query.page_size), filter } : undefined)
    return detail ?? reply.code(404).send({ error: { code: 'NOT_FOUND', message: '任务不存在' } })
  })

  app.post('/api/test-jobs/:id/cancel', { preHandler: requireAdmin }, async (request, reply) => {
    const id = (request.params as { id: string }).id
    const session = currentSession(request)!
    if (!requestCancel(id, session.user.id)) return reply.code(409).send({ error: { code: 'NOT_CANCELLABLE', message: '任务已结束或不存在' } })
    abortJob(id)
    audit(session.user.id, 'test_job.cancel', id)
    publishJob(id)
    return { ok: true }
  })

  app.post('/api/test-jobs/:id/resume', { preHandler: requireAdmin }, async (request, reply) => {
    const id = (request.params as { id: string }).id
    const session = currentSession(request)!
    if (!resumeJobWithSession(id, session.idHash, session.user.id)) return reply.code(409).send({ error: { code: 'NOT_RESUMABLE', message: '任务不处于待授权状态' } })
    audit(session.user.id, 'test_job.resume', id)
    enqueueJob(id)
    return { ok: true }
  })

  app.post('/api/test-jobs/:id/retry-failed', { preHandler: requireAdmin }, async (request, reply) => {
    const id = (request.params as { id: string }).id
    const session = currentSession(request)!
    const job = getJob(id, session.user.id)
    if (!job) return reply.code(404).send({ error: { code: 'NOT_FOUND', message: '任务不存在' } })
    if (isJobRunning(id)) return reply.code(409).send({ error: { code: 'JOB_RUNNING', message: '任务仍在运行' } })
    const count = resetFailedItems(id, session.user.id)
    if (count === 0) return reply.code(409).send({ error: { code: 'NO_FAILED_ITEMS', message: '没有可重试的失败项' } })
    audit(session.user.id, 'test_job.retry_failed', id, { count })
    enqueueJob(id)
    return { ok: true, count }
  })

  app.get('/api/test-jobs/:id/export.csv', { preHandler: requireAdmin }, async (request, reply) => {
    const id = (request.params as { id: string }).id
    const detail = getJobDetail(id, currentSession(request)!.user.id)
    if (!detail) return reply.code(404).send({ error: { code: 'NOT_FOUND', message: '任务不存在' } })
    const header = ['账号ID', '账号名称', '平台', '类型', '状态', '延迟(ms)', '尝试次数', '结果信息']
    const lines = [header.map(csvCell).join(',')]
    for (const item of detail.items) lines.push([item.account_id, item.account_name, item.platform, item.account_type, item.status, item.latency_ms, item.attempts, item.message].map(csvCell).join(','))
    reply.header('Content-Type', 'text/csv; charset=utf-8')
    reply.header('Content-Disposition', 'attachment; filename="test-job-' + id + '.csv"')
    return '\ufeff' + lines.join('\r\n')
  })

  app.get('/api/test-jobs/:id/events', { preHandler: requireAdmin }, async (request, reply: FastifyReply) => {
    const id = (request.params as { id: string }).id
    if (!getJob(id, currentSession(request)!.user.id)) return reply.code(404).send({ error: { code: 'NOT_FOUND', message: '任务不存在' } })
    reply.hijack()
    reply.raw.writeHead(200, { 'Content-Type': 'text/event-stream; charset=utf-8', 'Cache-Control': 'no-cache, no-transform', Connection: 'keep-alive', 'X-Accel-Buffering': 'no' })
    const send = () => reply.raw.write('event: update\ndata: ' + JSON.stringify({ job_id: id, at: Date.now() }) + '\n\n')
    send()
    const unsubscribe = subscribeJob(id, send)
    const heartbeat = setInterval(() => reply.raw.write(': heartbeat\n\n'), 15000)
    heartbeat.unref()
    reply.raw.once('close', () => { clearInterval(heartbeat); unsubscribe() })
  })
}
