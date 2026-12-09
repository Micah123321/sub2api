import type { Account } from '../shared/types.js'
import { USAGE_PLANS, type UsagePlan } from '../shared/usage-plans.js'

export function readString(source: unknown, keys: string[]): string {
  if (!source || typeof source !== 'object') return ''
  const record = source as Record<string, unknown>
  for (const key of keys) {
    const value = record[key]
    if (typeof value === 'string' && value.trim()) return value.trim().toLowerCase()
  }
  return ''
}

function readNumber(source: unknown, keys: string[]): number | null {
  if (!source || typeof source !== 'object') return null
  const record = source as Record<string, unknown>
  for (const key of keys) {
    const value = record[key]
    if (typeof value === 'number' && Number.isFinite(value)) return value
    if (typeof value === 'string' && value.trim()) {
      const parsed = Number(value.trim().replace(/%$/, ''))
      if (Number.isFinite(parsed)) return parsed
    }
  }
  return null
}

function readRaw(source: unknown, keys: string[]): unknown {
  if (!source || typeof source !== 'object') return null
  const record = source as Record<string, unknown>
  for (const key of keys) {
    if (record[key] !== undefined && record[key] !== null) return record[key]
  }
  return null
}

function nestedUsageNumber(source: unknown, keys: string[]): number | null {
  if (!source || typeof source !== 'object') return null
  const record = source as Record<string, unknown>
  for (const key of keys) {
    const value = record[key]
    if (!value || typeof value !== 'object') continue
    const percent = readNumber(value, ['used_percent', 'usage_percent', 'percent', 'utilization'])
    if (percent !== null) return percent
  }
  return null
}

export function codexPlan(account: Account): string {
  return readString(account.credentials, ['plan_type', 'chatgpt_plan_type', 'subscription_tier', 'subscription_type']) || readString(account.extra, ['plan_type', 'chatgpt_plan_type', 'subscription_tier', 'subscription_type'])
}

export function usagePanelPlan(account: Account): UsagePlan | null {
  const plan = codexPlan(account)
  return USAGE_PLANS.includes(plan as UsagePlan) ? plan as UsagePlan : null
}

export function plusFiveHourLimit(account: Account): 'present' | 'weekly_only' | 'absent' | 'unknown' {
  const record = (value: unknown): value is Record<string, unknown> => !!value && typeof value === 'object' && !Array.isArray(value)
  const minutes = account.extra?.codex_5h_window_minutes
  const observedFive = minutes === 300 || minutes === '300'
  const snapshot = account.extra?.codex_quota_usage_snapshot
  if (snapshot == null) return observedFive ? 'present' : 'unknown'
  if (!record(snapshot) || (snapshot.plan_type && snapshot.plan_type !== 'plus') || !record(snapshot.rate_limit)) return 'unknown'
  const durations = new Set<number>()
  for (const slot of [snapshot.rate_limit.primary_window, snapshot.rate_limit.secondary_window]) {
    if (slot == null) continue
    if (!record(slot)) return 'unknown'
    const seconds = slot.limit_window_seconds
    if ((seconds !== 18000 && seconds !== 604800 && seconds !== 2592000) || durations.has(seconds)) return 'unknown'
    durations.add(seconds)
  }
  if (durations.has(18000)) return 'present'
  if (observedFive) return 'unknown'
  if (durations.size === 1 && durations.has(604800)) return 'weekly_only'
  return durations.size ? 'absent' : 'unknown'
}

export function isUsagePanelAccount(account: Account): boolean {
  return account.platform === 'openai' && account.type === 'oauth' && account.parent_account_id == null
    && usagePanelPlan(account) !== null && !isExpiredPlusAccount(account)
}

