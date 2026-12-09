import type { Account, AccountDotUsage, DotFallbackReason, DotMode, DotUsageWindow, PlusUsageAccountRow, PlusUsagePanel, PlusUsageRefreshResult, PlusUsageTrendPoint } from '../shared/types.js'
import { currentCodexUsage, isUsagePanelAccount, plusFiveHourLimit, usagePanelPlan } from './account-inspection.js'
import { USAGE_PLANS, type UsagePlan } from '../shared/usage-plans.js'
import { config } from './config.js'
import { aggregatePlusUsage } from './plus-usage-aggregation.js'
import { buildGlobalPrediction, estimateFromCycle } from './plus-usage-prediction.js'
import { plusUsageSchedulingHints } from './plus-usage-scheduling.js'
import { AGENT_PORTAL_ADMIN_SESSION_HASH, audit, getAgentPortalAdminAuthStatus, getLatestPlusUsageSnapshotTime, insertPlusUsageSnapshots, listPlusUsageSnapshotsSince, prunePlusUsageSnapshots, updateSessionUser } from './database.js'
import { upstream, UpstreamError } from './upstream.js'

const SNAPSHOT_MIN_INTERVAL_MS = 10 * 60 * 1000
const TREND_WINDOW_HOURS = 48
const TREND_MAX_POINTS = 200

interface SeriesPoint { t: number; value: number }

async function assertPortalAdminAuth(): Promise<string> {
  const status = getAgentPortalAdminAuthStatus()
  if (!status.configured) throw new UpstreamError('未配置代理看板读取授权，无法读取 Plus 用量面板', 503, 'ADMIN_SESSION_REQUIRED')
  const user = await upstream.currentUser(AGENT_PORTAL_ADMIN_SESSION_HASH)
  if (user.role !== 'admin' || user.status === 'disabled') throw new UpstreamError('代理看板读取授权不是可用管理员，无法读取 Plus 用量面板', 403, 'ADMIN_REQUIRED')
  updateSessionUser(AGENT_PORTAL_ADMIN_SESSION_HASH, user)
  return AGENT_PORTAL_ADMIN_SESSION_HASH
}

const refreshingAccounts = new Set<number>()

export async function refreshUsagePanelAccount(sessionHash: string, accountId: number): Promise<PlusUsageRefreshResult> {
  if (refreshingAccounts.has(accountId)) throw new UpstreamError('该账号正在刷新额度，请稍后查看', 409, 'QUOTA_REFRESH_IN_PROGRESS')
  refreshingAccounts.add(accountId)
  try {
    const account = await upstream.getAccount(sessionHash, accountId)
    if (account.id !== accountId || !isUsagePanelAccount(account)) throw new UpstreamError('该账号不在用量面板中', 404, 'USAGE_ACCOUNT_NOT_FOUND')
    const result = await upstream.refreshAccountQuota(sessionHash, accountId)
    if (typeof result?.usage_snapshot_persisted !== 'boolean' || typeof result.rate_limit_cleared !== 'boolean') {
      throw new UpstreamError('上游未确认额度同步结果，请稍后查看面板', 502, 'QUOTA_REFRESH_UNCONFIRMED')
    }
    return {
      account_id: accountId,
      ok: result.usage_snapshot_persisted && result.cache_persisted === true && result.credits_cache_persisted === true && !result.warning_code,
      usage_snapshot_persisted: result.usage_snapshot_persisted,
      rate_limit_cleared: result.rate_limit_cleared
    }
  } finally { refreshingAccounts.delete(accountId) }
}

export async function listUsageOauthAccounts(sessionHash: string): Promise<Account[]> {
  const result: Account[] = []
  let page = 1
  let pages = 1
  do {
    const params = new URLSearchParams({ page: String(page), page_size: '100', platform: 'openai', type: 'oauth' })
    const response = await upstream.listAccounts(sessionHash, params)
    result.push(...response.items)
    pages = response.pages
    page += 1
  } while (page <= pages)
  return Array.from(new Map(result.filter(isUsagePanelAccount).map(account => [account.id, account])).values())
}

export async function listPlusOauthAccounts(sessionHash: string): Promise<Account[]> {
  return (await listUsageOauthAccounts(sessionHash)).filter(account => usagePanelPlan(account) === 'plus')
}

