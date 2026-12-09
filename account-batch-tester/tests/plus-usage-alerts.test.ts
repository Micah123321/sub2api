import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import type { Account, UpstreamUser } from '../src/shared/types.js'
import { config } from '../src/server/config.js'
import { AGENT_PORTAL_ADMIN_SESSION_HASH, clearAgentPortalAdminAuth, createSession, db, upsertAgentPortalAdminAuth } from '../src/server/database.js'
import { getPlusUsageAlertStatus, runPlusUsageAlertsOnce, startPlusUsageAlertsScheduler, stopPlusUsageAlertsScheduler } from '../src/server/plus-usage-alerts.js'
import { getPlusUsagePanel } from '../src/server/plus-usage-monitor.js'
import { upstream, UpstreamError } from '../src/server/upstream.js'
import { buildApp } from '../src/server/app.js'

const now = Date.parse('2026-10-25T04:34:00+08:00')
const hour = 3600000
const admin: UpstreamUser = { id: 7, username: 'admin', email: 'admin@example.com', role: 'admin', status: 'active' }
const original = { enabled: config.plusUsageAlertsEnabled, interval: config.plusUsageAlertsIntervalMs, delay: config.plusUsageAlertsStartDelayMs }
function account(id: number, used5h: unknown = 95, used7d: unknown = 0, overrides: Partial<Account> = {}): Account {
  return { id, name: 'PRIVATE_ACCOUNT_' + id, platform: 'openai', type: 'oauth', status: 'active', schedulable: true,
    credentials: { plan_type: 'plus', access_token: 'PRIVATE_TOKEN_FIXTURE' },
    extra: { codex_5h_used_percent: used5h, codex_7d_used_percent: used7d,
      codex_5h_reset_at: new Date(now + 3 * hour).toISOString(), codex_7d_reset_at: new Date(now + 24 * hour).toISOString() }, ...overrides }
}
function fixtures(items: Account[]) {
  vi.spyOn(upstream, 'currentUser').mockResolvedValue(admin)
  const list = vi.spyOn(upstream, 'listAccounts').mockResolvedValue({ items, total: items.length, page: 1, page_size: 100, pages: 1 })
  const send = vi.spyOn(upstream, 'sendPlusUsageAlerts').mockResolvedValue({ message: 'sent' })
  return { list, send }
}
beforeEach(() => {
  vi.useFakeTimers({ toFake: ['Date'] }); vi.setSystemTime(now)
  config.plusUsageAlertsEnabled = true; config.plusUsageAlertsIntervalMs = 600000; config.plusUsageAlertsStartDelayMs = 30000
  db.exec("DELETE FROM plus_usage_pool_alerts; DELETE FROM audit_logs WHERE action LIKE 'plus.usage_alerts.%'")
  upsertAgentPortalAdminAuth({ user: admin, accessToken: 'ADMIN_FIXTURE', expiresIn: 3600, updatedBy: admin.id })
})
afterEach(async () => {
  await stopPlusUsageAlertsScheduler()
  config.plusUsageAlertsEnabled = original.enabled; config.plusUsageAlertsIntervalMs = original.interval; config.plusUsageAlertsStartDelayMs = original.delay
  vi.restoreAllMocks(); vi.unstubAllGlobals(); vi.useRealTimers()
})

