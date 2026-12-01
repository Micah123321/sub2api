import { afterEach, describe, expect, it, vi } from 'vitest'
import type { Account, UsageCostLog } from '../src/shared/types.js'
import { clearPlusDollarUsageCache, dollarRow, getPlusDollarUsage } from '../src/server/plus-dollar-usage.js'
import { upstream, type UsageCostWindow } from '../src/server/upstream.js'

const now = Date.parse('2026-11-02T12:00:00.000Z')
const start = '2026-11-02T08:00:00.000Z'
const reset = '2026-11-02T13:00:00.000Z'
const weekReset = '2026-11-06T00:00:00.000Z'
function account(id = 1, extra: Record<string, unknown> = {}): Account {
  return { id, name: 'Plus ' + id, platform: 'openai', type: 'oauth', status: 'active', schedulable: true, credentials: { plan_type: 'plus' }, extra: { codex_5h_used_percent: 25, codex_5h_reset_at: reset, codex_7d_used_percent: 50, codex_7d_reset_at: weekReset, ...extra } }
}
function log(id: number, created_at: string, total_cost: number, account_id = 1): UsageCostLog { return { id, account_id, created_at, total_cost } }
function source(rows: Account[]) {
  vi.spyOn(Date, 'now').mockReturnValue(now)
  vi.spyOn(upstream, 'listAccounts').mockResolvedValue({ items: rows, total: rows.length, page: 1, page_size: 100, pages: 1 })
  vi.spyOn(upstream, 'currentUser').mockResolvedValue({ id: 1, role: 'admin', status: 'active' } as never)
  return vi.spyOn(upstream, 'getUsageWindowCosts')
}
function preciseTime(value: string): bigint {
  const fraction = /[.]([0-9]+)/.exec(value)?.[1] ?? ''
  return BigInt(Date.parse(value)) * 1000000n + BigInt(fraction.padEnd(9, '0').slice(3, 9))
}
const aggregate = (items: UsageCostLog[]) => async (_session: string, windows: UsageCostWindow[]) => ({ costs: windows.map(window => ({ key: window.key, total_cost: items.filter(log => log.account_id === window.account_id && preciseTime(log.created_at) >= preciseTime(window.start_at) && preciseTime(log.created_at) <= preciseTime(window.end_at)).reduce((sum, log) => sum + log.total_cost, 0) })) })
afterEach(() => { clearPlusDollarUsageCache(); vi.restoreAllMocks() })

