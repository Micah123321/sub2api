import type { Account, PlusDollarRow, PlusDollarUsage, PlusFiveHourDollarRow } from '../shared/types.js'
import { codexFiveHourUsagePercent, codexSevenDayUsagePercent, usagePanelPlan } from './account-inspection.js'
import { listUsageOauthAccounts } from './plus-usage-monitor.js'
import { upstream, UpstreamError, type UsageCostWindow } from './upstream.js'
import { DEFAULT_PLUS_5H_TOTAL_USD, DEFAULT_PLUS_7D_TOTAL_USD, DEFAULT_TEAM_5H_TOTAL_USD, DEFAULT_TEAM_7D_TOTAL_USD } from '../shared/plus-dollar-estimates.js'

const CYCLE_MS = 168 * 3600000
const FIVE_HOUR_MS = 5 * 3600000
const MAX_WINDOWS = 200
const CACHE_TTL_MS = 5000
const MAX_CACHE_SESSIONS = 64
const MAX_CACHE_ACCOUNTS = 2000
interface DollarCacheEntry { promise: Promise<PlusDollarUsage>; generatedAt: number; expiresAt: number; pending: boolean; userId: number }
const dollarCache = new Map<string, DollarCacheEntry>()

export function clearPlusDollarUsageCache(): void { dollarCache.clear() }

function cacheDeadline(result: PlusDollarUsage): number {
  const generated = Date.parse(result.generated_at)
  let deadline = generated + CACHE_TTL_MS
  for (const row of result.accounts) {
    for (const reset of [row.reset_at, row.five_hour.reset_at]) {
      const timestamp = reset === null ? NaN : Date.parse(reset)
      if (timestamp > generated) deadline = Math.min(deadline, timestamp)
    }
  }
  return deadline
}

// Identity isolation includes pending requests. Never share results across sessions.
export async function getPlusDollarUsage(sessionHash: string): Promise<PlusDollarUsage> {
  let refreshed = false
  for (;;) {
    // Revalidate authorization even on cache hits (portal credentials can change
    // under a stable session hash, and an admin may have been demoted).
    let user
    try { user = await upstream.currentUser(sessionHash) } catch (error) { dollarCache.delete(sessionHash); throw error }
    if (user.role !== 'admin' || user.status === 'disabled') {
      dollarCache.delete(sessionHash)
      throw new UpstreamError('需要有效管理员身份读取窗口成本', 403, 'ADMIN_REQUIRED')
    }
    const now = Date.now()
    let entry = dollarCache.get(sessionHash)
    if (entry && entry.userId !== user.id) { dollarCache.delete(sessionHash); entry = undefined }
    if (entry && !entry.pending && (now >= entry.expiresAt || now < entry.generatedAt)) {
      dollarCache.delete(sessionHash)
      entry = undefined
    }
    const started = !entry
    if (!entry) {
      for (const [key, cached] of dollarCache) {
        if (!cached.pending && (cached.expiresAt <= now || dollarCache.size >= MAX_CACHE_SESSIONS)) dollarCache.delete(key)
      }
      if (dollarCache.size >= MAX_CACHE_SESSIONS) throw new UpstreamError('窗口成本请求繁忙，请稍后重试', 503, 'WINDOW_COSTS_BUSY')
      entry = { promise: collectDollarUsage(sessionHash), generatedAt: now, expiresAt: now + CACHE_TTL_MS, pending: true, userId: user.id }
      dollarCache.set(sessionHash, entry)
      const current = entry
      void current.promise.then(result => {
        current.pending = false
        current.generatedAt = Date.parse(result.generated_at)
        current.expiresAt = cacheDeadline(result)
        const completedAt = Date.now()
        if ((result.accounts.length > MAX_CACHE_ACCOUNTS || completedAt >= current.expiresAt || completedAt < current.generatedAt) && dollarCache.get(sessionHash) === current) dollarCache.delete(sessionHash)
      }, () => {
        if (dollarCache.get(sessionHash) === current) dollarCache.delete(sessionHash)
      })
    }
    const result = await entry.promise
    const completedAt = Date.now()
    const generated = Date.parse(result.generated_at)
    // A query can straddle reset. Discard that snapshot even for its first reader.
    const crossedReset = result.accounts.some(row => [row.reset_at, row.five_hour.reset_at].some(reset => {
      const timestamp = reset === null ? NaN : Date.parse(reset)
      return timestamp > generated && timestamp <= completedAt
    }))
    // Keep expired work singleflight until it settles. Only its initiator may
    // return a slow snapshot; waiters refresh once using the new collection time.
    if (crossedReset || completedAt < generated || (!started && completedAt >= entry.expiresAt)) {
      if (dollarCache.get(sessionHash) === entry) dollarCache.delete(sessionHash)
      if (refreshed) throw new UpstreamError('窗口成本快照已过期，请稍后重试', 503, 'WINDOW_COSTS_BUSY', true)
      refreshed = true
      continue
    }
    return structuredClone(result)
  }
}

