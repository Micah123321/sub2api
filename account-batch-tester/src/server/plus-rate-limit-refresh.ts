import type { Account, PlusRateLimitRefreshStatus } from '../shared/types.js'
import { isPlusRateLimitRefreshAccount } from './account-inspection.js'
import { config } from './config.js'
import { AGENT_PORTAL_ADMIN_SESSION_HASH, audit, getAgentPortalAdminAuthStatus, updateSessionUser } from './database.js'
import { collectPlusUsageSnapshot } from './plus-usage-monitor.js'
import { upstream, UpstreamError } from './upstream.js'

const MAX_FAILURES = 20
const state: PlusRateLimitRefreshStatus = {
  enabled: config.plusRateLimitRefreshEnabled,
  running: false,
  interval_ms: config.plusRateLimitRefreshIntervalMs,
  model: config.PLUS_RATE_LIMIT_REFRESH_MODEL,
  last_started_at: null,
  last_finished_at: null,
  next_run_at: null,
  scanned_count: 0,
  matched_count: 0,
  success_count: 0,
  failed_count: 0,
  skipped_reason: null,
  last_error: null,
  failures: []
}
let timer: ReturnType<typeof setTimeout> | null = null
let started = false

function isoAfter(ms: number): string { return new Date(Date.now() + ms).toISOString() }
function scheduleAfter(ms: number): void {
  if (!state.enabled) return
  state.next_run_at = isoAfter(ms)
  timer = setTimeout(() => { void runPlusRateLimitRefreshOnce() }, ms)
}

async function listAllAccounts(sessionHash: string): Promise<Account[]> {
  const result: Account[] = []
  let page = 1
  let pages = 1
  do {
    const params = new URLSearchParams({ page: String(page), page_size: '100', platform: 'openai', type: 'oauth', status: 'rate_limited' })
    const response = await upstream.listAccounts(sessionHash, params)
    result.push(...response.items)
    pages = response.pages
    page += 1
  } while (page <= pages)
  return result
}

async function assertPortalAdminAuth(): Promise<string> {
  const status = getAgentPortalAdminAuthStatus()
  if (!status.configured) throw new UpstreamError('未配置代理看板读取授权，无法执行 Plus 限流刷新检测', 503, 'ADMIN_SESSION_REQUIRED')
  const user = await upstream.currentUser(AGENT_PORTAL_ADMIN_SESSION_HASH)
  if (user.role !== 'admin' || user.status === 'disabled') throw new UpstreamError('代理看板读取授权不是可用管理员，无法执行 Plus 限流刷新检测', 403, 'ADMIN_REQUIRED')
  updateSessionUser(AGENT_PORTAL_ADMIN_SESSION_HASH, user)
  return AGENT_PORTAL_ADMIN_SESSION_HASH
}

async function runLimited<T>(items: T[], concurrency: number, worker: (item: T) => Promise<void>): Promise<void> {
  let cursor = 0
  const workers = Array.from({ length: Math.min(concurrency, items.length) }, async () => {
    while (cursor < items.length) {
      const item = items[cursor++]!
      await worker(item)
    }
  })
  await Promise.all(workers)
}

export async function runPlusRateLimitRefreshOnce(): Promise<PlusRateLimitRefreshStatus> {
  if (!state.enabled) return getPlusRateLimitRefreshState()
  if (state.running) return getPlusRateLimitRefreshState()
  if (timer) { clearTimeout(timer); timer = null }
  state.running = true
  state.last_started_at = new Date().toISOString()
  state.last_finished_at = null
  state.next_run_at = null
  state.scanned_count = 0
  state.matched_count = 0
  state.success_count = 0
  state.failed_count = 0
  state.skipped_reason = null
  state.last_error = null
  state.failures = []
  try {
    const sessionHash = await assertPortalAdminAuth()
    const accounts = await listAllAccounts(sessionHash)
    collectPlusUsageSnapshot(sessionHash, accounts, true)
    const targets = accounts.filter(isPlusRateLimitRefreshAccount)
    state.scanned_count = accounts.length
    state.matched_count = targets.length
    if (targets.length === 0) state.skipped_reason = '没有 Plus、限流中且 7d 用量不等于 100% 的节点'
    await runLimited(targets, config.PLUS_RATE_LIMIT_REFRESH_CONCURRENCY, async (account) => {
      try {
        const result = await upstream.testAccount(sessionHash, account.id, undefined, { modelId: state.model, mode: 'default' })
        if (result.success) state.success_count += 1
        else {
          state.failed_count += 1
          if (state.failures.length < MAX_FAILURES) state.failures.push({ account_id: account.id, account_name: account.name, message: result.message })
        }
      } catch (error) {
        state.failed_count += 1
        const message = error instanceof Error ? error.message : '测试失败'
        if (state.failures.length < MAX_FAILURES) state.failures.push({ account_id: account.id, account_name: account.name, message })
      }
    })
    audit(null, 'plus.rate_limit_refresh.run', undefined, { scanned: state.scanned_count, matched: state.matched_count, success: state.success_count, failed: state.failed_count, model: state.model })
  } catch (error) {
    state.last_error = error instanceof Error ? error.message : 'Plus 限流刷新检测执行失败'
    audit(null, 'plus.rate_limit_refresh.error', undefined, { message: state.last_error })
  } finally {
    state.running = false
    state.last_finished_at = new Date().toISOString()
    scheduleAfter(state.interval_ms)
  }
  return getPlusRateLimitRefreshState()
}

export function startPlusRateLimitRefreshScheduler(): void {
  if (started) return
  started = true
  if (!state.enabled) return
  scheduleAfter(config.plusRateLimitRefreshStartDelayMs)
}

export function stopPlusRateLimitRefreshScheduler(): void {
  if (timer) clearTimeout(timer)
  timer = null
  state.next_run_at = null
  started = false
}

export function getPlusRateLimitRefreshState(): PlusRateLimitRefreshStatus {
  return { ...state, failures: state.failures.map((failure) => ({ ...failure })) }
}
