import { afterEach, describe, expect, it, vi } from 'vitest'
import type { Account, UpstreamUser } from '../src/shared/types.js'
import { codexWindowResetAt } from '../src/server/account-inspection.js'
import { buildGlobalPrediction, estimateFromCycle } from '../src/server/plus-usage-prediction.js'
import { getPlusUsagePanel } from '../src/server/plus-usage-monitor.js'
import { upsertAgentPortalAdminAuth } from '../src/server/database.js'
import { upstream } from '../src/server/upstream.js'
import { aggregatePlusUsage } from '../src/server/plus-usage-aggregation.js'

const now = Date.parse('2026-11-14T02:52:13+08:00')
const hour = 3_600_000
const row = (used: number | null, reset: number | null) => ({
  used_7d_percent: used, reset_7d_at: reset === null ? null : new Date(now + reset * hour).toISOString()
})
afterEach(() => { vi.restoreAllMocks(); vi.useRealTimers() })

describe('weekly pool prediction', () => {
  it('weights capacity and individual burn rates across all three subscription plans', () => {
    const samples = [
      { ...row(90, 18), plan_type: 'plus' as const },
      { ...row(10, 68), plan_type: 'team' as const },
      { ...row(40, 118), plan_type: 'business' as const }
    ]
    const result = buildGlobalPrediction(samples, now, true)
    const poolRate = 90 / 150 + 10 / 100 * 5 + 40 / 50 * 5
    expect(result).toMatchObject({ mode: 'cycle_safe', accounted_accounts: 3, excluded_accounts: 0,
      estimated_capacity_units: 1100, estimated_free_units: 760, hours_until_reset: 18 })
    expect(result.hours_until_exhausted).toBeCloseTo(760 / poolRate)
    expect(result.burn_rate_percent_per_hour).toBeCloseTo(poolRate / 11)
    expect(result.full_cycle_usage_percent).toBeCloseTo(poolRate / 11 * 168)
    const unweighted = buildGlobalPrediction(samples, now)
    expect(unweighted).toEqual(buildGlobalPrediction(samples, now, false))
    expect(unweighted).toMatchObject({ estimated_capacity_units: 300, estimated_free_units: 160 })
    expect(unweighted.hours_until_exhausted).toBeCloseTo(160 / (90 / 150 + 10 / 100 + 40 / 50))
    expect(buildGlobalPrediction([...samples].reverse(), now, true).hours_until_exhausted)
      .toBeCloseTo(result.hours_until_exhausted!)
  })
  it('excludes missing and disabled plan capacity from the weighted rate cohort', () => {
    const result = buildGlobalPrediction([
      { ...row(50, 68), plan_type: 'plus' },
      { ...row(null, 68), plan_type: 'team' },
      { ...row(0, 68), plan_type: 'business', schedulable: false }
    ], now, true)
    expect(result).toMatchObject({ mode: 'partial_data', accounted_accounts: 1, excluded_accounts: 2,
      estimated_capacity_units: 100, estimated_free_units: 50, hours_until_exhausted: 100,
      burn_rate_percent_per_hour: 0.5 })
  })
  it('uses separate 5h and 7d planning capacities while preserving unweighted callers', () => {
    const samples = ([['plus', 90], ['team', 10], ['business', 40]] as const)
      .map(([plan_type, used]) => ({ plan_type, used_5h_percent: used, used_7d_percent: used }))
    const result = aggregatePlusUsage(samples, true)
    expect(result.sevenDay).toMatchObject({ account_count: 3, capacity_units: 1100, used_units: 340 })
    expect(result.sevenDay.used_percent).toBeCloseTo(340 / 11)
    expect(result.fiveHour.account_count).toBe(3)
    expect(result.fiveHour.capacity_units).toBeCloseTo(100 * (1 + 2 * 70 / 15))
    expect(result.fiveHour.used_percent).toBeCloseTo((90 + 50 * 70 / 15) / (1 + 2 * 70 / 15))
    expect(aggregatePlusUsage(samples)).toEqual(aggregatePlusUsage(samples, false))
    expect(aggregatePlusUsage(samples).sevenDay).toMatchObject({ capacity_units: 300, used_units: 140 })
    expect(aggregatePlusUsage([{ used_5h_percent: 10, used_7d_percent: 20 }]).sevenDay.used_percent).toBe(20)
  })
  it('keeps forecasting the valid cohort when two of thirty resets are unknown', () => {
    const result = buildGlobalPrediction([...Array.from({ length: 28 }, () => row(20, 68)), row(0, null), row(0, -1)], now)
    expect(result).toMatchObject({ mode: 'partial_data', accounted_accounts: 28, excluded_accounts: 2,
      estimated_capacity_units: 2800, estimated_free_units: 2240, hours_until_reset: 68 })
    expect(result.hours_until_exhausted).toBeCloseTo(400)
    expect(result.burn_rate_percent_per_hour).toBeCloseTo(0.2)
  })
  it('sums individual rates without diluting demand when an unused account is added', () => {
    const busy = buildGlobalPrediction([row(50, 100)], now)
    const expanded = buildGlobalPrediction([row(50, 100), row(0, 168)], now)
    expect(busy.hours_until_exhausted).toBeCloseTo(68)
    expect(expanded.hours_until_exhausted).toBeCloseTo(204)
    const mixed = buildGlobalPrediction([row(60, 60), row(77.8, 79)], now)
    expect(mixed.hours_until_exhausted).toBeCloseTo(62.2 / (60 / 108 + 77.8 / 89))
    expect(buildGlobalPrediction([row(77.8, 79), row(60, 60)], now)).toEqual(mixed)
  })
  it('isolates an exhausted young account without discarding the rest of the forecast', () => {
    expect(buildGlobalPrediction([row(100, 167.5), row(50, 68)], now)).toMatchObject({
      mode: 'partial_data', accounted_accounts: 1, excluded_accounts: 1,
      estimated_capacity_units: 100, estimated_free_units: 50, hours_until_exhausted: 100
    })
    // An exhausted mature cycle still records real demand that can move to the remaining pool.
    expect(buildGlobalPrediction([row(100, 100), row(50, 68)], now).hours_until_exhausted)
      .toBeCloseTo(50 / (100 / 68 + 50 / 100))
  })
  it('uses the same account cohort for capacity and rate, excluding unknown usage and disabled capacity', () => {
    const result = buildGlobalPrediction([row(50, 68), row(null, 68), row(70, null),
      { ...row(0, 68), schedulable: false }, { ...row(0, 68), status: 'error' }], now)
    expect(result).toMatchObject({ mode: 'partial_data', accounted_accounts: 1, excluded_accounts: 4,
      estimated_capacity_units: 100, estimated_free_units: 50, hours_until_exhausted: 100 })
  })
  it('compares exhaustion to the next reset instead of a synthetic average deadline', () => {
    const result = buildGlobalPrediction([row(80, 10), row(80, 100)], now)
    expect(result.hours_until_exhausted).toBeGreaterThan(10)
    expect(result.hours_until_exhausted).toBeLessThan(55)
    expect(result).toMatchObject({ mode: 'cycle_safe', hours_until_reset: 10,
      reset_at: new Date(now + 10 * hour).toISOString() })
    expect(buildGlobalPrediction([row(50, 84)], now)).toMatchObject({ mode: 'cycle_safe', buffer_hours: 0 })
  })
  it('distinguishes a fully idle pool and a fully exhausted new cycle from missing data', () => {
    expect(buildGlobalPrediction([row(0, 168), row(0, 68)], now)).toMatchObject({ mode: 'no_consumption',
      burn_rate_percent_per_hour: 0, hours_until_exhausted: null, accounted_accounts: 2 })
    expect(buildGlobalPrediction([row(100, 167.5)], now)).toMatchObject({ mode: 'cycle_exhaust', hours_until_exhausted: 0 })
    for (const rows of [[], [row(null, 68)], [row(20, null)], [row(20, -1)], [row(20, 169)], [row(20, 167.5)]]) {
      expect(buildGlobalPrediction(rows, now)).toMatchObject({ mode: 'missing_data', hours_until_exhausted: null })
    }
  })
  it.each([NaN, Infinity, -1])('does not count invalid usage %s as capacity', value => {
    expect(buildGlobalPrediction([row(value, 68)], now)).toMatchObject({ accounted_accounts: 0, hours_until_exhausted: null })
  })
})

