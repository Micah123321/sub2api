import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { buildApp } from '../src/server/app.js'
import { createJob, createSession, db, getSession } from '../src/server/database.js'
import { upstream } from '../src/server/upstream.js'
import type { FastifyInstance } from 'fastify'
import type { UpstreamUser } from '../src/shared/types.js'

let nextUser = 9600
let user: UpstreamUser, sid: string, app: FastifyInstance
const ids: string[] = []
beforeEach(async () => {
  user = { id: ++nextUser, email: 'history@example.com', username: 'history', role: 'admin', status: 'active' }
  sid = createSession({ user, accessToken: 'HISTORY_FIXTURE' })
  ids.length = 0
  for (let i = 0; i < 51; i++) {
    const id = 'history-' + user.id + '-' + String(i).padStart(3, '0')
    ids.push(id)
    createJob({ id, sessionHash: getSession(sid)!.idHash, createdBy: user.id, concurrency: 1, accounts: [] })
    db.prepare('UPDATE test_jobs SET created_at = ? WHERE id = ?').run('2026-12-01T00:00:00.000Z', id)
  }
  createJob({ id: 'foreign-' + user.id, sessionHash: getSession(sid)!.idHash, createdBy: user.id + 10000, concurrency: 1, accounts: [] })
  vi.spyOn(upstream, 'currentUser').mockResolvedValue(user)
  app = await buildApp()
})
afterEach(async () => { await app.close(); vi.restoreAllMocks() })
const query = (suffix = '') => app.inject({ url: '/api/test-jobs' + suffix, cookies: { sid } })

describe('job history pagination', () => {
  it('keeps the legacy bounded array without query parameters', async () => {
    const response = await query()
    expect(response.statusCode).toBe(200)
    expect(response.json()).toHaveLength(50)
    expect(response.json()[0].id).toBe(ids[50])
  })
  it('reaches item 51 with stable ordering and no foreign-user rows', async () => {
    const first = (await query('?page=1&page_size=50')).json()
    const last = (await query('?page=2&page_size=50')).json()
    expect(first).toMatchObject({ total: 51, page: 1, page_size: 50, pages: 2 })
    expect(last).toMatchObject({ total: 51, page: 2, page_size: 50, pages: 2 })
    expect([...first.items, ...last.items].map((row: { id: string }) => row.id)).toEqual([...ids].reverse())
    expect(last.items).toHaveLength(1)
    expect(JSON.stringify(first)).not.toContain('HISTORY_FIXTURE')
    expect(first.items[0]).not.toHaveProperty('sessionHash')
  })
  it.each(['?page=-1&page_size=Infinity', '?page=1.5&page_size=0', '?page=NaN&page_size=-5'])('bounds malformed pagination %s', async suffix => {
    const response = await query(suffix)
    expect(response.statusCode).toBe(200)
    expect(response.json()).toMatchObject({ page: 1, page_size: 50, pages: 2, total: 51 })
  })
  it('caps page size and clamps a page beyond the end', async () => {
    const response = await query('?page=999&page_size=99999')
    expect(response.json()).toMatchObject({ page: 1, page_size: 500, pages: 1, total: 51 })
    expect(response.json().items).toHaveLength(51)
  })
  it('falls back after the last page disappears and handles an empty history', async () => {
    db.prepare('DELETE FROM test_jobs WHERE id = ?').run(ids[0]!)
    expect((await query('?page=2')).json()).toMatchObject({ page: 1, pages: 1, total: 50 })
    db.prepare('DELETE FROM test_jobs WHERE created_by = ?').run(user.id)
    expect((await query('?page=2')).json()).toMatchObject({ page: 1, pages: 1, total: 0, items: [] })
  })
  it('requires an authenticated administrator', async () => {
    expect((await app.inject({ url: '/api/test-jobs?page=1' })).statusCode).toBe(401)
    vi.mocked(upstream.currentUser).mockResolvedValue({ ...user, role: 'user' })
    expect((await query('?page=1')).statusCode).toBe(403)
  })
})
