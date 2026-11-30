import { afterEach, describe, expect, it, vi } from 'vitest'
import Fastify from 'fastify'
import { classifyPublicAI, createTransparencyReader, projectActivity, projectCapacity, registerPublicTransparencyRoutes } from '../src/server/public-transparency.js'
import * as panelService from '../src/server/plus-usage-monitor.js'
import { aggregateModelUsage } from '../src/server/plus-model-usage.js'
import { upstream } from '../src/server/upstream.js'
import type { PlusUsagePanel, PlusUsageAccountRow, PlusModelUsage, ModelStat } from '../src/shared/types.js'
import type { PlusUsageSnapshotRow } from '../src/server/database.js'
import * as database from '../src/server/database.js'

const now = Date.parse('2026-09-14T08:00:00Z')
const future = new Date(now + 3600_000).toISOString()
function row(overrides: Partial<PlusUsageAccountRow> = {}): PlusUsageAccountRow {
  return { account_id: 987654, account_name: 'PRIVATE_EMAIL@example.com', status: 'active', schedulable: true, used_5h_percent: 10, used_7d_percent: 20, reset_5h_at: future, reset_7d_at: future, predicted_exhaustion_hours: 12, predicted_exhaustion_at: future, burn_rate_per_hour: 2, ...overrides }
}
const panel = (rows: PlusUsageAccountRow[]) => ({ accounts: rows, total_accounts: 987654, capacity_units: 987654, prediction: { private: true } }) as unknown as PlusUsagePanel
const activity = { requests: 10, total_tokens: 100, cache_hit_percent: 75, models: [{ model: 'OpenAI', request_share: 100 }] }
const capacity = projectCapacity(panel([row()]), [], now)
afterEach(() => { vi.restoreAllMocks(); vi.useRealTimers() })

