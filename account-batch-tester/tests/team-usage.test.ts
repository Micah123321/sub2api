import { DatabaseSync } from 'node:sqlite'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import type { Account, ModelStat, UpstreamUser } from '../src/shared/types.js'
import { isExpiredPlusAccount, isPlusRateLimitRefreshAccount, isUsagePanelAccount } from '../src/server/account-inspection.js'
import { collectPlusUsageSnapshot, collectUsageSnapshot, getPlusUsagePanel, listPlusOauthAccounts, listUsageOauthAccounts } from '../src/server/plus-usage-monitor.js'
import { db, insertPlusUsageSnapshots, listPlusUsageSnapshotsSince, migrateUsageSnapshotPlans, upsertAgentPortalAdminAuth } from '../src/server/database.js'
import { clearPlusDollarUsageCache, getPlusDollarUsage } from '../src/server/plus-dollar-usage.js'
import { getPlusModelUsage } from '../src/server/plus-model-usage.js'
import { runPlusUsageAlertsOnce, stopPlusUsageAlertsScheduler } from '../src/server/plus-usage-alerts.js'
import { plusSchedulingDisplay } from '../src/shared/plus-scheduling-display.js'
import { projectCapacity } from '../src/server/public-transparency.js'
import { config } from '../src/server/config.js'
import { upstream } from '../src/server/upstream.js'

const now = Date.parse('2026-11-29T00:00:00.000Z')
const hour = 3600000
const admin: UpstreamUser = { id: 7201, username: 'fixture', email: 'fixture@example.com', role: 'admin', status: 'active' }
const originalAlerts = config.plusUsageAlertsEnabled
function account(id: number, plan: string, overrides: Partial<Account> = {}): Account {
  return { id, name: plan + '-' + id, platform: 'openai', type: 'oauth', status: 'active', schedulable: true, credentials: { plan_type: plan },
    extra: { codex_5h_used_percent: 20, codex_7d_used_percent: 40, codex_5h_reset_at: new Date(now + 2 * hour).toISOString(), codex_7d_reset_at: new Date(now + 48 * hour).toISOString() }, ...overrides }
}
function source(items: Account[]) {
  return vi.spyOn(upstream, 'listAccounts').mockResolvedValue({ items, total: items.length, page: 1, page_size: 100, pages: 1 })
}
beforeEach(() => {
  clearPlusDollarUsageCache()
  vi.spyOn(Date, 'now').mockReturnValue(now)
  // Team/Business snapshots live in a separate table for legacy rollback compatibility.
  db.exec('DELETE FROM plus_usage_snapshots; DELETE FROM subscription_usage_snapshots; DELETE FROM plus_usage_pool_alerts')
  expect(listPlusUsageSnapshotsSince('2000', ['plus', 'team', 'business'])).toEqual([])
  upsertAgentPortalAdminAuth({ user: admin, accessToken: 'SYNTHETIC_ADMIN', expiresIn: 3600, updatedBy: admin.id })
  vi.spyOn(upstream, 'currentUser').mockResolvedValue(admin)
})
afterEach(async () => { await stopPlusUsageAlertsScheduler(); config.plusUsageAlertsEnabled = originalAlerts; vi.restoreAllMocks() })

