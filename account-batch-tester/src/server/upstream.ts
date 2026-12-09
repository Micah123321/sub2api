import type { UsageCostLog, Account, AgentUserUsageStats, BalanceHistoryResponse, BulkAccountUpdatePayload, BulkAccountUpdateResult, ManagedUser, ModelStatsResponse, PaginatedResponse, ProxyInfo, UpstreamUser } from '../shared/types.js'
import type { PlusUsageAlert } from '../shared/plus-usage-alerts.js'
import { config } from './config.js'
import { getSessionByHash, updateSessionTokens } from './database.js'

interface ApiEnvelope<T> { code: number | string; message?: string; reason?: string; data?: T }
interface AuthPayload { access_token: string; refresh_token?: string; expires_in?: number; token_type: string; user: UpstreamUser }
interface TwoFactorPayload { requires_2fa: true; temp_token: string; user_email_masked?: string }
export interface TestPayload { success: boolean; message: string; latency_ms?: number }
export interface UsageCostWindow { key: string; account_id: number; start_at: string; end_at: string }
export interface UsageWindowCosts { costs: Array<{ key: string; total_cost: number }> }
export interface TestAccountOptions { modelId?: string; prompt?: string; mode?: string }
interface TestEvent { type?: string; text?: string; success?: boolean; error?: string }
interface RequestOptions { method?: string; body?: unknown; signal?: AbortSignal; timeoutMs?: number; authSessionHash?: string; retryAuth?: boolean }

export class UpstreamError extends Error {
  constructor(message: string, public status: number, public code?: string, public retryable = false, public reason?: string) { super(message) }
}
const DEFAULT_TEST_MODEL = 'gpt-5.6-luna'
const refreshFlights = new Map<string, Promise<void>>()

function withTimeout(timeoutMs: number, external?: AbortSignal): { signal: AbortSignal; cleanup: () => void } {
  const controller = new AbortController()
  const timer = setTimeout(() => controller.abort(new DOMException('Timed out', 'TimeoutError')), timeoutMs)
  const abort = () => controller.abort(external?.reason ?? new DOMException('Cancelled', 'AbortError'))
  if (external?.aborted) abort()
  else external?.addEventListener('abort', abort, { once: true })
  return { signal: controller.signal, cleanup: () => { clearTimeout(timer); external?.removeEventListener('abort', abort) } }
}

async function decode<T>(response: Response): Promise<T> {
  const raw = await response.text()
  let body: ApiEnvelope<T>
  try { body = JSON.parse(raw) as ApiEnvelope<T> } catch { throw new UpstreamError('上游返回了非 JSON 响应', response.status, 'INVALID_RESPONSE', response.status >= 500) }
  if (!response.ok || String(body.code) !== '0') {
    const code = String(body.code ?? response.status)
    throw new UpstreamError(body.message || '上游请求失败', response.status, code, response.status === 429 || response.status >= 500, body.reason)
  }
  return body.data as T
}

function parseTestEventLine(line: string): TestPayload | null {
  const trimmed = line.trim()
  if (!trimmed.startsWith('data:')) return null
  const json = trimmed.slice(5).trim()
  if (!json || (!json.includes('test_complete') && !json.includes('"type":"error"') && !json.includes('"type": "error"'))) return null
  let event: TestEvent
  try { event = JSON.parse(json) as TestEvent } catch { return null }
  if (event.type === 'error') return { success: false, message: event.error || event.text || '账号测试失败' }
  if (event.type === 'test_complete') return { success: event.success !== false, message: event.text || (event.success === false ? '账号测试失败' : '测试成功') }
  return null
}

export function parseAccountTestSSE(text: string): TestPayload {
  for (const line of text.split(/\r?\n/)) {
    const terminal = parseTestEventLine(line)
    if (terminal) return terminal
  }
  throw new UpstreamError('账号测试流缺少终止事件', 502, 'INVALID_TEST_STREAM')
}

