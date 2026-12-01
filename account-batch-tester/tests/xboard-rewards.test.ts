import { afterAll, afterEach, beforeAll, beforeEach, describe, expect, it, vi } from 'vitest'
import type { FastifyInstance } from 'fastify'
import { buildApp } from '../src/server/app.js'
import { config } from '../src/server/config.js'
import { db } from '../src/server/database.js'

const ref = '11111111-1111-4111-8111-111111111111:22222222-2222-4222-8222-222222222222'
const token = 'test-integration-token-32-characters-minimum'
const key = 'test-dedicated-admin-key'
const fixture = { external_ref: ref, id: 9, code: 'TEST-REWARD-NOT-REDEEMABLE', type: 'balance', value: 12.34, status: 'unused', expires_at: null, used_at: null }
const saved = { token: config.XBOARD_REWARDS_TOKEN, key: config.XBOARD_REWARDS_ADMIN_API_KEY, timeout: config.UPSTREAM_TIMEOUT_MS }
const headers = { authorization: 'Bearer ' + token }
const payload = { external_ref: ref, amount_usd: '12.34' }
let app: FastifyInstance
let upstreamFetch: ReturnType<typeof vi.fn>
beforeAll(async () => { app = await buildApp() })
beforeEach(() => {
  config.XBOARD_REWARDS_TOKEN = token
  config.XBOARD_REWARDS_ADMIN_API_KEY = key
  upstreamFetch = vi.fn(async () => Response.json({ code: 0, data: fixture }))
  vi.stubGlobal('fetch', upstreamFetch)
})
afterEach(() => { vi.unstubAllGlobals(); vi.restoreAllMocks() })
afterAll(async () => {
  await app.close(); db.close()
  config.XBOARD_REWARDS_TOKEN = saved.token; config.XBOARD_REWARDS_ADMIN_API_KEY = saved.key; config.UPSTREAM_TIMEOUT_MS = saved.timeout
})

