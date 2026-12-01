import { afterEach, describe, expect, it, vi } from 'vitest'
import type { Account, UpstreamUser } from '../src/shared/types.js'
import { plusUsageSchedulingHint, plusUsageSchedulingHints } from '../src/server/plus-usage-scheduling.js'
import { buildApp } from '../src/server/app.js'
import { createSession } from '../src/server/database.js'
import { upstream } from '../src/server/upstream.js'

const now = Date.parse('2026-11-05T03:00:00+08:00')
const hour = 3_600_000
const iso = (time: number) => new Date(time).toISOString()
const account = (extra: Record<string, unknown> = {}, patch: Partial<Account> = {}): Account => ({
  id: 41, name: 'plus-scheduling', platform: 'openai', type: 'oauth', status: 'active', schedulable: true,
  priority: 0, credentials: { plan_type: 'plus' }, extra: { codex_7d_used_percent: 20,
    codex_7d_reset_at: iso(now + 2 * hour), codex_usage_updated_at: iso(now - 60_000), ...extra }, ...patch
})
afterEach(() => { vi.restoreAllMocks(); vi.unstubAllGlobals() })

describe('Plus scheduling panel hints', () => {
  it('promotes zero 7d usage to refresh the reset window', () => {
    const row = account({ codex_7d_used_percent: 0, codex_7d_reset_at: iso(now + 6 * 24 * hour) })
    expect(plusUsageSchedulingHint(row, now)).toEqual({ reason: 'zero_usage_priority', remaining_percent: 100 })
  })
  it('identifies near-reset capacity without changing account priority or usage', () => {
    const row = account()
    const saved = structuredClone(row)
    expect(plusUsageSchedulingHint(row, now)).toEqual({ reason: 'reset_priority', remaining_percent: 80 })
    expect(row).toEqual(saved)
  })
  it('identifies greater remaining capacity in the same reset and manual priority tier', () => {
    const left = account({ codex_7d_reset_at: iso(now + 3 * 24 * hour) })
    const right = account({ codex_7d_used_percent: 70, codex_7d_reset_at: iso(now + 3 * 24 * hour + 30_000) }, { id: 42 })
    const hints = plusUsageSchedulingHints([left, right], now)
    expect(hints.get(41)).toMatchObject({ reason: 'headroom_priority', remaining_percent: 80 })
    expect(hints.get(42)).toMatchObject({ reason: 'balanced', remaining_percent: 30 })
    expect(plusUsageSchedulingHints([left, { ...right, priority: 1 }], now).get(41)?.reason).toBe('balanced')
  })
  it('preserves load balancing within the same five-percentage-point remainder tier', () => {
    const reset = iso(now + 3 * 24 * hour)
    const hints = plusUsageSchedulingHints([account({ codex_7d_reset_at: reset, codex_7d_used_percent: 21 }),
      account({ codex_7d_reset_at: reset, codex_7d_used_percent: 24 }, { id: 42 })], now)
    expect([...hints.values()].every(hint => hint.reason === 'balanced')).toBe(true)
  })
  it.each([
    { codex_7d_used_percent: undefined }, { codex_7d_used_percent: -1 }, { codex_7d_used_percent: 101 },
    { codex_7d_used_percent: NaN }, { codex_7d_used_percent: Infinity }, { codex_7d_used_percent: true },
    { codex_usage_updated_at: undefined }, { codex_usage_updated_at: 'bad' },
    { codex_usage_updated_at: iso(now + 1) }, { codex_usage_updated_at: iso(now - 8 * hour) },
    { codex_7d_reset_at: iso(now) }, { codex_7d_reset_at: iso(now + 7 * 24 * hour + 1) },
    { codex_7d_reset_at: undefined, codex_secondary_used_percent: 30 },
    { codex_7d_used_percent: undefined, codex_primary_used_percent: 20 }
  ])('does not promote missing, expired or invalid observations: %j', extra => {
    expect(plusUsageSchedulingHint(account(extra), now).reason).toBe('waiting_data')
  })
  it('anchors relative canonical reset seconds at the observation time', () => {
    expect(plusUsageSchedulingHint(account({ codex_7d_reset_at: undefined, codex_7d_reset_after_seconds: 7260 }), now).reason).toBe('reset_priority')
    expect(plusUsageSchedulingHint(account({ codex_7d_reset_at: undefined, codex_7d_reset_after_seconds: Infinity }), now).reason).toBe('waiting_data')
  })
  it('keeps unknown five-hour reset times neutral and ignores malformed absolute reset dates', () => {
    expect(plusUsageSchedulingHint(account({ codex_5h_used_percent: 100 }), now).reason).toBe('reset_priority')
    expect(plusUsageSchedulingHint(account({ codex_7d_reset_at: 'bad', codex_7d_reset_after_seconds: 3600 }), now).reason).toBe('waiting_data')
  })
  it('does not compare remaining capacity across separate scheduling groups', () => {
    const reset = iso(now + 3 * 24 * hour)
    const hints = plusUsageSchedulingHints([account({ codex_7d_reset_at: reset }, { group_ids: [1] }),
      account({ codex_7d_reset_at: reset, codex_7d_used_percent: 70 }, { id: 42, group_ids: [2] })], now)
    expect(hints.get(41)?.reason).toBe('balanced')
  })
  it('excludes exhausted current windows and releases an expired five-hour window', () => {
    expect(plusUsageSchedulingHint(account({ codex_7d_used_percent: 100 }), now).reason).toBe('window_exhausted')
    const extra = { codex_5h_used_percent: 100, codex_5h_reset_at: iso(now + hour) }
    expect(plusUsageSchedulingHint(account(extra), now).reason).toBe('window_exhausted')
    expect(plusUsageSchedulingHint(account({ ...extra, codex_5h_reset_at: iso(now) }), now).reason).toBe('reset_priority')
  })
  it.each(['team', 'business'])('uses account windows for %s without guessing monthly expiry', plan => {
    const row = account({}, { name: '2026-11-01', credentials: { plan_type: plan } })
    expect(plusUsageSchedulingHint(row, now)).toEqual({ reason: 'reset_priority', remaining_percent: 80 })
  })
  it.each<Partial<Account>>([{ platform: 'anthropic' }, { type: 'apikey' }, { credentials: { plan_type: 'free' } },
    { parent_account_id: 7 }, { status: 'rate_limited' }, { schedulable: false }])('does not claim ineligible accounts participate: %j', patch => {
    expect(plusUsageSchedulingHint(account({}, patch), now).reason).toBe('unavailable')
  })
})