async function parseAccountTestStream(response: Response): Promise<TestPayload> {
  if (!response.body) throw new UpstreamError('账号测试流为空', 502, 'INVALID_TEST_STREAM')
  const reader = response.body.getReader()
  const decoder = new TextDecoder()
  let buffer = ''
  let droppingLargeLine = false
  let terminalResult: TestPayload | null = null
  while (true) {
    const { done, value } = await reader.read()
    if (done) break
    buffer += decoder.decode(value, { stream: true })
    let newline = buffer.indexOf('\n')
    while (newline >= 0) {
      const line = buffer.slice(0, newline)
      buffer = buffer.slice(newline + 1)
      if (droppingLargeLine) droppingLargeLine = false
      else {
        const terminal = parseTestEventLine(line)
        if (terminal && !terminalResult) terminalResult = terminal
      }
      newline = buffer.indexOf('\n')
    }
    if (buffer.length > 65_536) {
      buffer = ''
      droppingLargeLine = true
    }
  }
  buffer += decoder.decode()
  if (!droppingLargeLine && !terminalResult) terminalResult = parseTestEventLine(buffer)
  if (terminalResult) return terminalResult
  throw new UpstreamError('账号测试流缺少终止事件', 502, 'INVALID_TEST_STREAM')
}

async function refreshSession(sessionHash: string): Promise<void> {
  const existing = refreshFlights.get(sessionHash)
  if (existing) return existing
  const flight = (async () => {
    const session = getSessionByHash(sessionHash)
    if (!session?.refreshToken) throw new UpstreamError('登录已过期，请重新登录', 401, 'AUTH_REQUIRED')
    const result = await upstreamRequest<{ access_token: string; refresh_token?: string; expires_in?: number }>('/auth/refresh', { method: 'POST', body: { refresh_token: session.refreshToken }, retryAuth: false })
    updateSessionTokens(sessionHash, result.access_token, result.refresh_token ?? session.refreshToken, result.expires_in ?? 900)
  })().finally(() => refreshFlights.delete(sessionHash))
  refreshFlights.set(sessionHash, flight)
  return flight
}

async function authHeaders(route: string, sessionHash?: string): Promise<Record<string, string>> {
  const headers: Record<string, string> = { 'Content-Type': 'application/json', Accept: 'application/json' }
  if (route.startsWith('/admin/')) headers['X-Admin-UI-Request'] = '1'
  if (!sessionHash) return headers
  let session = getSessionByHash(sessionHash)
  if (!session) throw new UpstreamError('插件会话已过期，请重新登录', 401, 'AUTH_REQUIRED')
  if (session.tokenExpiresAt <= Date.now() + 60_000 && session.refreshToken) {
    await refreshSession(sessionHash)
    session = getSessionByHash(sessionHash)
  }
  if (!session) throw new UpstreamError('插件会话已过期，请重新登录', 401, 'AUTH_REQUIRED')
  headers.Authorization = 'Bearer ' + session.accessToken
  return headers
}

function normalizeNetworkError(error: unknown, external?: AbortSignal): UpstreamError {
  if (error instanceof UpstreamError) return error
  if (external?.aborted) return new UpstreamError('任务已取消', 499, 'CANCELLED')
  if (error instanceof Error && (error.name === 'AbortError' || error.name === 'TimeoutError')) return new UpstreamError('上游请求超时', 504, 'TIMEOUT', true)
  return new UpstreamError(error instanceof Error ? error.message : '无法连接上游服务', 502, 'NETWORK_ERROR', true)
}

async function isMissingExternalReward(response: Response): Promise<boolean> {
  const reader = response.body?.getReader()
  if (!reader) return false
  try {
    if (!/^application\/json(?:;|$)/i.test(response.headers.get('content-type') ?? '')) return false
    const chunks: Uint8Array[] = []
    let size = 0
    for (;;) {
      const { done, value } = await reader.read()
      if (done) break
      size += value.byteLength
      if (size > 4096) return false
      chunks.push(value)
    }
    const body = JSON.parse(Buffer.concat(chunks).toString('utf8')) as { code?: unknown; reason?: unknown } | null
    return body?.code === 404 && body.reason === 'REDEEM_CODE_NOT_FOUND'
  } catch { return false } finally { await reader.cancel().catch(() => undefined); reader.releaseLock() }
}