describe('Xboard server-only rewards bridge', () => {
  it.each(['token', 'key'])('returns 503 when %s is absent without consulting sessions', async field => {
    if (field === 'token') config.XBOARD_REWARDS_TOKEN = ''
    else config.XBOARD_REWARDS_ADMIN_API_KEY = ''
    for (const method of ['POST', 'GET'] as const) {
      const response = await app.inject({ method, url: '/api/integrations/xboard/rewards' + (method === 'GET' ? '/' + ref : ''), headers, ...(method === 'POST' ? { payload } : {}) })
      expect(response.statusCode).toBe(503)
    }
    expect(upstreamFetch).not.toHaveBeenCalled()
  })
  it.each(['', 'Bearer wrong', 'Basic ' + token, 'Bearer ' + token + 'extra', 'Bearer ' + token + ' '])('rejects invalid credentials: %s', async authorization => {
    const response = await app.inject({ method: 'POST', url: '/api/integrations/xboard/rewards', headers: { authorization }, payload })
    expect(response.statusCode).toBe(401); expect(response.headers['www-authenticate']).toBe('Bearer')
    expect(upstreamFetch).not.toHaveBeenCalled()
  })
  it('authenticates before parsing an invalid external body', async () => {
    const response = await app.inject({ method: 'POST', url: '/api/integrations/xboard/rewards', headers: { 'content-type': 'application/json' }, payload: '{' })
    expect(response.statusCode).toBe(401)
  })
  it.each(['0', '-1', '0.00', '00.01', '1e2', 'NaN', 'Infinity', '1.001', '1.', '.1', ' 1', '1 ', '1,2', '1a2', '1\n', '1\r\n', '1000000.01', '999999999999999999', 1, null])('rejects invalid amount %s', async amount => {
    const response = await app.inject({ method: 'POST', url: '/api/integrations/xboard/rewards', headers, payload: { ...payload, amount_usd: amount } })
    expect(response.statusCode).toBe(400); expect(upstreamFetch).not.toHaveBeenCalled()
  })
  it.each(['0.01', '1', '1.0', '1.00', '1000000.00'])('accepts exact bounded decimal %s', async amount => {
    upstreamFetch.mockImplementation(async () => Response.json({ code: 0, data: { ...fixture, value: Number(amount) } }))
    const response = await app.inject({ method: 'POST', url: '/api/integrations/xboard/rewards', headers, payload: { ...payload, amount_usd: amount } })
    expect(response.statusCode).toBe(200)
  })
  it.each(['', '../x', 'a/b', 'a b', 'ref\n', 'x'.repeat(201)])('rejects malformed external ref %s', async external_ref => {
    const response = await app.inject({ method: 'POST', url: '/api/integrations/xboard/rewards', headers, payload: { ...payload, external_ref } })
    expect(response.statusCode).toBe(400); expect(upstreamFetch).not.toHaveBeenCalled()
  })
  it('forwards only the dedicated key and a stable idempotency key, including concurrent retries', async () => {
    const results = await Promise.all(Array.from({ length: 8 }, () => app.inject({ method: 'POST', url: '/api/integrations/xboard/rewards', headers: { ...headers, cookie: 'session=browser-cookie', 'idempotency-key': 'untrusted-random-key' }, payload })))
    for (const response of results) { expect(response.statusCode).toBe(200); expect(response.json()).toEqual({ code: 0, data: fixture }); expect(response.headers['cache-control']).toBe('no-store') }
    for (const [url, options] of upstreamFetch.mock.calls) {
      expect(url).toBe(config.upstreamApiBase + '/admin/redeem-codes/external-rewards')
      expect(options.headers).toEqual({ 'Content-Type': 'application/json', Accept: 'application/json', 'x-api-key': key, 'Idempotency-Key': ref })
      expect(JSON.parse(options.body)).toEqual(payload); expect(options.redirect).toBe('error')
    }
  })
  it.each(['unused', 'used', 'expired'])('queries current redemption status %s', async status => {
    const data = { ...fixture, status, used_at: status === 'used' ? '2026-10-25T10:00:00Z' : null, expires_at: status === 'expired' ? '2020-01-01T00:00:00Z' : null }
    upstreamFetch.mockImplementation(async () => Response.json({ code: 0, data: { ...data, extra_private_field: 'omit' } }))
    const response = await app.inject({ method: 'GET', url: '/api/integrations/xboard/rewards/' + ref, headers })
    expect(response.statusCode).toBe(200); expect(response.json()).toEqual({ code: 0, data })
    expect(upstreamFetch.mock.calls[0]?.[1].method).toBe('GET')
    expect(upstreamFetch.mock.calls[0]?.[0]).toContain(encodeURIComponent(ref))
  })
  it.each([409, 429, 503])('preserves upstream HTTP %s without exposing error text', async status => {
    upstreamFetch.mockImplementation(async () => Response.json({ message: token + fixture.code + key }, { status }))
    const response = await app.inject({ method: 'POST', url: '/api/integrations/xboard/rewards', headers, payload })
    expect(response.statusCode).toBe(status); expect(response.body).not.toContain(token); expect(response.body).not.toContain(fixture.code); expect(response.body).not.toContain(key)
  })
  it('only treats the Go lookup record-not-found contract as absence', async () => {
    upstreamFetch.mockImplementation(async () => Response.json({ code: 404, reason: 'REDEEM_CODE_NOT_FOUND', message: token + fixture.code }, { status: 404 }))
    const response = await app.inject({ method: 'GET', url: '/api/integrations/xboard/rewards/' + ref, headers })
    expect(response.statusCode).toBe(404)
    expect(response.json().error.code).toBe('EXTERNAL_REWARD_NOT_FOUND')
    expect(response.body).not.toContain(token); expect(response.body).not.toContain(fixture.code)
    expect(upstreamFetch.mock.calls[0]?.[1].method).toBe('GET')
  })
  it.each([
    { code: 404, message: '404 page not found' },
    { error: { code: 'NOT_FOUND', message: 'route missing' } },
    { code: 404, reason: 'OTHER_NOT_FOUND' },
    { code: 0, reason: 'REDEEM_CODE_NOT_FOUND' },
    { code: '404', reason: 'REDEEM_CODE_NOT_FOUND' },
    null
  ])('does not turn ambiguous 404 into permission to issue: %j', async body => {
    upstreamFetch.mockImplementation(async () => Response.json(body, { status: 404 }))
    const response = await app.inject({ method: 'GET', url: '/api/integrations/xboard/rewards/' + ref, headers })
    expect(response.statusCode).toBe(502)
    expect(response.json().error.code).toBe('XBOARD_REWARDS_UPSTREAM_ERROR')
    expect(upstreamFetch).toHaveBeenCalledTimes(1)
  })
  it.each(['', '<html>not found</html>', '{', JSON.stringify({ code: 404, reason: 'REDEEM_CODE_NOT_FOUND', padding: 'x'.repeat(4096) })])('rejects invalid or oversized missing-record response', async body => {
    upstreamFetch.mockImplementation(async () => new Response(body, { status: 404, headers: { 'content-type': 'application/json' } }))
    const response = await app.inject({ method: 'GET', url: '/api/integrations/xboard/rewards/' + ref, headers })
    expect(response.statusCode).toBe(502)
  })
  it.each(['POST', 'expire'])('does not classify a %s 404 as a missing lookup record', async action => {
    upstreamFetch.mockImplementation(async () => Response.json({ code: 404, reason: 'REDEEM_CODE_NOT_FOUND' }, { status: 404 }))
    const response = await app.inject({ method: 'POST', url: '/api/integrations/xboard/rewards' + (action === 'expire' ? '/' + ref + '/expire' : ''), headers, ...(action === 'POST' ? { payload } : {}) })
    expect(response.statusCode).toBe(502)
  })
  it('distinguishes a missing local integration route from a missing reward', async () => {
    const response = await app.inject({ method: 'GET', url: '/api/integrations/xboard/missing/' + ref, headers })
    expect(response.statusCode).toBe(404); expect(response.json().error?.code).not.toBe('EXTERNAL_REWARD_NOT_FOUND')
    expect(upstreamFetch).not.toHaveBeenCalled()
  })
  it('bounds request size and rejects unexpected fields', async () => {
    const oversized = await app.inject({ method: 'POST', url: '/api/integrations/xboard/rewards', headers, payload: { ...payload, padding: 'x'.repeat(5000) } })
    expect(oversized.statusCode).toBe(413)
    const extra = await app.inject({ method: 'POST', url: '/api/integrations/xboard/rewards', headers, payload: { ...payload, user_id: 9 } })
    expect(extra.statusCode).toBe(400); expect(upstreamFetch).not.toHaveBeenCalled()
  })
  it('expires repeatedly using only the dedicated credentials and stable ref', async () => {
    const data = { ...fixture, status: 'expired' }
    upstreamFetch.mockImplementation(async () => Response.json({ code: 0, data }))
    const results = await Promise.all(Array.from({ length: 8 }, () => app.inject({ method: 'POST', url: '/api/integrations/xboard/rewards/' + encodeURIComponent(ref) + '/expire', headers: { ...headers, cookie: 'session=browser-cookie', 'idempotency-key': 'ignored' } })))
    for (const response of results) {
      expect(response.statusCode).toBe(200); expect(response.json()).toEqual({ code: 0, data }); expect(response.headers['cache-control']).toBe('no-store')
    }
    expect(upstreamFetch).toHaveBeenCalledTimes(8)
    for (const [url, options] of upstreamFetch.mock.calls) {
      expect(url).toBe(config.upstreamApiBase + '/admin/redeem-codes/external-rewards/' + encodeURIComponent(ref) + '/expire')
      expect(options.method).toBe('POST'); expect(options.body).toBeUndefined()
      expect(options.headers).toEqual({ 'Content-Type': 'application/json', Accept: 'application/json', 'x-api-key': key, 'Idempotency-Key': ref })
      expect(options.redirect).toBe('error')
    }
  })
  it.each([404, 409])('preserves expiration failure HTTP %s', async status => {
    upstreamFetch.mockImplementation(async () => Response.json({ message: token + fixture.code + key }, { status }))
    const response = await app.inject({ method: 'POST', url: '/api/integrations/xboard/rewards/' + ref + '/expire', headers })
    expect(response.statusCode).toBe(status === 404 ? 502 : status)
    expect(response.body).not.toContain(token); expect(response.body).not.toContain(fixture.code); expect(response.body).not.toContain(key)
  })
  it.each(['', 'Bearer wrong', 'Basic ' + token])('requires dedicated expiration credentials: %s', async authorization => {
    const response = await app.inject({ method: 'POST', url: '/api/integrations/xboard/rewards/' + ref + '/expire', headers: { authorization, cookie: 'session=browser-cookie', 'content-type': 'application/json' }, payload: '{' })
    expect(response.statusCode).toBe(401); expect(response.headers['www-authenticate']).toBe('Bearer'); expect(upstreamFetch).not.toHaveBeenCalled()
  })
  it.each(['token', 'key'])('disables expiration when %s is absent', async field => {
    if (field === 'token') config.XBOARD_REWARDS_TOKEN = ''
    else config.XBOARD_REWARDS_ADMIN_API_KEY = ''
    const response = await app.inject({ method: 'POST', url: '/api/integrations/xboard/rewards/' + ref + '/expire', headers })
    expect(response.statusCode).toBe(503); expect(upstreamFetch).not.toHaveBeenCalled()
  })
  it.each(['{}', 'null', '[]', '1', ' ', '{', '{"amount_usd":"1"}', '{"external_ref":"other"}'])('rejects expiration body %s', async body => {
    const response = await app.inject({ method: 'POST', url: '/api/integrations/xboard/rewards/' + ref + '/expire', headers: { ...headers, 'content-type': 'application/json' }, payload: body })
    expect(response.statusCode).toBe(400); expect(upstreamFetch).not.toHaveBeenCalled()
  })
  it.each(['amount_usd=1', 'value=1', 'external_ref=other'])('rejects expiration parameters %s', async query => {
    const response = await app.inject({ method: 'POST', url: '/api/integrations/xboard/rewards/' + ref + '/expire?' + query, headers })
    expect(response.statusCode).toBe(400); expect(upstreamFetch).not.toHaveBeenCalled()
  })
  it.each(['a b', '../x', 'x'.repeat(201)])('rejects invalid expiration ref %s', async invalidRef => {
    const response = await app.inject({ method: 'POST', url: '/api/integrations/xboard/rewards/' + encodeURIComponent(invalidRef) + '/expire', headers })
    expect(response.statusCode).toBe(invalidRef.length > 200 ? 414 : 400); expect(upstreamFetch).not.toHaveBeenCalled()
  })
  it.each(['GET', 'POST'] as const)('supports a 200-character permanent ref for %s', async method => {
    const longRef = 'x'.repeat(200)
    const data = { ...fixture, external_ref: longRef, status: 'expired' }
    upstreamFetch.mockImplementation(async () => Response.json({ code: 0, data }))
    const response = await app.inject({ method, url: '/api/integrations/xboard/rewards/' + longRef + (method === 'POST' ? '/expire' : ''), headers })
    expect(response.statusCode).toBe(200); expect(response.json()).toEqual({ code: 0, data })
  })
  it.each(['unused', 'used'])('rejects non-expired upstream success %s', async status => {
    upstreamFetch.mockImplementation(async () => Response.json({ code: 0, data: { ...fixture, status } }))
    const response = await app.inject({ method: 'POST', url: '/api/integrations/xboard/rewards/' + ref + '/expire', headers })
    expect(response.statusCode).toBe(502)
  })
  it('sanitizes network failures and malformed successful responses', async () => {
    upstreamFetch.mockRejectedValueOnce(new Error(token + fixture.code + key))
    let response = await app.inject({ method: 'POST', url: '/api/integrations/xboard/rewards', headers, payload })
    expect(response.statusCode).toBe(502); expect(response.body).not.toContain(token); expect(response.body).not.toContain(fixture.code)
    upstreamFetch.mockImplementationOnce(async () => Response.json({ code: 0, data: { ...fixture, external_ref: 'other' } }))
    response = await app.inject({ method: 'POST', url: '/api/integrations/xboard/rewards', headers, payload })
    expect(response.statusCode).toBe(502); expect(response.body).not.toContain(fixture.code)
  })
})
