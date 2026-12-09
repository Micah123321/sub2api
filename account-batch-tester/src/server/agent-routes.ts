import type { FastifyInstance } from 'fastify'
import { z } from 'zod'
import type { AgentDashboard, AgentManagedUser, AgentPortalAdminAuthStatus, ManagedUser } from '../shared/types.js'
import { currentSession, requireAdmin, requireSession } from './auth.js'
import { AGENT_PORTAL_ADMIN_SESSION_HASH, AgentBindingRuleError, audit, bindUserToAgent, clearAgentPortalAdminAuth, createLoginChallenge, deleteLoginChallenge, enrichUsersWithAgentState, findAdminSessionHashes, getAgentPortalAdminAuthStatus, getBindingAgent, getLoginChallenge, isAgentUser, listBoundUserIds, revokeSession, setAgentEnabled, unbindUserFromAgent, updateSessionUser, upsertAgentPortalAdminAuth, type SessionRecord } from './database.js'
import { getFreeAutoActiveState, runFreeAutoActiveOnce } from './free-auto-active.js'
import { getPlusRateLimitRefreshState, runPlusRateLimitRefreshOnce } from './plus-rate-limit-refresh.js'
import { getPlusUsagePanel, refreshUsagePanelAccount } from './plus-usage-monitor.js'
import { getPlusModelUsage } from './plus-model-usage.js'
import { getPlusDollarUsage } from './plus-dollar-usage.js'
import { getPlusExpiryState, runPlusExpiryOnce } from './plus-expiry.js'
import { getPlusUsageAlertStatus, sendPlusUsageTestEmail } from './plus-usage-alerts.js'
import { upstream, UpstreamError } from './upstream.js'

const refreshParamsSchema = z.object({ id: z.string().regex(/^[1-9][0-9]*$/).transform(Number).refine(Number.isSafeInteger) }).strict()
const emptyRefreshBody = z.object({}).strict().optional()
const userIdParamsSchema = z.object({ userId: z.coerce.number().int().positive() })
const agentIdParamsSchema = z.object({ agentId: z.coerce.number().int().positive() })
const bindingParamsSchema = z.object({ agentId: z.coerce.number().int().positive(), userId: z.coerce.number().int().positive() })
const setAgentSchema = z.object({ enabled: z.boolean().default(true) })
const bindSchema = z.object({ user_id: z.number().int().positive() })
const portalAuthLoginSchema = z.object({ email: z.string().email(), password: z.string().min(1), turnstile_token: z.string().optional(), tencent_captcha_ticket: z.string().optional(), tencent_captcha_randstr: z.string().optional() })
const portalAuth2FASchema = z.object({ challenge_id: z.string().min(20), totp_code: z.string().regex(/^\d{6}$/) })

function positive(value: unknown, fallback: number, max = 100): number {
  const parsed = Number(value)
  if (!Number.isFinite(parsed)) return fallback
  return Math.min(max, Math.max(1, Math.trunc(parsed)))
}

function userListParams(query: Record<string, unknown>): URLSearchParams {
  const params = new URLSearchParams()
  params.set('page', String(positive(query.page, 1, 10000)))
  params.set('page_size', String(positive(query.page_size, 20, 100)))
  for (const key of ['status', 'role', 'search', 'sort_by', 'sort_order']) {
    const value = query[key]
    if (typeof value === 'string' && value.trim()) params.set(key, value.trim())
  }
  return params
}

function pageParams(query: Record<string, unknown>): URLSearchParams {
  const params = new URLSearchParams()
  params.set('page', String(positive(query.page, 1, 10000)))
  params.set('page_size', String(positive(query.page_size, 20, 100)))
  const type = query.type
  if (typeof type === 'string' && type.trim()) params.set('type', type.trim())
  return params
}

function modelParams(query: Record<string, unknown>): URLSearchParams {
  const params = new URLSearchParams()
  for (const key of ['start_date', 'end_date', 'model', 'model_source', 'request_type', 'stream', 'billing_type']) {
    const value = query[key]
    if (typeof value === 'string' && value.trim()) params.set(key, value.trim())
  }
  return params
}