describe('Plus / Team pool usage alert delivery', () => {
  it.each(['team', 'business'])('includes %s-only pools with weighted capacities', async (plan) => {
    const { send } = fixtures([account(1, 96, 96, { credentials: { plan_type: plan } })])
    const panel = await getPlusUsagePanel({ force: true })
    expect(await runPlusUsageAlertsOnce()).toMatchObject({ scanned_count: 1, sent_windows: 2, last_error: null })
    const alerts = send.mock.calls[0]![1]
    expect(alerts[0]!.capacity_units).toBeCloseTo(100 * 70 / 15)
    expect(alerts[0]!.used_percent).toBeCloseTo(panel.avg_used_5h_percent!)
    expect(alerts[1]).toMatchObject({ account_count: 1, used_units: 480, capacity_units: 500, used_percent: 96 })
  })
  it('does not alert for exhausted Plus accounts while Team capacity is available', async () => {
    const { send } = fixtures([account(1, 100, 100), account(2, 0, 0, { credentials: { plan_type: 'team' } })])
    expect(await runPlusUsageAlertsOnce()).toMatchObject({ scanned_count: 2, matched_windows: 0 })
    expect(send).not.toHaveBeenCalled()
  })
  it('matches mixed panel weighting and excludes exhausted Team accounts from 5h', async () => {
    const { send } = fixtures([account(1, 96, 96),
      account(2, 100, 100, { credentials: { plan_type: 'team' } }),
      account(3, 96, 96, { credentials: { plan_type: 'business' } })])
    const panel = await getPlusUsagePanel({ force: true })
    expect(await runPlusUsageAlertsOnce()).toMatchObject({ scanned_count: 3, sent_windows: 2 })
    const alerts = send.mock.calls[0]![1]
    expect(alerts[0]!.account_count).toBe(2)
    expect(alerts[0]!.capacity_units).toBeCloseTo(100 + 100 * 70 / 15)
    expect(alerts[0]!.used_percent).toBeCloseTo(panel.avg_used_5h_percent!)
    expect(alerts[1]).toMatchObject({ account_count: 3, used_units: panel.used_units, capacity_units: 1100, used_percent: panel.utilization_percent })
  })
  it('does not alert for a single exhausted account while panel totals remain below 95 percent', async () => {
    const items = [account(1, 100, 100), ...Array.from({ length: 17 }, (_, i) => account(i + 2, 32.4, 370 / 17))]
    const { send } = fixtures(items)
    const panel = await getPlusUsagePanel({ force: true })
    expect(panel.total_accounts).toBe(18)
    expect(panel.avg_used_5h_percent).toBeCloseTo(32.4)
    expect(panel.used_units).toBeCloseTo(470)
    expect(panel.utilization_percent).toBeCloseTo(470 / 1800 * 100)
    expect(await runPlusUsageAlertsOnce()).toMatchObject({ scanned_count: 18, matched_windows: 0, sent_windows: 0, last_error: null })
    expect(send).not.toHaveBeenCalled()
  })
  it('does not alert when only one five-hour account is exhausted and its weekly quota remains available', async () => {
    const { send } = fixtures([account(1, 100, 20), account(2, 0, 20), account(3, 0, 20)])
    const panel = await getPlusUsagePanel({ force: true })
    expect(panel.avg_used_5h_percent).toBeCloseTo(100 / 3)
    expect(await runPlusUsageAlertsOnce()).toMatchObject({ matched_windows: 0, sent_windows: 0 })
    expect(send).not.toHaveBeenCalled()
  })
  it('alerts for both pool windows at an inclusive 95 percent and exactly matches panel calculations', async () => {
    const { send } = fixtures([account(1, 100, 94), account(2, 90, 96),
      account(3, 100, 100, { credentials: { plan_type: 'free' } }), account(4, 100, 100, { platform: 'anthropic' })])
    const panel = await getPlusUsagePanel({ force: true })
    expect(await runPlusUsageAlertsOnce()).toMatchObject({ threshold_percent: 95, interval_ms: 600000, scanned_count: 2, matched_windows: 2, sent_windows: 2, last_error: null })
    expect(send).toHaveBeenCalledExactlyOnceWith(AGENT_PORTAL_ADMIN_SESSION_HASH, [
      { window: '5h', used_percent: panel.avg_used_5h_percent, account_count: 2, used_units: 190, capacity_units: 200 },
      { window: '7d', used_percent: panel.utilization_percent, account_count: 2, used_units: panel.used_units, capacity_units: panel.capacity_units }
    ])
    expect(JSON.stringify(send.mock.calls)).not.toContain('PRIVATE')
    expect(getPlusUsageAlertStatus().last_sent_at).toBe(new Date(now).toISOString())
    await runPlusUsageAlertsOnce()
    expect(send).toHaveBeenCalledTimes(1)
  })
  it('excludes weekly exhausted accounts from the five-hour numerator and denominator', async () => {
    const { send } = fixtures([account(1, 100, 100), account(2, 94, 0)])
    await runPlusUsageAlertsOnce()
    expect(send).not.toHaveBeenCalled()
  })
  it('excludes missing usage, includes zeroes, and keeps the two window denominators independent', async () => {
    const items = [account(1, 100, 95), account(2, null, 95), account(3, 0, null)]
    const { list, send } = fixtures(items)
    await runPlusUsageAlertsOnce()
    expect(send.mock.calls[0]![1]).toEqual([{ window: '7d', used_percent: 95, account_count: 2, used_units: 190, capacity_units: 200 }])
    list.mockResolvedValue({ items: items.slice(0, 2), total: 2, page: 1, page_size: 100, pages: 1 })
    vi.setSystemTime(now + hour)
    await runPlusUsageAlertsOnce()
    expect(send.mock.calls[1]![1]).toEqual([
      { window: '5h', used_percent: 100, account_count: 1, used_units: 100, capacity_units: 100 },
      { window: '7d', used_percent: 95, account_count: 2, used_units: 190, capacity_units: 200 }
    ])
  })
  it('compares raw totals before display rounding and treats missing or empty pools as unknown', async () => {
    const { list, send } = fixtures([account(1, 94.96, 94.96)])
    await runPlusUsageAlertsOnce()
    list.mockResolvedValueOnce({ items: [account(1, null, null)], total: 1, page: 1, page_size: 100, pages: 1 })
    await runPlusUsageAlertsOnce()
    list.mockResolvedValueOnce({ items: [], total: 0, page: 1, page_size: 100, pages: 1 })
    await runPlusUsageAlertsOnce()
    expect(send).not.toHaveBeenCalled()
  })
  it('deduplicates persisted pool alerts independently of legacy per-account history', async () => {
    const { send } = fixtures([account(1, 95, 95)])
    // Upgrade fixture: existing per-account acknowledgements must not suppress a pool alert.
    db.exec('CREATE TABLE IF NOT EXISTS plus_usage_alerts (admin_user_id INTEGER, account_id INTEGER, window TEXT, reset_at_ms INTEGER, sent_at TEXT)')
    db.prepare('INSERT INTO plus_usage_alerts VALUES (?, ?, ?, ?, ?)').run(admin.id, 1, '7d', now + hour, new Date(now).toISOString())
    db.prepare('INSERT INTO plus_usage_pool_alerts VALUES (?, ?, ?)').run(admin.id, '5h', new Date(now - 600000).toISOString())
    await runPlusUsageAlertsOnce()
    expect(send).not.toHaveBeenCalled()
    vi.setSystemTime(now + 50 * 60000)
    await runPlusUsageAlertsOnce()
    expect(send.mock.calls[0]![1].map(alert => alert.window)).toEqual(['5h', '7d'])
  })
  it('allows at most one summary per hour and repeats for a persistently high pool at the exact boundary', async () => {
    const { send } = fixtures([account(1, 95, 95)])
    await runPlusUsageAlertsOnce()
    vi.setSystemTime(now + hour - 1)
    expect(await runPlusUsageAlertsOnce()).toMatchObject({ matched_windows: 2, sent_windows: 0 })
    expect(send).toHaveBeenCalledTimes(1)
    vi.setSystemTime(now + hour)
    expect(await runPlusUsageAlertsOnce()).toMatchObject({ matched_windows: 2, sent_windows: 2 })
    expect(send).toHaveBeenCalledTimes(2)
    vi.setSystemTime(now + hour + 600000)
    await runPlusUsageAlertsOnce()
    expect(send).toHaveBeenCalledTimes(2)
  })
  it('shares the hourly limit across five-hour and weekly triggers', async () => {
    const item = account(1, 95, 20)
    const { send } = fixtures([item])
    await runPlusUsageAlertsOnce()
    item.extra!.codex_7d_used_percent = 95
    vi.setSystemTime(now + 600000)
    expect(await runPlusUsageAlertsOnce()).toMatchObject({ matched_windows: 2, sent_windows: 0 })
    expect(send).toHaveBeenCalledTimes(1)
    vi.setSystemTime(now + hour)
    await runPlusUsageAlertsOnce()
    expect(send.mock.calls.map(call => call[1].map(alert => alert.window))).toEqual([['5h'], ['5h', '7d']])
  })
  it('keeps the hourly limit through recovery and only sends when totals are currently high', async () => {
    const item = account(1, 95, 95)
    const { send } = fixtures([item])
    await runPlusUsageAlertsOnce()
    item.extra!.codex_5h_used_percent = 20; item.extra!.codex_7d_used_percent = 20
    vi.setSystemTime(now + 600000)
    await runPlusUsageAlertsOnce()
    item.extra!.codex_5h_used_percent = 96
    vi.setSystemTime(now + 1200000)
    await runPlusUsageAlertsOnce()
    expect(send).toHaveBeenCalledTimes(1)
    item.extra!.codex_5h_used_percent = 20
    vi.setSystemTime(now + hour)
    await runPlusUsageAlertsOnce()
    expect(send).toHaveBeenCalledTimes(1)
    item.extra!.codex_7d_used_percent = 95
    vi.setSystemTime(now + hour + 600000)
    await runPlusUsageAlertsOnce()
    expect(send.mock.calls[1]![1].map(alert => alert.window)).toEqual(['7d'])
  })
  it('keeps the hourly limit when pool data is temporarily missing', async () => {
    const item = account(1, 95, 95)
    const { list, send } = fixtures([item])
    await runPlusUsageAlertsOnce()
    list.mockResolvedValueOnce({ items: [account(1, null, null)], total: 1, page: 1, page_size: 100, pages: 1 })
    await runPlusUsageAlertsOnce()
    list.mockResolvedValueOnce({ items: [], total: 0, page: 1, page_size: 100, pages: 1 })
    await runPlusUsageAlertsOnce()
    await runPlusUsageAlertsOnce()
    expect(send).toHaveBeenCalledTimes(1)
  })
  it('does not acknowledge failed delivery and retries both pool windows without exposing errors', async () => {
    const { send } = fixtures([account(1, 95, 95)])
    send.mockRejectedValueOnce(new UpstreamError('PRIVATE_SMTP_PASSWORD', 502, 'EMAIL_DELIVERY_FAILED'))
    const failed = await runPlusUsageAlertsOnce()
    expect(failed).toMatchObject({ last_error: 'EMAIL_DELIVERY_FAILED', sent_windows: 0 })
    expect(db.prepare('SELECT COUNT(*) AS count FROM plus_usage_pool_alerts').get()).toEqual({ count: 0 })
    expect(JSON.stringify(failed)).not.toContain('PRIVATE')
    expect(await runPlusUsageAlertsOnce()).toMatchObject({ last_error: null, sent_windows: 2 })
    expect(send).toHaveBeenCalledTimes(2)
  })
  it.each([
    ['EMAIL_NOT_CONFIGURED', 'EMAIL_NOT_CONFIGURED'],
    ['PLUS_USAGE_ALERT_SEND_FAILED', 'EMAIL_DELIVERY_FAILED'],
    ['PLUS_USAGE_ALERT_RECIPIENT_INVALID', 'ADMIN_EMAIL_REQUIRED']
  ])('maps main service reason %s and sends only the pool aggregate HTTP contract', async (reason, expected) => {
    vi.spyOn(upstream, 'currentUser').mockResolvedValue(admin)
    vi.spyOn(upstream, 'listAccounts').mockResolvedValue({ items: [account(1)], total: 1, page: 1, page_size: 100, pages: 1 })
    const fetchMock = vi.fn().mockResolvedValueOnce(new Response(JSON.stringify({ code: 503, reason, message: 'delivery unavailable' }), { status: 503 }))
      .mockResolvedValueOnce(new Response(JSON.stringify({ code: 0, data: { message: 'sent' } }), { status: 200 }))
    vi.stubGlobal('fetch', fetchMock)
    expect(await runPlusUsageAlertsOnce()).toMatchObject({ last_error: expected, sent_windows: 0 })
    expect(await runPlusUsageAlertsOnce()).toMatchObject({ last_error: null, sent_windows: 1 })
    const [url, init] = fetchMock.mock.calls[0]!
    expect(url).toBe(config.upstreamApiBase + '/admin/settings/plus-usage-alerts')
    expect(init.method).toBe('POST')
    expect(init.headers.Authorization).toBe('Bearer ADMIN_FIXTURE')
    expect(JSON.parse(init.body)).toEqual({ scope: 'pool', alerts: [{ window: '5h', used_percent: 95, account_count: 1, used_units: 95, capacity_units: 100 }] })
    expect(init.body).not.toMatch(/PRIVATE|account_id|account_name|reset_at|smtp|recipient|email/)
  })
  it('does not collect or send with absent or downgraded administrator authorization', async () => {
    const { list, send } = fixtures([account(1)])
    clearAgentPortalAdminAuth(admin.id)
    expect(await runPlusUsageAlertsOnce()).toMatchObject({ last_error: 'ADMIN_SESSION_REQUIRED' })
    expect(list).not.toHaveBeenCalled(); expect(send).not.toHaveBeenCalled()
    upsertAgentPortalAdminAuth({ user: admin, accessToken: 'ADMIN_FIXTURE', expiresIn: 3600, updatedBy: admin.id })
    vi.mocked(upstream.currentUser).mockResolvedValue({ ...admin, role: 'user' })
    expect(await runPlusUsageAlertsOnce()).toMatchObject({ last_error: 'ADMIN_REQUIRED' })
    expect(list).not.toHaveBeenCalled(); expect(send).not.toHaveBeenCalled()
  })
  it('merges concurrent checks into a single flight', async () => {
    const { send } = fixtures([account(1)])
    const first = runPlusUsageAlertsOnce(), second = runPlusUsageAlertsOnce()
    expect(first).toBe(second)
    await Promise.all([first, second])
    expect(send).toHaveBeenCalledTimes(1)
  })
  it('schedules checks every ten minutes, starts only once and stops cleanly', async () => {
    vi.useRealTimers(); vi.useFakeTimers(); vi.setSystemTime(now)
    const { list, send } = fixtures([account(1)])
    startPlusUsageAlertsScheduler(); startPlusUsageAlertsScheduler()
    await vi.advanceTimersByTimeAsync(30000)
    expect(list).toHaveBeenCalledTimes(1)
    expect(getPlusUsageAlertStatus().next_run_at).toBe(new Date(now + 630000).toISOString())
    await vi.advanceTimersByTimeAsync(600000)
    expect(list).toHaveBeenCalledTimes(2); expect(send).toHaveBeenCalledTimes(1)
    await stopPlusUsageAlertsScheduler()
    await vi.advanceTimersByTimeAsync(600000)
    expect(list).toHaveBeenCalledTimes(2)
    expect(getPlusUsageAlertStatus().next_run_at).toBeNull()
  })
  it('honors the disable switch without collecting accounts', async () => {
    const { list, send } = fixtures([account(1)])
    config.plusUsageAlertsEnabled = false
    expect(await runPlusUsageAlertsOnce()).toMatchObject({ enabled: false })
    expect(list).not.toHaveBeenCalled(); expect(send).not.toHaveBeenCalled()
  })
  it('protects status with admin auth and prevents caching without triggering email', async () => {
    const { send } = fixtures([])
    const app = await buildApp()
    try {
      expect((await app.inject('/api/agent-admin/plus-usage-alerts')).statusCode).toBe(401)
      const token = createSession({ user: admin, accessToken: 'SESSION_FIXTURE', expiresIn: 3600 })
      const response = await app.inject({ url: '/api/agent-admin/plus-usage-alerts', headers: { cookie: 'sid=' + token } })
      expect(response.statusCode).toBe(200)
      expect(response.headers['cache-control']).toBe('private, no-store')
      expect(response.json()).toMatchObject({ threshold_percent: 95, interval_ms: 600000, reminder_cooldown_ms: hour })
      vi.mocked(upstream.currentUser).mockResolvedValue({ ...admin, role: 'user' })
      expect((await app.inject({ url: '/api/agent-admin/plus-usage-alerts', headers: { cookie: 'sid=' + token } })).statusCode).toBe(403)
      expect(send).not.toHaveBeenCalled()
    } finally { await app.close() }
  })
})
