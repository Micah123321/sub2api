import fs from 'node:fs'
import path from 'node:path'
import os from 'node:os'
import { afterAll, afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import type { Account, UpstreamUser } from '../src/shared/types.js'
import { api } from '../src/web/api.js'
import { buildApp } from '../src/server/app.js'
import { config, validateProductionSecret } from '../src/server/config.js'
import { decrypt, encrypt } from '../src/server/crypto.js'
import { bindUserToAgent, clearAgentPortalAdminAuth, createJob, createSession, db, finishItem, finishJob, getJobDetail, getSession, listPendingItems, markItemRunning, markJobRunning, recoverInterruptedJobs, reclassifyHistoricalTestResults, recordFreeAutoActiveRun, setAgentEnabled, upsertAgentPortalAdminAuth } from '../src/server/database.js'
import { codexFiveHourUsagePercent, codexSevenDayUsagePercent, codexWindowResetAt, isFreeZeroSevenDayUsageAccount, isPlusRateLimitRefreshAccount } from '../src/server/account-inspection.js'
import { runFreeAutoActiveOnce, stopFreeAutoActiveScheduler } from '../src/server/free-auto-active.js'
import { runPlusRateLimitRefreshOnce, stopPlusRateLimitRefreshScheduler } from '../src/server/plus-rate-limit-refresh.js'
import { buildGlobalPrediction, getPlusUsagePanel } from '../src/server/plus-usage-monitor.js'
import { classifyTestFailure, isRetryableTestFailure } from '../src/server/job-runner.js'
import { csvCell } from '../src/server/routes.js'
import { absoluteTimestamp, clearPlusDollarUsageCache, dollarRow, estimateDollars, getPlusDollarUsage } from '../src/server/plus-dollar-usage.js'
import { aggregateModelUsage, getPlusModelUsage, modelUsageQuery } from '../src/server/plus-model-usage.js'
import { parseAccountTestSSE, upstream, UpstreamError, type UsageCostWindow } from '../src/server/upstream.js'

// These run-once tests need enabled state before scheduler modules initialize.
// The shared setup still isolates storage/network; afterEach stops scheduled timers.
vi.mock('../src/server/config.js', async (importOriginal) => {
  const actual = await importOriginal<typeof import('../src/server/config.js')>()
  return { ...actual, config: { ...actual.config, freeAutoActiveEnabled: true, plusRateLimitRefreshEnabled: true } }
})

const admin: UpstreamUser = { id: 7, username: 'admin', email: 'admin@example.com', role: 'admin', status: 'active' }
const accounts: Account[] = [
  { id: 1, name: 'one', platform: 'openai', type: 'oauth', status: 'active', schedulable: true },
  { id: 2, name: 'two', platform: 'anthropic', type: 'oauth', status: 'active', schedulable: true }
]
let ownerToken = ''

describe('core security and persistence', () => {
  it('encrypts stored secrets with authenticated encryption', () => {
    const encrypted = encrypt('sensitive-token')
    expect(encrypted).not.toContain('sensitive-token')
    expect(decrypt(encrypted)).toBe('sensitive-token')
  })

  it('rejects the public development secret in production', () => {
    expect(() => validateProductionSecret('production', 'development-only-change-me-32-bytes')).toThrow(/PLUGIN_SECRET/)
    expect(() => validateProductionSecret('production', 'a-secure-production-secret-with-32-chars')).not.toThrow()
  })

  it('persists a session and calculates final job counts', () => {
    ownerToken = createSession({ user: admin, accessToken: 'access', refreshToken: 'refresh', expiresIn: 900 })
    const session = getSession(ownerToken)
    expect(session?.user.role).toBe('admin')
    createJob({ id: 'job-test', sessionHash: session!.idHash, createdBy: admin.id, concurrency: 2, accounts: [...accounts, { ...accounts[0]!, id: 3, name: 'three' }] })
    const items = listPendingItems('job-test')
    markItemRunning(items[0]!.id)
    finishItem(items[0]!.id, 'success', { success: true, latencyMs: 10, message: 'ok' })
    markItemRunning(items[1]!.id)
    finishItem(items[1]!.id, 'business_failed', { success: false, message: 'denied' })
    finishItem(items[2]!.id, 'rate_limit_active', { success: false, message: 'API returned 429' })
    finishJob('job-test')
    const job = getJobDetail('job-test', admin.id)
    expect(job?.status).toBe('partial_failed')
    expect(job?.success_count).toBe(1)
    expect(job?.failed_count).toBe(2)
    expect(getJobDetail('job-test', 999)).toBeNull()
  })

  it('reclassifies historical account test failures by upstream error code', () => {
    const session = getSession(ownerToken)!
    const historicalAccounts = [
      { ...accounts[0]!, id: 9101, name: 'old-401' },
      { ...accounts[1]!, id: 9102, name: 'old-429' }
    ]
    createJob({ id: 'job-history-classify', sessionHash: session.idHash, createdBy: admin.id, concurrency: 1, accounts: historicalAccounts })
    const items = listPendingItems('job-history-classify')
    finishItem(items[0]!.id, 'business_failed', { success: false, message: 'API returned 401: { "error": { "code": "token_invalidated" } }' })
    finishItem(items[1]!.id, 'business_failed', { success: false, message: 'API returned 429: {"error":{"type":"usage_limit_reached"}}' })
    reclassifyHistoricalTestResults()
    const detail = getJobDetail('job-history-classify', admin.id)!
    expect(detail.items.map((item) => item.status)).toEqual(['account_invalid', 'rate_limit_active'])
  })

  it('marks an in-flight item unknown instead of replaying it on restart', () => {
    const session = getSession(ownerToken)!
    createJob({ id: 'job-interrupted', sessionHash: session.idHash, createdBy: admin.id, concurrency: 1, accounts })
    markJobRunning('job-interrupted')
    markItemRunning(listPendingItems('job-interrupted')[0]!.id)
    recoverInterruptedJobs()
    const detail = getJobDetail('job-interrupted', admin.id)!
    expect(detail.items[0]?.status).toBe('interrupted')
    expect(detail.items[0]?.error_type).toBe('INTERRUPTED')
    expect(detail.items[1]?.status).toBe('pending')
  })
})

describe('free auto active selection', () => {
  it('selects only OpenAI OAuth Free accounts with zero seven day usage', () => {
    expect(isFreeZeroSevenDayUsageAccount({ ...accounts[0]!, credentials: { plan_type: 'free' }, extra: { codex_7d_used_percent: 0 } })).toBe(true)
    expect(isFreeZeroSevenDayUsageAccount({ ...accounts[0]!, credentials: { plan_type: 'free' }, extra: { codex_7d_used_percent: 0.1 } })).toBe(false)
    expect(isFreeZeroSevenDayUsageAccount({ ...accounts[0]!, credentials: { plan_type: 'plus' }, extra: { codex_7d_used_percent: 0 } })).toBe(false)
    expect(isFreeZeroSevenDayUsageAccount({ ...accounts[1]!, credentials: { plan_type: 'free' }, extra: { codex_7d_used_percent: 0 } })).toBe(false)
    expect(isFreeZeroSevenDayUsageAccount({ ...accounts[0]!, credentials: { plan_type: 'free' }, extra: { passive_usage_7d_utilization: 0 } })).toBe(true)
  })

  it('selects only rate-limited Plus accounts whose seven day usage is not 100 percent', () => {
    expect(isPlusRateLimitRefreshAccount({ ...accounts[0]!, status: 'rate_limited', credentials: { plan_type: 'plus' }, extra: { codex_7d_used_percent: 99.5 } })).toBe(true)
    expect(isPlusRateLimitRefreshAccount({ ...accounts[0]!, status: 'rate_limited', credentials: { plan_type: 'plus' }, extra: { codex_7d_used_percent: 0 } })).toBe(true)
    expect(isPlusRateLimitRefreshAccount({ ...accounts[0]!, status: 'rate_limited', credentials: { plan_type: 'plus' }, extra: { codex_7d_used_percent: 100 } })).toBe(false)
    expect(isPlusRateLimitRefreshAccount({ ...accounts[0]!, status: 'active', credentials: { plan_type: 'plus' }, extra: { codex_7d_used_percent: 50 } })).toBe(false)
    expect(isPlusRateLimitRefreshAccount({ ...accounts[0]!, status: 'rate_limited', credentials: { plan_type: 'free' }, extra: { codex_7d_used_percent: 50 } })).toBe(false)
  })
})

describe('upstream account-test contract', () => {
  it('parses a successful SSE terminal event', () => {
    expect(parseAccountTestSSE('data: {"type":"status","text":"running"}\n\ndata: {"type":"test_complete","success":true}\n\n')).toEqual({ success: true, message: '测试成功' })
  })

  it('parses a business failure SSE event', () => {
    expect(parseAccountTestSSE('data: {"type":"error","error":"invalid token"}\n\n')).toEqual({ success: false, message: 'invalid token' })
  })

  it('rejects a stream without a terminal event', () => {
    expect(() => parseAccountTestSSE('data: {"type":"status"}\n\n')).toThrowError(UpstreamError)
  })

  it('consumes a streamed SSE response from the real test client path', async () => {
    const session = getSession(ownerToken)!
    const encoder = new TextEncoder()
    const body = new ReadableStream({ start(controller) { controller.enqueue(encoder.encode('data: {"type":"status"}\n\n')); controller.enqueue(encoder.encode('data: {"type":"test_complete","success":true}\n\n')); controller.close() } })
    const fetchMock = vi.fn().mockResolvedValue(new Response(body, { status: 200, headers: { 'content-type': 'text/event-stream' } }))
    vi.stubGlobal('fetch', fetchMock)
    await expect(upstream.testAccount(session.idHash, 1)).resolves.toMatchObject({ success: true, message: '测试成功' })
    expect(fetchMock).toHaveBeenCalledWith(expect.stringContaining('/admin/accounts/1/test'), expect.objectContaining({ body: JSON.stringify({ model_id: 'gpt-5.6-luna' }) }))
  })

  it('sends custom model and prompt options to account test', async () => {
    const session = getSession(ownerToken)!
    const encoder = new TextEncoder()
    const fetchMock = vi.fn().mockResolvedValue(new Response(new ReadableStream({ start(controller) { controller.enqueue(encoder.encode('data: {"type":"test_complete","success":true}\n\n')); controller.close() } }), { status: 200, headers: { 'content-type': 'text/event-stream' } }))
    vi.stubGlobal('fetch', fetchMock)
    await expect(upstream.testAccount(session.idHash, 1, undefined, { modelId: 'gpt-5.5', prompt: 'x'.repeat(200), mode: 'default' })).resolves.toMatchObject({ success: true })
    const body = JSON.parse((fetchMock.mock.calls[0]?.[1] as RequestInit).body as string)
    expect(body).toMatchObject({ model_id: 'gpt-5.5', mode: 'default' })
    expect(body.prompt).toHaveLength(200)
  })

  it('drains the test stream after completion so upstream recovery can finish', async () => {
    const session = getSession(ownerToken)!
    const encoder = new TextEncoder()
    let cancelled = false
    const chunks = [
      'data: {"type":"test_complete","success":true}\n\n',
      ': upstream-recovery-finished\n\n'
    ]
    const body = new ReadableStream({
      pull(controller) {
        const chunk = chunks.shift()
        if (chunk) controller.enqueue(encoder.encode(chunk))
        else controller.close()
      },
      cancel() { cancelled = true }
    })
    vi.stubGlobal('fetch', vi.fn().mockResolvedValue(new Response(body, { status: 200, headers: { 'content-type': 'text/event-stream' } })))
    await expect(upstream.testAccount(session.idHash, 1)).resolves.toMatchObject({ success: true })
    expect(chunks).toHaveLength(0)
    expect(cancelled).toBe(false)
  })

  it('classifies an aborted in-flight test as cancelled', async () => {
    const session = getSession(ownerToken)!
    vi.stubGlobal('fetch', vi.fn().mockImplementation((_url: string, init: RequestInit) => new Promise((_resolve, reject) => {
      const signal = init.signal as AbortSignal
      if (signal.aborted) reject(signal.reason)
      else signal.addEventListener('abort', () => reject(signal.reason), { once: true })
    })))
    const controller = new AbortController()
    const pending = upstream.testAccount(session.idHash, 1, controller.signal)
    controller.abort(new DOMException('Cancelled', 'AbortError'))
    await expect(pending).rejects.toMatchObject({ code: 'CANCELLED' })
  })
})

describe('free auto active scheduler', () => {
  it('tests only Free zero-usage OpenAI OAuth accounts with the refresh model and context', async () => {
    upsertAgentPortalAdminAuth({ user: admin, accessToken: 'auto-admin-access', refreshToken: 'auto-admin-refresh', expiresIn: 900, updatedBy: admin.id })
    const tested: Array<{ id: number; body: Record<string, unknown> }> = []
    const encoder = new TextEncoder()
    vi.stubGlobal('fetch', vi.fn().mockImplementation(async (url: string, init: RequestInit = {}) => {
      const target = String(url)
      const authorization = new Headers(init.headers).get('authorization')
      if (target.includes('/auth/me')) return new Response(JSON.stringify({ code: 0, data: admin }), { status: 200, headers: { 'content-type': 'application/json' } })
      if (target.includes('/admin/accounts?')) {
        expect(authorization).toBe('Bearer auto-admin-access')
        return new Response(JSON.stringify({ code: 0, data: { items: [
          { ...accounts[0]!, id: 701, name: 'free-zero', credentials: { plan_type: 'free' }, extra: { codex_7d_used_percent: 0 } },
          { ...accounts[0]!, id: 702, name: 'free-used', credentials: { plan_type: 'free' }, extra: { codex_7d_used_percent: 1 } },
          { ...accounts[0]!, id: 703, name: 'plus-zero', credentials: { plan_type: 'plus' }, extra: { codex_7d_used_percent: 0 } },
          { ...accounts[1]!, id: 704, name: 'anthropic-free', credentials: { plan_type: 'free' }, extra: { codex_7d_used_percent: 0 } }
        ], total: 4, page: 1, page_size: 100, pages: 1 } }), { status: 200, headers: { 'content-type': 'application/json' } })
      }
      const match = target.match(/\/admin\/accounts\/(\d+)\/test/)
      if (match) {
        tested.push({ id: Number(match[1]), body: JSON.parse(String(init.body)) })
        return new Response(new ReadableStream({ start(controller) { controller.enqueue(encoder.encode('data: {"type":"test_complete","success":true}\n\n')); controller.close() } }), { status: 200, headers: { 'content-type': 'text/event-stream' } })
      }
      throw new Error('unexpected upstream call: ' + target)
    }))
    const status = await runFreeAutoActiveOnce()
    expect(status).toMatchObject({ model: 'gpt-5.6-terra', scanned_count: 4, matched_count: 1, cooldown_skipped_count: 0, success_count: 1, failed_count: 0 })
    expect(tested).toHaveLength(1)
    expect(tested[0]?.id).toBe(701)
    expect(tested[0]?.body.model_id).toBe('gpt-5.6-terra')
    expect(tested[0]?.body.mode).toBe('default')
    expect(String(tested[0]?.body.prompt).length).toBe(50000)
  })

  it('skips Free zero-usage accounts that were auto-activated within 48 hours', async () => {
    upsertAgentPortalAdminAuth({ user: admin, accessToken: 'auto-cooldown-access', refreshToken: 'auto-cooldown-refresh', expiresIn: 900, updatedBy: admin.id })
    recordFreeAutoActiveRun({ accountId: 801, accountName: 'recent-free-zero', success: true, message: '测试成功' })
    const tested: number[] = []
    vi.stubGlobal('fetch', vi.fn().mockImplementation(async (url: string) => {
      const target = String(url)
      if (target.includes('/auth/me')) return new Response(JSON.stringify({ code: 0, data: admin }), { status: 200, headers: { 'content-type': 'application/json' } })
      if (target.includes('/admin/accounts?')) return new Response(JSON.stringify({ code: 0, data: { items: [
        { ...accounts[0]!, id: 801, name: 'recent-free-zero', credentials: { plan_type: 'free' }, extra: { codex_7d_used_percent: 0 } }
      ], total: 1, page: 1, page_size: 100, pages: 1 } }), { status: 200, headers: { 'content-type': 'application/json' } })
      if (target.includes('/admin/accounts/') && target.includes('/test')) tested.push(1)
      throw new Error('unexpected upstream call: ' + target)
    }))
    const status = await runFreeAutoActiveOnce()
    expect(status).toMatchObject({ scanned_count: 1, matched_count: 0, cooldown_skipped_count: 1, success_count: 0, failed_count: 0, skipped_reason: '命中的 Free 0% 节点均在 48 小时冷却内' })
    expect(tested).toHaveLength(0)
  })
})



describe('plus rate-limit refresh scheduler', () => {
  it('tests only rate-limited Plus accounts with non-full seven day usage using gpt-6-astra', async () => {
    upsertAgentPortalAdminAuth({ user: admin, accessToken: 'plus-admin-access', refreshToken: 'plus-admin-refresh', expiresIn: 900, updatedBy: admin.id })
    const tested: Array<{ id: number; body: Record<string, unknown> }> = []
    vi.stubGlobal('fetch', vi.fn().mockImplementation(async (url: string, init: RequestInit = {}) => {
      const target = String(url)
      const authorization = new Headers(init.headers).get('authorization')
      if (target.includes('/auth/me')) return new Response(JSON.stringify({ code: 0, data: admin }), { status: 200, headers: { 'content-type': 'application/json' } })
      if (target.includes('/admin/accounts?')) {
        expect(authorization).toBe('Bearer plus-admin-access')
        expect(target).toContain('status=rate_limited')
        return new Response(JSON.stringify({ code: 0, data: { items: [
          { ...accounts[0]!, id: 901, name: 'plus-ready', status: 'rate_limited', credentials: { plan_type: 'plus' }, extra: { codex_7d_used_percent: 90 } },
          { ...accounts[0]!, id: 902, name: 'plus-full', status: 'rate_limited', credentials: { plan_type: 'plus' }, extra: { codex_7d_used_percent: 100 } },
          { ...accounts[0]!, id: 903, name: 'free-limited', status: 'rate_limited', credentials: { plan_type: 'free' }, extra: { codex_7d_used_percent: 0 } },
          { ...accounts[0]!, id: 904, name: 'plus-active', status: 'active', credentials: { plan_type: 'plus' }, extra: { codex_7d_used_percent: 50 } }
        ], total: 4, page: 1, page_size: 100, pages: 1 } }), { status: 200, headers: { 'content-type': 'application/json' } })
      }
      if (target.includes('/admin/accounts/') && target.includes('/test')) {
        const accountId = Number(target.split('/admin/accounts/')[1]?.split('/test')[0] ?? 0)
        tested.push({ id: accountId, body: JSON.parse(String(init.body)) })
        return new Response(JSON.stringify({ code: 0, data: { success: true, message: '测试成功', latency_ms: 123 } }), { status: 200, headers: { 'content-type': 'application/json' } })
      }
      throw new Error('unexpected upstream call: ' + target)
    }))
    const status = await runPlusRateLimitRefreshOnce()
    expect(status).toMatchObject({ model: 'gpt-6-astra', scanned_count: 4, matched_count: 1, success_count: 1, failed_count: 0 })
    expect(tested).toHaveLength(1)
    expect(tested[0]?.id).toBe(901)
    expect(tested[0]?.body).toMatchObject({ model_id: 'gpt-6-astra', mode: 'default' })
  })
})



describe('plus usage inspection', () => {
  it('reads five hour usage and window reset times', () => {
    const account = { ...accounts[0]!, extra: { codex_5h_used_percent: 42.5, codex_7d_used_percent: 61.2, codex_5h_reset_at: new Date(Date.now() + 3_600_000).toISOString(), codex_7d_reset_after_seconds: 7200, codex_usage_updated_at: new Date().toISOString() } }
    expect(codexFiveHourUsagePercent(account)).toBe(42.5)
    expect(codexSevenDayUsagePercent(account)).toBe(61.2)
    expect(codexWindowResetAt(account, '5h')).not.toBeNull()
    const reset7d = codexWindowResetAt(account, '7d')
    expect(reset7d).not.toBeNull()
    expect(reset7d!).toBeGreaterThan(Date.now() + 3_600_000)
  })

  it('falls back to session window utilization for 5h usage', () => {
    expect(codexFiveHourUsagePercent({ ...accounts[0]!, extra: { session_window_utilization: 0.25 } })).toBe(25)
    expect(codexFiveHourUsagePercent({ ...accounts[0]!, extra: {} })).toBeNull()
    expect(codexWindowResetAt({ ...accounts[0]!, extra: {} }, '7d')).toBeNull()
  })
})

describe('plus dollar usage', () => {
  beforeEach(() => clearPlusDollarUsageCache())
  afterEach(() => { clearPlusDollarUsageCache(); vi.restoreAllMocks() })
  const now = Date.parse('2026-09-05T12:34:56.000Z')
  const reset = '2026-09-08T06:07:08.000Z'
  const start = '2026-09-01T06:07:08.000Z'
  const plus = (id = 1, percent: number | null = 25): Account => ({ ...accounts[0]!, id, credentials: { plan_type: 'plus' }, extra: { codex_7d_reset_at: reset, codex_7d_used_percent: percent } })
  it('preserves zero, missing, exhausted and invalid cycle semantics', () => {
    for (const percent of [0, null, -1, 101]) {
      const row = dollarRow(plus(1, percent), now)
      estimateDollars(row, 10)
      expect(row.estimated_total_usd).toBeNull()
      expect(row.estimated_remaining_usd).toBeNull()
    }
    const row = dollarRow(plus(), now)
    estimateDollars(row, 12)
    expect(row).toMatchObject({ used_usd: 12, estimated_total_usd: 48, estimated_remaining_usd: 36, cycle_start_at: start })
    const empty = dollarRow(plus(), now)
    estimateDollars(empty, 0)
    expect(empty.used_usd).toBe(0)
    expect(empty.estimated_total_usd).toBeNull()
    const full = dollarRow(plus(1, 100), now)
    estimateDollars(full, 12)
    expect(full).toMatchObject({ estimated_total_usd: 12, estimated_remaining_usd: 0 })
    for (const invalid of ['bad', '2026-02-30T00:00:00Z', '2026-09-05T12:34:56Z', '2026-10-01T00:00:00Z', '2026-09-08', '2026-09-08T06:07:08.000001Z', undefined]) {
      const invalidRow = dollarRow({ ...plus(1, 100), extra: { codex_7d_used_percent: 100, codex_7d_reset_at: invalid, codex_7d_reset_after_seconds: 100 } }, now)
      expect(invalidRow.cycle_start_at).toBeNull()
      expect(invalidRow.used_usd).toBeNull()
      expect(invalidRow.estimated_remaining_usd).toBeNull()
    }
    expect(absoluteTimestamp('2026-09-01T14:07:08+08:00')).toBe(Date.parse(start))
  })
  it('delegates exact account windows, preserves estimates and checks current admin auth', async () => {
    vi.spyOn(Date, 'now').mockReturnValue(now)
    const token = createSession({ user: admin, accessToken: 'dollar-test', expiresIn: 900 })
    let role = 'admin'
    let fail = false
    const queried: Array<{ method: string | undefined; windows: UsageCostWindow[] }> = []
    const logs = vi.spyOn(upstream, 'listAccountUsageCosts')
    vi.stubGlobal('fetch', vi.fn(async (url: string, options?: RequestInit) => {
      const target = new URL(String(url))
      let data: unknown
      if (target.pathname.endsWith('/auth/me')) data = { ...admin, role }
      else if (target.pathname.endsWith('/admin/accounts')) data = { items: [plus(), plus(2, 0), plus(3, 100), { ...plus(4), type: 'apikey' }, { ...plus(5), credentials: { plan_type: 'free' } }, { ...plus(6), platform: 'anthropic' }], pages: 1 }
      else if (target.pathname.endsWith('/admin/usage/window-costs')) {
        queried.push({ method: options?.method, windows: JSON.parse(options?.body as string).windows })
        if (fail) throw new Error('offline')
        data = { costs: [{ key: '3:7d', total_cost: 0 }, { key: '1:7d', total_cost: 12 }, { key: '2:7d', total_cost: 0 }] }
      } else throw new Error('unexpected request')
      return new Response(JSON.stringify({ code: 0, data }))
    }))
    const app = await buildApp()
    try {
      const url = '/api/agent-admin/plus-dollar-usage'
      expect((await app.inject({ url })).statusCode).toBe(401)
      const response = await app.inject({ url, headers: { cookie: 'sid=' + token } })
      expect(response.statusCode).toBe(200)
      expect(response.headers['cache-control']).toContain('no-store')
      expect(queried).toEqual([{ method: 'POST', windows: [
        { key: '1:7d', account_id: 1, start_at: start, end_at: '2026-09-05T12:34:56.000Z' },
        { key: '2:7d', account_id: 2, start_at: start, end_at: '2026-09-05T12:34:56.000Z' },
        { key: '3:7d', account_id: 3, start_at: start, end_at: '2026-09-05T12:34:56.000Z' }
      ] }])
      expect(response.json()).toMatchObject({ account_count: 3, covered_accounts: 3, estimable_accounts: 3, unknown_accounts: 0, defaulted_accounts: 2, incomplete_accounts: 0, used_usd: 12, estimated_total_usd: 188, estimated_remaining_usd: 106 })
      expect(response.json().accounts[0]).toMatchObject({ used_usd: 12, estimated_total_usd: 48, estimated_remaining_usd: 36, estimate_source: 'logs' })
      expect(response.json().accounts[1]).toMatchObject({ used_usd: 0, estimated_total_usd: 70, estimated_remaining_usd: 70, estimate_source: 'default' })
      expect(response.json().accounts[2]).toMatchObject({ used_usd: 0, estimated_total_usd: 70, estimated_remaining_usd: 0, estimate_source: 'default' })
      role = 'user'
      expect((await app.inject({ url, headers: { cookie: 'sid=' + token } })).statusCode).toBe(403)
      expect(queried).toHaveLength(1)

      clearPlusDollarUsageCache()
      role = 'admin'
      fail = true
      const failed = await app.inject({ url, headers: { cookie: 'sid=' + token } })
      expect(failed.statusCode).toBe(200)
      expect(failed.json()).toMatchObject({ account_count: 3, covered_accounts: 0, estimable_accounts: 3, unknown_accounts: 0, defaulted_accounts: 3, incomplete_accounts: 3, used_usd: null, estimated_total_usd: 210, estimated_remaining_usd: 122.5 })
      expect(failed.json().accounts[2]).toMatchObject({ used_usd: null, estimated_total_usd: 70, estimated_remaining_usd: 0, estimate_source: 'default' })
      expect(queried).toHaveLength(2)
      expect(logs).not.toHaveBeenCalled()
    } finally { await app.close() }
  })
  it('rejects missing, mismatched, duplicate and invalid window costs without partial totals', async () => {
    vi.spyOn(Date, 'now').mockReturnValue(now)
    vi.spyOn(upstream, 'currentUser').mockResolvedValue(admin)
    vi.spyOn(upstream, 'listAccounts').mockResolvedValue({ items: [plus(), plus(2)], total: 2, page: 1, pages: 1, page_size: 100 })
    const cost = { key: '1:7d', total_cost: 10 }
    const read = vi.spyOn(upstream, 'getUsageWindowCosts')
    for (const costs of [
      [], [cost], [cost, cost], [cost, { key: '9:7d', total_cost: 10 }],
      [cost, { key: '2:7d', total_cost: 10 }, { key: '3:7d', total_cost: 10 }],
      ...[NaN, Infinity, -1].map(total_cost => [cost, { key: '2:7d', total_cost }])
    ]) {
      clearPlusDollarUsageCache()
      read.mockResolvedValue({ costs })
      const result = await getPlusDollarUsage('test')
      expect(result).toMatchObject({ used_usd: null, covered_accounts: 0, incomplete_accounts: 2 })
      expect(result.accounts.map(row => row.used_usd)).toEqual([null, null])
    }
    clearPlusDollarUsageCache()
    read.mockResolvedValue({ costs: [{ key: '2:7d', total_cost: 1000 }, cost] })
    const result = await getPlusDollarUsage('test')
    expect(result).toMatchObject({ used_usd: 1010, covered_accounts: 2, incomplete_accounts: 0 })
    expect(result.accounts.map(row => row.used_usd)).toEqual([10, 1000])
    expect(read).toHaveBeenLastCalledWith('test', [
      { key: '1:7d', account_id: 1, start_at: start, end_at: '2026-09-05T12:34:56.000Z' },
      { key: '2:7d', account_id: 2, start_at: start, end_at: '2026-09-05T12:34:56.000Z' }
    ])
  })
  it('bounds window batches, discards earlier costs on failure and propagates account-list failures', async () => {
    vi.spyOn(Date, 'now').mockReturnValue(now)
    vi.spyOn(upstream, 'currentUser').mockResolvedValue(admin)
    const items = Array.from({ length: 205 }, (_, i) => plus(i + 1))
    const list = vi.spyOn(upstream, 'listAccounts').mockImplementation(async (_session, params) => {
      const page = Number(params.get('page'))
      return { items: items.slice((page - 1) * 100, page * 100), total: items.length, page, pages: 3, page_size: 100 }
    })
    let active = 0
    let max = 0
    const read = vi.spyOn(upstream, 'getUsageWindowCosts').mockImplementation(async (_session, windows) => {
      active++; max = Math.max(max, active)
      await new Promise(resolve => setImmediate(resolve))
      active--
      return { costs: windows.map(window => ({ key: window.key, total_cost: 0 })) }
    })
    expect(await getPlusDollarUsage('test')).toMatchObject({ used_usd: 0, covered_accounts: 205, incomplete_accounts: 0 })
    expect(max).toBe(1)
    expect(read.mock.calls.map(call => call[1].length)).toEqual([200, 5])
    expect(read.mock.calls.flatMap(call => call[1])).toEqual(items.map(account => ({ key: account.id + ':7d', account_id: account.id, start_at: start, end_at: '2026-09-05T12:34:56.000Z' })))
    expect(list).toHaveBeenCalledTimes(3)

    clearPlusDollarUsageCache()
    read.mockClear()
    read.mockImplementationOnce(async (_session, windows) => ({ costs: windows.map(window => ({ key: window.key, total_cost: 10 })) }))
      .mockRejectedValueOnce(new Error('offline'))
    const failed = await getPlusDollarUsage('test')
    expect(read.mock.calls.map(call => call[1].length)).toEqual([200, 5])
    expect(failed).toMatchObject({ used_usd: null, covered_accounts: 0, incomplete_accounts: 205 })
    expect(failed.accounts.every(row => row.used_usd === null)).toBe(true)

    clearPlusDollarUsageCache()
    read.mockClear()
    list.mockRejectedValue(new Error('offline'))
    await expect(getPlusDollarUsage('test')).rejects.toThrow('offline')
    expect(read).not.toHaveBeenCalled()
  })
})

describe('plus model usage', () => {
  const row = { model: 'gpt-5.6-sol', requests: 2, input_tokens: 1000000, output_tokens: 200000, cache_creation_tokens: 0, cache_read_tokens: 800000, total_tokens: 2000000, cost: 12, actual_cost: 6, account_cost: 6 }
  const range = { start_date: '2026-09-01', end_date: '2026-09-07', timezone: 'Asia/Shanghai' }
  it('sums model components and preserves separate dollar accounting without duplicating cache tokens', () => {
    const result = aggregateModelUsage([row, row, { ...row, model: 'other', account_cost: undefined }])
    expect(result.totals.total_tokens).toBe(6000000)
    expect(result.totals.input_tokens).toBe(3000000)
    expect(result.totals.cache_read_tokens).toBe(2400000)
    expect(result.totals.cost).toBe(36)
    expect(result.totals.actual_cost).toBe(18)
    expect(result.totals.account_cost).toBeUndefined()
    expect(result.models[0]?.request_share).toBeCloseTo(200 / 3)
    expect(result.models[0]?.token_share).toBeCloseTo(200 / 3)
    expect(result.models[0]?.cost_share).toBeCloseTo(200 / 3)
    expect(result.models[0]?.account_cost).toBe(12)
    expect(aggregateModelUsage([]).models).toEqual([])
    expect(aggregateModelUsage([]).totals.total_tokens).toBe(0)
    expect(() => aggregateModelUsage([{ ...row, cost: NaN }])).toThrow()
  })
  it('keeps zero-usage Plus accounts in scope and does not query global model usage for an empty pool', async () => {
    let emptyPool = false
    let modelCalls = 0
    vi.stubGlobal('fetch', vi.fn(async (url: string) => {
      const target = new URL(String(url))
      if (target.pathname.endsWith('/admin/accounts')) return new Response(JSON.stringify({ code: 0, data: { items: emptyPool ? [] : [{ ...accounts[0]!, credentials: { plan_type: 'plus' } }], pages: 1 } }))
      if (target.pathname.endsWith('/dashboard/models')) { modelCalls++; expect(target.searchParams.get('account_id')).toBe('1'); return new Response(JSON.stringify({ code: 0, data: { models: null } })) }
      throw new Error('unexpected request')
    }))
    const token = createSession({ user: admin, accessToken: 'zero-model-stats', expiresIn: 900 })
    const hash = getSession(token)!.idHash
    const zeroUsage = await getPlusModelUsage(hash, range)
    expect(zeroUsage.account_count).toBe(1)
    expect(zeroUsage.totals.requests).toBe(0)
    emptyPool = true
    const empty = await getPlusModelUsage(hash, range)
    expect(empty.account_count).toBe(0)
    expect(empty.models).toEqual([])
    expect(modelCalls).toBe(1)
  })
  it('validates calendar dates, timezone and inclusive range bounds', () => {
    expect(modelUsageQuery.safeParse(range).success).toBe(true)
    for (const invalid of [{ start_date: '2026-02-30' }, { end_date: '2026-08-01' }, { end_date: '2027-01-01' }, { timezone: 'Invalid/Zone' }, { account_id: 7 }]) {
      expect(modelUsageQuery.safeParse({ ...range, ...invalid }).success).toBe(false)
    }
  })
  it('loads all pages, scopes model requests to unique Plus OAuth accounts, and enforces admin access', async () => {
    const token = createSession({ user: admin, accessToken: 'model-admin', expiresIn: 900 })
    let role = 'admin'
    let fail = false
    const queried: string[] = []
    vi.stubGlobal('fetch', vi.fn(async (url: string) => {
      const target = new URL(String(url))
      let data: unknown
      if (target.pathname.endsWith('/auth/me')) data = { ...admin, role }
      else if (target.pathname.endsWith('/admin/accounts')) {
        const plus = { ...accounts[0]!, credentials: { plan_type: 'plus' } }
        data = { items: target.searchParams.get('page') === '1' ? [plus, { ...plus, id: 2, credentials: { plan_type: 'free' } }, { ...plus, id: 3, type: 'apikey' }] : [plus, { ...plus, id: 4 }, { ...plus, id: 5, platform: 'anthropic' }], pages: 2, total: 6, page: Number(target.searchParams.get('page')), page_size: 100 }
      } else if (target.pathname.endsWith('/dashboard/models')) {
        expect(target.searchParams.get('start_date')).toBe(range.start_date)
        expect(target.searchParams.get('end_date')).toBe(range.end_date)
        expect(target.searchParams.get('timezone')).toBe(range.timezone)
        expect(target.searchParams.get('model_source')).toBe('requested')
        queried.push(target.searchParams.get('account_id')!)
        if (fail) throw new Error('unavailable')
        data = { models: [row] }
      } else throw new Error('unexpected request')
      return new Response(JSON.stringify({ code: 0, data }), { headers: { 'content-type': 'application/json' } })
    }))
    const app = await buildApp()
    const url = '/api/agent-admin/plus-model-usage?' + new URLSearchParams(range)
    try {
      expect((await app.inject({ url })).statusCode).toBe(401)
      const response = await app.inject({ url, headers: { cookie: 'sid=' + token } })
      expect(response.statusCode).toBe(200)
      expect(response.headers['cache-control']).toContain('no-store')
      expect(queried.sort()).toEqual(['1', '4'])
      expect(response.json().account_count).toBe(2)
      expect(response.json().totals.total_tokens).toBe(4000000)
      role = 'user'
      expect((await app.inject({ url, headers: { cookie: 'sid=' + token } })).statusCode).toBe(403)
      expect(queried).toHaveLength(2)
      fail = true
      await expect(getPlusModelUsage(getSession(token)!.idHash, range)).rejects.toThrow('未生成汇总')
    } finally { await app.close() }
  })
})

describe('plus usage panel', () => {
  it('counts unused and newly reset accounts in the pool instead of taking the earliest exhaustion', () => {
    const now = Date.parse('2026-09-08T00:00:00Z')
    const row = (used: number | null, remaining: number) => ({ used_7d_percent: used, reset_7d_at: new Date(now + remaining * 3600000).toISOString() })
    const busy = buildGlobalPrediction([row(50, 100)], now)
    const expanded = buildGlobalPrediction([row(50, 100), row(0, 168)], now)
    expect(expanded.accounted_accounts).toBe(2)
    expect(expanded.hours_until_exhausted).toBeCloseTo(204)
    expect(expanded.hours_until_exhausted!).toBeGreaterThan(busy.hours_until_exhausted!)
    expect(buildGlobalPrediction([row(0, 168), row(0, 168)], now).accounted_accounts).toBe(2)
    expect(buildGlobalPrediction([row(0, 168)], now).hours_until_exhausted).toBeNull()
    expect(buildGlobalPrediction([row(50, -1)], now).mode).toBe('missing_data')
    expect(buildGlobalPrediction([row(null, 100)], now).accounted_accounts).toBe(0)
    const full = buildGlobalPrediction([row(100, 100), row(0, 100)], now)
    expect(full.accounted_accounts).toBe(2)
    expect(full.hours_until_exhausted).toBeCloseTo(68)
    expect(buildGlobalPrediction([row(80, 160)], now).full_cycle_usage_percent!).toBeGreaterThan(100)
  })
  it('aggregates plus capacity, reset stats and prediction from snapshots', async () => {
    db.exec('DELETE FROM plus_usage_snapshots')
    upsertAgentPortalAdminAuth({ user: admin, accessToken: 'panel-admin-access', refreshToken: 'panel-admin-refresh', expiresIn: 900, updatedBy: admin.id })
    const base = { ...accounts[0]!, platform: 'openai' as const, type: 'oauth' as string, credentials: { plan_type: 'plus' } }
    let call = 0
    vi.stubGlobal('fetch', vi.fn().mockImplementation(async (url: string) => {
      const target = String(url)
      if (target.includes('/auth/me')) return new Response(JSON.stringify({ code: 0, data: admin }), { status: 200, headers: { 'content-type': 'application/json' } })
      if (target.includes('/admin/accounts?')) {
        call += 1
        const used7d = call === 1 ? 50 : 70
        return new Response(JSON.stringify({ code: 0, data: { items: [
          { ...base, id: 921, name: 'panel-plus-a', status: 'active', extra: { codex_5h_used_percent: 20, codex_7d_used_percent: used7d, codex_7d_reset_at: new Date(Date.now() + 30 * 3_600_000).toISOString() } },
          { ...base, id: 922, name: 'panel-plus-b', status: 'rate_limited', extra: { codex_5h_used_percent: 90, codex_7d_used_percent: used7d + 10, codex_7d_reset_at: new Date(Date.now() + 80 * 3_600_000).toISOString() } },
          { ...accounts[1]!, id: 923, name: 'not-openai', extra: { codex_7d_used_percent: 30 } }
        ], total: 3, page: 1, page_size: 100, pages: 1 } }), { status: 200, headers: { 'content-type': 'application/json' } })
      }
      throw new Error('unexpected upstream call: ' + target)
    }))
    const first = await getPlusUsagePanel({ force: true })
    expect(first.total_accounts).toBe(2)
    expect(first.accounts_with_7d_data).toBe(2)
    expect(first.utilization_percent).toBeCloseTo(55, 0)
    expect(first.prediction.accounted_accounts).toBe(2)
    expect(first.reset_stats.buckets.lt24h).toBe(0)
    expect(first.reset_stats.buckets.from24to48h).toBe(1)
    expect(first.reset_stats.buckets.after48h).toBe(1)
    expect(first.accounts[0]?.used_7d_percent).toBeGreaterThanOrEqual(first.accounts[1]?.used_7d_percent ?? 0)
  })

  it.each<{ label: string; usage: Array<[number | null, number | null]>; expected: number }>([
    { label: 'excludes exhausted weekly accounts', usage: [[0, 100], [100, 110], [20, 30], [60, 50]], expected: 40 },
    { label: 'includes zero usage and weekly usage below 100 percent', usage: [[20, 99.9], [0, 0], [100, 50]], expected: 40 },
    { label: 'preserves accounts with unknown weekly usage', usage: [[80, null], [20, 10]], expected: 50 },
    { label: 'excludes missing five-hour usage', usage: [[null, 50], [60, 40]], expected: 60 },
    { label: 'handles an entirely exhausted pool', usage: [[80, 100], [0, 100]], expected: 0 },
    { label: 'handles an empty pool', usage: [], expected: 0 }
  ])('$label when averaging five-hour usage', async ({ usage, expected }) => {
    db.exec('DELETE FROM plus_usage_snapshots')
    upsertAgentPortalAdminAuth({ user: admin, accessToken: 'panel-average-fixture', expiresIn: 900, updatedBy: admin.id })
    const items: Account[] = usage.map(([used5h, used7d], index) => ({
      ...accounts[0]!, id: 960 + index, credentials: { plan_type: 'plus' },
      extra: { codex_5h_used_percent: used5h, codex_7d_used_percent: used7d, codex_7d_reset_at: new Date(Date.now() + 60 * 3_600_000).toISOString() }
    }))
    const currentUser = vi.spyOn(upstream, 'currentUser').mockResolvedValue(admin)
    const listAccounts = vi.spyOn(upstream, 'listAccounts').mockResolvedValue({ items, total: items.length, page: 1, page_size: 100, pages: 1 })
    try {
      const panel = await getPlusUsagePanel({ force: true })
      const known7d = usage.flatMap(([, value]) => value === null ? [] : [value])
      expect(panel.avg_used_5h_percent).toBeCloseTo(expected)
      expect(panel.total_accounts).toBe(usage.length)
      expect(panel.accounts).toHaveLength(usage.length)
      expect(panel.accounts_with_7d_data).toBe(known7d.length)
      expect(panel.capacity_units).toBe(known7d.length * 100)
      expect(panel.used_units).toBeCloseTo(known7d.reduce((sum, value) => sum + value, 0))
    } finally { currentUser.mockRestore(); listAccounts.mockRestore() }
  })

  it('derives per-account rate from cycle elapsed time and flags exhaustion before reset', async () => {
    db.exec('DELETE FROM plus_usage_snapshots')
    upsertAgentPortalAdminAuth({ user: admin, accessToken: 'panel-cycle-access', refreshToken: 'panel-cycle-refresh', expiresIn: 900, updatedBy: admin.id })
    const base = { ...accounts[0]!, platform: 'openai' as const, type: 'oauth' as string, credentials: { plan_type: 'plus' } }
    // 账号 A：距重置 60h → 已进行 108h；60%/108h ≈ 0.56%/h → 剩 40% 够 ~72h > 60h → 安全
    // 账号 B：距重置 79h → 已进行 89h；77.8%/89h ≈ 0.87%/h → 剩 22.2% 只够 ~25.5h < 79h → 重置前用完
    vi.stubGlobal('fetch', vi.fn().mockImplementation(async (url: string) => {
      const target = String(url)
      if (target.includes('/auth/me')) return new Response(JSON.stringify({ code: 0, data: admin }), { status: 200, headers: { 'content-type': 'application/json' } })
      if (target.includes('/admin/accounts?')) return new Response(JSON.stringify({ code: 0, data: { items: [
        { ...base, id: 941, name: 'safe-plus', status: 'active', extra: { codex_7d_used_percent: 60, codex_7d_reset_at: new Date(Date.now() + 60 * 3_600_000).toISOString() } },
        { ...base, id: 942, name: 'risky-plus', status: 'active', extra: { codex_7d_used_percent: 77.8, codex_7d_reset_at: new Date(Date.now() + 79 * 3_600_000).toISOString() } }
      ], total: 2, page: 1, page_size: 100, pages: 1 } }), { status: 200, headers: { 'content-type': 'application/json' } })
      throw new Error('unexpected upstream call: ' + target)
    }))
    const panel = await getPlusUsagePanel({ force: true })
    expect(panel.prediction.mode).toBe('cycle_exhaust')
    expect(panel.prediction.accounted_accounts).toBe(2)
    expect(panel.prediction.hours_until_exhausted).not.toBeNull()
    expect(panel.prediction.hours_until_exhausted!).toBeCloseTo(62.2 / (60 / 108 + 77.8 / 89), 2)
    expect(panel.prediction.hours_until_exhausted!).toBeGreaterThan(20)
    const risky = panel.accounts.find((row) => row.account_name === 'risky-plus')
    const safe = panel.accounts.find((row) => row.account_name === 'safe-plus')
    expect(risky?.predicted_exhaustion_hours).not.toBeNull()
    expect(risky?.predicted_exhaustion_hours!).toBeLessThan(30)
    expect(risky?.burn_rate_per_hour).not.toBeNull()
    expect(risky?.burn_rate_per_hour!).toBeGreaterThan(0.8)
    expect(risky?.burn_rate_per_hour!).toBeLessThan(0.95)
    expect(safe?.predicted_exhaustion_hours).toBeCloseTo(72, 2)
    expect(safe?.prediction_state).toBe('reset_first')
  })

  it('reports cycle_safe when every account outlasts its reset', async () => {
    db.exec('DELETE FROM plus_usage_snapshots')
    const base = { ...accounts[0]!, platform: 'openai' as const, type: 'oauth' as string, credentials: { plan_type: 'plus' } }
    // 已进行 100h 用了 50% → 0.5%/h → 剩 50% 够 100h；距重置 68h < 100h → 重置先到，安全
    vi.stubGlobal('fetch', vi.fn().mockImplementation(async (url: string) => {
      const target = String(url)
      if (target.includes('/auth/me')) return new Response(JSON.stringify({ code: 0, data: admin }), { status: 200, headers: { 'content-type': 'application/json' } })
      if (target.includes('/admin/accounts?')) return new Response(JSON.stringify({ code: 0, data: { items: [
        { ...base, id: 951, name: 'safe-only', status: 'active', extra: { codex_7d_used_percent: 50, codex_7d_reset_at: new Date(Date.now() + 68 * 3_600_000).toISOString() } }
      ], total: 1, page: 1, page_size: 100, pages: 1 } }), { status: 200, headers: { 'content-type': 'application/json' } })
      throw new Error('unexpected upstream call: ' + target)
    }))
    const panel = await getPlusUsagePanel({ force: true })
    expect(panel.prediction.mode).toBe('cycle_safe')
    expect(panel.prediction.buffer_hours).not.toBeNull()
    expect(panel.prediction.buffer_hours!).toBeGreaterThan(24)
    expect(panel.prediction.full_cycle_usage_percent).not.toBeNull()
    expect(panel.prediction.full_cycle_usage_percent!).toBeLessThan(100)
    expect(panel.accounts[0]?.predicted_exhaustion_hours).toBeCloseTo(100, 2)
    expect(panel.accounts[0]?.prediction_state).toBe('reset_first')
  })

  it('rejects the panel without portal admin auth', async () => {
    clearAgentPortalAdminAuth(admin.id)
    await expect(getPlusUsagePanel()).rejects.toThrow(/代理看板读取授权/)
  })
})

describe('test retry classification', () => {
  it.each([
    'Request failed: socks connect tcp 189.24.108.39:30601->chatgpt.com:443: dial tcp 189.24.108.39:30601: i/o timeout',
    'Request failed: proxyconnect tcp: connection reset by peer',
    'Request failed: TLS handshake timeout',
    'Request failed: lookup chatgpt.com: no such host'
  ])('retries a transient test failure once: %s', (message) => {
    expect(isRetryableTestFailure(message)).toBe(true)
  })

  it.each(['invalid token', 'API returned 401', 'insufficient quota'])('does not retry a deterministic failure: %s', (message) => {
    expect(isRetryableTestFailure(message)).toBe(false)
  })

  it.each([
    ['API returned 401: { "error": { "code": "token_invalidated" } }', 'account_invalid'],
    ['API returned 429: {"error":{"type":"usage_limit_reached","plan_type":"free"}}', 'rate_limit_active'],
    ['model did not respond', 'business_failed']
  ])('classifies deterministic account test failures: %s', (message, expected) => {
    expect(classifyTestFailure(message)).toBe(expected)
  })
})

describe('export boundary', () => {
  it.each(['=1+1', '+cmd', '-1+2', '@SUM(A1)', '\tformula', '\rformula'])('neutralizes spreadsheet formula input %s', (value) => {
    expect(csvCell(value)).toContain("'" + value)
  })
})

describe('HTTP boundary', () => {
  it('does not send a JSON content type for bodyless actions', async () => {
    const fetchMock = vi.fn().mockResolvedValue(new Response(JSON.stringify({ ok: true }), { status: 200, headers: { 'content-type': 'application/json' } }))
    vi.stubGlobal('fetch', fetchMock)
    await expect(api.cancelJob('job-id')).resolves.toEqual({ ok: true })
    const init = fetchMock.mock.calls[0]?.[1] as RequestInit
    expect(init.body).toBeUndefined()
    expect(new Headers(init.headers).has('content-type')).toBe(false)
  })





  it('revalidates upstream role before allowing admin-only APIs', async () => {
    const staleToken = createSession({ user: admin, accessToken: 'stale-admin-access', refreshToken: 'stale-admin-refresh', expiresIn: 900 })
    vi.stubGlobal('fetch', vi.fn().mockResolvedValue(new Response(JSON.stringify({ code: 0, data: { ...admin, role: 'user' } }), { status: 200, headers: { 'content-type': 'application/json' } })))
    const app = await buildApp()
    const response = await app.inject({ method: 'GET', url: '/api/test-jobs', headers: { cookie: 'sid=' + staleToken } })
    expect(response.statusCode).toBe(403)
    expect(getSession(staleToken)?.user.role).toBe('user')
    await app.close()
  })

  it('clears a stale cookie even after agent authorization is removed', async () => {
    const staleAgent: UpstreamUser = { id: 88, username: 'stale-agent', email: 'stale-agent@example.com', role: 'user', status: 'active' }
    setAgentEnabled(staleAgent.id, admin.id, true)
    const staleToken = createSession({ user: staleAgent, accessToken: 'stale-agent-access', expiresIn: 900 })
    setAgentEnabled(staleAgent.id, admin.id, false)
    const app = await buildApp()
    const response = await app.inject({ method: 'POST', url: '/api/session/logout', headers: { cookie: 'sid=' + staleToken } })
    expect(response.statusCode).toBe(200)
    expect(getSession(staleToken)).toBeNull()
    expect(String(response.headers['set-cookie'])).toContain('sid=')
    await app.close()
  })

  it('rejects binding an administrator as a business agent child', async () => {
    const adminToken = createSession({ user: admin, accessToken: 'admin-bind-access', refreshToken: 'admin-bind-refresh', expiresIn: 900 })
    setAgentEnabled(601, admin.id, true)
    vi.stubGlobal('fetch', vi.fn().mockImplementation(async (url: string) => {
      const target = String(url)
      if (target.includes('/auth/me')) return new Response(JSON.stringify({ code: 0, data: admin }), { status: 200, headers: { 'content-type': 'application/json' } })
      if (target.includes('/admin/users/' + admin.id)) return new Response(JSON.stringify({ code: 0, data: admin }), { status: 200, headers: { 'content-type': 'application/json' } })
      throw new Error('unexpected upstream call: ' + target)
    }))
    const app = await buildApp()
    const response = await app.inject({ method: 'POST', url: '/api/agent-admin/agents/601/bindings', headers: { cookie: 'sid=' + adminToken }, payload: { user_id: admin.id } })
    expect(response.statusCode).toBe(400)
    expect(response.json().error.code).toBe('TARGET_IS_ADMIN')
    await app.close()
  })

  it('allows business agents to view bound users but blocks admin-only batch APIs', async () => {
    const agent: UpstreamUser = { id: 42, username: 'agent', email: 'agent@example.com', role: 'user', status: 'active' }
    const child = { id: 100, username: 'child', email: 'child@example.com', role: 'user', status: 'active', balance: 12.5 }
    setAgentEnabled(agent.id, admin.id, true)
    bindUserToAgent(agent.id, child.id, admin.id)
    createSession({ user: admin, accessToken: 'admin-agent-access', refreshToken: 'admin-agent-refresh', expiresIn: 900 })
    const agentToken = createSession({ user: agent, accessToken: 'agent-access', refreshToken: 'agent-refresh', expiresIn: 900 })
    const fetchMock = vi.fn().mockImplementation(async (url: string, init: RequestInit) => {
      const headers = new Headers(init.headers)
      const authorization = headers.get('authorization')
      const target = String(url)
      if (target.includes('/auth/me')) return new Response(JSON.stringify({ code: 0, data: authorization === 'Bearer agent-access' ? agent : admin }), { status: 200, headers: { 'content-type': 'application/json' } })
      expect(authorization).not.toBe('Bearer agent-access')
      if (target.includes('/admin/users/42')) return new Response(JSON.stringify({ code: 0, data: { ...agent, balance: 0 } }), { status: 200, headers: { 'content-type': 'application/json' } })
      if (target.includes('/admin/users/100')) return new Response(JSON.stringify({ code: 0, data: child }), { status: 200, headers: { 'content-type': 'application/json' } })
      if (target.includes('/admin/dashboard/users-usage')) return new Response(JSON.stringify({ code: 0, data: { stats: { '100': { user_id: 100, today_actual_cost: 1.25, total_actual_cost: 9.5 } } } }), { status: 200, headers: { 'content-type': 'application/json' } })
      throw new Error('unexpected upstream call: ' + target)
    })
    vi.stubGlobal('fetch', fetchMock)
    const app = await buildApp()
    const me = await app.inject({ method: 'GET', url: '/api/session/me', headers: { cookie: 'sid=' + agentToken } })
    expect(me.json()).toMatchObject({ authenticated: true, plugin_role: 'agent', is_agent: true })
    const blocked = await app.inject({ method: 'GET', url: '/api/test-jobs', headers: { cookie: 'sid=' + agentToken } })
    expect(blocked.statusCode).toBe(403)
    const dashboard = await app.inject({ method: 'GET', url: '/api/agent-portal/dashboard', headers: { cookie: 'sid=' + agentToken } })
    expect(dashboard.statusCode).toBe(200)
    expect(dashboard.json()).toMatchObject({ total_balance: 12.5, total_today_actual_cost: 1.25, users: [{ id: 100, email: 'child@example.com' }] })
    await app.close()
  })



  it('saves a dedicated admin authorization for agent portal data reads', async () => {
    const agent: UpstreamUser = { id: 142, username: 'portal-agent', email: 'portal-agent@example.com', role: 'user', status: 'active' }
    const child = { id: 143, username: 'portal-child', email: 'portal-child@example.com', role: 'user', status: 'active', balance: 18 }
    setAgentEnabled(agent.id, admin.id, true)
    bindUserToAgent(agent.id, child.id, admin.id)
    const adminToken = createSession({ user: admin, accessToken: 'settings-admin-access', refreshToken: 'settings-admin-refresh', expiresIn: 900 })
    const agentToken = createSession({ user: agent, accessToken: 'portal-agent-access', refreshToken: 'portal-agent-refresh', expiresIn: 900 })
    const seenAdminCalls: string[] = []
    vi.stubGlobal('fetch', vi.fn().mockImplementation(async (url: string, init: RequestInit = {}) => {
      const target = String(url)
      const authorization = new Headers(init.headers).get('authorization')
      if (target.includes('/auth/me')) {
        if (authorization === 'Bearer portal-agent-access') return new Response(JSON.stringify({ code: 0, data: agent }), { status: 200, headers: { 'content-type': 'application/json' } })
        return new Response(JSON.stringify({ code: 0, data: admin }), { status: 200, headers: { 'content-type': 'application/json' } })
      }
      if (target.includes('/auth/login')) return new Response(JSON.stringify({ code: 0, data: { access_token: 'portal-admin-access', refresh_token: 'portal-admin-refresh', expires_in: 900, token_type: 'Bearer', user: admin } }), { status: 200, headers: { 'content-type': 'application/json' } })
      if (target.includes('/admin/')) {
        seenAdminCalls.push(authorization ?? '')
        expect(authorization).toBe('Bearer portal-admin-access')
      }
      if (target.includes('/admin/users/142')) return new Response(JSON.stringify({ code: 0, data: { ...agent, balance: 0 } }), { status: 200, headers: { 'content-type': 'application/json' } })
      if (target.includes('/admin/users/143')) return new Response(JSON.stringify({ code: 0, data: child }), { status: 200, headers: { 'content-type': 'application/json' } })
      if (target.includes('/admin/dashboard/users-usage')) return new Response(JSON.stringify({ code: 0, data: { stats: { '143': { user_id: 143, today_actual_cost: 2, total_actual_cost: 10 } } } }), { status: 200, headers: { 'content-type': 'application/json' } })
      throw new Error('unexpected upstream call: ' + target)
    }))
    const app = await buildApp()
    const saved = await app.inject({ method: 'POST', url: '/api/agent-admin/portal-auth/login', headers: { cookie: 'sid=' + adminToken }, payload: { email: 'admin@example.com', password: 'secret' } })
    expect(saved.statusCode).toBe(200)
    expect(saved.json()).toMatchObject({ configured: true, email: 'admin@example.com' })
    const tested = await app.inject({ method: 'POST', url: '/api/agent-admin/portal-auth/test', headers: { cookie: 'sid=' + adminToken } })
    expect(tested.statusCode).toBe(200)
    expect(tested.json()).toMatchObject({ ok: true, configured: true, email: 'admin@example.com' })
    const dashboard = await app.inject({ method: 'GET', url: '/api/agent-portal/dashboard', headers: { cookie: 'sid=' + agentToken } })
    expect(dashboard.statusCode).toBe(200)
    expect(dashboard.json()).toMatchObject({ total_balance: 18, total_today_actual_cost: 2, users: [{ id: 143, email: 'portal-child@example.com' }] })
    expect(seenAdminCalls.length).toBeGreaterThan(0)
    await app.close()
  })


  it('tests saved agent portal authorization without expiring the current admin session', async () => {
    const adminToken = createSession({ user: admin, accessToken: 'portal-test-admin-access', refreshToken: 'portal-test-admin-refresh', expiresIn: 900 })
    vi.stubGlobal('fetch', vi.fn().mockImplementation(async (url: string, init: RequestInit = {}) => {
      const target = String(url)
      const authorization = new Headers(init.headers).get('authorization')
      if (target.includes('/auth/me')) {
        if (authorization === 'Bearer invalid-portal-access') return new Response(JSON.stringify({ code: 401, error: { code: 'AUTH_REQUIRED', message: 'expired' } }), { status: 401, headers: { 'content-type': 'application/json' } })
        return new Response(JSON.stringify({ code: 0, data: admin }), { status: 200, headers: { 'content-type': 'application/json' } })
      }
      if (target.includes('/auth/login')) return new Response(JSON.stringify({ code: 0, data: { access_token: 'invalid-portal-access', refresh_token: 'invalid-portal-refresh', expires_in: 900, token_type: 'Bearer', user: admin } }), { status: 200, headers: { 'content-type': 'application/json' } })
      if (target.includes('/auth/refresh')) return new Response(JSON.stringify({ code: 401, error: { code: 'AUTH_REQUIRED', message: 'refresh expired' } }), { status: 401, headers: { 'content-type': 'application/json' } })
      throw new Error('unexpected upstream call: ' + target)
    }))
    const app = await buildApp()
    const saved = await app.inject({ method: 'POST', url: '/api/agent-admin/portal-auth/login', headers: { cookie: 'sid=' + adminToken }, payload: { email: 'admin@example.com', password: 'secret' } })
    expect(saved.statusCode).toBe(200)
    const tested = await app.inject({ method: 'POST', url: '/api/agent-admin/portal-auth/test', headers: { cookie: 'sid=' + adminToken } })
    expect(tested.statusCode).toBe(409)
    expect(tested.json().error.code).toBe('PORTAL_AUTH_INVALID')
    expect(getSession(adminToken)).not.toBeNull()
    await app.close()
  })

  it('exports plain access tokens one per line from the unredacted data endpoint', async () => {
    const adminToken = createSession({ user: admin, accessToken: 'export-admin-access', refreshToken: 'export-admin-refresh', expiresIn: 900 })
    let exportTarget = ''
    vi.stubGlobal('fetch', vi.fn().mockImplementation(async (url: string) => {
      const target = String(url)
      if (target.includes('/auth/me')) return new Response(JSON.stringify({ code: 0, data: admin }), { status: 200, headers: { 'content-type': 'application/json' } })
      if (target.includes('/admin/accounts/data')) {
        exportTarget = target
        return new Response(JSON.stringify({ code: 0, data: { type: 'sub2api-data', exported_at: new Date().toISOString(), proxies: [], accounts: [
          { name: 'plus-a', platform: 'openai', type: 'oauth', credentials: { access_token: 'eyJtoken-a', refresh_token: 'rt-a' } },
          { name: 'apikey-b', platform: 'openai', type: 'apikey', credentials: { api_key: 'sk-b' } }
        ] } }), { status: 200, headers: { 'content-type': 'application/json' } })
      }
      throw new Error('unexpected upstream call: ' + target)
    }))
    const app = await buildApp()
    const empty = await app.inject({ method: 'POST', url: '/api/accounts/export-tokens', headers: { cookie: 'sid=' + adminToken }, payload: { select_all: false, accounts: [] } })
    expect(empty.statusCode).toBe(400)
    const exported = await app.inject({ method: 'POST', url: '/api/accounts/export-tokens', headers: { cookie: 'sid=' + adminToken }, payload: { select_all: false, accounts: [
      { id: 11, name: 'plus-a', platform: 'openai', type: 'oauth', status: 'active', schedulable: true },
      { id: 12, name: 'apikey-b', platform: 'openai', type: 'apikey', status: 'active', schedulable: true }
    ] } })
    expect(exported.statusCode).toBe(200)
    expect(exportTarget).toContain('include_proxies=false')
    expect(exportTarget).toContain('ids=11,12')
    const body = exported.json() as { tokens: string[]; missing: string[]; total: number }
    expect(body.tokens).toEqual(['eyJtoken-a'])
    expect(body.missing).toEqual(['apikey-b'])
    expect(body.total).toBe(2)
    await app.close()
  })

  it('rejects non-admin credentials as agent portal read authorization', async () => {
    const regular: UpstreamUser = { id: 144, username: 'regular', email: 'regular@example.com', role: 'user', status: 'active' }
    const adminToken = createSession({ user: admin, accessToken: 'portal-config-admin-access', refreshToken: 'portal-config-admin-refresh', expiresIn: 900 })
    vi.stubGlobal('fetch', vi.fn().mockImplementation(async (url: string) => {
      const target = String(url)
      if (target.includes('/auth/me')) return new Response(JSON.stringify({ code: 0, data: admin }), { status: 200, headers: { 'content-type': 'application/json' } })
      if (target.includes('/auth/login')) return new Response(JSON.stringify({ code: 0, data: { access_token: 'regular-access', refresh_token: 'regular-refresh', expires_in: 900, token_type: 'Bearer', user: regular } }), { status: 200, headers: { 'content-type': 'application/json' } })
      throw new Error('unexpected upstream call: ' + target)
    }))
    const app = await buildApp()
    const response = await app.inject({ method: 'POST', url: '/api/agent-admin/portal-auth/login', headers: { cookie: 'sid=' + adminToken }, payload: { email: 'regular@example.com', password: 'secret' } })
    expect(response.statusCode).toBe(403)
    expect(response.json().error.code).toBe('ADMIN_REQUIRED')
    await app.close()
  })

  it('allows an agent to belong to another agent without creating a third level', async () => {
    const adminToken = createSession({ user: admin, accessToken: 'admin-tree-access', refreshToken: 'admin-tree-refresh', expiresIn: 900 })
    setAgentEnabled(501, admin.id, true)
    setAgentEnabled(502, admin.id, true)
    setAgentEnabled(504, admin.id, true)
    bindUserToAgent(504, 505, admin.id)
    vi.stubGlobal('fetch', vi.fn().mockImplementation(async (url: string) => {
      const target = String(url)
      if (target.includes('/auth/me')) return new Response(JSON.stringify({ code: 0, data: admin }), { status: 200, headers: { 'content-type': 'application/json' } })
      if (target.includes('/admin/users/502')) return new Response(JSON.stringify({ code: 0, data: { id: 502, username: 'agent-b', email: 'agent-b@example.com', role: 'user', status: 'active', balance: 0 } }), { status: 200, headers: { 'content-type': 'application/json' } })
      if (target.includes('/admin/users/503')) return new Response(JSON.stringify({ code: 0, data: { id: 503, username: 'child-c', email: 'child-c@example.com', role: 'user', status: 'active', balance: 0 } }), { status: 200, headers: { 'content-type': 'application/json' } })
      if (target.includes('/admin/users/504')) return new Response(JSON.stringify({ code: 0, data: { id: 504, username: 'agent-d', email: 'agent-d@example.com', role: 'user', status: 'active', balance: 0 } }), { status: 200, headers: { 'content-type': 'application/json' } })
      throw new Error('unexpected upstream call: ' + target)
    }))
    const app = await buildApp()
    const allowed = await app.inject({ method: 'POST', url: '/api/agent-admin/agents/501/bindings', headers: { cookie: 'sid=' + adminToken }, payload: { user_id: 502 } })
    expect(allowed.statusCode).toBe(200)
    const childOfChild = await app.inject({ method: 'POST', url: '/api/agent-admin/agents/502/bindings', headers: { cookie: 'sid=' + adminToken }, payload: { user_id: 503 } })
    expect(childOfChild.statusCode).toBe(400)
    expect(childOfChild.json().error.code).toBe('THIRD_LEVEL_BLOCKED')
    const parentWithChildren = await app.inject({ method: 'POST', url: '/api/agent-admin/agents/501/bindings', headers: { cookie: 'sid=' + adminToken }, payload: { user_id: 504 } })
    expect(parentWithChildren.statusCode).toBe(400)
    expect(parentWithChildren.json().error.code).toBe('THIRD_LEVEL_BLOCKED')
    await app.close()
  })

  it('filters account search results to accounts without a proxy', async () => {
    vi.stubGlobal('fetch', vi.fn().mockImplementation(async (url: string) => {
      const target = String(url)
      if (target.includes('/auth/me')) return new Response(JSON.stringify({ code: 0, data: admin }), { status: 200, headers: { 'content-type': 'application/json' } })
      const page = Number(new URL(target).searchParams.get('page') ?? '1')
      const items = page === 1 ? [{ ...accounts[0], proxy_id: null }, { ...accounts[1], proxy_id: 9 }] : Array.from({ length: 100 }, (_, index) => ({ ...accounts[1], id: 1000 + page * 100 + index, proxy_id: 9 }))
      return new Response(JSON.stringify({ code: 0, data: { items, total: 10002, page, page_size: 100, pages: 101 } }), { status: 200, headers: { 'content-type': 'application/json' } })
    }))
    const app = await buildApp()
    const response = await app.inject({ method: 'GET', url: '/api/accounts?proxy=none&page=1&page_size=20', headers: { cookie: 'sid=' + ownerToken } })
    expect(response.statusCode).toBe(200)
    expect(response.json()).toMatchObject({ total: 1, page: 1, page_size: 20, pages: 1, items: [{ id: 1, proxy_id: null }] })
    await app.close()
  })


  it('filters Codex subscription plans locally from account credentials', async () => {
    const pages: Account[][] = [
      [
        { id: 1, name: 'free', platform: 'openai', type: 'oauth', status: 'active', schedulable: true, credentials: { plan_type: 'free' } },
        { id: 2, name: 'plus-a', platform: 'openai', type: 'oauth', status: 'active', schedulable: true, credentials: { plan_type: 'plus' } }
      ],
      [
        { id: 3, name: 'plus-b', platform: 'openai', type: 'oauth', status: 'active', schedulable: true, extra: { subscription_tier: 'Plus' } },
        { id: 4, name: 'team', platform: 'openai', type: 'oauth', status: 'active', schedulable: true, credentials: { plan_type: 'team' } }
      ]
    ]
    const fetchMock = vi.fn().mockImplementation(async (url: string) => {
      const target = String(url)
      if (target.includes('/auth/me')) return new Response(JSON.stringify({ code: 0, data: admin }), { status: 200, headers: { 'content-type': 'application/json' } })
      if (target.includes('/admin/accounts')) {
        expect(target).not.toContain('codex_plan=')
        const page = Number(new URL(target).searchParams.get('page') ?? '1')
        return new Response(JSON.stringify({ code: 0, data: { items: pages[page - 1] ?? [], total: 4, page, page_size: 100, pages: 2 } }), { status: 200, headers: { 'content-type': 'application/json' } })
      }
      throw new Error('unexpected upstream call: ' + target)
    })
    vi.stubGlobal('fetch', fetchMock)
    const app = await buildApp()
    const response = await app.inject({ method: 'GET', url: '/api/accounts?codex_plan=plus&page=1&page_size=20', headers: { cookie: 'sid=' + ownerToken } })
    expect(response.statusCode).toBe(200)
    expect(response.json()).toMatchObject({ total: 2, items: [{ id: 2 }, { id: 3 }] })
    await app.close()
  })

  it('expands local all-account filters before bulk updating accounts', async () => {
    let bulkBody: unknown
    const fetchMock = vi.fn().mockImplementation(async (url: string, init: RequestInit = {}) => {
      const target = String(url)
      if (target.includes('/auth/me')) return new Response(JSON.stringify({ code: 0, data: admin }), { status: 200, headers: { 'content-type': 'application/json' } })
      if (target.includes('/admin/accounts/bulk-update')) {
        bulkBody = JSON.parse(String(init.body)) as unknown
        return new Response(JSON.stringify({ code: 0, data: { success: 1, failed: 0, success_ids: [1], failed_ids: [], results: [{ account_id: 1, success: true }] } }), { status: 200, headers: { 'content-type': 'application/json' } })
      }
      if (target.includes('/admin/accounts')) {
        const items: Account[] = [
          { id: 1, name: 'plus-no-proxy', platform: 'openai', type: 'oauth', status: 'active', schedulable: true, proxy_id: null, credentials: { plan_type: 'plus' } },
          { id: 2, name: 'plus-proxy', platform: 'openai', type: 'oauth', status: 'active', schedulable: true, proxy_id: 9, credentials: { plan_type: 'plus' } },
          { id: 3, name: 'free-no-proxy', platform: 'openai', type: 'oauth', status: 'active', schedulable: true, proxy_id: null, credentials: { plan_type: 'free' } }
        ]
        return new Response(JSON.stringify({ code: 0, data: { items, total: 3, page: 1, page_size: 100, pages: 1 } }), { status: 200, headers: { 'content-type': 'application/json' } })
      }
      throw new Error('unexpected upstream call: ' + target)
    })
    vi.stubGlobal('fetch', fetchMock)
    const app = await buildApp()
    const response = await app.inject({ method: 'POST', url: '/api/accounts/bulk-update', headers: { cookie: 'sid=' + ownerToken }, payload: { select_all: true, filters: { platform: 'openai', proxy: 'none', codex_plan: 'plus' }, updates: { status: 'inactive', proxy_id: 0 } } })
    expect(response.statusCode).toBe(200)
    expect(response.json()).toMatchObject({ success: 1, failed: 0 })
    expect(bulkBody).toEqual({ status: 'inactive', proxy_id: 0, account_ids: [1] })
    await app.close()
  })


  it('forwards model restriction mapping through account bulk update', async () => {
    let bulkBody: unknown
    const fetchMock = vi.fn().mockImplementation(async (url: string, init: RequestInit = {}) => {
      const target = String(url)
      if (target.includes('/auth/me')) return new Response(JSON.stringify({ code: 0, data: admin }), { status: 200, headers: { 'content-type': 'application/json' } })
      if (target.includes('/admin/accounts/bulk-update')) {
        bulkBody = JSON.parse(String(init.body)) as unknown
        return new Response(JSON.stringify({ code: 0, data: { success: 2, failed: 0, success_ids: [1, 2], failed_ids: [], results: [{ account_id: 1, success: true }, { account_id: 2, success: true }] } }), { status: 200, headers: { 'content-type': 'application/json' } })
      }
      throw new Error('unexpected upstream call: ' + target)
    })
    vi.stubGlobal('fetch', fetchMock)
    const app = await buildApp()
    const response = await app.inject({ method: 'POST', url: '/api/accounts/bulk-update', headers: { cookie: 'sid=' + ownerToken }, payload: { select_all: false, accounts, updates: { credentials: { model_mapping: { 'gpt-5.6-luna': 'gpt-5.6-luna', 'claude-*': 'claude-sonnet-4-6' } } } } })
    expect(response.statusCode).toBe(200)
    expect(bulkBody).toEqual({ account_ids: [1, 2], credentials: { model_mapping: { 'gpt-5.6-luna': 'gpt-5.6-luna', 'claude-*': 'claude-sonnet-4-6' } } })
    await app.close()
  })

  it('randomly binds active proxies only to selected accounts without a proxy', async () => {
    const updates: Array<{ url: string; body: unknown }> = []
    const fetchMock = vi.fn().mockImplementation(async (url: string, init: RequestInit) => {
      const target = String(url)
      if (target.includes('/auth/me')) return new Response(JSON.stringify({ code: 0, data: admin }), { status: 200, headers: { 'content-type': 'application/json' } })
      if (target.includes('/admin/proxies/all')) return new Response(JSON.stringify({ code: 0, data: [{ id: 77, name: 'proxy-a', status: 'active' }] }), { status: 200, headers: { 'content-type': 'application/json' } })
      if (target.includes('/admin/accounts/1')) {
        updates.push({ url: target, body: JSON.parse(String(init.body)) as unknown })
        return new Response(JSON.stringify({ code: 0, data: { ...accounts[0], proxy_id: 77 } }), { status: 200, headers: { 'content-type': 'application/json' } })
      }
      throw new Error('unexpected upstream call: ' + target)
    })
    vi.stubGlobal('fetch', fetchMock)
    const app = await buildApp()
    const response = await app.inject({ method: 'POST', url: '/api/accounts/random-proxy-bind', headers: { cookie: 'sid=' + ownerToken }, payload: { select_all: false, accounts: [{ ...accounts[0], status: 'rate_limited', proxy_id: null }, { ...accounts[1], proxy_id: 8 }] } })
    expect(response.statusCode).toBe(200)
    expect(response.json()).toMatchObject({ total: 2, target_count: 1, bound_count: 1, skipped_count: 1, failed_count: 0 })
    expect(updates).toEqual([{ url: expect.stringContaining('/admin/accounts/1'), body: { proxy_id: 77 } }])
    await app.close()
  })

  it('does not trust spoofed forwarded addresses for login rate limits', async () => {
    vi.stubGlobal('fetch', vi.fn().mockImplementation(() => Promise.resolve(new Response(JSON.stringify({ code: 401, message: 'invalid credentials' }), { status: 401, headers: { 'content-type': 'application/json' } }))))
    const app = await buildApp()
    let status = 0
    for (let index = 0; index < 11; index += 1) {
      const response = await app.inject({ method: 'POST', url: '/api/session/login', headers: { 'x-forwarded-for': '203.0.113.' + index }, payload: { email: 'admin@example.com', password: 'wrong' } })
      status = response.statusCode
    }
    expect(status).toBe(429)
    await app.close()
  })

  it('does not upgrade HTTP assets to HTTPS', async () => {
    const fixtureRoot = fs.mkdtempSync(path.join(os.tmpdir(), 'panel-static-test-'))
    const previousRoot = config.webRoot
    let app: Awaited<ReturnType<typeof buildApp>> | undefined
    try {
      fs.writeFileSync(path.join(fixtureRoot, 'index.html'), '<!doctype html><title>Static fixture</title>')
      config.webRoot = fixtureRoot
      app = await buildApp()
      const response = await app.inject({ method: 'GET', url: '/' })
      expect(response.statusCode).toBe(200)
      expect(response.body).toContain('Static fixture')
      expect(response.headers['content-security-policy']).toBeTruthy()
      expect(response.headers['content-security-policy']).not.toContain('upgrade-insecure-requests')
    } finally {
      config.webRoot = previousRoot
      try { await app?.close() } finally { fs.rmSync(fixtureRoot, { recursive: true, force: true }) }
    }
  })

  it('exposes health, protects APIs, and isolates administrator jobs', async () => {
    const otherUser: UpstreamUser = { ...admin, id: 8, email: 'other@example.com' }
    vi.stubGlobal('fetch', vi.fn().mockImplementation(async (_url: string, init: RequestInit) => {
      const authorization = new Headers(init.headers).get('authorization')
      return new Response(JSON.stringify({ code: 0, data: authorization === 'Bearer other-access' ? otherUser : admin }), { status: 200, headers: { 'content-type': 'application/json' } })
    }))
    const app = await buildApp()
    const health = await app.inject({ method: 'GET', url: '/api/health' })
    expect(health.statusCode).toBe(200)
    const accountsResponse = await app.inject({ method: 'GET', url: '/api/accounts' })
    expect(accountsResponse.statusCode).toBe(401)

    const otherToken = createSession({ user: otherUser, accessToken: 'other-access', expiresIn: 900 })
    const hidden = await app.inject({ method: 'GET', url: '/api/test-jobs/job-test', headers: { cookie: 'sid=' + otherToken } })
    expect(hidden.statusCode).toBe(404)
    const visible = await app.inject({ method: 'GET', url: '/api/test-jobs/job-test', headers: { cookie: 'sid=' + ownerToken } })
    expect(visible.statusCode).toBe(200)
    await app.close()
  })
})

afterEach(() => { stopFreeAutoActiveScheduler(); stopPlusRateLimitRefreshScheduler(); vi.unstubAllGlobals() })

afterAll(() => {
  db.close()
  // setup.ts owns the disposable database; never remove a workspace database.
})