describe('weekly account prediction', () => {
  it('preserves the finite estimate when the account resets first', () => {
    expect(estimateFromCycle(50, now + 68 * hour, now)).toMatchObject({ state: 'reset_first',
      hours_until_exhausted: 100, rate_percent_per_hour: 0.5 })
    expect(estimateFromCycle(80, now + 68 * hour, now)).toMatchObject({ state: 'before_reset', hours_until_exhausted: 25 })
  })
  it('keeps unknown, zero, exhausted and newly started cycle states separate', () => {
    expect(estimateFromCycle(null, now + 68 * hour, now)).toMatchObject({ state: 'missing_data', rate_percent_per_hour: null })
    expect(estimateFromCycle(0, now + 168 * hour, now)).toMatchObject({ state: 'no_consumption', rate_percent_per_hour: 0 })
    expect(estimateFromCycle(100, now + 167.5 * hour, now)).toMatchObject({ state: 'exhausted', hours_until_exhausted: 0 })
    expect(estimateFromCycle(10, now + 167.5 * hour, now)).toMatchObject({ state: 'warming_up', hours_until_exhausted: null })
    expect(estimateFromCycle(10, now + 167 * hour, now).hours_until_exhausted).toBe(9)
    expect(estimateFromCycle(30, now, now).state).toBe('missing_data')
    expect(estimateFromCycle(30, NaN, now).state).toBe('missing_data')
  })
  it('ignores unrepresentable horizons instead of throwing on tiny reported percentages', () => {
    for (const used of [Number.MIN_VALUE, 1e-30]) {
      expect(estimateFromCycle(used, now + 68 * hour, now)).toMatchObject({ state: 'missing_data', hours_until_exhausted: null })
      expect(buildGlobalPrediction([row(used, 68)], now).mode).toBe('missing_data')
    }
  })
  it('anchors cached relative deadlines to observation time and never rolls them forward on refresh', () => {
    const account: Account = { id: 1, name: 'relative-reset', platform: 'openai', type: 'oauth',
      status: 'active', schedulable: true, extra: { codex_7d_reset_after_seconds: 7200 } }
    expect(codexWindowResetAt(account, '7d', now)).toBeNull()
    expect(codexWindowResetAt(account, '7d', now + hour)).toBeNull()
    account.extra!.codex_usage_updated_at = new Date(now).toISOString()
    expect(codexWindowResetAt(account, '7d', now)).toBe(now + 2 * hour)
    expect(codexWindowResetAt(account, '7d', now + hour)).toBe(now + 2 * hour)
    account.extra!.codex_7d_reset_after_seconds = 0
    expect(codexWindowResetAt(account, '7d', now)).toBe(now)
  })
  it('enables all-plan weighted usage and prediction through the panel service with a Plus-only opt-out', async () => {
    vi.useFakeTimers({ toFake: ['Date'] }); vi.setSystemTime(now)
    const admin: UpstreamUser = { id: 1, username: 'weighted', email: 'weighted@example.test', role: 'admin', status: 'active' }
    upsertAgentPortalAdminAuth({ user: admin, accessToken: 'WEIGHTED_FIXTURE', expiresIn: 3600, updatedBy: admin.id })
    const items: Account[] = ([['plus', 90, 18], ['team', 10, 68], ['business', 40, 118]] as const)
      .map(([plan, used, reset], index) => ({
        id: index + 1, name: 'weighted-' + index, platform: 'openai', type: 'oauth', status: 'active', schedulable: true,
        credentials: { plan_type: plan }, extra: { codex_5h_used_percent: used, codex_7d_used_percent: used,
          codex_5h_reset_at: new Date(now + 2 * hour).toISOString(), codex_7d_reset_at: row(used, reset).reset_7d_at }
      }))
    vi.spyOn(upstream, 'currentUser').mockResolvedValue(admin)
    vi.spyOn(upstream, 'listAccounts').mockResolvedValue({ items, total: items.length, pages: 1, page: 1, page_size: 100 })
    const result = await getPlusUsagePanel({ force: true })
    expect(result).toMatchObject({ total_accounts: 3, plan_counts: { plus: 1, team: 1, business: 1 },
      capacity_units: 1100, used_units: 340, free_units: 760,
      reset_stats: { buckets: { lt24h: 1, from24to48h: 0, after48h: 2, unknown: 0 } },
      prediction: { accounted_accounts: 3, estimated_capacity_units: 1100, estimated_free_units: 760 } })
    expect(result.utilization_percent).toBeCloseTo(340 / 11)
    expect(result.avg_used_7d_percent).toBeCloseTo(340 / 11)
    expect(result.avg_used_5h_percent).toBeCloseTo((90 + 50 * 70 / 15) / (1 + 2 * 70 / 15))
    expect(result.prediction.hours_until_exhausted).toBeCloseTo(760 / (90 / 150 + 10 / 100 * 5 + 40 / 50 * 5))
    const plusOnly = await getPlusUsagePanel({ force: true, includeTeam: false })
    expect(plusOnly).toMatchObject({ total_accounts: 1, capacity_units: 100, used_units: 90,
      utilization_percent: 90, prediction: { accounted_accounts: 1, estimated_capacity_units: 100, estimated_free_units: 10 } })
  })
  it('returns partial coverage and explicit account states through the real panel service', async () => {
    vi.useFakeTimers({ toFake: ['Date'] }); vi.setSystemTime(now)
    const admin: UpstreamUser = { id: 1, username: 'prediction', email: 'prediction@example.test', role: 'admin', status: 'active' }
    upsertAgentPortalAdminAuth({ user: admin, accessToken: 'PREDICTION_FIXTURE', expiresIn: 3600, updatedBy: admin.id })
    const items: Account[] = [row(50, 68), row(null, 68), row(0, -1)].map((usage, index) => ({
      id: index + 1, name: 'prediction-' + index, platform: 'openai', type: 'oauth', status: 'active', schedulable: true,
      credentials: { plan_type: 'plus' }, extra: { codex_7d_used_percent: usage.used_7d_percent, codex_7d_reset_at: usage.reset_7d_at }
    }))
    vi.spyOn(upstream, 'currentUser').mockResolvedValue(admin)
    vi.spyOn(upstream, 'listAccounts').mockResolvedValue({ items, total: items.length, pages: 1, page: 1, page_size: 100 })
    const test = vi.spyOn(upstream, 'testAccount')
    const panel = await getPlusUsagePanel({ force: true })
    expect(panel.prediction).toMatchObject({ mode: 'partial_data', accounted_accounts: 1, excluded_accounts: 2,
      hours_until_exhausted: 100, estimated_free_units: 50 })
    expect(panel.accounts.find(account => account.account_id === 1)).toMatchObject({ prediction_state: 'reset_first', predicted_exhaustion_hours: 100 })
    expect(panel.accounts.find(account => account.account_id === 2)).toMatchObject({ prediction_state: 'missing_data', burn_rate_per_hour: null })
    expect(panel.accounts.find(account => account.account_id === 3)).toMatchObject({ prediction_state: 'missing_data', used_7d_percent: 0 })
    expect(test).not.toHaveBeenCalled()
  })
})