describe('public aggregate privacy and measurement', () => {
  it('includes Team and Business in weighted utilization, count-based coverage and resets', () => {
    const at = (hours: number) => new Date(now + hours * 3600_000).toISOString()
    const rows = [
      row({ account_id: 1, plan_type: 'plus', used_5h_percent: 90, used_7d_percent: 90 }),
      row({ account_id: 2, plan_type: 'team', used_5h_percent: 10, used_7d_percent: 10, reset_7d_at: at(30) }),
      row({ account_id: 3, plan_type: 'business', used_5h_percent: 0, used_7d_percent: 0, reset_7d_at: at(72) }),
      row({ account_id: 4, plan_type: 'team', used_5h_percent: null, used_7d_percent: null, reset_7d_at: null }),
      row({ account_id: 5, plan_type: 'business', schedulable: false, used_7d_percent: 100 }),
      row({ account_id: 6, plan_type: 'team', status: 'error', used_7d_percent: 100 })
    ]
    const result = projectCapacity(panel(rows), [], now)
    expect(result).toMatchObject({ remaining_7d_percent: 87.3, used_5h_percent: 13.2, coverage_7d_percent: 75, coverage_5h_percent: 75,
      resets: { within_24h_percent: 25, within_48h_percent: 25, later_percent: 25, unknown_percent: 25 } })
    const serialized = JSON.stringify(result)
    expect(serialized).not.toMatch(/account_id|account_name|PRIVATE|plan_counts|capacity_units/)
  })
  it('excludes future cycles outside their 5h/7d window while accepting exact boundaries', () => {
    const at = (hours: number) => new Date(now + hours * 3600_000).toISOString()
    const plus = row({ account_id: 1, plan_type: 'plus', used_5h_percent: 0, used_7d_percent: 0, reset_5h_at: at(5), reset_7d_at: at(168) })
    const team = row({ account_id: 2, plan_type: 'team', used_5h_percent: 100, used_7d_percent: 100, reset_5h_at: at(6), reset_7d_at: at(192) })
    const result = projectCapacity(panel([plus, team]), [], now)
    expect(result).toMatchObject({ remaining_7d_percent: 100, used_5h_percent: 0, coverage_7d_percent: 50, coverage_5h_percent: 50 })
    const historical: PlusUsageSnapshotRow = { id: 2, account_id: 2, account_name: 'PRIVATE', status: 'active', usage_plan: 'team', used_5h: 100, used_7d: 100, taken_at: new Date(now).toISOString(), reset_5h_at: at(6), reset_7d_at: at(192) }
    expect(projectCapacity(panel([]), [historical], now).trend).toEqual([])
    team.reset_5h_at = at(5)
    expect(projectCapacity(panel([plus, team]), [], now).used_5h_percent).toBe(82.4)
  })
  it('excludes current exhausted weekly windows from 5h usage but preserves observation coverage', () => {
    const rows = [row({ plan_type: 'plus', used_5h_percent: 20 }), row({ account_id: 2, plan_type: 'team', used_5h_percent: 100, used_7d_percent: 100 })]
    const result = projectCapacity(panel(rows), [], now)
    expect(result.used_5h_percent).toBe(20)
    expect(result.coverage_5h_percent).toBe(100)
    expect(result.remaining_7d_percent).toBe(13.3)
    expect(projectCapacity(panel([rows[1]!]), [], now).used_5h_percent).toBeNull()
    rows[1]!.reset_7d_at = new Date(now).toISOString()
    expect(projectCapacity(panel(rows), [], now).used_5h_percent).toBe(85.9)
  })
  it('weights all plan histories using the latest account observation per hour', () => {
    const sample = (accountId: number, minute: number, value: number, plan?: PlusUsageSnapshotRow['usage_plan']): PlusUsageSnapshotRow => ({
      id: accountId * 100 + minute, account_id: accountId, account_name: 'PRIVATE', status: 'active', usage_plan: plan,
      taken_at: new Date(now - 3600_000 + minute * 60_000).toISOString(), used_5h: 0, used_7d: value, reset_5h_at: future, reset_7d_at: future
    })
    const history = [sample(1, 10, 90), sample(2, 30, 20, 'team'), sample(3, 15, 40, 'business'), sample(2, 10, 100, 'team'),
      sample(4, 10, 100, 'team'), { ...sample(5, 10, 100, 'business'), status: 'error' }]
    history[4]!.reset_7d_at = new Date(now - 2 * 3600_000).toISOString()
    const result = projectCapacity(panel([]), history, now)
    expect(result.trend).toEqual([{ taken_at: '2026-09-14T07:00:00.000Z', used_7d_percent: 35.5 }])
  })
  it('keeps the latest active historical sample when account status later changes', () => {
    const base: PlusUsageSnapshotRow = { id: 1, account_id: 1, account_name: 'PRIVATE', status: 'active', usage_plan: 'team', used_5h: 0, used_7d: 20, reset_5h_at: future, reset_7d_at: future, taken_at: new Date(now - 50 * 60_000).toISOString() }
    const result = projectCapacity(panel([row({ plan_type: 'team', status: 'error', schedulable: false })]), [base, { ...base, id: 2, status: 'error', used_7d: 100, taken_at: new Date(now - 30 * 60_000).toISOString() }], now)
    expect(result.remaining_7d_percent).toBeNull()
    expect(result.trend[0]!.used_7d_percent).toBe(20)
  })
  it('does not backfill an older value when the latest active Team observation is unknown', () => {
    const base: PlusUsageSnapshotRow = { id: 1, account_id: 1, account_name: 'PRIVATE', status: 'active', usage_plan: 'team', used_5h: 0, used_7d: 20, reset_5h_at: future, reset_7d_at: future, taken_at: new Date(now - 50 * 60_000).toISOString() }
    expect(projectCapacity(panel([]), [base, { ...base, id: 2, used_7d: null, taken_at: new Date(now - 30 * 60_000).toISOString() }], now).trend).toEqual([])
  })
  it('does not double-count an account whose plan changes within an hour', () => {
    const base = { id: 1, account_id: 1, account_name: 'PRIVATE', status: 'active', used_5h: 0, reset_5h_at: future, reset_7d_at: future }
    const history: PlusUsageSnapshotRow[] = [
      { ...base, usage_plan: 'plus', used_7d: 90, taken_at: new Date(now - 50 * 60_000).toISOString() },
      { ...base, id: 2, usage_plan: 'team', used_7d: 10, taken_at: new Date(now - 30 * 60_000).toISOString() }
    ]
    expect(projectCapacity(panel([]), history, now).trend[0]!.used_7d_percent).toBe(10)
  })
  it('excludes unusable accounts and missing/expired windows without reporting false zeroes', () => {
    const result = projectCapacity(panel([row(), row({ account_id: 2, used_7d_percent: null, reset_5h_at: new Date(now).toISOString() }), row({ account_id: 3, schedulable: false, used_7d_percent: 100 }), row({ account_id: 4, status: 'rate_limited', used_7d_percent: 100 })]), [], now)
    expect(result.remaining_7d_percent).toBe(80)
    expect(result.used_5h_percent).toBe(10)
    expect(result.coverage_7d_percent).toBe(50)
    expect(result.coverage_5h_percent).toBe(50)
    expect(projectCapacity(panel([]), [], now).remaining_7d_percent).toBeNull()
    expect(projectCapacity(panel([row({ used_7d_percent: NaN })]), [], now).remaining_7d_percent).toBeNull()
    const serialized = JSON.stringify(result)
    for (const key of ['987654', 'PRIVATE', 'account_id', 'account_name', 'capacity_units', 'prediction', 'reset_7d_at']) expect(serialized).not.toContain(key)
  })
  it('groups latest hourly samples without leaking account counts or identifiers', () => {
    const snapshot = (minute: number, value: number): PlusUsageSnapshotRow => ({ id: minute, account_id: 987654, account_name: 'PRIVATE', status: 'active', taken_at: new Date(now - 3600_000 + minute * 60_000).toISOString(), used_5h: 0, used_7d: value, reset_5h_at: future, reset_7d_at: future })
    const result = projectCapacity(panel([row()]), [snapshot(10, 10), snapshot(20, 30)], now)
    expect(result.trend).toEqual([{ taken_at: '2026-09-14T07:00:00.000Z', used_7d_percent: 30 }])
  })
  it('keeps historical samples when present scheduling changes', () => {
    const snapshot = (id: number, value: number): PlusUsageSnapshotRow => ({ id, account_id: id, account_name: 'PRIVATE', status: 'active', taken_at: new Date(now - 3600_000).toISOString(), used_5h: 0, used_7d: value, reset_5h_at: future, reset_7d_at: future })
    const history = [snapshot(1, 0), snapshot(2, 100)]
    const before = projectCapacity(panel([row({ account_id: 1 }), row({ account_id: 2 })]), history, now)
    const after = projectCapacity(panel([row({ account_id: 1 }), row({ account_id: 2, schedulable: false })]), history, now)
    expect(after.trend).toEqual(before.trend)
    expect(after.trend[0]!.used_7d_percent).toBe(50)
  })
  it('allowlists model labels and drops costs, counts and arbitrary private properties', () => {
    const result = projectActivity({ account_count: 987654, totals: { requests: 10, total_tokens: 100, actual_cost: 123 }, models: [{ model: 'gpt-5.3-codex', requests: 6, actual_cost: 456 }, { model: 'PRIVATE_ROUTE@example.com', requests: 4 }] } as PlusModelUsage)
    expect(result).toEqual({ requests: 10, total_tokens: 100, cache_hit_percent: null, models: [{ model: 'OpenAI', request_share: 60 }, { model: '其他 AI', request_share: 40 }] })
  })
})