// Require an absolute timestamp with timezone. Relative reset_after_seconds may be stale.
export function absoluteTimestamp(value: unknown): number | null {
  if (typeof value !== 'string' || !/^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(?:[.][0-9]+)?(?:Z|[+-][0-9]{2}:[0-9]{2})$/.test(value)) return null
  const day = value.slice(0, 10)
  const calendar = Date.parse(day + 'T00:00:00Z')
  if (!Number.isFinite(calendar) || new Date(calendar).toISOString().slice(0, 10) !== day || Number(value.slice(11, 13)) > 23) return null
  const ms = Date.parse(value)
  return Number.isFinite(ms) ? ms : null
}

function fiveHourRow(account: Account, now: number): PlusFiveHourDollarRow {
  const value = codexFiveHourUsagePercent(account)
  const percent = value !== null && value >= 0 && value <= 100 ? value : null
  const resetValue = account.extra?.codex_5h_reset_at ?? account.credentials?.codex_5h_reset_at
  const fraction = typeof resetValue === 'string' ? /[.]([0-9]+)/.exec(resetValue)?.[1] : undefined
  const reset = fraction && /[1-9]/.test(fraction.slice(3)) ? null : absoluteTimestamp(resetValue)
  const valid = reset !== null && reset > now && reset - FIVE_HOUR_MS <= now
  const exhausted = valid && percent === 100
  return {
    estimate_source: 'logs', used_percent_assumed: false,
    used_percent: reset !== null && reset <= now && percent !== null ? 0 : percent,
    cycle_start_at: valid ? new Date(reset - FIVE_HOUR_MS).toISOString() : null,
    reset_at: reset === null ? null : new Date(reset).toISOString(),
    used_usd: null, estimated_total_usd: null, window_remaining_usd: exhausted ? 0 : null,
    estimated_remaining_usd: exhausted ? 0 : null, limited_by_7d: false, weekly_remaining_unknown: false,
    reason: valid ? null : '缺少有效的当前 5h 周期绝对重置时间'
  }
}

export function dollarRow(account: Account, now: number): PlusDollarRow {
  const rawPercent = codexSevenDayUsagePercent(account)
  const percent = rawPercent !== null && Number.isFinite(rawPercent) && rawPercent >= 0 && rawPercent <= 100 ? rawPercent : null
  const resetValue = account.extra?.codex_7d_reset_at ?? account.credentials?.codex_7d_reset_at
  // Reject sub-millisecond reset precision rather than silently moving a boundary.
  const fraction = typeof resetValue === 'string' ? /[.]([0-9]+)/.exec(resetValue)?.[1] : undefined
  const reset = fraction && /[1-9]/.test(fraction.slice(3)) ? null : absoluteTimestamp(resetValue)
  const valid = reset !== null && reset > now && reset - CYCLE_MS <= now
  return { plan_type: usagePanelPlan(account) ?? undefined, account_id: account.id, account_name: account.name, five_hour: fiveHourRow(account, now),
    estimate_source: 'logs', used_percent_assumed: false,
    used_7d_percent: reset !== null && reset <= now && percent !== null ? 0 : percent,
    cycle_start_at: valid ? new Date(reset - CYCLE_MS).toISOString() : null,
    reset_at: reset === null ? null : new Date(reset).toISOString(), used_usd: null,
    estimated_total_usd: null, estimated_remaining_usd: valid && percent === 100 ? 0 : null,
    reason: valid ? null : '缺少有效的当前周期绝对重置时间' }
}

export function estimateDollars(row: PlusDollarRow, used: number): void {
  row.used_usd = used
  const percent = row.used_7d_percent
  if (percent === null || percent === 0 || used <= 0) {
    row.reason = percent === null ? '缺少有效的 7d 用量百分比' : percent === 0 ? '0% 用量，无法推算美元容量' : '缺少正值日志成本，无法推算美元容量'
    return
  }
  const total = used / (percent / 100)
  if (!Number.isFinite(total)) { row.reason = '估算金额超出有效范围'; return }
  row.estimated_total_usd = total
  row.estimated_remaining_usd = Math.max(0, total - used)
}

function estimateFiveHourDollars(row: PlusFiveHourDollarRow, used: number): void {
  row.used_usd = used
  const percent = row.used_percent
  if (percent === null || percent === 0 || used <= 0) {
    row.reason = percent === null ? '缺少有效的 5h 用量百分比' : percent === 0 ? '5h 用量为 0%，美元容量未知' : '5h 周期内没有正值日志成本，美元容量未知'
    return
  }
  const total = used / (percent / 100)
  if (!Number.isFinite(total)) { row.reason = '5h 估算金额超出有效范围'; return }
  row.estimated_total_usd = total
  row.window_remaining_usd = Math.max(0, total - used)
  row.estimated_remaining_usd = row.window_remaining_usd
}