// This integration never consults browser or agent-portal sessions.
export async function xboardRewardsRequest<T>(externalRef: string, amountUSD?: string, action?: 'expire'): Promise<T> {
  if (!config.XBOARD_REWARDS_ADMIN_API_KEY) throw new UpstreamError('Xboard rewards upstream credentials are not configured', 503, 'XBOARD_REWARDS_UNAVAILABLE')
  const timeout = withTimeout(config.UPSTREAM_TIMEOUT_MS)
  try {
    const issuing = amountUSD !== undefined
    const route = '/admin/redeem-codes/external-rewards' + (issuing ? '' : '/' + encodeURIComponent(externalRef)) + (action === 'expire' ? '/expire' : '')
    const response = await fetch(config.upstreamApiBase + route, {
      method: issuing || action === 'expire' ? 'POST' : 'GET',
      headers: { 'Content-Type': 'application/json', Accept: 'application/json', 'x-api-key': config.XBOARD_REWARDS_ADMIN_API_KEY, 'Idempotency-Key': externalRef },
      body: issuing ? JSON.stringify({ external_ref: externalRef, amount_usd: amountUSD }) : undefined,
      signal: timeout.signal, redirect: 'error'
    })
    // Never propagate upstream error text: it may contain a credential or issued code.
    if (!response.ok) {
      if (response.status === 404) {
        const absent = await isMissingExternalReward(response)
        if (absent && !issuing && action === undefined) {
          throw new UpstreamError('External reward does not exist', 404, 'EXTERNAL_REWARD_NOT_FOUND')
        }
        throw new UpstreamError('Upstream reward endpoint is unavailable', 502, 'XBOARD_REWARDS_UPSTREAM_ERROR')
      }
      const status = [400, 409, 429, 503].includes(response.status) ? response.status : 502
      await response.body?.cancel()
      throw new UpstreamError('Upstream reward request failed', status, status === 409 ? 'EXTERNAL_REWARD_CONFLICT' : 'XBOARD_REWARDS_UPSTREAM_ERROR')
    }
    const body = await response.json() as ApiEnvelope<T>
    if (!body || body.code !== 0 || !body.data) throw new UpstreamError('Invalid upstream reward response', 502, 'XBOARD_REWARDS_INVALID_RESPONSE')
    return body.data
  } catch (error) {
    if (error instanceof UpstreamError) throw error
    if (timeout.signal.aborted) throw new UpstreamError('Upstream reward request timed out', 504, 'XBOARD_REWARDS_TIMEOUT', true)
    throw new UpstreamError('Upstream reward service is unavailable', 502, 'XBOARD_REWARDS_UPSTREAM_ERROR', true)
  } finally { timeout.cleanup() }
}

export async function upstreamRequest<T>(route: string, options: RequestOptions = {}): Promise<T> {
  const timeout = withTimeout(options.timeoutMs ?? config.UPSTREAM_TIMEOUT_MS, options.signal)
  try {
    timeout.signal.throwIfAborted()
    const headers = await authHeaders(route, options.authSessionHash)
    timeout.signal.throwIfAborted()
    const response = await fetch(config.upstreamApiBase + route, { method: options.method ?? 'GET', headers, body: options.body === undefined ? undefined : JSON.stringify(options.body), signal: timeout.signal })
    if (response.status === 401 && options.authSessionHash && options.retryAuth !== false) {
      timeout.signal.throwIfAborted()
      await refreshSession(options.authSessionHash)
      return upstreamRequest<T>(route, { ...options, retryAuth: false })
    }
    return await decode<T>(response)
  } catch (error) { throw normalizeNetworkError(error, options.signal) } finally { timeout.cleanup() }
}

async function testAccount(sessionHash: string, accountId: number, signal?: AbortSignal, options: TestAccountOptions = {}, retryAuth = true): Promise<TestPayload> {
  const timeout = withTimeout(config.TEST_TIMEOUT_MS, signal)
  const started = Date.now()
  try {
    const route = '/admin/accounts/' + accountId + '/test'
    const headers = await authHeaders(route, sessionHash)
    headers.Accept = 'text/event-stream'
    const body: Record<string, unknown> = { model_id: options.modelId ?? DEFAULT_TEST_MODEL }
    if (options.prompt !== undefined) body.prompt = options.prompt
    if (options.mode !== undefined) body.mode = options.mode
    const response = await fetch(config.upstreamApiBase + route, { method: 'POST', headers, body: JSON.stringify(body), signal: timeout.signal })
    if (response.status === 401 && retryAuth) {
      await refreshSession(sessionHash)
      return testAccount(sessionHash, accountId, signal, options, false)
    }
    if (!response.ok) return await decode<TestPayload>(response)
    const contentType = response.headers.get('content-type') ?? ''
    const result = contentType.includes('application/json') ? await decode<TestPayload>(response) : await parseAccountTestStream(response)
    return { ...result, latency_ms: result.latency_ms ?? Date.now() - started }
  } catch (error) { throw normalizeNetworkError(error, signal) } finally { timeout.cleanup() }
}

