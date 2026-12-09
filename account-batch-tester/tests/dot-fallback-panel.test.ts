import { afterEach, describe, expect, it, vi } from 'vitest'
import type { Account } from '../src/shared/types.js'
import { accountDotMode, getPlusUsagePanel, loadDotUsage } from '../src/server/plus-usage-monitor.js'
import { upstream, UpstreamError } from '../src/server/upstream.js'

vi.mock('../src/server/database.js', () => ({
  audit: vi.fn(), getLatestPlusUsageSnapshotTime: () => new Date().toISOString(), listPlusUsageSnapshotsSince: () => [],
  getSessionByHash: () => ({ accessToken: 'fixture', tokenExpiresAt: Date.now() + 3600000 })
}))
const sample: Account = { id: 1, name: 'fixture', platform: 'openai', type: 'oauth', status: 'active', schedulable: true }
const flags = { openai_dot_fallback_active: true, openai_dot_fallback_reason: '5h_pool_pressure' }
const zero = { requests: 0, input_tokens: 0, output_tokens: 0, cost_usd: 0 }
const usage = { five_hour: zero, seven_day: { requests: 2, input_tokens: 30, output_tokens: 20, cost_usd: 1.234 } }
afterEach(() => { vi.restoreAllMocks(); vi.unstubAllGlobals() })

describe('admin Dot observability', () => {
  it('reads supported modes, gives manual priority, and suppresses stale reasons', () => {
    expect(accountDotMode(sample)).toEqual({ mode: 'normal', reason: null })
    expect(accountDotMode({ ...sample, extra: { ...flags, openai_dot_enabled: true } })).toEqual({ mode: 'manual_dot', reason: null })
    for (const reason of ['7d_exhausted', '5h_pool_pressure']) {
      expect(accountDotMode({ ...sample, extra: { ...flags, openai_dot_fallback_reason: reason } })).toEqual({ mode: 'auto_dot', reason })
    }
    expect(accountDotMode({ ...sample, extra: { ...flags, openai_dot_fallback_reason: 'other' } })).toEqual({ mode: 'auto_dot', reason: null })
    for (const overrides of [{ parent_account_id: 2 }, { platform: 'other' }, { type: 'apikey' },
      { credentials: { auth_mode: ' PersonalAccessToken ' } }, { credentials: { openai_auth_mode: 'personal_access_token' } },
      { credentials: { auth_mode: 'agentIdentity' } }]) {
      expect(accountDotMode({ ...sample, ...overrides, extra: { ...flags, openai_dot_enabled: true } })).toEqual({ mode: 'normal', reason: null })
    }
  })

  it('keeps valid zeroes, limits batch size, and leaves missing or failed rows unknown', async () => {
    const get = vi.spyOn(upstream, 'accountDotUsage')
      .mockResolvedValueOnce({ accounts: { '1': usage, '2': { ...usage, five_hour: { ...zero, cost_usd: null } }, '403': usage }, history_complete: false })
      .mockRejectedValueOnce(new UpstreamError('fixture', 503))
      .mockResolvedValueOnce({ accounts: { '401': usage }, history_complete: false })
    const ids = Array.from({ length: 401 }, (_, i) => i + 1)
    expect(await loadDotUsage('fixture', ids)).toEqual(new Map([[1, usage], [401, usage]]))
    expect(get.mock.calls.map(([, batch]) => batch.length)).toEqual([200, 200, 1])
    expect(get.mock.calls.flatMap(([, batch]) => batch)).toEqual(ids)
  })

  it('does not repeat queries to a legacy backend that lacks Dot statistics', async () => {
    const get = vi.spyOn(upstream, 'accountDotUsage').mockRejectedValue(new UpstreamError('missing', 404))
    expect((await loadDotUsage('fixture', Array.from({ length: 201 }, (_, i) => i + 1))).size).toBe(0)
    expect(get).toHaveBeenCalledTimes(1)
  })

  it('enriches only opted-in rows without changing pool weights or requested-plan filtering', async () => {
    const accounts = [
      { ...sample, extra: { ...flags, plan_type: 'plus', codex_5h_used_percent: 88, codex_7d_used_percent: 65 } },
      { ...sample, id: 2, extra: { plan_type: 'team', codex_5h_used_percent: 2, codex_7d_used_percent: 100 } }
    ]
    vi.spyOn(upstream, 'listAccounts').mockResolvedValue({ items: accounts, pages: 1, page: 1, page_size: 100, total: 2 })
    const get = vi.spyOn(upstream, 'accountDotUsage').mockResolvedValue({ accounts: { '1': usage }, history_complete: false })
    const base = await getPlusUsagePanel({ sessionHash: 'fixture' })
    expect(get).not.toHaveBeenCalled()
    for (const row of base.accounts) for (const key of ['mode', 'reason', 'dot_usage']) expect(row).not.toHaveProperty(key)
    const admin = await getPlusUsagePanel({ sessionHash: 'fixture', includeDotUsage: true })
    expect(admin.avg_used_5h_percent).toBeCloseTo(88)
    expect(base.avg_used_5h_percent).toEqual(admin.avg_used_5h_percent)
    expect(admin.accounts.find(a => a.account_id === 1)).toMatchObject({ mode: 'auto_dot', reason: '5h_pool_pressure', dot_usage: usage })
    expect(admin.accounts.find(a => a.account_id === 2)).toMatchObject({ mode: 'normal', dot_usage: null })
  })

  it('preserves weekly-only accounts without counting stale five-hour data', async () => {
    const account = { ...sample, extra: { plan_type: 'plus', codex_5h_used_percent: 100, codex_7d_used_percent: 20, codex_quota_usage_snapshot: { plan_type: 'plus', rate_limit: { primary_window: { limit_window_seconds: 604800 } } } } }
    vi.spyOn(upstream, 'listAccounts').mockResolvedValue({ items: [account], pages: 1, page: 1, page_size: 100, total: 1 })
    const panel = await getPlusUsagePanel({ sessionHash: 'fixture' })
    expect(panel.accounts[0]).toMatchObject({ five_hour_limit: 'weekly_only', used_5h_percent: null, reset_5h_at: null, used_7d_percent: 20 })
  })

  it('projects settings without other admin keys and does not write to an old backend', async () => {
    const outbound = vi.fn(async () => Response.json({ code: 0, data: { other: 'private' } }))
    vi.stubGlobal('fetch', outbound)
    expect(await upstream.dotFallbackSettings('fixture')).toEqual({ enabled: null })
    await expect(upstream.setDotFallback('fixture', false)).rejects.toMatchObject({ code: 'DOT_SETTINGS_UNAVAILABLE' })
    expect(outbound.mock.calls).toHaveLength(2)
  })

  it.each([true, false])('sends only the named setting for enabled=%s and reads it back', async (enabled) => {
    const reply = (value: boolean) => Response.json({ code: 0, data: { openai_dot_fallback_enabled: value, other: 'private' } })
    const outbound = vi.fn<typeof fetch>().mockResolvedValueOnce(reply(!enabled)).mockResolvedValueOnce(reply(enabled)).mockResolvedValueOnce(reply(enabled))
    vi.stubGlobal('fetch', outbound)
    expect(await upstream.setDotFallback('fixture', enabled)).toEqual({ enabled })
    expect(outbound.mock.calls.map(([, init]) => init?.method)).toEqual(['GET', 'PUT', 'GET'])
    expect(JSON.parse(String(outbound.mock.calls[1]![1]?.body))).toEqual({ openai_dot_fallback_enabled: enabled })
  })
})
