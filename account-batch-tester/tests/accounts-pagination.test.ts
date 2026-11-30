import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { buildApp } from '../src/server/app.js'
import { createSession } from '../src/server/database.js'
import { upstream } from '../src/server/upstream.js'
import type { Account, UpstreamUser } from '../src/shared/types.js'
import { AccountListCache, accountListCache } from '../src/server/account-list-cache.js'

const admin: UpstreamUser = { id: 9201, email: 'pagination@example.com', username: 'pagination', role: 'admin', status: 'active' }
const accounts: Account[] = Array.from({ length: 1250 }, (_, index) => ({
  id: index + 1, name: 'account-' + (index + 1), platform: 'openai', type: 'oauth', status: 'active', schedulable: true,
  proxy_id: index < 1105 ? null : 8, credentials: { plan_type: index < 1105 ? 'free' : 'plus' }
}))
let sid = ''
beforeEach(() => {
  sid = createSession({ user: admin, accessToken: 'PAGINATION_FIXTURE', expiresIn: 3600 })
  vi.spyOn(upstream, 'currentUser').mockResolvedValue(admin)
})
afterEach(() => { vi.restoreAllMocks(); accountListCache.invalidate() })
function listing() {
  return vi.spyOn(upstream, 'listAccounts').mockImplementation(async (_hash, query) => {
    const page = Number(query.get('page')), size = Number(query.get('page_size'))
    return { items: accounts.slice((page - 1) * size, page * size), total: accounts.length, page, page_size: size, pages: Math.ceil(accounts.length / size) }
  })
}