function applyDefaultEstimates(row: PlusDollarRow): void {
  const five = row.five_hour
  if (row.estimated_total_usd === null) {
    row.estimate_source = 'default'
    row.used_percent_assumed = row.used_7d_percent === null
    row.estimated_total_usd = DEFAULT_PLUS_7D_TOTAL_USD
    row.estimated_remaining_usd = DEFAULT_PLUS_7D_TOTAL_USD * (1 - (row.used_7d_percent ?? 0) / 100)
    row.reason = (row.reason ? row.reason + '；' : '') + '按默认 7d 总容量 $' + DEFAULT_PLUS_7D_TOTAL_USD.toFixed(2) + ' 估算' + (row.used_percent_assumed ? '，已用比例未知，按全额剩余估算' : '')
  }
  if (five.estimated_total_usd === null) {
    five.estimate_source = 'default'
    five.used_percent_assumed = five.used_percent === null
    five.estimated_total_usd = DEFAULT_PLUS_5H_TOTAL_USD
    five.window_remaining_usd = DEFAULT_PLUS_5H_TOTAL_USD * (1 - (five.used_percent ?? 0) / 100)
    five.estimated_remaining_usd = five.window_remaining_usd
    five.reason = (five.reason ? five.reason + '；' : '') + '按默认 5h 总容量 $' + DEFAULT_PLUS_5H_TOTAL_USD.toFixed(2) + ' 估算' + (five.used_percent_assumed ? '，已用比例未知，按全额剩余估算' : '')
  }
}

function applyTeamEstimates(row: PlusDollarRow): void {
  const apply = (window: '5h' | '7d') => {
    const target = window === '5h' ? row.five_hour : row
    const percent = window === '5h' ? row.five_hour.used_percent : row.used_7d_percent
    const budget = window === '5h' ? DEFAULT_TEAM_5H_TOTAL_USD : DEFAULT_TEAM_7D_TOTAL_USD
    const inferred = target.estimated_total_usd
    const total = inferred === null ? budget : Math.min(inferred, budget)
    target.estimated_total_usd = total
    target.estimate_source = inferred === null ? 'default' : 'logs'
    // Unknown usage is not a full balance; logged spend can only reduce the budget.
    const remaining = percent === null ? null : Math.max(0, Math.min(total * (1 - percent / 100), total - (target.used_usd ?? 0)))
    target.estimated_remaining_usd = remaining
    if (window === '5h') row.five_hour.window_remaining_usd = remaining
    if (inferred === null || inferred > budget) {
      target.reason = (target.reason ? target.reason + '；' : '') + '按 Team / Business 保守 ' + window + ' 总容量 $' + budget.toFixed(2) + (inferred === null ? ' 估算' : ' 封顶')
    }
    if (percent === null) target.reason = (target.reason ? target.reason + '；' : '') + '已用比例未知，剩余额度暂不计入'
  }
  apply('7d')
  apply('5h')
}

function applyWeeklyLimit(row: PlusDollarRow): void {
  const five = row.five_hour
  // Default weekly estimates are also a budget limit; expired usage was reset before fallback.
  const weekly = row.estimated_remaining_usd
  if (weekly === 0 || (weekly !== null && five.estimated_remaining_usd !== null && weekly < five.estimated_remaining_usd)) {
    five.estimated_remaining_usd = weekly
    five.limited_by_7d = true
  }
  five.weekly_remaining_unknown = weekly === null && five.estimated_remaining_usd !== null && five.estimated_remaining_usd > 0
}

// Validate the entire response before exposing any amount from a batch.
async function windowCosts(sessionHash: string, windows: UsageCostWindow[]): Promise<Map<string, number>> {
  const data = await upstream.getUsageWindowCosts(sessionHash, windows)
  if (!data || !Array.isArray(data.costs) || data.costs.length !== windows.length) throw new Error('incomplete')
  const expected = new Set(windows.map(window => window.key))
  const costs = new Map<string, number>()
  for (const cost of data.costs) {
    if (!cost || !expected.has(cost.key) || costs.has(cost.key) || typeof cost.total_cost !== 'number' || !Number.isFinite(cost.total_cost) || cost.total_cost < 0) throw new Error('invalid')
    costs.set(cost.key, cost.total_cost)
  }
  return costs
}

