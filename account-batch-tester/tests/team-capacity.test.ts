import { describe, expect, it } from 'vitest'
import type { UsagePlan } from '../src/shared/usage-plans.js'
import { aggregatePlusUsage } from '../src/server/plus-usage-aggregation.js'
import { buildGlobalPrediction } from '../src/server/plus-usage-prediction.js'

const now = Date.parse('2026-11-29T00:00:00.000Z')
const hour = 3_600_000
const usage = (plan_type: UsagePlan | undefined, used_5h_percent: number | null, used_7d_percent: number | null) => ({
  plan_type, used_5h_percent, used_7d_percent
})
const prediction = (plan_type: UsagePlan | undefined, used_7d_percent: number | null, resetHours: number | null) => ({
  plan_type, used_7d_percent, reset_7d_at: resetHours === null ? null : new Date(now + resetHours * hour).toISOString()
})

describe('subscription capacity aggregation', () => {
  const mixed = [usage('plus', 20, 40), usage('team', 80, 60), usage('business', 50, 20)]

  it('weights both usage and capacity with the conservative capacity for each window', () => {
    const result = aggregatePlusUsage(mixed, true)
    expect(result.sevenDay).toMatchObject({ account_count: 3, capacity_units: 1100, used_units: 440, used_percent: 40 })
    expect(result.fiveHour.account_count).toBe(3)
    expect(result.fiveHour.capacity_units).toBeCloseTo(100 * (1 + 2 * 70 / 15))
    expect(result.fiveHour.used_units).toBeCloseTo(20 + (80 + 50) * 70 / 15)
    expect(result.fiveHour.used_percent).toBeCloseTo((20 + (80 + 50) * 70 / 15) / (1 + 2 * 70 / 15))
  })

  it('keeps equal account weights by default and when explicitly disabled', () => {
    const result = aggregatePlusUsage(mixed)
    expect(result).toEqual(aggregatePlusUsage(mixed, false))
    expect(result.fiveHour).toMatchObject({ account_count: 3, capacity_units: 300, used_units: 150, used_percent: 50 })
    expect(result.sevenDay).toMatchObject({ account_count: 3, capacity_units: 300, used_units: 120, used_percent: 40 })
  })

  it('counts missing data independently for each window without inventing capacity', () => {
    const result = aggregatePlusUsage([usage('plus', 20, 40), usage('team', null, 60), usage('business', 50, null)], true)
    expect(result.sevenDay).toMatchObject({ account_count: 2, capacity_units: 600, used_units: 340 })
    expect(result.sevenDay.used_percent).toBeCloseTo(340 / 6)
    expect(result.fiveHour.account_count).toBe(2)
    expect(result.fiveHour.capacity_units).toBeCloseTo(100 * (1 + 70 / 15))
    expect(result.fiveHour.used_percent).toBeCloseTo((20 + 50 * 70 / 15) / (1 + 70 / 15))
    for (const rows of [[], [usage('team', null, null)]]) {
      const empty = aggregatePlusUsage(rows, true)
      expect(empty.fiveHour).toMatchObject({ account_count: 0, capacity_units: 0, used_units: 0, used_percent: null })
      expect(empty.sevenDay).toMatchObject({ account_count: 0, capacity_units: 0, used_units: 0, used_percent: null })
    }
  })

  it('excludes weekly exhausted Team and Business accounts from both 5h numerator and denominator', () => {
    const result = aggregatePlusUsage([usage('plus', 20, 40), usage('team', 80, 100), usage('business', 90, 100)], true)
    expect(result.fiveHour).toMatchObject({ account_count: 1, capacity_units: 100, used_units: 20, used_percent: 20 })
    expect(result.sevenDay).toMatchObject({ account_count: 3, capacity_units: 1100, used_units: 1040 })
    expect(result.sevenDay.used_percent).toBeCloseTo(1040 / 11)
  })

  it('preserves Plus-only results including legacy rows without a plan', () => {
    const rows = [usage('plus', 20, 40), usage(undefined, 60, 80), usage('plus', 100, 100), usage('plus', null, null)]
    expect(aggregatePlusUsage(rows, true)).toEqual(aggregatePlusUsage(rows))
  })
})