function adminAuthUnavailable(): UpstreamError {
  return new UpstreamError('请在业务代理管理页保存代理看板管理员授权后再查看数据', 503, 'ADMIN_SESSION_REQUIRED')
}

function savePortalAuth(result: { access_token: string; refresh_token?: string; expires_in?: number; user: { id: number; username: string; email: string; role: 'admin' | 'user'; status: string } }, updatedBy: number): AgentPortalAdminAuthStatus {
  if (result.user.role !== 'admin' || result.user.status === 'disabled') throw new UpstreamError('只能保存状态正常的管理员账号作为代理看板读取授权', 403, 'ADMIN_REQUIRED')
  return upsertAgentPortalAdminAuth({ user: result.user, accessToken: result.access_token, refreshToken: result.refresh_token, expiresIn: result.expires_in, updatedBy })
}

async function testPortalAuth(): Promise<AgentPortalAdminAuthStatus> {
  const status = getAgentPortalAdminAuthStatus()
  if (!status.configured) throw new UpstreamError('请先保存代理看板读取授权', 400, 'PORTAL_AUTH_REQUIRED')
  try {
    const user = await upstream.currentUser(AGENT_PORTAL_ADMIN_SESSION_HASH)
    if (user.role !== 'admin' || user.status === 'disabled') {
      revokeSession(AGENT_PORTAL_ADMIN_SESSION_HASH)
      throw new UpstreamError('代理看板读取授权对应账号不是状态正常的管理员，请重新保存', 409, 'PORTAL_AUTH_INVALID')
    }
    updateSessionUser(AGENT_PORTAL_ADMIN_SESSION_HASH, user)
    return getAgentPortalAdminAuthStatus()
  } catch (error) {
    if (error instanceof UpstreamError && error.status === 401) {
      revokeSession(AGENT_PORTAL_ADMIN_SESSION_HASH)
      throw new UpstreamError('代理看板读取授权已失效，请重新保存', 409, 'PORTAL_AUTH_INVALID')
    }
    throw error
  }
}

async function adminSessionHash(session: SessionRecord): Promise<string> {
  const hashes = findAdminSessionHashes(session.user.role === 'admin' ? session.idHash : undefined)
  for (const hash of hashes) {
    try {
      const user = await upstream.currentUser(hash)
      if (user.role === 'admin' && user.status !== 'disabled') {
        updateSessionUser(hash, user)
        return hash
      }
      if (hash !== session.idHash) revokeSession(hash)
    } catch (error) {
      if (error instanceof UpstreamError && error.status === 401) {
        revokeSession(hash)
        continue
      }
      throw error
    }
  }
  throw adminAuthUnavailable()
}

async function loadUsersByIds(sessionHash: string, ids: number[]): Promise<ManagedUser[]> {
  const unique = Array.from(new Set(ids))
  const users = await Promise.all(unique.map((id) => upstream.getUser(sessionHash, id).catch(() => null)))
  return users.filter((user): user is ManagedUser => user !== null)
}

async function attachBoundAgentNames(sessionHash: string, users: AgentManagedUser[]): Promise<AgentManagedUser[]> {
  const ids = Array.from(new Set(users.map((user) => user.bound_agent_id).filter((id): id is number => typeof id === 'number' && id > 0)))
  if (ids.length === 0) return users
  const agents = await loadUsersByIds(sessionHash, ids)
  const names = new Map(agents.map((agent) => [agent.id, agent.email || agent.username || String(agent.id)]))
  return users.map((user) => ({ ...user, bound_agent_email: user.bound_agent_id ? names.get(user.bound_agent_id) ?? null : null }))
}

async function withAgentState(sessionHash: string, users: ManagedUser[]): Promise<AgentManagedUser[]> {
  return attachBoundAgentNames(sessionHash, enrichUsersWithAgentState(users))
}

async function boundUsers(sessionHash: string, agentUserId: number): Promise<AgentManagedUser[]> {
  return withAgentState(sessionHash, await loadUsersByIds(sessionHash, listBoundUserIds(agentUserId)))
}

