import type { PlusUsageAccountRow, PlusUsagePanel } from '../shared/types.js'
import { usageCapacityWeight } from '../shared/plus-dollar-estimates.js'

export const SEVEN_DAY_WINDOW_HOURS = 168
const HOUR_MS = 3_600_000
const MIN_ELAPSED_HOURS = 1

type CycleState = NonNullable<PlusUsageAccountRow['prediction_state']>
interface CycleEstimate {
  state: CycleState
  rate_percent_per_hour: number | null
  elapsed_hours: number | null
  hours_until_exhausted: number | null
  exhausted_at: string | null
  reset_at: string | null
  hours_until_reset: number | null
}

export function estimateFromCycle(used: number | null, resetMs: number | null, now = Date.now()): CycleEstimate {
  const resetHours = resetMs === null ? NaN : (resetMs - now) / HOUR_MS
  const validReset = Number.isFinite(resetHours) && resetHours > 0 && resetHours <= SEVEN_DAY_WINDOW_HOURS
  const elapsed = validReset ? SEVEN_DAY_WINDOW_HOURS - resetHours : null
  const base: CycleEstimate = {
    state: 'missing_data', rate_percent_per_hour: null, elapsed_hours: elapsed,
    hours_until_exhausted: null, exhausted_at: null,
    reset_at: validReset ? new Date(resetMs!).toISOString() : null,
    hours_until_reset: validReset ? resetHours : null
  }
  if (used === null || !Number.isFinite(used) || used < 0) return base
  // Exhaustion is known even when the cycle is too young to estimate a rate.
  if (used >= 100) return { ...base, state: 'exhausted', hours_until_exhausted: 0,
    exhausted_at: new Date(now).toISOString(),
    rate_percent_per_hour: elapsed !== null && elapsed >= MIN_ELAPSED_HOURS ? 100 / elapsed : null }
  if (!validReset) return base
  if (used === 0) return { ...base, state: 'no_consumption', rate_percent_per_hour: 0 }
  if (elapsed! < MIN_ELAPSED_HOURS) return { ...base, state: 'warming_up' }
  const rate = used / elapsed!
  const hours = (100 - used) / rate
  const exhaustedAt = new Date(now + hours * HOUR_MS)
  if (!Number.isFinite(hours) || !Number.isFinite(exhaustedAt.getTime())) return base
  return { ...base, state: hours < resetHours ? 'before_reset' : 'reset_first',
    rate_percent_per_hour: rate, hours_until_exhausted: hours,
    exhausted_at: exhaustedAt.toISOString() }
}

type PredictionRow = Pick<PlusUsageAccountRow, 'used_7d_percent' | 'reset_7d_at'>
  & Partial<Pick<PlusUsageAccountRow, 'status' | 'schedulable' | 'plan_type'>>

type GlobalPrediction = PlusUsagePanel['prediction'] & {
  excluded_accounts: number
  estimated_capacity_units: number
  estimated_free_units: number
}

export function buildGlobalPrediction(rows: PredictionRow[], now = Date.now(), weighted = false): GlobalPrediction {
  const candidates = rows.flatMap(row => {
    if (row.schedulable === false || (row.status !== undefined && !['active', 'rate_limited'].includes(row.status))) return []
    const cycle = estimateFromCycle(row.used_7d_percent, row.reset_7d_at === null ? null : Date.parse(row.reset_7d_at), now)
    if (cycle.hours_until_reset === null || cycle.state === 'missing_data' || cycle.state === 'warming_up') return []
    return [{ used: Math.min(100, row.used_7d_percent!), cycle, weight: weighted ? usageCapacityWeight(row.plan_type, '7d') : 1 }]
  })
  // Keep an exhausted young cycle from blocking other accounts with measurable rates.
  const estimates = candidates.some(row => row.used < 100)
    ? candidates.filter(row => row.cycle.rate_percent_per_hour !== null) : candidates
  // Capacity and rate must describe the same cohort; show excluded accounts explicitly.
  const capacity = estimates.reduce((sum, row) => sum + 100 * row.weight, 0)
  const remaining = estimates.reduce((sum, row) => sum + (100 - row.used) * row.weight, 0)
  const count = estimates.length
  const base: GlobalPrediction = {
    mode: 'missing_data', burn_rate_percent_per_hour: null, hours_until_exhausted: null,
    exhausted_at: null, reset_at: null, hours_until_reset: null, buffer_hours: null,
    full_cycle_usage_percent: null, elapsed_hours: null, accounted_accounts: count,
    excluded_accounts: rows.length - count, estimated_capacity_units: capacity,
    estimated_free_units: remaining, window_hours: SEVEN_DAY_WINDOW_HOURS
  }
  if (!count) return base
  const nextReset = Math.min(...estimates.map(row => row.cycle.hours_until_reset!))
  Object.assign(base, { hours_until_reset: nextReset, reset_at: new Date(now + nextReset * HOUR_MS).toISOString(),
    elapsed_hours: estimates.reduce((sum, row) => sum + row.cycle.elapsed_hours!, 0) / count })
  const partial = count !== rows.length
  if (remaining === 0) return { ...base, mode: partial ? 'partial_data' : 'cycle_exhaust',
    hours_until_exhausted: 0, exhausted_at: new Date(now).toISOString(), buffer_hours: -nextReset }
  const poolRate = estimates.reduce((sum, row) => sum + row.cycle.rate_percent_per_hour! * row.weight, 0)
  const ratePercent = poolRate / capacity * 100
  Object.assign(base, { burn_rate_percent_per_hour: ratePercent, full_cycle_usage_percent: ratePercent * SEVEN_DAY_WINDOW_HOURS })
  if (poolRate === 0) return { ...base, mode: partial ? 'partial_data' : 'no_consumption' }
  const hours = remaining / poolRate
  return { ...base, mode: partial ? 'partial_data' : hours < nextReset ? 'cycle_exhaust' : 'cycle_safe',
    hours_until_exhausted: hours, exhausted_at: new Date(now + hours * HOUR_MS).toISOString(), buffer_hours: hours - nextReset }
}