describe('AI categories and token-weighted cache rates', () => {
  const model = (name: string, requests: number, input = 10, read = 80, write = 10): ModelStat => ({ model: name, requests, input_tokens: input, output_tokens: 50, cache_read_tokens: read, cache_creation_tokens: write, total_tokens: input + read + write + 50, cost: 123, actual_cost: 456 })
  it.each([['gpt-5.4-2026-09-01', 'OpenAI'], ['openai/gpt-5.5', 'OpenAI'], ['o3-pro', 'OpenAI'], ['anthropic/claude-sonnet-4-6', 'Claude'], ['claude-opus-4-1-20250805', 'Claude'], ['deepseek-ai/DeepSeek-V3.2', 'DeepSeek'], ['google/gemini-2.5-pro', 'Gemini'], ['grok-4', 'Grok'], ['Qwen3.5-Plus', 'Qwen'], ['kimi-k2', 'Kimi'], ['glm-5', 'GLM'], ['PRIVATE_ROUTE@example.com', '其他 AI']])('classifies %s into a fixed public category', (name, expected) => { expect(classifyPublicAI(name)).toBe(expected) })
  it('combines versions across providers using request shares and keeps unknown aliases private', () => {
    const result = projectActivity(aggregateModelUsage([model('gpt-5.4', 3), model('gpt-5.5', 2), model('claude-opus-4-6', 2), model('deepseek-v3.2', 1), model('gemini-3-pro', 1), model('PRIVATE_ROUTE', 1)]))
    expect(result.models).toEqual([{ model: 'OpenAI', request_share: 50 }, { model: 'Claude', request_share: 20 }, { model: 'DeepSeek', request_share: 10 }, { model: 'Gemini', request_share: 10 }, { model: '其他 AI', request_share: 10 }])
    expect(result.cache_hit_percent).toBe(80)
    expect(JSON.stringify(result)).not.toMatch(/PRIVATE|cost|input_tokens|cache_read_tokens/)
  })
  it('weights cache hits by input volume including cache writes, excluding output tokens', () => {
    const result = projectActivity(aggregateModelUsage([model('gpt-5', 1, 10, 90, 0), model('claude-sonnet-4', 1, 400, 0, 500)]))
    expect(result.cache_hit_percent).toBe(9)
    expect(projectActivity(aggregateModelUsage([])).cache_hit_percent).toBeNull()
    expect(projectActivity(aggregateModelUsage([model('gpt-5', 1, 10, 0, 0)])).cache_hit_percent).toBe(0)
    expect(projectActivity(aggregateModelUsage([model('gpt-5', 1, 0, 10, 0)])).cache_hit_percent).toBe(100)
    for (const invalid of [NaN, -1, Infinity]) expect(() => aggregateModelUsage([model('gpt-5', 1, invalid)])).toThrow()
  })
})

