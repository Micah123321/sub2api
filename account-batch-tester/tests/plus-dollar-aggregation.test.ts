import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import type { Account } from '../src/shared/types.js'
import { clearPlusDollarUsageCache, getPlusDollarUsage } from '../src/server/plus-dollar-usage.js'
import { upstream, UpstreamError } from '../src/server/upstream.js'

const now = Date.parse('2026-11-29T00:00:00Z')
function account(id: number, reset = now + 3600000): Account {
  return { id, name: 'fixture-' + id, platform: 'openai', type: 'oauth', status: 'active', schedulable: true, credentials: { plan_type: 'team' }, extra: { codex_5h_used_percent: 50, codex_7d_used_percent: 50, codex_5h_reset_at: new Date(reset).toISOString(), codex_7d_reset_at: new Date(now + 86400000).toISOString() } }
}
function source(count = 1, reset?: number) {
  const items = Array.from({ length: count }, (_, i) => account(i + 1, reset))
  return vi.spyOn(upstream, 'listAccounts').mockResolvedValue({ items, total: items.length, page: 1, page_size: 100, pages: 1 })
}
function aggregate() {
  return vi.spyOn(upstream, 'getUsageWindowCosts').mockImplementation(async (_session, windows) => ({ costs: windows.map(window => ({ key: window.key, total_cost: 10 })) }))
}
beforeEach(() => {
  clearPlusDollarUsageCache()
  vi.spyOn(Date, 'now').mockReturnValue(now)
  vi.spyOn(upstream, 'currentUser').mockResolvedValue({ id: 1, role: 'admin', status: 'active' } as never)
})
afterEach(() => { clearPlusDollarUsageCache(); vi.restoreAllMocks() })