function snapshotRows(accounts: Account[]) {
  const now = Date.now()
  return accounts.map((account) => ({
    plan: usagePanelPlan(account)!,
    accountId: account.id,
    accountName: account.name,
    status: account.status,
    ...currentCodexUsage(account, now)
  }))
}

export function collectUsageSnapshot(sessionHash: string, accounts: Account[], force = false, plans: UsagePlan[] = USAGE_PLANS): { collected: boolean; takenAt: string | null } {
  const now = Date.now()
  const takenAt = new Date(now).toISOString()
  const eligible = accounts.filter(isUsagePanelAccount)
  let collected = false
  let latest: string | null = null
  for (const plan of plans) {
    const previous = getLatestPlusUsageSnapshotTime(plan)
    if (previous && (!latest || previous > latest)) latest = previous
    if (!force && previous && now - Date.parse(previous) < SNAPSHOT_MIN_INTERVAL_MS) continue
    const rows = eligible.filter(account => usagePanelPlan(account) === plan)
    if (!rows.length) continue
    insertPlusUsageSnapshots(takenAt, snapshotRows(rows))
    collected = true
  }
  if (collected) prunePlusUsageSnapshots()
  return { collected, takenAt: collected ? takenAt : latest }
}

export function collectPlusUsageSnapshot(sessionHash: string, accounts: Account[], force = false) {
  return collectUsageSnapshot(sessionHash, accounts, force, ['plus'])
}

export { buildGlobalPrediction } from './plus-usage-prediction.js'

function aggregateSeries(rows: Array<{ taken_at: string; account_id: number; used_7d: number | null }>): Array<{ t: number; avg7d: number; count: number }> {
  const byTime = new Map<string, { sum: number; count: number }>()
  for (const row of rows) {
    if (row.used_7d === null) continue
    const bucket = byTime.get(row.taken_at) ?? { sum: 0, count: 0 }
    bucket.sum += row.used_7d
    bucket.count += 1
    byTime.set(row.taken_at, bucket)
  }
  return Array.from(byTime.entries())
    .map(([takenAt, bucket]) => ({ t: Date.parse(takenAt), avg7d: bucket.sum / bucket.count, count: bucket.count }))
    .sort((left, right) => left.t - right.t)
}

function accountSeries(rows: Array<{ taken_at: string; account_id: number; used_7d: number | null }>, accountId: number): SeriesPoint[] {
  return rows
    .filter((row) => row.account_id === accountId && row.used_7d !== null)
    .map((row) => ({ t: Date.parse(row.taken_at), value: row.used_7d as number }))
}

function resetBuckets(resetAt: number | null): 'lt24h' | '24to48h' | 'gt48h' | 'unknown' {
  if (resetAt === null || resetAt <= Date.now()) return 'unknown'
  const hours = (resetAt - Date.now()) / 3_600_000
  if (hours <= 24) return 'lt24h'
  if (hours <= 48) return '24to48h'
  return 'gt48h'
}

export function accountDotMode(account: Account): { mode: DotMode; reason: DotFallbackReason | null } {
  const normalize = (v: unknown) => typeof v === 'string' ? v.trim().toLowerCase() : ''
  const auth = normalize(account.credentials?.auth_mode)
  const legacy = normalize(account.credentials?.openai_auth_mode)
  const pat = (v: string) => v === 'personalaccesstoken' || v === 'personal_access_token'
  if (account.platform === 'openai' && account.type === 'oauth' && account.parent_account_id == null &&
      auth !== 'agentidentity' && !pat(auth) && !pat(legacy)) {
    if (account.extra?.openai_dot_enabled === true) return { mode: 'manual_dot', reason: null }
    if (account.extra?.openai_dot_fallback_active === true) {
      const reason = account.extra.openai_dot_fallback_reason
      return { mode: 'auto_dot', reason: reason === '7d_exhausted' || reason === '5h_pool_pressure' ? reason : null }
    }
  }
  return { mode: 'normal', reason: null }
}