describe('snapshot cache and failure handling', () => {
  it('deduplicates concurrent refreshes and ignores caller refresh frequency', async () => {
    const collect = vi.fn().mockResolvedValue(capacity)
    const read = createTransparencyReader({ capacity: collect, activity: async () => activity, now: () => now })
    const results = await Promise.all([read(), read(), read()])
    expect(collect).toHaveBeenCalledTimes(1)
    expect(results[0]).toEqual(results[1])
    await read()
    expect(collect).toHaveBeenCalledTimes(1)
  })
  it('serves stale data immediately while a slow refresh remains in flight', async () => {
    let clock = now
    let finish!: (value: typeof activity) => void
    const usage = vi.fn().mockResolvedValue(activity)
    const read = createTransparencyReader({ capacity: async () => capacity, activity: usage, now: () => clock })
    const first = await read()
    clock += 600_000
    usage.mockImplementation(() => new Promise(resolve => { finish = resolve }))
    expect(await read()).toEqual({ ...first, stale: true })
    expect(await read()).toEqual({ ...first, stale: true })
    expect(usage).toHaveBeenCalledTimes(2)
    finish(activity)
  })
  it('retains old timestamp on full failure, backs off, and expires old data', async () => {
    let clock = now
    const collect = vi.fn().mockResolvedValue(capacity)
    const usage = vi.fn().mockResolvedValue(activity)
    const read = createTransparencyReader({ capacity: collect, activity: usage, now: () => clock })
    const first = await read()
    collect.mockRejectedValue(new Error('PRIVATE_TOKEN')); usage.mockRejectedValue(new Error('PRIVATE_URL'))
    clock += 600_000
    expect(await read()).toEqual({ ...first, stale: true })
    await read()
    expect(collect).toHaveBeenCalledTimes(2)
    clock += 3600_000
    expect(await read()).toBeNull()
  })
  it('degrades sections independently and marks previous-day statistics stale', async () => {
    let clock = Date.parse('2026-09-14T15:59:00Z')
    const read = createTransparencyReader({ capacity: async () => capacity, activity: async () => { throw new Error('private') }, now: () => clock })
    expect(await read()).toMatchObject({ capacity, activity: null, stale: false, date: '2026-09-14' })
    clock += 120_000
    expect(await read()).toMatchObject({ stale: true, date: '2026-09-14' })
  })
  it('bounds cold-start waits while keeping one collection in flight', async () => {
    vi.useFakeTimers()
    let finish!: (value: typeof activity) => void
    const usage = vi.fn(() => new Promise<typeof activity>(resolve => { finish = resolve }))
    const read = createTransparencyReader({ capacity: async () => capacity, activity: usage, now: () => now })
    const first = read()
    await vi.advanceTimersByTimeAsync(5000)
    expect(await first).toBeNull()
    const second = read()
    finish(activity)
    expect(await second).toMatchObject({ activity, stale: false })
    expect(usage).toHaveBeenCalledTimes(1)
  })
  it('caches initial failure rather than hammering upstream', async () => {
    const collect = vi.fn().mockRejectedValue(new Error('private'))
    const read = createTransparencyReader({ capacity: collect, activity: collect, now: () => now })
    expect(await read()).toBeNull(); expect(await read()).toBeNull()
    expect(collect).toHaveBeenCalledTimes(2)
  })
})