async function collectDollarUsage(sessionHash: string): Promise<PlusDollarUsage> {
  const source = await listUsageOauthAccounts(sessionHash)
  const now = Date.now()
  const accounts = source.map(account => dollarRow(account, now))
  const end = new Date(now).toISOString()
  const windows: UsageCostWindow[] = []
  for (const row of accounts) {
    if (row.cycle_start_at) windows.push({ key: row.account_id + ':7d', account_id: row.account_id, start_at: row.cycle_start_at, end_at: end })
    if (row.five_hour.cycle_start_at) windows.push({ key: row.account_id + ':5h', account_id: row.account_id, start_at: row.five_hour.cycle_start_at, end_at: end })
  }
  const costs = new Map<string, number>()
  let failure: string | null = null
  try {
    // Keep all batches provisional: a failed batch never yields partial pool sums.
    for (let offset = 0; offset < windows.length; offset += MAX_WINDOWS) {
      const batch = await windowCosts(sessionHash, windows.slice(offset, offset + MAX_WINDOWS))
      for (const [key, cost] of batch) costs.set(key, cost)
    }
  } catch (error) {
    if (error instanceof UpstreamError && [401, 403].includes(error.status)) throw error
    costs.clear()
    failure = error instanceof UpstreamError && [404, 405, 501].includes(error.status)
      ? '上游版本未提供窗口成本聚合接口；实际金额未知'
      : '窗口成本聚合失败或数据无效；实际金额未知'
  }
  for (const row of accounts) {
    if (failure) {
      if (row.cycle_start_at) row.reason = failure
      if (row.five_hour.cycle_start_at) row.five_hour.reason = failure
    } else {
      const weekly = costs.get(row.account_id + ':7d')
      const five = costs.get(row.account_id + ':5h')
      if (weekly !== undefined) estimateDollars(row, weekly)
      if (five !== undefined) estimateFiveHourDollars(row.five_hour, five)
    }
    if ((row.plan_type ?? 'plus') === 'plus') applyDefaultEstimates(row)
    else applyTeamEstimates(row)
    applyWeeklyLimit(row)
  }
  const covered = accounts.filter(row => row.used_usd !== null)
  const estimable = accounts.filter(row => row.estimated_total_usd !== null)
  const remaining = accounts.filter(row => row.estimated_remaining_usd !== null)
  const sum = (rows: PlusDollarRow[], key: 'used_usd' | 'estimated_total_usd' | 'estimated_remaining_usd') => {
    if (!rows.length) return null
    const value = rows.reduce((total, row) => total + row[key]!, 0)
    return Number.isFinite(value) ? value : null
  }
  const fiveRows = accounts.map(row => row.five_hour)
  const fiveCovered = fiveRows.filter(row => row.used_usd !== null)
  const fiveEstimable = fiveRows.filter(row => row.estimated_total_usd !== null)
  const fiveRemaining = fiveRows.filter(row => row.estimated_remaining_usd !== null)
  const sumFive = (rows: PlusFiveHourDollarRow[], key: 'used_usd' | 'estimated_total_usd' | 'estimated_remaining_usd') => {
    if (!rows.length) return null
    const value = rows.reduce((total, row) => total + row[key]!, 0)
    return Number.isFinite(value) ? value : null
  }
  return { defaulted_accounts: accounts.filter(row => row.estimate_source === 'default').length,
    assumed_unused_accounts: accounts.filter(row => row.used_percent_assumed).length, five_hour: {
    defaulted_accounts: fiveRows.filter(row => row.estimate_source === 'default').length,
    assumed_unused_accounts: fiveRows.filter(row => row.used_percent_assumed).length,
    covered_accounts: fiveCovered.length, estimable_accounts: fiveEstimable.length,
    remaining_known_accounts: fiveRemaining.length, unknown_accounts: fiveRows.length - fiveRemaining.length,
    incomplete_accounts: fiveRows.length - fiveCovered.length,
    limited_by_7d_accounts: fiveRows.filter(row => row.limited_by_7d).length,
    weekly_remaining_unknown_accounts: fiveRows.filter(row => row.weekly_remaining_unknown).length,
    used_usd: sumFive(fiveCovered, 'used_usd'), estimated_total_usd: sumFive(fiveEstimable, 'estimated_total_usd'),
    estimated_remaining_usd: sumFive(fiveRemaining, 'estimated_remaining_usd')
  }, generated_at: new Date(now).toISOString(), accounts, account_count: accounts.length,
    covered_accounts: covered.length, estimable_accounts: estimable.length, remaining_known_accounts: remaining.length, unknown_accounts: accounts.length - remaining.length,
    incomplete_accounts: accounts.length - covered.length, used_usd: sum(covered, 'used_usd'),
    estimated_total_usd: sum(estimable, 'estimated_total_usd'), estimated_remaining_usd: sum(remaining, 'estimated_remaining_usd') }
}