describe('batched window dollar aggregation', () => {
  it('uses explicit conservative defaults while preserving unknown actual costs', async () => {
    const items = (['plus', 'team', 'business'] as const).map((plan, index) => ({
      ...account(index + 1), credentials: { plan_type: plan }
    }))
    vi.spyOn(upstream, 'listAccounts').mockResolvedValue({ items, total: 3, page: 1, page_size: 100, pages: 1 })
    aggregate().mockRejectedValue(new UpstreamError('missing', 404))
    const result = await getPlusDollarUsage('three-plans')
    expect(result.accounts.map(row => row.plan_type)).toEqual(['plus', 'team', 'business'])
    expect(result.accounts[0]).toMatchObject({ estimated_total_usd: 70, estimated_remaining_usd: 35, estimate_source: 'default', five_hour: { estimated_total_usd: 15, estimated_remaining_usd: 7.5 } })
    for (const row of result.accounts.slice(1)) {
      expect(row).toMatchObject({ used_usd: null, estimated_total_usd: 350, estimated_remaining_usd: 175, estimate_source: 'default', five_hour: { used_usd: null, estimated_total_usd: 70, estimated_remaining_usd: 35 } })
    }
    expect(result).toMatchObject({ defaulted_accounts: 3, unknown_accounts: 0, used_usd: null })
  })

  it.each(['team', 'business'])('preserves actual %s costs beyond conservative estimate caps', async plan => {
    const items = [{ ...account(1), credentials: { plan_type: plan } }]
    vi.spyOn(upstream, 'listAccounts').mockResolvedValue({ items, total: 1, page: 1, page_size: 100, pages: 1 })
    aggregate().mockResolvedValue({ costs: [{ key: '1:7d', total_cost: 400 }, { key: '1:5h', total_cost: 100 }] })
    const result = await getPlusDollarUsage('actual-' + plan)
    expect(result.accounts[0]).toMatchObject({ plan_type: plan, used_usd: 400, estimated_total_usd: 350, estimated_remaining_usd: 0, estimate_source: 'logs', five_hour: { used_usd: 100, estimated_total_usd: 70, estimated_remaining_usd: 0, estimate_source: 'logs' } })
  })

  it('splits at 200 windows using one now and one account listing', async () => {
    const accounts = source(205)
    const read = aggregate()
    const result = await getPlusDollarUsage('fixture')
    expect(accounts).toHaveBeenCalledTimes(1)
    expect(read.mock.calls.map(call => call[1].length)).toEqual([200, 200, 10])
    expect(new Set(read.mock.calls.flatMap(call => call[1].map(window => window.end_at)))).toEqual(new Set([new Date(now).toISOString()]))
    expect(result).toMatchObject({ account_count: 205, covered_accounts: 205, used_usd: 2050 })
  })
  it('discards earlier successful batches when a later batch fails', async () => {
    source(101)
    const read = aggregate()
    read.mockResolvedValueOnce({ costs: Array.from({ length: 100 }, (_, i) => [{ key: (i + 1) + ':7d', total_cost: 10 }, { key: (i + 1) + ':5h', total_cost: 10 }]).flat() }).mockRejectedValueOnce(new Error('failure'))
    const result = await getPlusDollarUsage('fixture')
    expect(result).toMatchObject({ covered_accounts: 0, used_usd: null, unknown_accounts: 0, defaulted_accounts: 101 })
    expect(result.five_hour.used_usd).toBeNull()
  })
  it.each([404, 405, 501])('keeps missing endpoint status %s unknown without reading logs', async status => {
    source()
    const read = aggregate().mockRejectedValue(new UpstreamError('missing', status))
    const logs = vi.spyOn(upstream, 'listAccountUsageCosts')
    const result = await getPlusDollarUsage('fixture')
    expect(result.used_usd).toBeNull()
    expect(result.accounts[0]!.reason).toContain('上游版本未提供')
    expect(logs).not.toHaveBeenCalled()
    expect(read).toHaveBeenCalledTimes(1)
  })
  it.each([401, 403])('propagates aggregation authorization status %s without caching', async status => {
    const accounts = source()
    const read = aggregate().mockRejectedValueOnce(new UpstreamError('auth', status))
    await expect(getPlusDollarUsage('fixture')).rejects.toMatchObject({ status })
    await getPlusDollarUsage('fixture')
    expect(read).toHaveBeenCalledTimes(2)
    expect(accounts).toHaveBeenCalledTimes(2)
  })
  it.each([NaN, Infinity, -1])('rejects non-finite or negative aggregate %s atomically', async total_cost => {
    source()
    aggregate().mockResolvedValue({ costs: [{ key: '1:7d', total_cost: 10 }, { key: '1:5h', total_cost }] })
    expect(await getPlusDollarUsage('fixture')).toMatchObject({ used_usd: null, five_hour: { used_usd: null } })
  })
  it('shares concurrent same-session work and returns independent result objects', async () => {
    const accounts = source()
    const read = aggregate()
    const results = await Promise.all(Array.from({ length: 10 }, () => getPlusDollarUsage('same')))
    expect(accounts).toHaveBeenCalledTimes(1)
    expect(read).toHaveBeenCalledTimes(1)
    results[0]!.accounts[0]!.used_usd = 999
    expect(results[1]!.accounts[0]!.used_usd).toBe(10)
    expect((await getPlusDollarUsage('same')).used_usd).toBe(10)
  })
  it('isolates session hashes and expires the short TTL', async () => {
    const accounts = source()
    const read = aggregate()
    await getPlusDollarUsage('a')
    await getPlusDollarUsage('b')
    expect(read).toHaveBeenCalledTimes(2)
    vi.mocked(Date.now).mockReturnValue(now + 4999)
    await getPlusDollarUsage('a')
    expect(read).toHaveBeenCalledTimes(2)
    vi.mocked(Date.now).mockReturnValue(now + 5000)
    await getPlusDollarUsage('a')
    expect(read).toHaveBeenCalledTimes(3)
    expect(accounts).toHaveBeenCalledTimes(3)
  })
  it('invalidates at reset even before TTL expiry', async () => {
    const accounts = source(1, now + 1000)
    const read = aggregate()
    await getPlusDollarUsage('fixture')
    vi.mocked(Date.now).mockReturnValue(now + 1000)
    const result = await getPlusDollarUsage('fixture')
    expect(accounts).toHaveBeenCalledTimes(2)
    expect(read).toHaveBeenCalledTimes(2)
    expect(read.mock.calls[1]![1].map(window => window.key)).toEqual(['1:7d'])
    expect(result.accounts[0]!.five_hour.used_usd).toBeNull()
  })
  it('refreshes a pending snapshot that expires before its waiter resumes', async () => {
    const accounts = source()
    let resolveFirst!: (value: { costs: Array<{ key: string; total_cost: number }> }) => void
    let signalFirstStarted!: () => void
    const firstStarted = new Promise<void>(resolve => { signalFirstStarted = resolve })
    const firstResponse = new Promise<{ costs: Array<{ key: string; total_cost: number }> }>(resolve => { resolveFirst = resolve })
    let firstKeys: string[] = []
    const read = aggregate().mockImplementationOnce(async (_session, windows) => {
      firstKeys = windows.map(window => window.key)
      signalFirstStarted()
      return firstResponse
    })

    const first = getPlusDollarUsage('fixture')
    await firstStarted
    vi.mocked(Date.now).mockReturnValue(now + 6000)
    const waiting = getPlusDollarUsage('fixture')
    await Promise.resolve()
    vi.mocked(Date.now).mockReturnValue(now + 8000)
    resolveFirst({ costs: firstKeys.map(key => ({ key, total_cost: 10 })) })

    const [original, refreshed] = await Promise.all([first, waiting])
    expect(original.generated_at).toBe(new Date(now).toISOString())
    expect(refreshed.generated_at).toBe(new Date(now + 8000).toISOString())
    expect(accounts).toHaveBeenCalledTimes(2)
    expect(read).toHaveBeenCalledTimes(2)
    expect(read.mock.calls[1]![1].every(window => window.end_at === new Date(now + 8000).toISOString())).toBe(true)
  })

  it('rebuilds a query that finishes after reset', async () => {
    const accounts = source(1, now + 1000)
    const read = aggregate()
    read.mockImplementationOnce(async (_session, windows) => {
      vi.mocked(Date.now).mockReturnValue(now + 1000)
      return { costs: windows.map(window => ({ key: window.key, total_cost: 10 })) }
    })
    const result = await getPlusDollarUsage('fixture')
    expect(accounts).toHaveBeenCalledTimes(2)
    expect(result.generated_at).toBe(new Date(now + 1000).toISOString())
    expect(result.accounts[0]!.five_hour.used_usd).toBeNull()
  })
  it('checks authorization on hits and separates a replaced portal identity', async () => {
    source()
    const read = aggregate()
    await getPlusDollarUsage('stable-portal')
    vi.mocked(upstream.currentUser).mockResolvedValue({ id: 2, role: 'admin', status: 'active' } as never)
    await getPlusDollarUsage('stable-portal')
    expect(read).toHaveBeenCalledTimes(2)
    vi.mocked(upstream.currentUser).mockResolvedValue({ id: 2, role: 'user', status: 'active' } as never)
    await expect(getPlusDollarUsage('stable-portal')).rejects.toMatchObject({ status: 403 })
    vi.mocked(upstream.currentUser).mockRejectedValue(new UpstreamError('expired', 401))
    await expect(getPlusDollarUsage('stable-portal')).rejects.toMatchObject({ status: 401 })
    expect(read).toHaveBeenCalledTimes(2)
  })
  it('bounds completed session entries and evicts older results', async () => {
    source()
    const read = aggregate()
    for (let i = 0; i < 65; i++) await getPlusDollarUsage('session-' + i)
    await getPlusDollarUsage('session-0')
    expect(read).toHaveBeenCalledTimes(66)
  })
})
