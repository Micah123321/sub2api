import { afterAll, afterEach, beforeAll, beforeEach, describe, expect, it, vi } from 'vitest'
import { buildApp } from '../src/server/app.js'
import { api } from '../src/web/api.js'
import { Readable } from 'node:stream'
import { createSession, db, getSession } from '../src/server/database.js'
import { upstream, UpstreamError } from '../src/server/upstream.js'
import type { Account, UpstreamUser } from '../src/shared/types.js'

const admin: UpstreamUser = { id: 3001, role: 'admin', status: 'active', email: 'admin@example.test', username: 'fixture' }
const sample: Account = { id: 42, name: 'Fixture', platform: 'openai', type: 'oauth', status: 'active', schedulable: true, extra: { plan_type: 'plus' } }
const success = { cache_persisted: true, credits_cache_persisted: true, usage_snapshot_persisted: true, rate_limit_cleared: false }
const path = (id: string | number = 42) => '/api/agent-admin/plus-usage/accounts/' + id + '/refresh'
let app: Awaited<ReturnType<typeof buildApp>>, sid: string, hash: string
const send = (id: string | number = 42) => app.inject({ method: 'POST', url: path(id), cookies: { sid } })

beforeAll(async () => {
  app = await buildApp()
  app.addHook('onRequest', async request => {
    if (request.headers['transfer-encoding'] === 'chunked') expect(request.headers['content-length']).toBeUndefined()
  })
  sid = createSession({ user: admin, accessToken: 'synthetic-session', expiresIn: 3600 })
  hash = getSession(sid)!.idHash
})
beforeEach(() => { vi.spyOn(upstream, 'currentUser').mockResolvedValue(admin) })
afterEach(() => { vi.restoreAllMocks(); vi.unstubAllGlobals() })
afterAll(async () => { await app.close() })