function readDotWindow(value: unknown): DotUsageWindow | null {
  if (!value || typeof value !== 'object') return null
  const { requests, input_tokens, output_tokens, cost_usd, total_tokens, unclassified_requests } = value as Partial<DotUsageWindow>
  const count = (n: unknown): n is number => typeof n === 'number' && Number.isSafeInteger(n) && n >= 0
  if (!count(requests) || !count(input_tokens) || !count(output_tokens) || typeof cost_usd !== 'number' || !Number.isFinite(cost_usd) || cost_usd < 0) return null
  return { requests, input_tokens, output_tokens, cost_usd, ...(count(total_tokens) ? { total_tokens } : {}), ...(count(unclassified_requests) ? { unclassified_requests } : {}) }
}

export async function loadDotUsage(sessionHash: string, ids: number[]): Promise<Map<number, AccountDotUsage>> {
  const usage = new Map<number, AccountDotUsage>()
  // Bound optional enrichment across all batches, not per request or per account.
  const signal = AbortSignal.timeout(5000)
  for (let offset = 0; offset < ids.length && !signal.aborted; offset += 200) {
    const batch = ids.slice(offset, offset + 200)
    try {
      const result = await upstream.accountDotUsage(sessionHash, batch, signal)
      for (const id of batch) {
        const entry = result?.accounts?.[id]
        if (!entry || typeof entry !== 'object') continue
        const windows = entry as Partial<Record<keyof AccountDotUsage, unknown>>
        const five_hour = readDotWindow(windows.five_hour), seven_day = readDotWindow(windows.seven_day)
        if (five_hour && seven_day) {
          const normal = windows.normal as Partial<AccountDotUsage> | undefined
          const normalFive = readDotWindow(normal?.five_hour), normalSeven = readDotWindow(normal?.seven_day)
          usage.set(id, { five_hour, seven_day, ...(normalFive && normalSeven ? { normal: { five_hour: normalFive, seven_day: normalSeven } } : {}) })
        }
      }
    } catch (error) {
      // A missing endpoint or invalid session affects every remaining batch.
      if (error instanceof UpstreamError && [401, 403, 404, 405, 429].includes(error.status)) break
    }
  }
  return usage
}