describe('account list large pages', () => {
  it.each([200, 300, 500])('forwards %i-row pages with the correct second-page offset', async size => {
    const read = listing(), app = await buildApp()
    try {
      const response = await app.inject({ url: '/api/accounts?page=2&page_size=' + size + '&platform=openai', cookies: { sid } })
      expect(response.statusCode).toBe(200)
      const result = response.json()
      expect(result).toMatchObject({ page: 2, page_size: size, total: 1250, pages: Math.ceil(1250 / size) })
      expect(result.items.map((account: Account) => account.id)).toEqual(accounts.slice(size, size * 2).map(account => account.id))
      expect(read.mock.calls[0]![1].get('page_size')).toBe(String(size))
      expect(read.mock.calls[0]![1].get('lite')).toBe('true')
    } finally { await app.close() }
  })

  it.each([200, 300, 500])('paginates %i matching rows after local proxy and subscription filters', async size => {
    listing()
    const app = await buildApp()
    try {
      const response = await app.inject({ url: '/api/accounts?page=2&page_size=' + size + '&proxy=none&codex_plan=free', cookies: { sid } })
      expect(response.statusCode).toBe(200)
      const result = response.json()
      expect(result).toMatchObject({ page: 2, page_size: size, total: 1105, pages: Math.ceil(1105 / size) })
      expect(result.items.map((account: Account) => account.id)).toEqual(accounts.slice(size, size * 2).map(account => account.id))
    } finally { await app.close() }
  })

  it('builds one snapshot for concurrent requests and reuses it across pages', async () => {
    const read = listing(), app = await buildApp()
    try {
      const responses = await Promise.all([1, 2].map(page => app.inject({ url: '/api/accounts?proxy=none&codex_plan=free&page=' + page + '&page_size=500', cookies: { sid } })))
      expect(responses.every(response => response.statusCode === 200)).toBe(true)
      expect(read).toHaveBeenCalledTimes(13)
      await app.inject({ url: '/api/accounts?proxy=none&codex_plan=free&page=3&page_size=500', cookies: { sid } })
      expect(read).toHaveBeenCalledTimes(13)
    } finally { await app.close() }
  })

  it('isolates snapshot reads by session and sort parameters', async () => {
    const read = listing(), app = await buildApp()
    const otherSid = createSession({ user: admin, accessToken: 'SECOND_PAGINATION_FIXTURE' })
    try {
      for (const [token, sort] of [[sid, 'name'], [otherSid, 'name'], [sid, 'id']]) {
        const response = await app.inject({ url: '/api/accounts?proxy=none&sort_by=' + sort + '&sort_order=asc', cookies: { sid: token! } })
        expect(response.statusCode).toBe(200)
      }
      expect(read).toHaveBeenCalledTimes(39)
      expect(read.mock.calls[0]![1].get('sort_by')).toBe('name')
      expect(read.mock.calls[26]![1].get('sort_by')).toBe('id')
    } finally { await app.close() }
  })

  it('checks current permissions even when a snapshot is cached', async () => {
    const read = listing(), app = await buildApp()
    try {
      expect((await app.inject({ url: '/api/accounts?proxy=none', cookies: { sid } })).statusCode).toBe(200)
      vi.mocked(upstream.currentUser).mockResolvedValue({ ...admin, role: 'user' })
      expect((await app.inject({ url: '/api/accounts?proxy=none&page=2', cookies: { sid } })).statusCode).toBe(403)
      expect(read).toHaveBeenCalledTimes(13)
    } finally { await app.close() }
  })

  it('invalidates listing snapshots after random proxy binding', async () => {
    const read = listing(), app = await buildApp()
    vi.spyOn(upstream, 'listActiveProxies').mockResolvedValue([{ id: 8, name: 'proxy-fixture', status: 'active' }])
    vi.spyOn(upstream, 'updateAccountProxy').mockResolvedValue(accounts[0]!)
    try {
      await app.inject({ url: '/api/accounts?proxy=none', cookies: { sid } })
      const response = await app.inject({ method: 'POST', url: '/api/accounts/random-proxy-bind', cookies: { sid }, payload: { accounts: [accounts[0]!] } })
      expect(response.statusCode).toBe(200)
      await app.inject({ url: '/api/accounts?proxy=none', cookies: { sid } })
      expect(read).toHaveBeenCalledTimes(26)
    } finally { await app.close() }
  })

  it('rebuilds after ten seconds and invalidates after a bulk mutation', async () => {
    const read = listing(), app = await buildApp()
    const initial = Date.now(), clock = vi.spyOn(Date, 'now').mockReturnValue(initial)
    vi.spyOn(upstream, 'bulkUpdateAccounts').mockResolvedValue({ success: 1, failed: 0, success_ids: [1], failed_ids: [], results: [] })
    try {
      const url = '/api/accounts?proxy=none'
      await app.inject({ url, cookies: { sid } })
      clock.mockReturnValue(initial + 9999)
      await app.inject({ url, cookies: { sid } })
      expect(read).toHaveBeenCalledTimes(13)
      clock.mockReturnValue(initial + 10001)
      await app.inject({ url, cookies: { sid } })
      expect(read).toHaveBeenCalledTimes(26)
      const mutation = await app.inject({ method: 'POST', url: '/api/accounts/bulk-update', cookies: { sid }, payload: { account_ids: [1], updates: { schedulable: false } } })
      expect(mutation.statusCode).toBe(200)
      await app.inject({ url, cookies: { sid } })
      expect(read).toHaveBeenCalledTimes(39)
    } finally { await app.close() }
  })

  it('forces a fresh select_all read instead of using the listing snapshot', async () => {
    let source = accounts.slice(0, 3)
    const read = vi.spyOn(upstream, 'listAccounts').mockImplementation(async (_hash, query) => ({ items: source, total: source.length, pages: 1, page: Number(query.get('page')), page_size: 100 }))
    const update = vi.spyOn(upstream, 'bulkUpdateAccounts').mockResolvedValue({ success: 1, failed: 0, success_ids: [2], failed_ids: [], results: [] })
    const app = await buildApp()
    try {
      await app.inject({ url: '/api/accounts?proxy=none', cookies: { sid } })
      source = [accounts[1]!]
      const response = await app.inject({ method: 'POST', url: '/api/accounts/bulk-update', cookies: { sid }, payload: { select_all: true, filters: { proxy: 'none' }, updates: { schedulable: false } } })
      expect(response.statusCode).toBe(200)
      expect(read).toHaveBeenCalledTimes(2)
      expect(update.mock.calls[0]![1].account_ids).toEqual([2])
    } finally { await app.close() }
  })

  it('returns only the remaining matches on the last large page', async () => {
    listing()
    const app = await buildApp()
    try {
      const response = await app.inject({ url: '/api/accounts?page=3&page_size=500&codex_plan=free', cookies: { sid } })
      expect(response.json()).toMatchObject({ page: 3, page_size: 500, total: 1105, pages: 3 })
      expect(response.json().items.map((account: Account) => account.id)).toEqual(accounts.slice(1000, 1105).map(account => account.id))
    } finally { await app.close() }
  })

  it.each(['5000', 'Infinity', '2.5'])('normalizes invalid or oversized page size %s', async input => {
    const read = listing(), app = await buildApp()
    try {
      const response = await app.inject({ url: '/api/accounts?page=-1&page_size=' + input, cookies: { sid } })
      expect(response.statusCode).toBe(200)
      const expectedSize = input === '5000' ? 500 : 20
      expect(response.json()).toMatchObject({ page: 1, page_size: expectedSize })
      expect(read.mock.calls[0]![1].get('page')).toBe('1')
    } finally { await app.close() }
  })
})