describe('manual subscription quota refresh', () => {
  it('sends JSON through the real frontend client and Fastify parser even with chunked framing', async () => {
    vi.spyOn(upstream, 'getAccount').mockResolvedValue(sample)
    const refresh = vi.spyOn(upstream, 'refreshAccountQuota').mockResolvedValue(success)
    const legacy = await app.inject({ method: 'POST', url: path(), cookies: { sid }, headers: { 'transfer-encoding': 'chunked' } })
    expect(legacy.statusCode).toBe(415)
    expect(refresh).not.toHaveBeenCalled()
    vi.stubGlobal('fetch', vi.fn(async (url: string, init: RequestInit) => {
      const headers = Object.fromEntries(new Headers(init.headers).entries())
      expect(headers['content-type']).toBe('application/json')
      expect(init.body).toBe('{}')
      expect(init.method).toBe('POST')
      expect(init.credentials).toBe('include')
      const response = await app.inject({ method: init.method as 'POST', url, cookies: { sid }, headers: { ...headers, 'transfer-encoding': 'chunked' }, payload: Readable.from([String(init.body)]) })
      return new Response(response.body, { status: response.statusCode, headers: { 'content-type': 'application/json' } })
    }))
    expect(await api.refreshPlusUsageAccount(42)).toEqual({ account_id: 42, ok: true, usage_snapshot_persisted: true, rate_limit_cleared: false })
    expect(refresh).toHaveBeenCalledExactlyOnceWith(hash, 42)
  })

  it('requires a currently active admin before looking up any target', async () => {
    const get = vi.spyOn(upstream, 'getAccount'), refresh = vi.spyOn(upstream, 'refreshAccountQuota')
    const anonymous = await app.inject({ method: 'POST', url: path() })
    expect(anonymous.statusCode).toBe(401)
    expect(anonymous.headers['cache-control']).toContain('no-store')
    for (const user of [{ ...admin, role: 'user' as const }, { ...admin, status: 'disabled' }]) {
      vi.mocked(upstream.currentUser).mockResolvedValueOnce(user)
      expect((await send()).statusCode).toBe(403)
    }
    expect(get).not.toHaveBeenCalled(); expect(refresh).not.toHaveBeenCalled()
  })

  it('accepts only canonical positive safe integer IDs and an empty body', async () => {
    const get = vi.spyOn(upstream, 'getAccount')
    for (const id of ['0', '-2', '042', '1.5', '1e2', '+42', '0x2a', '9007199254740992', '%2042']) {
      expect((await send(id)).statusCode, id).toBe(400)
    }
    for (const payload of ['null', '[]', '{"account_id":1}', '{"force":true}']) {
      const response = await app.inject({ method: 'POST', url: path(), cookies: { sid }, headers: { 'content-type': 'application/json' }, payload })
      expect(response.statusCode, payload).toBe(400)
    }
    expect(get).not.toHaveBeenCalled()
  })

  it.each([{ extra: { plan_type: 'free' } }, { parent_account_id: 2 }, { platform: 'other' }, { type: 'apikey' }, { id: 24 }])('rejects ineligible and mismatched account details: %j', async overrides => {
    vi.spyOn(upstream, 'getAccount').mockResolvedValue({ ...sample, ...overrides })
    const refresh = vi.spyOn(upstream, 'refreshAccountQuota')
    expect((await send()).statusCode).toBe(404)
    expect(refresh).not.toHaveBeenCalled()
  })

  it.each(['plus', 'team', 'business'])('uses the current session for the %s parent and returns only confirmed flags', async plan => {
    const get = vi.spyOn(upstream, 'getAccount').mockResolvedValue({ ...sample, extra: { plan_type: plan } })
    const outbound = vi.fn(async () => Response.json({ code: 0, data: { ...success, rate_limit_cleared: true, email: 'private@example.test' } }))
    vi.stubGlobal('fetch', outbound)
    const response = await app.inject({ method: 'POST', url: path(), cookies: { sid }, payload: {} })
    expect(get).toHaveBeenCalledExactlyOnceWith(hash, 42)
    expect(outbound).toHaveBeenCalledExactlyOnceWith('http://127.0.0.1:1/api/v1/admin/openai/accounts/42/quota/refresh', expect.objectContaining({ method: 'POST', headers: expect.objectContaining({ Authorization: 'Bearer synthetic-session' }), body: undefined }))
    expect(response.statusCode).toBe(200)
    expect(response.headers['cache-control']).toContain('no-store')
    expect(response.json()).toEqual({ account_id: 42, ok: true, usage_snapshot_persisted: true, rate_limit_cleared: true })
    const audit = db.prepare("SELECT admin_user_id, target_id, metadata_json FROM audit_logs WHERE action = 'plus.usage.quota_refresh' ORDER BY rowid DESC LIMIT 1").get()!
    expect(audit).toMatchObject({ admin_user_id: admin.id, target_id: '42' })
    expect(JSON.parse(String(audit.metadata_json))).toEqual(response.json())
  })

  it('locks before lookup, returns 409 to duplicates and releases the lock after failure', async () => {
    let entered!: () => void, release!: (account: Account) => void
    const started = new Promise<void>(resolve => { entered = resolve })
    const gate = new Promise<Account>(resolve => { release = resolve })
    const get = vi.spyOn(upstream, 'getAccount').mockImplementationOnce(() => { entered(); return gate }).mockResolvedValue(sample)
    const refresh = vi.spyOn(upstream, 'refreshAccountQuota').mockRejectedValueOnce(new UpstreamError('fixture', 409)).mockResolvedValue(success)
    const first = send().then(reply => reply)
    await started
    const duplicate = await send()
    expect(duplicate.statusCode).toBe(409); expect(duplicate.json().error.code).toBe('QUOTA_REFRESH_IN_PROGRESS')
    expect(get).toHaveBeenCalledTimes(1); expect(refresh).not.toHaveBeenCalled()
    release(sample)
    expect((await first).statusCode).toBe(409)
    expect(refresh).toHaveBeenCalledTimes(1)
    expect((await send()).json()).toEqual({ account_id: 42, ok: true, usage_snapshot_persisted: true, rate_limit_cleared: false })
  })

  it.each([
    { ...success, usage_snapshot_persisted: false }, { ...success, cache_persisted: false },
    { ...success, credits_cache_persisted: false }, { ...success, warning_code: 'concurrent_change' }
  ])('keeps partial results distinct from successful synchronization', async flags => {
    vi.spyOn(upstream, 'getAccount').mockResolvedValue(sample)
    vi.spyOn(upstream, 'refreshAccountQuota').mockResolvedValue(flags)
    const response = await send()
    expect(response.statusCode).toBe(200)
    expect(response.json()).toEqual({ account_id: 42, ok: false, usage_snapshot_persisted: flags.usage_snapshot_persisted, rate_limit_cleared: false })
  })

  it('does not confirm a legacy response, invent values after a failed query or retry a write', async () => {
    vi.spyOn(upstream, 'getAccount').mockResolvedValue(sample)
    const outbound = vi.fn().mockResolvedValueOnce(Response.json({ code: 0, data: { cache_persisted: true } }))
      .mockResolvedValueOnce(Response.json({ code: 401, message: 'Fixture error' }, { status: 401 }))
    vi.stubGlobal('fetch', outbound)
    const legacy = await send(), failed = await send()
    expect(legacy.statusCode).toBe(502)
    expect(legacy.json().error.code).toBe('QUOTA_REFRESH_UNCONFIRMED')
    expect(failed.statusCode).toBe(401)
    expect(Object.keys(failed.json())).toEqual(['error'])
    expect(outbound).toHaveBeenCalledTimes(2)
  })
})