export function codexSevenDayUsagePercent(account: Account): number | null {
  if (account.extra?.codex_7d_used_percent === null) return null
  const direct = readNumber(account.extra, ['codex_7d_used_percent', 'codex_secondary_used_percent', 'seven_day_used_percent', 'usage_7d_percent'])
    ?? readNumber(account.credentials, ['codex_7d_used_percent', 'seven_day_used_percent', 'usage_7d_percent'])
    ?? readNumber(account as unknown as Record<string, unknown>, ['codex_7d_used_percent', 'seven_day_used_percent', 'usage_7d_percent'])
  if (direct !== null) return direct

  const nested = nestedUsageNumber(account.extra, ['seven_day', '7d', 'codex_7d'])
    ?? nestedUsageNumber(account.credentials, ['seven_day', '7d', 'codex_7d'])
  if (nested !== null) return nested

  const passive = readNumber(account.extra, ['passive_usage_7d_utilization'])
  if (passive !== null) return passive > 0 && passive <= 1 ? passive * 100 : passive
  return null
}

export function isFreeZeroSevenDayUsageAccount(account: Account): boolean {
  if (account.platform !== 'openai' || account.type !== 'oauth') return false
  if (!['active', 'rate_limited'].includes(account.status)) return false
  if (codexPlan(account) !== 'free') return false
  const usage = codexSevenDayUsagePercent(account)
  return usage !== null && usage <= 0
}

export function isExpiredPlusAccount(account: Account, now = Date.now()): boolean {
  if (account.platform !== 'openai' || account.type !== 'oauth' || account.parent_account_id != null || codexPlan(account) !== 'plus') return false
  const reset = codexWindowResetAt(account, '7d', now)
  return reset !== null && reset > now + 7 * 86_400_000
}

export function isPlusRateLimitRefreshAccount(account: Account): boolean {
  if (account.platform !== 'openai' || account.type !== 'oauth') return false
  if (account.status !== 'rate_limited') return false
  if (codexPlan(account) !== 'plus' || isExpiredPlusAccount(account)) return false
  const usage = codexSevenDayUsagePercent(account)
  return usage !== null && Math.abs(usage - 100) > 0.0001
}

export function codexFiveHourUsagePercent(account: Account): number | null {
  if (account.extra?.codex_5h_used_percent === null) return null
  const direct = readNumber(account.extra, ['codex_5h_used_percent', 'codex_primary_used_percent', 'five_hour_used_percent'])
    ?? readNumber(account.credentials, ['codex_5h_used_percent', 'five_hour_used_percent'])
  if (direct !== null) return direct
  const sessionWindow = readNumber(account.extra, ['session_window_utilization'])
  if (sessionWindow !== null) return sessionWindow > 0 && sessionWindow <= 1 ? sessionWindow * 100 : sessionWindow
  return null
}

function parseResetDate(value: unknown): number | null {
  if (typeof value === 'string' && value.trim()) {
    const parsed = Date.parse(value.trim())
    return Number.isFinite(parsed) ? parsed : null
  }
  return null
}

// Match the main service: a saved usage value belongs only to its reset window.
export function currentCodexUsage(account: Account, now = Date.now()) {
  const reset5hAt = codexWindowResetAt(account, '5h', now)
  const reset7dAt = codexWindowResetAt(account, '7d', now)
  const current = (used: number | null, resetAt: number | null) => used !== null && resetAt !== null && resetAt <= now ? 0 : used
  return {
    used5h: current(codexFiveHourUsagePercent(account), reset5hAt),
    used7d: current(codexSevenDayUsagePercent(account), reset7dAt),
    reset5hAt, reset7dAt
  }
}

export function codexWindowResetAt(account: Account, window: '5h' | '7d', now = Date.now()): number | null {
  if (account.extra?.['codex_' + window + '_reset_at'] === null) return null
  const suffix = window === '5h' ? '5h' : '7d'
  const alternate = window === '5h' ? 'primary' : 'secondary'
  const resetAt = parseResetDate(readRaw(account.extra, ['codex_' + suffix + '_reset_at']))
    ?? parseResetDate(readRaw(account.credentials, ['codex_' + suffix + '_reset_at']))
  if (resetAt !== null) return resetAt
  const resetAfter = readNumber(account.extra, ['codex_' + suffix + '_reset_after_seconds', 'codex_' + alternate + '_reset_after_seconds'])
  const observedAt = parseResetDate(readRaw(account.extra, ['codex_usage_updated_at']))
  // Relative durations are meaningful only at the saved observation time.
  if (resetAfter !== null && resetAfter >= 0 && observedAt !== null) return observedAt + resetAfter * 1000
  return null
}