describe('mixed subscription usage panel', () => {
  it('collects all supported parent accounts across pages while keeping the Plus-only query', async () => {
    const first = [account(1, 'plus'), account(2, 'team'), account(3, 'business'), account(4, 'free'), account(5, 'pro'), account(6, 'team', { parent_account_id: 2 }), account(7, 'plus', { parent_account_id: 1 })]
    const second = [account(3, 'business'), account(8, 'Business'), account(9, 'team', { platform: 'anthropic' }), account(10, 'team', { type: 'apikey' }), account(11, 'plus', { extra: { codex_7d_reset_at: new Date(now + 8 * 24 * hour).toISOString() } }), account(12, '', { credentials: {}, extra: { subscription_tier: 'TEAM' } })]
    const list = vi.spyOn(upstream, 'listAccounts').mockImplementation(async (_hash, params) => ({ items: params.get('page') === '1' ? first : second, total: 13, page: Number(params.get('page')), page_size: 100, pages: 2 }))
    expect((await listUsageOauthAccounts('fixture')).map(row => row.id)).toEqual([1, 2, 3, 8, 12])
    expect((await listPlusOauthAccounts('fixture')).map(row => row.id)).toEqual([1])
    expect(list).toHaveBeenCalledTimes(4)
  })
  it('combines percentages and status counts and exposes each real plan', async () => {
    const plus = account(1, 'plus', { extra: { codex_5h_used_percent: 20, codex_7d_used_percent: 40 } })
    const team = account(2, 'team', { extra: { codex_5h_used_percent: 80, codex_7d_used_percent: 60 } })
    const business = account(3, 'business', { status: 'rate_limited', extra: { codex_5h_used_percent: 100, codex_7d_used_percent: 100 } })
    source([plus, team, business])
    const panel = await getPlusUsagePanel({ force: true })
    expect(panel).toMatchObject({ total_accounts: 3, plan_counts: { plus: 1, team: 1, business: 1 }, capacity_units: 1100, used_units: 840, free_units: 260, status_counts: { active: 2, rate_limited: 1, other: 0 } })
    expect(panel.utilization_percent).toBeCloseTo(840 / 11)
    expect(panel.avg_used_5h_percent).toBeCloseTo((20 * 15 + 80 * 70) / 85)
    expect(panel.accounts.map(row => row.plan_type)).toEqual(['business', 'team', 'plus'])
    expect(listPlusUsageSnapshotsSince('2000')).toHaveLength(1)
    expect(listPlusUsageSnapshotsSince('2000', ['plus', 'team', 'business'])).toHaveLength(3)
    const businessRow = panel.accounts[0]!
    expect(plusSchedulingDisplay(businessRow, now, true).label).toBe('暂不参与')
  })
  it('does not suppress a newly added Team sample after fresh Plus sampling', () => {
    const rows = [account(1, 'plus'), account(2, 'team'), account(3, 'business')]
    collectPlusUsageSnapshot('fixture', rows, true)
    expect(collectUsageSnapshot('fixture', rows).collected).toBe(true)
    const samples = listPlusUsageSnapshotsSince('2000', ['plus', 'team', 'business'])
    expect(samples.map(row => row.usage_plan)).toEqual(['plus', 'team', 'business'])
    expect(collectUsageSnapshot('fixture', rows).collected).toBe(false)
  })
  it('keeps staggered and forced samples in independent plan trend series', async () => {
    source([account(1, 'plus', { extra: { codex_7d_used_percent: 90 } }), account(2, 'team', { extra: { codex_7d_used_percent: 10 } })])
    for (const [offset, plan, id, used] of [[-30, 'plus', 1, 90], [-25, 'team', 2, 10], [-15, 'plus', 1, 90], [-5, 'team', 2, 10]] as const) {
      insertPlusUsageSnapshots(new Date(now + offset * 60000).toISOString(), [{ plan, accountId: id, accountName: 'fixture', status: 'active', used5h: 0, used7d: used, reset5hAt: now + hour, reset7dAt: now + 48 * hour }])
    }
    const panel = await getPlusUsagePanel()
    expect(panel.trend_by_plan!.team!.map(point => point.avg_used_7d_percent)).toEqual([10, 10])
    expect(panel.trend_by_plan!.plus!.slice(0, 2).map(point => point.avg_used_7d_percent)).toEqual([90, 90])
    expect(panel.trend).toEqual(panel.trend_by_plan!.plus)
    expect(panel.trend.every(point => point.account_count === 1)).toBe(true)
  })
  it('keeps Team and Business throttles independent at the sampling boundary', () => {
    const rows = [account(2, 'team'), account(3, 'business')]
    const clock = vi.mocked(Date.now)
    expect(collectUsageSnapshot('fixture', rows, false, ['team']).collected).toBe(true)
    clock.mockReturnValue(now + 5 * 60000)
    expect(collectUsageSnapshot('fixture', rows).collected).toBe(true)
    expect(listPlusUsageSnapshotsSince('2000', ['team']).map(row => row.taken_at)).toEqual([new Date(now).toISOString()])
    expect(listPlusUsageSnapshotsSince('2000', ['business']).map(row => row.taken_at)).toEqual([new Date(now + 5 * 60000).toISOString()])
    clock.mockReturnValue(now + 10 * 60000 - 1)
    expect(collectUsageSnapshot('fixture', rows).collected).toBe(false)
    clock.mockReturnValue(now + 10 * 60000)
    expect(collectUsageSnapshot('fixture', rows).collected).toBe(true)
    expect(listPlusUsageSnapshotsSince('2000', ['team'])).toHaveLength(2)
    expect(listPlusUsageSnapshotsSince('2000', ['business'])).toHaveLength(1)
    clock.mockReturnValue(now + 11 * 60000)
    expect(collectUsageSnapshot('fixture', rows, true, ['business']).collected).toBe(true)
    expect(listPlusUsageSnapshotsSince('2000', ['team'])).toHaveLength(2)
    expect(listPlusUsageSnapshotsSince('2000', ['business'])).toHaveLength(2)
    expect(collectUsageSnapshot('fixture', rows).collected).toBe(false)
  })
  it('includes persisted Team and Business samples in the public weighted trend', async () => {
    source([
      account(1, 'plus', { extra: { codex_5h_used_percent: 90, codex_7d_used_percent: 90, codex_5h_reset_at: new Date(now + hour).toISOString(), codex_7d_reset_at: new Date(now + 48 * hour).toISOString() } }),
      account(2, 'team', { extra: { codex_5h_used_percent: 10, codex_7d_used_percent: 10, codex_5h_reset_at: new Date(now + hour).toISOString(), codex_7d_reset_at: new Date(now + 48 * hour).toISOString() } }),
      account(3, 'business', { extra: { codex_5h_used_percent: 0, codex_7d_used_percent: 0, codex_5h_reset_at: new Date(now + hour).toISOString(), codex_7d_reset_at: new Date(now + 48 * hour).toISOString() } })
    ])
    const panel = await getPlusUsagePanel({ includeTeam: true })
    const history = listPlusUsageSnapshotsSince(new Date(now - 48 * hour).toISOString(), ['plus', 'team', 'business'])
    expect(history.map(item => item.usage_plan).sort()).toEqual(['business', 'plus', 'team'])
    const result = projectCapacity(panel, history, now)
    expect(result.remaining_7d_percent).toBe(87.3)
    expect(result.used_5h_percent).toBe(13.2)
    expect(result.trend).toEqual([{ taken_at: new Date(now).toISOString(), used_7d_percent: 12.7 }])
    expect(result.coverage_7d_percent).toBe(100)
  })
  it('preserves an explicit Plus-only capacity and history query', async () => {
    source([account(1, 'plus'), account(2, 'team'), account(3, 'business')])
    await getPlusUsagePanel({ force: true })
    const panel = await getPlusUsagePanel({ includeTeam: false })
    expect(panel.total_accounts).toBe(1)
    expect(panel.plan_counts).toEqual({ plus: 1, team: 0, business: 0 })
    const history = listPlusUsageSnapshotsSince('2000')
    expect(history.map(row => row.usage_plan)).toEqual(['plus'])
    expect(projectCapacity(panel, history, now).remaining_7d_percent).toBe(60)
  })
  it('keeps Team accounts outside Plus expiry, refresh and email actions', async () => {
    const team = account(2, 'team', { status: 'rate_limited', extra: { codex_5h_used_percent: 100, codex_7d_used_percent: 100, codex_7d_reset_at: new Date(now + 8 * 24 * hour).toISOString() } })
    const business = { ...team, id: 3, credentials: { plan_type: 'business' } }
    for (const row of [team, business]) {
      expect(isUsagePanelAccount(row)).toBe(true)
      expect(isExpiredPlusAccount(row)).toBe(false)
      expect(isPlusRateLimitRefreshAccount(row)).toBe(false)
    }
    config.plusUsageAlertsEnabled = true
    source([account(1, 'plus'), team, business])
    const send = vi.spyOn(upstream, 'sendPlusUsageAlerts').mockResolvedValue({ message: 'synthetic' })
    expect(await runPlusUsageAlertsOnce()).toMatchObject({ scanned_count: 1, matched_windows: 0 })
    expect(send).not.toHaveBeenCalled()
  })
})