async function dotFallbackSettings(sessionHash: string): Promise<{ enabled: boolean | null }> {
  const data = await upstreamRequest<Record<string, unknown>>('/admin/settings', { authSessionHash: sessionHash })
  const enabled = data?.openai_dot_fallback_enabled
  return { enabled: typeof enabled === 'boolean' ? enabled : null }
}

export const upstream = {
  dotFallbackSettings,
  setDotFallback: async (sessionHash: string, enabled: boolean) => {
    // Older settings handlers may interpret a partial update as a full replacement.
    const current = await dotFallbackSettings(sessionHash)
    if (current.enabled === null) throw new UpstreamError('当前后端未提供 Dot 设置', 503, 'DOT_SETTINGS_UNAVAILABLE')
    if (current.enabled === enabled) return current
    await upstreamRequest('/admin/settings', { method: 'PUT', authSessionHash: sessionHash, retryAuth: false, body: { openai_dot_fallback_enabled: enabled } })
    const saved = await dotFallbackSettings(sessionHash)
    if (saved.enabled !== enabled) throw new UpstreamError('后端未确认 Dot 自动兜底设置', 502, 'DOT_SETTINGS_UNCONFIRMED')
    return saved
  },
  accountDotUsage: (sessionHash: string, accountIds: number[], signal: AbortSignal) =>
    upstreamRequest<{ accounts: Record<string, unknown>; history_complete: boolean }>('/admin/accounts/dot-usage', {
      method: 'POST', authSessionHash: sessionHash, body: { account_ids: accountIds }, signal
    }),
  plusUsageSchedulerStatus: async (sessionHash: string): Promise<{ enabled: boolean | null }> => {
    const settings = await upstreamRequest<Record<string, unknown>>('/admin/settings', { authSessionHash: sessionHash })
    const enabled = settings.openai_plus_usage_scheduler_enabled
    return { enabled: typeof enabled === 'boolean' ? enabled : null }
  },
  mailDeliverySettings: async (sessionHash: string) => {
    const settings = await upstreamRequest<Record<string, unknown>>('/admin/settings', { authSessionHash: sessionHash })
    return { configured: typeof settings.smtp_host === 'string' && settings.smtp_host.trim().length > 0, useTls: settings.smtp_use_tls === true }
  },
  sendTestEmail: (sessionHash: string, email: string, useTls: boolean) => upstreamRequest<{ message: string }>('/admin/settings/send-test-email', { method: 'POST', authSessionHash: sessionHash, body: { email, smtp_use_tls: useTls }, timeoutMs: 60000 }),
  sendPlusUsageAlerts: (sessionHash: string, alerts: PlusUsageAlert[]) => upstreamRequest<{ message: string }>('/admin/settings/plus-usage-alerts', { method: 'POST', authSessionHash: sessionHash, body: { scope: 'pool', alerts }, timeoutMs: 60000 }),
  publicSettings: () => upstreamRequest<Record<string, unknown>>('/settings/public'),
  login: (body: Record<string, unknown>) => upstreamRequest<AuthPayload | TwoFactorPayload>('/auth/login', { method: 'POST', body }),
  login2FA: (tempToken: string, totpCode: string) => upstreamRequest<AuthPayload>('/auth/login/2fa', { method: 'POST', body: { temp_token: tempToken, totp_code: totpCode } }),
  currentUser: (sessionHash: string) => upstreamRequest<UpstreamUser>('/auth/me', { authSessionHash: sessionHash }),
  logout: (refreshToken: string | null) => refreshToken ? upstreamRequest<void>('/auth/logout', { method: 'POST', body: { refresh_token: refreshToken }, retryAuth: false }).catch(() => undefined) : Promise.resolve(),
  listAccounts: (sessionHash: string, params: URLSearchParams) => upstreamRequest<PaginatedResponse<Account>>('/admin/accounts?' + params.toString(), { authSessionHash: sessionHash }),
  getAccount: (sessionHash: string, accountId: number, signal?: AbortSignal) => upstreamRequest<Account>('/admin/accounts/' + accountId, { authSessionHash: sessionHash, signal }),
  refreshAccountQuota: (sessionHash: string, accountId: number) => upstreamRequest<{
    usage_snapshot_persisted: boolean; rate_limit_cleared: boolean; cache_persisted: boolean; credits_cache_persisted: boolean; warning_code?: string
  }>('/admin/openai/accounts/' + accountId + '/quota/refresh', { method: 'POST', authSessionHash: sessionHash, retryAuth: false }),
  exportAccountData: (sessionHash: string, ids: number[], signal?: AbortSignal) => upstreamRequest<{ accounts: Array<{ name: string; platform: string; type: string; credentials?: Record<string, unknown> }> }>('/admin/accounts/data?include_proxies=false&ids=' + ids.join(','), { authSessionHash: sessionHash, timeoutMs: 60000, signal }),
  getProxy: (sessionHash: string, proxyId: number, signal?: AbortSignal) => upstreamRequest<{ protocol: string; host: string; port: number; username?: string; password?: string; status: string }>('/admin/proxies/' + proxyId, { authSessionHash: sessionHash, signal }),
  listActiveProxies: (sessionHash: string) => upstreamRequest<ProxyInfo[]>('/admin/proxies/all', { authSessionHash: sessionHash }),
  markAccountError: (sessionHash: string, accountId: number, signal?: AbortSignal) => upstreamRequest<Account>('/admin/accounts/' + accountId, { method: 'PUT', authSessionHash: sessionHash, body: { status: 'error' }, signal }),
  updateAccountProxy: (sessionHash: string, accountId: number, proxyId: number) => upstreamRequest<Account>('/admin/accounts/' + accountId, { method: 'PUT', authSessionHash: sessionHash, body: { proxy_id: proxyId } }),
  bulkUpdateAccounts: (sessionHash: string, payload: BulkAccountUpdatePayload) => upstreamRequest<BulkAccountUpdateResult>('/admin/accounts/bulk-update', { method: 'POST', authSessionHash: sessionHash, body: payload }),
  listUsers: (sessionHash: string, params: URLSearchParams) => upstreamRequest<PaginatedResponse<ManagedUser>>('/admin/users?' + params.toString(), { authSessionHash: sessionHash }),
  getUser: (sessionHash: string, userId: number) => upstreamRequest<ManagedUser>('/admin/users/' + userId, { authSessionHash: sessionHash }),
  getUserBalanceHistory: (sessionHash: string, userId: number, params: URLSearchParams) => upstreamRequest<BalanceHistoryResponse>('/admin/users/' + userId + '/balance-history?' + params.toString(), { authSessionHash: sessionHash }),
  getUsageWindowCosts: (sessionHash: string, windows: UsageCostWindow[]) => upstreamRequest<UsageWindowCosts>('/admin/usage/window-costs', { method: 'POST', authSessionHash: sessionHash, body: { windows } }),
  listAccountUsageCosts: (sessionHash: string, accountId: number, params: URLSearchParams) => {
    const query = new URLSearchParams(params)
    query.set('account_id', String(accountId))
    return upstreamRequest<PaginatedResponse<UsageCostLog>>('/admin/usage?' + query.toString(), { authSessionHash: sessionHash })
  },
  getDashboardModelStats: (sessionHash: string, params: URLSearchParams) => { const query = new URLSearchParams(params); query.set('model_source', 'requested'); return upstreamRequest<ModelStatsResponse>('/admin/dashboard/models?' + query.toString(), { authSessionHash: sessionHash }) },
  getAccountModelStats: (sessionHash: string, accountId: number, params: URLSearchParams) => { const query = new URLSearchParams(params); query.set('account_id', String(accountId)); query.set('model_source', 'requested'); return upstreamRequest<ModelStatsResponse>('/admin/dashboard/models?' + query.toString(), { authSessionHash: sessionHash }) },
  getUserModelStats: (sessionHash: string, userId: number, params: URLSearchParams) => { params.set('user_id', String(userId)); return upstreamRequest<ModelStatsResponse>('/admin/dashboard/models?' + params.toString(), { authSessionHash: sessionHash }) },
  getBatchUsersUsage: (sessionHash: string, userIds: number[]) => upstreamRequest<{ stats: Record<string, AgentUserUsageStats> }>('/admin/dashboard/users-usage', { method: 'POST', authSessionHash: sessionHash, body: { user_ids: userIds } }),
  testAccount
}