describe('anonymous route', () => {
  it('requests all subscription plans for current usage and history while keeping activity site-wide', async () => {
    vi.spyOn(Date, 'now').mockReturnValue(now)
    const collect = vi.spyOn(panelService, 'getPlusUsagePanel').mockResolvedValue(panel([
      row({ account_id: 1, plan_type: 'plus', used_7d_percent: 90 }),
      row({ account_id: 2, plan_type: 'team', used_7d_percent: 10 }),
      row({ account_id: 3, plan_type: 'business', used_7d_percent: 0 })
    ]))
    const history = vi.spyOn(database, 'listPlusUsageSnapshotsSince').mockReturnValue([
      { id: 1, account_id: 1, account_name: 'PRIVATE', status: 'active', usage_plan: 'plus', used_5h: 0, used_7d: 90, taken_at: new Date(now - 3600_000).toISOString(), reset_5h_at: future, reset_7d_at: future },
      { id: 2, account_id: 2, account_name: 'PRIVATE', status: 'active', usage_plan: 'team', used_5h: 0, used_7d: 10, taken_at: new Date(now - 3600_000).toISOString(), reset_5h_at: future, reset_7d_at: future }
    ])
    const models = vi.spyOn(upstream, 'getDashboardModelStats').mockResolvedValue({ start_date: '', end_date: '', models: [] })
    const app = Fastify(); await registerPublicTransparencyRoutes(app)
    try {
      const response = await app.inject('/api/public/transparency')
      expect(response.statusCode).toBe(200)
      expect(collect).toHaveBeenCalledWith({ includeTeam: true })
      expect(history).toHaveBeenCalledWith(new Date(now - 48 * 3600_000).toISOString(), ['plus', 'team', 'business'])
      expect(response.json().capacity.remaining_7d_percent).toBe(87.3)
      expect(response.json().capacity.trend[0].used_7d_percent).toBe(23.3)
      expect([...models.mock.calls[0]![1].keys()].sort()).toEqual(['end_date', 'start_date', 'timezone'])
      expect(response.headers['cache-control']).toBe('no-store')
      expect(response.body).not.toMatch(/PRIVATE|account_id|account_name|capacity_units/)
    } finally { await app.close() }
  })
  it('returns only public fields without login and cannot force refresh with query parameters', async () => {
    const collect = vi.spyOn(panelService, 'getPlusUsagePanel').mockResolvedValue(panel([row()]))
    const models = vi.spyOn(upstream, 'getDashboardModelStats').mockResolvedValue({ start_date: '', end_date: '', models: [] })
    const app = Fastify()
    await registerPublicTransparencyRoutes(app)
    try {
      const response = await app.inject('/api/public/transparency')
      expect(response.statusCode).toBe(200)
      expect(Object.keys(response.json()).sort()).toEqual(['activity', 'capacity', 'collected_at', 'date', 'stale', 'timezone'])
      expect(response.body).not.toContain('PRIVATE')
      expect(response.json().activity).toEqual({ requests: 0, total_tokens: 0, cache_hit_percent: null, models: [] })
      const query = models.mock.calls[0]![1]
      expect(query.get('timezone')).toBe('Asia/Shanghai')
      expect(query.get('start_date')).toBe(query.get('end_date'))
      expect(query.has('account_id')).toBe(false)
      await app.inject('/api/public/transparency?force=true&account_id=1')
      expect(collect).toHaveBeenCalledTimes(1)
      expect((await app.inject({ method: 'POST', url: '/api/public/transparency' })).statusCode).toBe(404)
    } finally { await app.close() }
  })
  it('returns a generic 503 without upstream errors or credentials', async () => {
    vi.spyOn(panelService, 'getPlusUsagePanel').mockRejectedValue(new Error('PRIVATE_TOKEN'))
    vi.spyOn(upstream, 'getDashboardModelStats').mockRejectedValue(new Error('PRIVATE_URL'))
    const app = Fastify(); await registerPublicTransparencyRoutes(app)
    try {
      const response = await app.inject('/api/public/transparency')
      expect(response.statusCode).toBe(503)
      expect(response.body).not.toContain('PRIVATE')
      expect(response.json().error.code).toBe('TRANSPARENCY_UNAVAILABLE')
    } finally { await app.close() }
  })
})