export async function getPlusUsagePanel(options: { force?: boolean; includeTeam?: boolean; includeDotUsage?: boolean; sessionHash?: string } = {}): Promise<PlusUsagePanel> {
  const sessionHash = options.sessionHash ?? await assertPortalAdminAuth()
  const plans: UsagePlan[] = options.includeTeam === false ? ['plus'] : USAGE_PLANS
  const accounts = (await listUsageOauthAccounts(sessionHash)).filter(account => plans.includes(usagePanelPlan(account)!))
  collectUsageSnapshot(sessionHash, accounts, options.force === true, plans)

  const trendSince = new Date(Date.now() - TREND_WINDOW_HOURS * 3_600_000).toISOString()
  const history = listPlusUsageSnapshotsSince(trendSince, plans)

  const dotUsage = options.includeDotUsage ? await loadDotUsage(sessionHash, accounts.map(account => account.id)) : undefined
  const now = Date.now()
  const schedulingHints = plusUsageSchedulingHints(accounts, now)
  const rows: PlusUsageAccountRow[] = accounts.map((account) => {
    const { used5h, used7d, reset5hAt, reset7dAt } = currentCodexUsage(account, now)
    const cycle = estimateFromCycle(used7d, reset7dAt, now)
    const plan = usagePanelPlan(account)!
    const fiveHourLimit = plan === 'plus' ? plusFiveHourLimit(account) : undefined
    const noFiveHour = fiveHourLimit === 'weekly_only' || fiveHourLimit === 'absent'
    return {
      plan_type: plan, five_hour_limit: fiveHourLimit,
      account_id: account.id,
      account_name: account.name,
      status: account.status,
      schedulable: account.schedulable,
      used_5h_percent: noFiveHour ? null : used5h,
      used_7d_percent: used7d,
      reset_5h_at: noFiveHour || reset5hAt === null ? null : new Date(reset5hAt).toISOString(),
      reset_7d_at: reset7dAt === null ? null : new Date(reset7dAt).toISOString(),
      predicted_exhaustion_hours: cycle.hours_until_exhausted,
      predicted_exhaustion_at: cycle.exhausted_at,
      burn_rate_per_hour: cycle.rate_percent_per_hour,
      prediction_state: cycle.state,
      scheduling: schedulingHints.get(account.id),
      ...(dotUsage && { ...accountDotMode(account), dot_usage: dotUsage.get(account.id) ?? null })
    }
  })

  const weighted = options.includeTeam !== false
  const { fiveHour, sevenDay } = aggregatePlusUsage(rows, weighted)
  const capacityUnits = sevenDay.capacity_units
  const usedUnits = sevenDay.used_units
  const trendSeries = aggregateSeries(history)
  const latestAvg = trendSeries.length > 0 ? trendSeries[trendSeries.length - 1]!.avg7d : (sevenDay.used_percent ?? 0)

  const reset7dBuckets = { lt24h: 0, from24to48h: 0, after48h: 0, unknown: 0 }
  const future7dResets: number[] = []
  for (const row of rows) {
    const bucket = resetBuckets(row.reset_7d_at === null ? null : Date.parse(row.reset_7d_at))
    if (bucket === 'lt24h') reset7dBuckets.lt24h += 1
    else if (bucket === '24to48h') reset7dBuckets.from24to48h += 1
    else if (bucket === 'gt48h') reset7dBuckets.after48h += 1
    else reset7dBuckets.unknown += 1
    if (row.reset_7d_at !== null) {
      const resetAt = Date.parse(row.reset_7d_at)
      if (Number.isFinite(resetAt) && resetAt > Date.now()) future7dResets.push(resetAt)
    }
  }

  const nextResetAt = future7dResets.length > 0 ? new Date(Math.min(...future7dResets)).toISOString() : null
  const lastResetAt = future7dResets.length > 0 ? new Date(Math.max(...future7dResets)).toISOString() : null
  const globalPrediction = buildGlobalPrediction(rows, now, weighted)

  // Keep independent sampling schedules from appearing as jumps in a mixed pool.
  const trendByPlan = Object.fromEntries(plans.map(plan => [plan,
    aggregateSeries(history.filter(row => (row.usage_plan ?? 'plus') === plan)).slice(-TREND_MAX_POINTS).map(point => ({
      taken_at: new Date(point.t).toISOString(), avg_used_7d_percent: point.avg7d, account_count: point.count
    }))
  ])) as Partial<Record<UsagePlan, PlusUsageTrendPoint[]>>
  const trend = trendByPlan.plus ?? []

  const panel: PlusUsagePanel = {
    generated_at: new Date().toISOString(),
    plan_counts: {
      plus: accounts.filter(account => usagePanelPlan(account) === 'plus').length,
      team: accounts.filter(account => usagePanelPlan(account) === 'team').length,
      business: accounts.filter(account => usagePanelPlan(account) === 'business').length
    },
    total_accounts: accounts.length,
    accounts_with_7d_data: sevenDay.account_count,
    status_counts: {
      active: rows.filter((row) => row.status === 'active').length,
      rate_limited: rows.filter((row) => row.status === 'rate_limited').length,
      other: rows.filter((row) => row.status !== 'active' && row.status !== 'rate_limited').length
    },
    capacity_units: capacityUnits,
    used_units: usedUnits,
    free_units: Math.max(0, capacityUnits - usedUnits),
    utilization_percent: sevenDay.used_percent ?? 0,
    avg_used_7d_percent: sevenDay.used_percent ?? 0,
    avg_used_5h_percent: fiveHour.used_percent ?? 0,
    reset_stats: {
      buckets: reset7dBuckets,
      next_7d_reset_at: nextResetAt,
      last_7d_reset_at: lastResetAt,
      avg_hours_until_7d_reset: future7dResets.length > 0 ? future7dResets.reduce((sum, resetAt) => sum + (resetAt - Date.now()), 0) / future7dResets.length / 3_600_000 : null
    },
    prediction: globalPrediction,
    trend,
    trend_by_plan: trendByPlan,
    accounts: rows.sort((left, right) => (right.used_7d_percent ?? -1) - (left.used_7d_percent ?? -1))
  }

  audit(null, 'plus.usage_panel.view', undefined, { total: panel.total_accounts, utilization: Math.round(panel.utilization_percent * 10) / 10 })
  return panel
}