describe('legacy snapshots', () => {
  it('preserves old rows as Plus and repeats migration without modifying existing data', () => {
    const legacy = new DatabaseSync(':memory:')
    try {
      legacy.exec("CREATE TABLE plus_usage_snapshots (account_id INTEGER, used_7d REAL); INSERT INTO plus_usage_snapshots VALUES (7, 42)")
      migrateUsageSnapshotPlans(legacy); migrateUsageSnapshotPlans(legacy)
      expect(legacy.prepare('SELECT * FROM plus_usage_snapshots').all()).toEqual([{ account_id: 7, used_7d: 42, usage_plan: 'plus' }])
    } finally { legacy.close() }
  })
})

describe('Team model costs and dollar estimates', () => {
  it.each(['team', 'business'])('caps %s sample capacity and subtracts recorded costs', async plan => {
    source([account(2, plan, { extra: { codex_5h_used_percent: 0, codex_7d_used_percent: 16, codex_5h_reset_at: new Date(now + hour).toISOString(), codex_7d_reset_at: new Date(now + 120 * hour).toISOString() } })])
    vi.spyOn(upstream, 'getUsageWindowCosts').mockImplementation(async (_hash, windows) => ({ costs: windows.map(window => ({ key: window.key, total_cost: window.key.endsWith(':7d') ? 59.69 : 0 })) }))
    const result = await getPlusDollarUsage('fixture')
    expect(result.estimated_total_usd).toBe(350)
    expect(result.estimated_remaining_usd).toBeCloseTo(290.31)
    expect(result.accounts[0]!.reason).toContain('封顶')
    expect(result.five_hour).toMatchObject({ estimated_total_usd: 70, estimated_remaining_usd: 70, defaulted_accounts: 1 })
  })
  it('caps both inflated log windows and keeps their actual costs', async () => {
    source([account(2, 'team', { extra: { codex_5h_used_percent: 1, codex_7d_used_percent: 1, codex_5h_reset_at: new Date(now + hour).toISOString(), codex_7d_reset_at: new Date(now + 24 * hour).toISOString() } })])
    vi.spyOn(upstream, 'getUsageWindowCosts').mockImplementation(async (_hash, windows) => ({ costs: windows.map(window => ({ key: window.key, total_cost: 10 })) }))
    const result = await getPlusDollarUsage('fixture')
    expect(result).toMatchObject({ used_usd: 10, estimated_total_usd: 350, estimated_remaining_usd: 340 })
    expect(result.five_hour).toMatchObject({ used_usd: 10, estimated_total_usd: 70, estimated_remaining_usd: 60 })
  })
  it('preserves actual spend above Team caps and clamps remaining balances to zero', async () => {
    source([account(2, 'team')])
    vi.spyOn(upstream, 'getUsageWindowCosts').mockImplementation(async (_hash, windows) => ({ costs: windows.map(window => ({ key: window.key, total_cost: window.key.endsWith(':7d') ? 400 : 80 })) }))
    const result = await getPlusDollarUsage('fixture')
    expect(result).toMatchObject({ used_usd: 400, estimated_total_usd: 350, estimated_remaining_usd: 0, defaulted_accounts: 0 })
    expect(result.five_hour).toMatchObject({ used_usd: 80, estimated_total_usd: 70, estimated_remaining_usd: 0, defaulted_accounts: 0 })
  })
  it('retains unknown Team balances when percentages are missing', async () => {
    source([account(2, 'team', { extra: {} })])
    const read = vi.spyOn(upstream, 'getUsageWindowCosts')
    const result = await getPlusDollarUsage('fixture')
    expect(read).not.toHaveBeenCalled()
    expect(result).toMatchObject({ estimated_total_usd: 350, estimated_remaining_usd: null, unknown_accounts: 1, assumed_unused_accounts: 0 })
    expect(result.five_hour).toMatchObject({ estimated_total_usd: 70, estimated_remaining_usd: null, unknown_accounts: 1, assumed_unused_accounts: 0 })
  })
  it('limits default Team five-hour funds by the weekly balance', async () => {
    source([account(2, 'team', { extra: { codex_5h_used_percent: 0, codex_7d_used_percent: 99 } })])
    const result = await getPlusDollarUsage('fixture')
    expect(result.five_hour.estimated_remaining_usd).toBeCloseTo(3.5)
    expect(result.five_hour.limited_by_7d_accounts).toBe(1)
  })
  it('resets expired Team percentages before applying conservative budgets', async () => {
    source([account(2, 'team', { extra: { codex_5h_used_percent: 100, codex_7d_used_percent: 100, codex_5h_reset_at: new Date(now).toISOString(), codex_7d_reset_at: new Date(now).toISOString() } })])
    const result = await getPlusDollarUsage('fixture')
    expect(result).toMatchObject({ estimated_remaining_usd: 350, five_hour: { estimated_remaining_usd: 70, limited_by_7d_accounts: 0 } })
  })
  it('aggregates model requests and costs for Plus, Team and Business only', async () => {
    source([account(1, 'plus'), account(2, 'team'), account(3, 'business'), account(4, 'free'), account(5, 'team', { parent_account_id: 2 })])
    const stats: ModelStat = { model: 'gpt-fixture', requests: 2, input_tokens: 10, output_tokens: 5, cache_creation_tokens: 0, cache_read_tokens: 5, total_tokens: 20, cost: 1, actual_cost: 1 }
    const read = vi.spyOn(upstream, 'getAccountModelStats').mockResolvedValue({ models: [stats] } as never)
    const result = await getPlusModelUsage('fixture', { start_date: '2026-11-29', end_date: '2026-11-29' })
    expect(read.mock.calls.map(call => call[1])).toEqual([1, 2, 3])
    expect(result).toMatchObject({ account_count: 3, totals: { requests: 6, total_tokens: 60, cost: 3 } })
  })
  it('uses each Team account log costs to estimate both current windows', async () => {
    source([account(2, 'team')])
    vi.spyOn(upstream, 'getUsageWindowCosts').mockImplementation(async (_hash, windows) => ({ costs: windows.map(window => ({ key: window.key, total_cost: 10 })) }))
    const result = await getPlusDollarUsage('fixture')
    expect(result).toMatchObject({ account_count: 1, covered_accounts: 1, estimated_total_usd: 25, estimated_remaining_usd: 15, defaulted_accounts: 0 })
    expect(result.accounts[0]).toMatchObject({ plan_type: 'team', five_hour: { estimated_total_usd: 50, estimated_remaining_usd: 15 } })
  })
  it('uses conservative Team capacities while retaining Plus defaults', async () => {
    source([account(1, 'plus'), account(2, 'team'), account(3, 'business')])
    vi.spyOn(upstream, 'getUsageWindowCosts').mockRejectedValue(new Error('SYNTHETIC_LOG_FAILURE'))
    const result = await getPlusDollarUsage('fixture')
    expect(result).toMatchObject({ account_count: 3, defaulted_accounts: 3, unknown_accounts: 0, remaining_known_accounts: 3, estimated_total_usd: 770, estimated_remaining_usd: 462 })
    for (const row of result.accounts.slice(1)) {
      expect(row.estimated_total_usd).toBe(350); expect(row.estimated_remaining_usd).toBe(210)
      expect(row.five_hour.estimated_total_usd).toBe(70); expect(row.five_hour.estimated_remaining_usd).toBe(56)
    }
    expect(JSON.stringify(result)).not.toContain('SYNTHETIC_LOG_FAILURE')
  })
  it('retains an exhausted Team balance of zero with conservative capacity', async () => {
    source([account(2, 'team', { extra: { codex_5h_used_percent: 100, codex_7d_used_percent: 100, codex_5h_reset_at: new Date(now + hour).toISOString(), codex_7d_reset_at: new Date(now + 24 * hour).toISOString() } })])
    vi.spyOn(upstream, 'getUsageWindowCosts').mockRejectedValue(new Error('synthetic'))
    const result = await getPlusDollarUsage('fixture')
    expect(result).toMatchObject({ account_count: 1, estimable_accounts: 1, remaining_known_accounts: 1, unknown_accounts: 0, estimated_total_usd: 350, estimated_remaining_usd: 0, five_hour: { estimated_remaining_usd: 0, unknown_accounts: 0 } })
  })
})