function mapBindingError(error: unknown): never {
  if (error instanceof AgentBindingRuleError) throw new UpstreamError(error.message, 400, error.code)
  throw error
}

function agentIdForPortal(session: SessionRecord, query: Record<string, unknown>): number {
  if (session.user.role === 'admin') {
    const requested = Number(query.agent_id)
    if (Number.isInteger(requested) && requested > 0) return requested
  }
  if (isAgentUser(session.user.id)) return session.user.id
  throw new UpstreamError('当前用户不是已启用的业务代理', 403, 'AGENT_REQUIRED')
}

function assertBound(agentUserId: number, userId: number): void {
  if (!listBoundUserIds(agentUserId).includes(userId)) throw new UpstreamError('只能查看当前代理旗下用户', 403, 'AGENT_USER_FORBIDDEN')
}

export async function registerAgentRoutes(app: FastifyInstance): Promise<void> {
  app.get('/api/agent-admin/portal-auth', { preHandler: requireAdmin }, async () => getAgentPortalAdminAuthStatus())

  app.post('/api/agent-admin/portal-auth/login', { preHandler: requireAdmin, config: { rateLimit: { max: 10, timeWindow: '1 minute' } } }, async (request) => {
    const session = currentSession(request)!
    const body = portalAuthLoginSchema.parse(request.body)
    const result = await upstream.login(body)
    if ('temp_token' in result) {
      const challengeId = createLoginChallenge(result.temp_token, result.user_email_masked)
      return { requires_2fa: true, challenge_id: challengeId, user_email_masked: result.user_email_masked }
    }
    return savePortalAuth(result, session.user.id)
  })

  app.post('/api/agent-admin/portal-auth/2fa', { preHandler: requireAdmin, config: { rateLimit: { max: 10, timeWindow: '1 minute' } } }, async (request, reply) => {
    const session = currentSession(request)!
    const body = portalAuth2FASchema.parse(request.body)
    const challenge = getLoginChallenge(body.challenge_id)
    if (!challenge) return reply.code(400).send({ error: { code: 'CHALLENGE_EXPIRED', message: '二次验证已过期，请重新保存授权' } })
    const result = await upstream.login2FA(challenge.tempToken, body.totp_code)
    deleteLoginChallenge(body.challenge_id)
    return savePortalAuth(result, session.user.id)
  })

  app.post('/api/agent-admin/portal-auth/test', { preHandler: requireAdmin }, async (request) => {
    const session = currentSession(request)!
    const status = await testPortalAuth()
    audit(session.user.id, 'agent.portal_admin_auth.test', status.user ? String(status.user.id) : undefined)
    return { ok: true, ...status }
  })

  app.delete('/api/agent-admin/portal-auth', { preHandler: requireAdmin }, async (request) => {
    const session = currentSession(request)!
    clearAgentPortalAdminAuth(session.user.id)
    return { ok: true, configured: false }
  })

  app.get('/api/agent-admin/free-auto-active', { preHandler: requireAdmin }, async () => getFreeAutoActiveState())

  app.post('/api/agent-admin/free-auto-active/run', { preHandler: requireAdmin }, async (request, reply) => {
    const session = currentSession(request)!
    audit(session.user.id, 'free.auto_active.manual_run')
    void runFreeAutoActiveOnce()
    return reply.code(202).send({ ok: true, ...getFreeAutoActiveState() })
  })

  app.get('/api/agent-admin/plus-dollar-usage', { preHandler: requireAdmin }, async (request, reply) => {
    reply.header('Cache-Control', 'private, no-store')
    return getPlusDollarUsage(currentSession(request)!.idHash)
  })

  app.get('/api/agent-admin/plus-model-usage', { preHandler: requireAdmin }, async (request, reply) => {
    reply.header('Cache-Control', 'private, no-store')
    return getPlusModelUsage(currentSession(request)!.idHash, request.query)
  })

  app.get('/api/agent-admin/plus-usage-scheduler', { preHandler: requireAdmin }, async (request, reply) => {
    reply.header('Cache-Control', 'private, no-store')
    return upstream.plusUsageSchedulerStatus(currentSession(request)!.idHash)
  })

  app.get('/api/agent-admin/dot-fallback-settings', { preHandler: requireAdmin }, async (request, reply) => {
    reply.header('Cache-Control', 'private, no-store')
    return upstream.dotFallbackSettings(currentSession(request)!.idHash)
  })

  app.put('/api/agent-admin/dot-fallback-settings', { preHandler: requireAdmin }, async (request, reply) => {
    reply.header('Cache-Control', 'private, no-store')
    const { enabled } = z.object({ enabled: z.boolean() }).strict().parse(request.body)
    const session = currentSession(request)!
    const result = await upstream.setDotFallback(session.idHash, enabled)
    audit(session.user.id, enabled ? 'plus.dot_fallback.enable' : 'plus.dot_fallback.disable')
    return result
  })

  app.get('/api/agent-admin/plus-usage-panel', { preHandler: requireAdmin }, async (request, reply) => {
    reply.header('Cache-Control', 'private, no-store')
    const force = (request.query as Record<string, unknown>).force === 'true'
    return getPlusUsagePanel({ force, includeDotUsage: true, sessionHash: currentSession(request)!.idHash })
  })

  app.post('/api/agent-admin/plus-usage/accounts/:id/refresh', {
    onRequest: async (_request, reply) => { reply.header('Cache-Control', 'private, no-store') },
    preHandler: requireAdmin
  }, async request => {
    const { id } = refreshParamsSchema.parse(request.params)
    emptyRefreshBody.parse(request.body)
    const session = currentSession(request)!
    try {
      const result = await refreshUsagePanelAccount(session.idHash, id)
      audit(session.user.id, 'plus.usage.quota_refresh', String(id), result)
      return result
    } catch (error) {
      // Upstream error text may contain account details; audit only the status.
      audit(session.user.id, 'plus.usage.quota_refresh', String(id), { ok: false, status: error instanceof UpstreamError ? error.status : 500 })
      throw error
    }
  })

  app.get('/api/agent-admin/plus-usage-alerts', { preHandler: requireAdmin }, async (_request, reply) => {
    reply.header('Cache-Control', 'private, no-store')
    return getPlusUsageAlertStatus()
  })

  app.post('/api/agent-admin/plus-usage-alerts/test', { preHandler: requireAdmin }, async (request, reply) => {
    z.object({}).strict().parse(request.body ?? {})
    reply.header('Cache-Control', 'private, no-store')
    return sendPlusUsageTestEmail(currentSession(request)!.user.id)
  })

  app.get('/api/agent-admin/plus-expiry', { preHandler: requireAdmin }, async (_request, reply) => {
    reply.header('Cache-Control', 'private, no-store')
    return getPlusExpiryState()
  })

  app.post('/api/agent-admin/plus-expiry/run', { preHandler: requireAdmin }, async (request, reply) => {
    audit(currentSession(request)!.user.id, 'plus.expiry.manual_run')
    void runPlusExpiryOnce()
    return reply.code(202).send({ ok: true, ...getPlusExpiryState() })
  })

  app.get('/api/agent-admin/plus-rate-limit-refresh', { preHandler: requireAdmin }, async () => getPlusRateLimitRefreshState())

  app.post('/api/agent-admin/plus-rate-limit-refresh/run', { preHandler: requireAdmin }, async (request, reply) => {
    const session = currentSession(request)!
    audit(session.user.id, 'plus.rate_limit_refresh.manual_run')
    void runPlusRateLimitRefreshOnce()
    return reply.code(202).send({ ok: true, ...getPlusRateLimitRefreshState() })
  })

  app.get('/api/agent-admin/users', { preHandler: requireAdmin }, async (request) => {
    const session = currentSession(request)!
    const result = await upstream.listUsers(session.idHash, userListParams(request.query as Record<string, unknown>))
    return { ...result, items: await withAgentState(session.idHash, result.items) }
  })

  app.put('/api/agent-admin/users/:userId/agent', { preHandler: requireAdmin }, async (request) => {
    const session = currentSession(request)!
    const { userId } = userIdParamsSchema.parse(request.params)
    const body = setAgentSchema.parse(request.body)
    await upstream.getUser(session.idHash, userId)
    setAgentEnabled(userId, session.user.id, body.enabled)
    audit(session.user.id, body.enabled ? 'agent.enable' : 'agent.disable', String(userId))
    return { ok: true, user_id: userId, enabled: body.enabled }
  })

  app.get('/api/agent-admin/agents/:agentId/bindings', { preHandler: requireAdmin }, async (request) => {
    const session = currentSession(request)!
    const { agentId } = agentIdParamsSchema.parse(request.params)
    const agent = (await withAgentState(session.idHash, [await upstream.getUser(session.idHash, agentId)]))[0]!
    const users = await boundUsers(session.idHash, agentId)
    return { agent, users }
  })

  app.post('/api/agent-admin/agents/:agentId/bindings', { preHandler: requireAdmin }, async (request) => {
    const session = currentSession(request)!
    const { agentId } = agentIdParamsSchema.parse(request.params)
    const body = bindSchema.parse(request.body)
    if (!isAgentUser(agentId)) throw new UpstreamError('目标用户尚未启用为业务代理', 400, 'AGENT_NOT_ENABLED')
    const target = await upstream.getUser(session.idHash, body.user_id)
    if (target.role === 'admin') throw new UpstreamError('管理员用户不能绑定为业务代理下级', 400, 'TARGET_IS_ADMIN')
    try { bindUserToAgent(agentId, body.user_id, session.user.id) } catch (error) { mapBindingError(error) }
    audit(session.user.id, 'agent.bind_user', String(agentId), { user_id: body.user_id })
    return { ok: true, agent_user_id: agentId, user_id: body.user_id }
  })

  app.delete('/api/agent-admin/agents/:agentId/bindings/:userId', { preHandler: requireAdmin }, async (request) => {
    const session = currentSession(request)!
    const { agentId, userId } = bindingParamsSchema.parse(request.params)
    unbindUserFromAgent(agentId, userId)
    audit(session.user.id, 'agent.unbind_user', String(agentId), { user_id: userId })
    return { ok: true }
  })

  app.get('/api/agent-portal/dashboard', { preHandler: requireSession }, async (request) => {
    const session = currentSession(request)!
    const agentUserId = agentIdForPortal(session, request.query as Record<string, unknown>)
    const hash = await adminSessionHash(session)
    const [agent, users] = await Promise.all([upstream.getUser(hash, agentUserId), boundUsers(hash, agentUserId)])
    const usage = users.length ? (await upstream.getBatchUsersUsage(hash, users.map((user) => user.id))).stats : {}
    const totalBalance = users.reduce((sum, user) => sum + (Number(user.balance) || 0), 0)
    const usageItems = Object.values(usage)
    const dashboard: AgentDashboard = {
      agent,
      users,
      usage,
      total_balance: totalBalance,
      total_today_actual_cost: usageItems.reduce((sum, item) => sum + (Number(item.today_actual_cost) || 0), 0),
      total_actual_cost: usageItems.reduce((sum, item) => sum + (Number(item.total_actual_cost) || 0), 0)
    }
    return dashboard
  })

  app.get('/api/agent-portal/users/:userId/balance-history', { preHandler: requireSession }, async (request) => {
    const session = currentSession(request)!
    const { userId } = userIdParamsSchema.parse(request.params)
    const agentUserId = agentIdForPortal(session, request.query as Record<string, unknown>)
    assertBound(agentUserId, userId)
    return upstream.getUserBalanceHistory(await adminSessionHash(session), userId, pageParams(request.query as Record<string, unknown>))
  })

  app.get('/api/agent-portal/users/:userId/models', { preHandler: requireSession }, async (request) => {
    const session = currentSession(request)!
    const { userId } = userIdParamsSchema.parse(request.params)
    const agentUserId = agentIdForPortal(session, request.query as Record<string, unknown>)
    assertBound(agentUserId, userId)
    return upstream.getUserModelStats(await adminSessionHash(session), userId, modelParams(request.query as Record<string, unknown>))
  })
}