function deferred<T>() {
  let resolve!: (value: T) => void
  const promise = new Promise<T>(done => { resolve = done })
  return { promise, resolve }
}

describe('snapshot cache race and bounds', () => {
  it('does not let a pre-mutation request refill the invalidated route cache', async () => {
    const started = deferred<void>(), oldRead = deferred<Account[]>()
    let calls = 0
    const read = vi.spyOn(upstream, 'listAccounts').mockImplementation(async () => {
      calls += 1
      if (calls === 1) started.resolve()
      const items = calls === 1 ? await oldRead.promise : [accounts[1]!]
      return { items, total: items.length, pages: 1, page: 1, page_size: 100 }
    })
    vi.spyOn(upstream, 'bulkUpdateAccounts').mockResolvedValue({ success: 1, failed: 0, results: [] })
    const app = await buildApp()
    const pending = app.inject({ url: '/api/accounts?proxy=none', cookies: { sid } }).then(response => response)
    try {
      await started.promise
      expect((await app.inject({ method: 'POST', url: '/api/accounts/bulk-update', cookies: { sid }, payload: { account_ids: [1], updates: { schedulable: false } } })).statusCode).toBe(200)
      const afterMutation = await app.inject({ url: '/api/accounts?proxy=none', cookies: { sid } })
      expect(afterMutation.json().items.map((account: Account) => account.id)).toEqual([2])
      oldRead.resolve([accounts[0]!])
      expect((await pending).statusCode).toBe(200)
      const latest = await app.inject({ url: '/api/accounts?proxy=none', cookies: { sid } })
      expect(latest.json().items.map((account: Account) => account.id)).toEqual([2])
      expect(read).toHaveBeenCalledTimes(2)
    } finally { oldRead.resolve([]); await pending; await app.close() }
  })

  it('bypasses both cached and in-flight snapshots for a forced fresh selection', async () => {
    const cache = new AccountListCache(), gate = deferred<Account[]>(), params = new URLSearchParams('proxy=none')
    const old = cache.get('session', params, () => gate.promise)
    const build = vi.fn().mockResolvedValue([accounts[1]!])
    expect(await cache.get('session', params, build, true)).toEqual([accounts[1]!])
    gate.resolve([accounts[0]!])
    await old
    expect(build).toHaveBeenCalledTimes(1)
  })

  it('bounds cached accounts and removes rejected builds so they can be retried', async () => {
    const cache = new AccountListCache(10000, 2, 1), params = new URLSearchParams('proxy=none')
    const build = vi.fn().mockResolvedValue([accounts[0]!])
    await cache.get('one', params, build)
    await cache.get('two', params, build)
    await cache.get('one', params, build)
    expect(build).toHaveBeenCalledTimes(3)
    const failed = vi.fn().mockRejectedValueOnce(new Error('SNAPSHOT_FIXTURE')).mockResolvedValue([])
    await expect(cache.get('retry', params, failed)).rejects.toThrow('SNAPSHOT_FIXTURE')
    await expect(cache.get('retry', params, failed)).resolves.toEqual([])
    expect(failed).toHaveBeenCalledTimes(2)
  })

  it('keeps concurrent snapshot builders bounded and permits a retry after completion', async () => {
    const cache = new AccountListCache(10000, 1), gate = deferred<Account[]>(), params = new URLSearchParams()
    const first = cache.get('one', params, () => gate.promise)
    await expect(cache.get('two', params, async () => [])).rejects.toThrow('Too many')
    gate.resolve([])
    await first
    await expect(cache.get('two', params, async () => [])).resolves.toEqual([])
  })
})