describe('subscription capacity prediction', () => {
  it.each(['team', 'business'] as const)('uses the same 7d weight for %s capacity, remaining units and demand', plan => {
    const result = buildGlobalPrediction([prediction('plus', 80, 68), prediction(plan, 20, 118)], now, true)
    // Plus: 20 free / 0.8 units per hour; Team/Business: 400 free / 2 units per hour.
    expect(result).toMatchObject({ mode: 'cycle_safe', accounted_accounts: 2, excluded_accounts: 0,
      estimated_capacity_units: 600, estimated_free_units: 420, hours_until_reset: 68 })
    expect(result.hours_until_exhausted).toBeCloseTo(420 / 2.8)
    expect(result.burn_rate_percent_per_hour).toBeCloseTo(2.8 / 600 * 100)
    expect(result.full_cycle_usage_percent).toBeCloseTo(2.8 / 600 * 100 * 168)
  })

  it('retains the default equal-weight prediction', () => {
    const rows = [prediction('plus', 80, 68), prediction('team', 20, 118)]
    const result = buildGlobalPrediction(rows, now)
    expect(result).toEqual(buildGlobalPrediction(rows, now, false))
    expect(result).toMatchObject({ estimated_capacity_units: 200, estimated_free_units: 100, accounted_accounts: 2 })
    expect(result.hours_until_exhausted).toBeCloseTo(100 / 1.2)
    expect(result.burn_rate_percent_per_hour).toBeCloseTo(0.6)
  })

  it('weights only the valid cohort and keeps coverage counts as account counts', () => {
    const rows = [prediction('team', 40, 68), prediction('business', null, 68), prediction('team', 20, null),
      prediction('team', 10, 167.5), prediction('business', 100, 167.5),
      { ...prediction('team', 0, 68), schedulable: false }, { ...prediction('business', 0, 68), status: 'error' }]
    const result = buildGlobalPrediction(rows, now, true)
    expect(result).toMatchObject({ mode: 'partial_data', accounted_accounts: 1, excluded_accounts: 6,
      estimated_capacity_units: 500, estimated_free_units: 300, hours_until_exhausted: 150 })
    expect(result.burn_rate_percent_per_hour).toBeCloseTo(0.4)
  })

  it('retains demand from mature exhausted accounts in the weighted pool', () => {
    const result = buildGlobalPrediction([prediction('plus', 50, 68), prediction('team', 100, 68)], now, true)
    expect(result).toMatchObject({ estimated_capacity_units: 600, estimated_free_units: 50, accounted_accounts: 2 })
    expect(result.hours_until_exhausted).toBeCloseTo(50 / 5.5)
    expect(result.burn_rate_percent_per_hour).toBeCloseTo(5.5 / 600 * 100)
  })

  it('keeps missing, idle and exhausted weighted pools distinct', () => {
    expect(buildGlobalPrediction([prediction('team', null, 68)], now, true)).toMatchObject({ mode: 'missing_data',
      accounted_accounts: 0, excluded_accounts: 1, estimated_capacity_units: 0, estimated_free_units: 0 })
    expect(buildGlobalPrediction([prediction('plus', 0, 168), prediction('team', 0, 68)], now, true)).toMatchObject({
      mode: 'no_consumption', estimated_capacity_units: 600, estimated_free_units: 600, burn_rate_percent_per_hour: 0 })
    expect(buildGlobalPrediction([prediction('business', 100, 167.5)], now, true)).toMatchObject({
      mode: 'cycle_exhaust', estimated_capacity_units: 500, estimated_free_units: 0, hours_until_exhausted: 0 })
  })

  it('preserves Plus-only forecasts including legacy rows without a plan', () => {
    const rows = [prediction('plus', 20, 68), prediction(undefined, 60, 108), prediction('plus', null, null)]
    expect(buildGlobalPrediction(rows, now, true)).toEqual(buildGlobalPrediction(rows, now))
  })
})
