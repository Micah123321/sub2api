import type { Account, PlusUsageSchedulingHint } from '../shared/types.js'
import { usagePanelPlan } from './account-inspection.js'
import { plusSchedulingExpiry } from './plus-usage-expiry.js'

const FIVE_MINUTES = 5 * 60_000
const SEVEN_DAYS = 7 * 86_400_000
const MAX_AGE = 8 * 3_600_000

function number(value: unknown): number | null {
  if (typeof value !== 'number' && (typeof value !== 'string' || !value.trim())) return null
  const parsed = Number(value)
  return Number.isFinite(parsed) && parsed >= 0 && parsed <= 100 ? parsed : null
}

function timestamp(value: unknown): number | null {
  if (typeof value !== 'string' || !value.trim()) return null
  const parsed = Date.parse(value)
  return Number.isFinite(parsed) ? parsed : null
}

function resetAt(extra: Record<string, unknown>, window: '5h' | '7d', observed: number): number | null {
  const absolute = extra['codex_' + window + '_reset_at']
  if (absolute !== undefined) return timestamp(absolute)
  const raw = extra['codex_' + window + '_reset_after_seconds']
  if (typeof raw !== 'number' && (typeof raw !== 'string' || !raw.trim())) return null
  const seconds = Number(raw)
  return Number.isFinite(seconds) && seconds >= 0 && seconds <= SEVEN_DAYS / 1000
    ? observed + seconds * 1000 : null
}

export function plusUsageSchedulingHint(account: Account, now = Date.now()): PlusUsageSchedulingHint {
  const hint: PlusUsageSchedulingHint = { reason: 'waiting_data', remaining_percent: null }
  if (account.platform !== 'openai' || account.type !== 'oauth' || usagePanelPlan(account) === null
    || account.parent_account_id != null || account.status !== 'active' || !account.schedulable) {
    return { ...hint, reason: 'unavailable' }
  }
  const extra = account.extra ?? {}
  const observed = timestamp(extra.codex_usage_updated_at)
  if (observed === null || observed > now || now - observed >= MAX_AGE) return hint
  const used = number(extra.codex_7d_used_percent)
  const reset = resetAt(extra, '7d', observed)
  if (used === null || reset === null || reset <= now || reset > now + SEVEN_DAYS) return hint
  hint.remaining_percent = 100 - used
  const used5h = number(extra.codex_5h_used_percent)
  const reset5h = resetAt(extra, '5h', observed)
  if (used >= 100 || (used5h !== null && used5h >= 100 && reset5h !== null && reset5h > now && reset5h <= now + SEVEN_DAYS)) {
    return { ...hint, reason: 'window_exhausted' }
  }
  const expiry = plusSchedulingExpiry(account, now)
  if (expiry) return { ...hint, reason: 'expiry_priority', expires_at: new Date(expiry.at).toISOString(), expiry_source: expiry.source }
  return { ...hint, reason: used === 0 ? 'zero_usage_priority' : reset - now <= 86_400_000 ? 'reset_priority' : 'balanced' }
}

export function plusUsageSchedulingHints(accounts: Account[], now = Date.now()): Map<number, PlusUsageSchedulingHint> {
  const hints = new Map(accounts.map(account => [account.id, plusUsageSchedulingHint(account, now)]))
  const peers = new Map<string, Array<{ account: Account; hint: PlusUsageSchedulingHint }>>()
  for (const account of accounts) {
    const hint = hints.get(account.id)!
    if (hint.reason !== 'balanced' && hint.reason !== 'reset_priority' && hint.reason !== 'zero_usage_priority') continue
    const extra = account.extra!
    const observed = timestamp(extra.codex_usage_updated_at)!
    const bucket = Math.floor(resetAt(extra, '7d', observed)! / FIVE_MINUTES)
    const memberships = [...new Set(account.group_ids ?? account.groups?.map(group => group.id) ?? [])].sort((left, right) => left - right).join(',')
    const key = String(account.priority ?? 0) + ':' + memberships + ':' + bucket
    const group = peers.get(key) ?? []
    group.push({ account, hint })
    peers.set(key, group)
  }
  for (const group of peers.values()) {
    const minimum = Math.min(...group.map(({ hint }) => Math.floor(hint.remaining_percent! / 5)))
    for (const { hint } of group) {
      if (hint.reason === 'balanced' && Math.floor(hint.remaining_percent! / 5) > minimum) hint.reason = 'headroom_priority'
    }
  }
  return hints
}