describe('Plus five hour dollar estimates', () => {
  it('uses exact per-account 5h bounds while reading both windows once', async () => {
    const read = source([account()])
    read.mockImplementation(aggregate([
      log(1, '2026-11-02T07:59:59.999999Z', 2),
      log(2, start, 3),
      log(3, '2026-11-02T19:59:59.999999+08:00', 4),
      log(4, new Date(now).toISOString(), 1),
      log(5, '2026-11-02T12:00:00.000001Z', 999)
    ]))
    const result = await getPlusDollarUsage('fixture')
    expect(read).toHaveBeenCalledTimes(1)
    expect(read.mock.calls[0]![1]).toEqual([
      { key: '1:7d', account_id: 1, start_at: '2026-10-30T00:00:00.000Z', end_at: new Date(now).toISOString() },
      { key: '1:5h', account_id: 1, start_at: start, end_at: new Date(now).toISOString() }
    ])
    expect(result.used_usd).toBe(10)
    expect(result.accounts[0]!.five_hour).toMatchObject({ used_percent: 25, cycle_start_at: start, reset_at: reset, used_usd: 8, estimated_total_usd: 32, window_remaining_usd: 24, estimated_remaining_usd: 10, limited_by_7d: true })
    expect(result.five_hour).toMatchObject({ covered_accounts: 1, estimable_accounts: 1, remaining_known_accounts: 1, unknown_accounts: 0, limited_by_7d_accounts: 1, used_usd: 8, estimated_total_usd: 32, estimated_remaining_usd: 10 })
  })
  it('keeps 5h estimates when the weekly cycle is unavailable and explains that limit', async () => {
    const read = source([account(1, { codex_7d_reset_at: undefined })])
    read.mockImplementation(aggregate([log(1, start, 5)]))
    const result = await getPlusDollarUsage('fixture')
    expect(read.mock.calls[0]![1][0]!.start_at).toBe(start)
    expect(result.estimated_remaining_usd).toBe(35)
    expect(result.five_hour).toMatchObject({ estimated_remaining_usd: 15, weekly_remaining_unknown_accounts: 0 })
    expect(result.accounts[0]!.estimate_source).toBe('default')
    expect(result.accounts[0]!.five_hour.weekly_remaining_unknown).toBe(false)
  })
  it('does not inflate 5h to the larger weekly remainder', async () => {
    source([account(1, { codex_5h_used_percent: 50, codex_7d_used_percent: 10 })]).mockImplementation(aggregate([log(1, start, 5)]))
    const result = await getPlusDollarUsage('fixture')
    expect(result.estimated_remaining_usd).toBe(45)
    expect(result.five_hour.estimated_remaining_usd).toBe(5)
    expect(result.five_hour.limited_by_7d_accounts).toBe(0)
  })
  it.each([0, null, -1, 101])('uses default capacity for %s percent and caps it by the weekly remainder', async percent => {
    source([account(1, { codex_5h_used_percent: percent })]).mockImplementation(aggregate([log(1, start, 5)]))
    const result = await getPlusDollarUsage('fixture')
    expect(result.five_hour).toMatchObject({ used_usd: 5, estimated_total_usd: 15, estimated_remaining_usd: 5, unknown_accounts: 0, defaulted_accounts: 1 })
  })
  it('uses default capacities for zero cost or empty logs', async () => {
    const read = source([account()])
    for (const items of [[], [log(1, start, 0)]]) {
      clearPlusDollarUsageCache()
      read.mockImplementation(aggregate(items))
      expect((await getPlusDollarUsage('fixture')).five_hour).toMatchObject({ used_usd: 0, estimated_total_usd: 15, estimated_remaining_usd: 11.25, covered_accounts: 1, unknown_accounts: 0, defaulted_accounts: 1 })
    }
  })
  it.each([undefined, 'invalid', '2026-11-02', '2026-11-02T13:00:00.000001Z', '2026-11-02T18:00:00Z', '2026-11-02T13:00:00'])('rejects invalid or noncurrent 5h reset %s', async value => {
    source([account(1, { codex_5h_reset_at: value, codex_5h_used_percent: 100, codex_5h_reset_after_seconds: 3600 })]).mockImplementation(aggregate([log(1, start, 5)]))
    const result = await getPlusDollarUsage('fixture')
    expect(result.accounts[0]!.five_hour).toMatchObject({ cycle_start_at: null, used_usd: null, estimated_total_usd: 15, estimated_remaining_usd: 0, estimate_source: 'default' })
    expect(result.five_hour.incomplete_accounts).toBe(1)
  })
  it('resets an expired 100% reading to zero percent without a stale zero-dollar claim', async () => {
    source([account(1, { codex_5h_reset_at: new Date(now).toISOString(), codex_5h_used_percent: 100 })]).mockImplementation(aggregate([log(1, start, 5)]))
    const result = await getPlusDollarUsage('fixture')
    expect(result.accounts[0]!.five_hour).toMatchObject({ used_percent: 0, cycle_start_at: null, window_remaining_usd: 15, estimated_remaining_usd: 5, estimate_source: 'default' })
  })
  it.each(['5h', '7d'])('reports known zero when the current %s window is exhausted despite failed logs', async window => {
    source([account(1, { [window === '5h' ? 'codex_5h_used_percent' : 'codex_7d_used_percent']: 100 })]).mockRejectedValue(new Error('offline'))
    const result = await getPlusDollarUsage('fixture')
    expect(result.five_hour).toMatchObject({ used_usd: null, estimated_total_usd: 15, estimated_remaining_usd: 0, remaining_known_accounts: 1, unknown_accounts: 0, incomplete_accounts: 1, defaulted_accounts: 1 })
  })
  it('ignores a stale weekly 100% cap after reset', async () => {
    source([account(1, { codex_7d_used_percent: 100, codex_7d_reset_at: '2026-11-02T10:00:00Z' })]).mockImplementation(aggregate([log(1, start, 5)]))
    const result = await getPlusDollarUsage('fixture')
    expect(result.five_hour).toMatchObject({ estimated_remaining_usd: 15, limited_by_7d_accounts: 0, weekly_remaining_unknown_accounts: 0 })
  })
  it('rejects partial or duplicate aggregates before committing either window', async () => {
    const read = source([account()])
    for (const costs of [[{ key: '1:5h', total_cost: 5 }], [{ key: '1:5h', total_cost: 5 }, { key: '1:5h', total_cost: 8 }]]) {
      clearPlusDollarUsageCache()
      read.mockResolvedValue({ costs })
      const result = await getPlusDollarUsage('fixture')
      expect(result.used_usd).toBeNull()
      expect(result.five_hour).toMatchObject({ used_usd: null, covered_accounts: 0, defaulted_accounts: 1 })
    }
  })
  it.each([NaN, Infinity, -1])('rejects invalid current-window cost %s', async cost => {
    source([account()]).mockImplementation(aggregate([log(1, start, cost)]))
    expect((await getPlusDollarUsage('fixture')).five_hour).toMatchObject({ estimated_total_usd: 15, estimated_remaining_usd: 11.25, defaulted_accounts: 1 })
  })
  it('handles 5h spanning midnight and a weekly reset later than its start', async () => {
    const rows = [account(1, { codex_5h_reset_at: '2026-11-02T10:00:00+08:00', codex_7d_reset_at: undefined })]
    const five = dollarRow(rows[0]!, Date.parse('2026-11-02T00:00:00Z')).five_hour
    expect(five.cycle_start_at).toBe('2026-11-01T21:00:00.000Z')
    const read = source([account(1, { codex_7d_reset_at: '2026-11-09T11:00:00.000Z' })])
    read.mockImplementation(aggregate([log(1, start, 2), log(2, '2026-11-02T11:00:00.000Z', 3)]))
    const result = await getPlusDollarUsage('fixture')
    expect(read.mock.calls[0]![1][0]!.start_at).toBe('2026-11-02T11:00:00.000Z')
    expect(result.used_usd).toBe(3)
    expect(result.five_hour.used_usd).toBe(5)
  })
  it('aggregates more than 10000 logs without requesting pages', async () => {
    const read = source([account()])
    const logs = vi.spyOn(upstream, 'listAccountUsageCosts')
    read.mockImplementation(aggregate(Array.from({ length: 10001 }, (_, i) => log(i + 1, start, 1))))
    const result = await getPlusDollarUsage('fixture')
    expect(result.used_usd).toBe(10001)
    expect(result.five_hour.used_usd).toBe(10001)
    expect(read).toHaveBeenCalledTimes(1)
    expect(logs).not.toHaveBeenCalled()
  })
  it('reads all account windows in one batch when below the limit', async () => {
    const read = source(Array.from({ length: 9 }, (_, i) => account(i + 1)))
    read.mockImplementation(aggregate([]))
    expect((await getPlusDollarUsage('fixture')).five_hour.covered_accounts).toBe(9)
    expect(read).toHaveBeenCalledTimes(1)
    expect(read.mock.calls[0]![1]).toHaveLength(18)
  })
  it('uses 15 and 70 as per-account total capacities, then applies the used percentages', async () => {
    source([account(1, { codex_5h_used_percent: 40, codex_7d_used_percent: 20 })]).mockRejectedValue(new Error('offline'))
    const result = await getPlusDollarUsage('fixture')
    expect(result.accounts[0]).toMatchObject({ estimate_source: 'default', estimated_total_usd: 70, estimated_remaining_usd: 56, used_usd: null, used_percent_assumed: false })
    expect(result.accounts[0]!.five_hour).toMatchObject({ estimate_source: 'default', estimated_total_usd: 15, window_remaining_usd: 9, estimated_remaining_usd: 9, used_usd: null, used_percent_assumed: false })
    expect(result).toMatchObject({ defaulted_accounts: 1, assumed_unused_accounts: 0, estimable_accounts: 1, unknown_accounts: 0 })
  })
  it('caps the five-hour remainder by a default weekly remainder', async () => {
    source([account(1, { codex_5h_used_percent: 0, codex_7d_used_percent: 90 })]).mockRejectedValue(new Error('offline'))
    const result = await getPlusDollarUsage('fixture')
    expect(result.estimated_remaining_usd).toBeCloseTo(7)
    expect(result.five_hour.estimated_remaining_usd).toBeCloseTo(7)
    expect(result.five_hour.limited_by_7d_accounts).toBe(1)
  })
  it('marks an assumed full remainder when both usage percentages are missing', async () => {
    source([account(1, { codex_5h_used_percent: null, codex_7d_used_percent: null })]).mockImplementation(aggregate([]))
    const result = await getPlusDollarUsage('fixture')
    expect(result).toMatchObject({ estimated_total_usd: 70, estimated_remaining_usd: 70, assumed_unused_accounts: 1, defaulted_accounts: 1, used_usd: 0 })
    expect(result.five_hour).toMatchObject({ estimated_total_usd: 15, estimated_remaining_usd: 15, assumed_unused_accounts: 1, defaulted_accounts: 1, used_usd: 0 })
    expect(result.accounts[0]!.reason).toContain('已用比例未知')
  })
  it('uses zero current usage after an expired weekly reset rather than retaining exhausted capacity', async () => {
    source([account(1, { codex_5h_used_percent: 0, codex_7d_used_percent: 100, codex_7d_reset_at: '2026-11-02T10:00:00Z' })]).mockImplementation(aggregate([]))
    const result = await getPlusDollarUsage('fixture')
    expect(result.accounts[0]).toMatchObject({ used_7d_percent: 0, estimated_remaining_usd: 70, estimate_source: 'default' })
    expect(result.five_hour.estimated_remaining_usd).toBe(15)
  })
  it('preserves an actually estimated zero remainder instead of replacing it with defaults', async () => {
    source([account(1, { codex_5h_used_percent: 100, codex_7d_used_percent: 100 })]).mockImplementation(aggregate([log(1, start, 5)]))
    const result = await getPlusDollarUsage('fixture')
    expect(result).toMatchObject({ estimated_total_usd: 5, estimated_remaining_usd: 0, defaulted_accounts: 0 })
    expect(result.accounts[0]!.five_hour).toMatchObject({ estimated_total_usd: 5, estimated_remaining_usd: 0, estimate_source: 'logs' })
  })
  it('returns null for an empty pool without requesting logs', async () => {
    const read = source([])
    expect((await getPlusDollarUsage('fixture')).five_hour).toMatchObject({ estimated_remaining_usd: null, remaining_known_accounts: 0, unknown_accounts: 0 })
    expect(read).not.toHaveBeenCalled()
  })
})