describe('Plus scheduler status endpoint', () => {
  const admin: UpstreamUser = { id: 41, username: 'scheduler-admin', email: 'scheduler@example.test', role: 'admin', status: 'active' }
  it('requires an administrator and returns only private, uncached switch state', async () => {
    const sid = createSession({ user: admin, accessToken: 'SCHEDULER_TEST', expiresIn: 3600 })
    const userSid = createSession({ user: { ...admin, id: 42, role: 'user' }, accessToken: 'SCHEDULER_USER_TEST', expiresIn: 3600 })
    const { createHash } = await import('node:crypto')
    const userHash = createHash('sha256').update(userSid).digest('hex')
    vi.spyOn(upstream, 'currentUser').mockImplementation(async hash => hash === userHash ? { ...admin, id: 42, role: 'user' } : admin)
    const status = vi.spyOn(upstream, 'plusUsageSchedulerStatus').mockResolvedValue({ enabled: true })
    const app = await buildApp()
    try {
      const anonymous = await app.inject({ url: '/api/agent-admin/plus-usage-scheduler' })
      expect(anonymous.statusCode).toBe(401)
      const user = await app.inject({ url: '/api/agent-admin/plus-usage-scheduler', headers: { cookie: 'sid=' + userSid } })
      expect(user.statusCode).toBe(403)
      expect(status).not.toHaveBeenCalled()
      for (const enabled of [true, false, null]) {
        status.mockResolvedValue({ enabled })
        const response = await app.inject({ url: '/api/agent-admin/plus-usage-scheduler', headers: { cookie: 'sid=' + sid } })
        expect(response.statusCode).toBe(200)
        expect(response.headers['cache-control']).toBe('private, no-store')
        expect(response.json()).toEqual({ enabled })
      }
    } finally { await app.close() }
  })
  it('filters the upstream settings response and preserves an unknown backend capability', async () => {
    const sid = createSession({ user: admin, accessToken: 'SCHEDULER_FILTER_TEST', expiresIn: 3600 })
    const { createHash } = await import('node:crypto')
    const hash = createHash('sha256').update(sid).digest('hex')
    const fetch = vi.fn().mockResolvedValue(new Response(JSON.stringify({ code: 0, data: {
      openai_plus_usage_scheduler_enabled: true, smtp_password: 'FIXTURE_NOT_TO_RETURN'
    } }), { status: 200, headers: { 'content-type': 'application/json' } }))
    vi.stubGlobal('fetch', fetch)
    expect(await upstream.plusUsageSchedulerStatus(hash)).toEqual({ enabled: true })
    fetch.mockResolvedValue(new Response(JSON.stringify({ code: 0, data: {} }), { status: 200 }))
    expect(await upstream.plusUsageSchedulerStatus(hash)).toEqual({ enabled: null })
  })
})
