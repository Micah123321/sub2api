import type { PlusDollarUsage, Account, AccountFilters, AgentBindingView, AgentDashboard, AgentManagedUser, AgentPortalAdminAuthStatus, BalanceHistoryResponse, BulkAccountUpdatePayload, BulkAccountUpdateResult, FreeAutoActiveStatus, JobDetail, JobDetailQuery, LoginChallenge, ModelStatsResponse, PaginatedResponse, PlusModelUsage, PlusRateLimitRefreshStatus, PlusUsagePanel, PlusUsageRefreshResult, PublicLoginSettings, RandomProxyBindResult, SessionInfo, TestJob } from '../shared/types.js'
import type { PlusUsageAlertStatus, PlusUsageTestEmailResult } from '../shared/plus-usage-alerts.js'
import type { JobHistoryQuery } from '../shared/types.js'
import type { TrialScan, TrialScanSettings, TrialSelection, TrialTokenExport } from '../shared/free-trial.js'
import type { OperatingPricingResponse, RechargeConversion } from '../shared/operating-pricing.js'

export class ApiError extends Error {
  constructor(message: string, public status: number, public code: string) { super(message) }
}
async function request<T>(url: string, init: RequestInit = {}): Promise<T> {
  const headers = new Headers(init.headers)
  if (init.body !== undefined && !headers.has('Content-Type')) headers.set('Content-Type', 'application/json')
  const response = await fetch(url, { ...init, credentials: 'include', headers })
  const contentType = response.headers.get('content-type') ?? ''
  const body = contentType.includes('application/json') ? await response.json() as { error?: { message?: string; code?: string } } : null
  if (!response.ok) {
    if (response.status === 401) window.dispatchEvent(new CustomEvent('plugin-auth-expired'))
    throw new ApiError(body?.error?.message ?? '请求失败', response.status, body?.error?.code ?? 'REQUEST_FAILED')
  }
  return body as T
}
const query = (params: object) => {
  const result = new URLSearchParams()
  for (const [key, value] of Object.entries(params)) if (value !== undefined && value !== '') result.set(key, String(value))
  return result.toString()
}
export const api = {
  loginConfig: () => request<PublicLoginSettings>('/api/session/config'),
  me: () => request<SessionInfo>('/api/session/me'),
  login: (body: Record<string, unknown>) => request<SessionInfo | LoginChallenge>('/api/session/login', { method: 'POST', body: JSON.stringify(body) }),
  login2FA: (challengeId: string, code: string) => request<SessionInfo>('/api/session/2fa', { method: 'POST', body: JSON.stringify({ challenge_id: challengeId, totp_code: code }) }),
  logout: () => request<{ ok: boolean }>('/api/session/logout', { method: 'POST' }),
  accounts: (params: { page: number; page_size: number } & AccountFilters) => request<PaginatedResponse<Account>>('/api/accounts?' + query(params)),
  randomProxyBind: (body: { accounts?: Account[]; select_all: boolean; filters?: AccountFilters }) => request<RandomProxyBindResult>('/api/accounts/random-proxy-bind', { method: 'POST', body: JSON.stringify(body) }),
  bulkUpdateAccounts: (body: { accounts?: Account[]; account_ids?: number[]; select_all: boolean; filters?: AccountFilters; updates: BulkAccountUpdatePayload }) => request<BulkAccountUpdateResult>('/api/accounts/bulk-update', { method: 'POST', body: JSON.stringify(body) }),
  exportAccessTokens: (body: { accounts?: Account[]; select_all: boolean; filters?: AccountFilters }) => request<{ tokens: string[]; missing: string[]; total: number }>('/api/accounts/export-tokens', { method: 'POST', body: JSON.stringify(body) }),
  createTrialScan: (body: TrialSelection) => request<TrialScan>('/api/accounts/trial-scans', { method: 'POST', body: JSON.stringify(body) }),
  trialScanSettings: () => request<TrialScanSettings>('/api/trial-scans/config'),
  latestTrialScan: () => request<TrialScan | null>('/api/trial-scans/latest'),
  trialScan: (id: string) => request<TrialScan>('/api/trial-scans/' + encodeURIComponent(id)),
  cancelTrialScan: (id: string) => request<TrialScan>('/api/trial-scans/' + encodeURIComponent(id) + '/cancel', { method: 'POST', body: JSON.stringify({}) }),
  exportTrialTokens: (id: string) => request<TrialTokenExport>('/api/trial-scans/' + encodeURIComponent(id) + '/export-tokens', { method: 'POST', body: JSON.stringify({}) }),
  createJob: (body: { accounts?: Account[]; select_all: boolean; filters?: AccountFilters; concurrency: number }) => request<TestJob>('/api/test-jobs', { method: 'POST', body: JSON.stringify(body) }),
  jobs: () => request<TestJob[]>('/api/test-jobs'),
  jobsPage: (params: JobHistoryQuery, signal?: AbortSignal) => request<PaginatedResponse<TestJob>>('/api/test-jobs?' + query(params), { signal }),
  job: (id: string, params?: JobDetailQuery, signal?: AbortSignal) => request<JobDetail>('/api/test-jobs/' + encodeURIComponent(id) + (params ? '?' + query(params) : ''), { signal }),
  cancelJob: (id: string) => request<{ ok: boolean }>('/api/test-jobs/' + encodeURIComponent(id) + '/cancel', { method: 'POST' }),
  resumeJob: (id: string) => request<{ ok: boolean }>('/api/test-jobs/' + encodeURIComponent(id) + '/resume', { method: 'POST' }),
  retryJob: (id: string) => request<{ ok: boolean; count: number }>('/api/test-jobs/' + encodeURIComponent(id) + '/retry-failed', { method: 'POST' }),
  agentPortalAuth: () => request<AgentPortalAdminAuthStatus>('/api/agent-admin/portal-auth'),
  saveAgentPortalAuth: (body: { email: string; password: string; turnstile_token?: string; tencent_captcha_ticket?: string; tencent_captcha_randstr?: string }) => request<AgentPortalAdminAuthStatus | LoginChallenge>('/api/agent-admin/portal-auth/login', { method: 'POST', body: JSON.stringify(body) }),
  saveAgentPortalAuth2FA: (challengeId: string, totpCode: string) => request<AgentPortalAdminAuthStatus>('/api/agent-admin/portal-auth/2fa', { method: 'POST', body: JSON.stringify({ challenge_id: challengeId, totp_code: totpCode }) }),
  testAgentPortalAuth: () => request<AgentPortalAdminAuthStatus & { ok: true }>('/api/agent-admin/portal-auth/test', { method: 'POST', body: JSON.stringify({}) }),
  clearAgentPortalAuth: () => request<{ ok: boolean; configured: false }>('/api/agent-admin/portal-auth', { method: 'DELETE' }),
  freeAutoActive: () => request<FreeAutoActiveStatus>('/api/agent-admin/free-auto-active'),
  runFreeAutoActive: () => request<FreeAutoActiveStatus & { ok: true }>('/api/agent-admin/free-auto-active/run', { method: 'POST', body: JSON.stringify({}) }),
  plusDollarUsage: () => request<PlusDollarUsage>('/api/agent-admin/plus-dollar-usage'),
  operatingPricing: () => request<OperatingPricingResponse>('/api/operating-pricing'),
  publishPricing: (body: RechargeConversion & { row_ids: string[] }) => request<{ ok: boolean; message?: string; count?: number }>('/api/operating-pricing/publish', { method: 'POST', body: JSON.stringify(body) }),
  addPublishedPricing: (body:RechargeConversion & {revision:string;row_ids:string[]}) => request<{ok:boolean;count:number}>('/api/operating-pricing/add-published',{method:'POST',body:JSON.stringify(body)}),
  bindPublishedPricing: (body:{revision:string;quote_id:string;source_id:string}) => request<{ok:boolean}>('/api/operating-pricing/bind-published',{method:'POST',body:JSON.stringify(body)}),
  publishedPricing: () => request<import('../shared/public-pricing.js').PublicPricingSnapshot & {revision:string;unresolved_ids?:string[]}>('/api/operating-pricing/published'),
  removePublishedPricing: (body:{revision:string;row_ids:string[]}) => request<{ok:boolean;count:number}>('/api/operating-pricing/remove-published',{method:'POST',body:JSON.stringify(body)}),
  updatePublishedPricing: (body: RechargeConversion) => request<{ok:boolean;message?:string}>('/api/operating-pricing/update-published', {method:'POST',body:JSON.stringify(body)}),
  unpublishPricing: () => request<{ ok: boolean }>('/api/operating-pricing/publish', { method: 'DELETE' }),
  plusUsageAlerts: () => request<PlusUsageAlertStatus>('/api/agent-admin/plus-usage-alerts'),
  sendPlusUsageTestEmail: () => request<PlusUsageTestEmailResult>('/api/agent-admin/plus-usage-alerts/test', { method: 'POST', body: JSON.stringify({}) }),
  plusUsageSchedulerStatus: () => request<{ enabled: boolean | null }>('/api/agent-admin/plus-usage-scheduler'),
  plusUsagePanel: (force = false) => request<PlusUsagePanel>('/api/agent-admin/plus-usage-panel' + (force ? '?force=true' : ''), { cache: 'no-store' }),
  refreshPlusUsageAccount: (id: number) => request<PlusUsageRefreshResult>('/api/agent-admin/plus-usage/accounts/' + id + '/refresh', { method: 'POST', body: JSON.stringify({}) }),
  plusModelUsage: (params: { start_date?: string; end_date?: string; timezone?: string }) => request<PlusModelUsage>('/api/agent-admin/plus-model-usage?' + query(params)),
  plusRateLimitRefresh: () => request<PlusRateLimitRefreshStatus>('/api/agent-admin/plus-rate-limit-refresh'),
  runPlusRateLimitRefresh: () => request<PlusRateLimitRefreshStatus & { ok: true }>('/api/agent-admin/plus-rate-limit-refresh/run', { method: 'POST', body: JSON.stringify({}) }),
  agentUsers: (params: { page: number; page_size: number; search?: string; role?: string; status?: string }) => request<PaginatedResponse<AgentManagedUser>>('/api/agent-admin/users?' + query(params)),
  setBusinessAgent: (userId: number, enabled: boolean) => request<{ ok: boolean; user_id: number; enabled: boolean }>('/api/agent-admin/users/' + userId + '/agent', { method: 'PUT', body: JSON.stringify({ enabled }) }),
  agentBindings: (agentId: number) => request<AgentBindingView>('/api/agent-admin/agents/' + agentId + '/bindings'),
  bindAgentUser: (agentId: number, userId: number) => request<{ ok: boolean }>('/api/agent-admin/agents/' + agentId + '/bindings', { method: 'POST', body: JSON.stringify({ user_id: userId }) }),
  unbindAgentUser: (agentId: number, userId: number) => request<{ ok: boolean }>('/api/agent-admin/agents/' + agentId + '/bindings/' + userId, { method: 'DELETE' }),
  agentDashboard: () => request<AgentDashboard>('/api/agent-portal/dashboard'),
  agentBalanceHistory: (userId: number, params: { page: number; page_size: number; type?: string }) => request<BalanceHistoryResponse>('/api/agent-portal/users/' + userId + '/balance-history?' + query(params)),
  agentModels: (userId: number, params: { start_date?: string; end_date?: string; model_source?: string }) => request<ModelStatsResponse>('/api/agent-portal/users/' + userId + '/models?' + query(params))
}
