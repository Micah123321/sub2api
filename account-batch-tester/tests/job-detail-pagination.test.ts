import { randomUUID } from 'node:crypto'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { buildApp } from '../src/server/app.js'
import { createJob, createSession, finishItem, getJobDetail, getSession, listPendingItems, markItemRunning } from '../src/server/database.js'
import { upstream } from '../src/server/upstream.js'
import type { Account, JobItemStatus, UpstreamUser } from '../src/shared/types.js'

const admin: UpstreamUser = { id: 9401, email: 'detail@example.com', username: 'detail', role: 'admin', status: 'active' }
let sid = '', id = ''
const statuses: JobItemStatus[] = ['success', 'account_invalid', 'rate_limit_active', 'business_failed', 'http_failed', 'timeout', 'interrupted', 'cancelled']
beforeEach(() => {
  sid = createSession({ user: admin, accessToken: 'DETAIL_FIXTURE' })
  id = randomUUID()
  const accounts: Account[] = Array.from({ length: 1123 }, (_, index) => ({ id: index + 1, name: 'detail-' + (index + 1), platform: 'openai', type: 'oauth', status: 'active', schedulable: true }))
  createJob({ id, sessionHash: getSession(sid)!.idHash, createdBy: admin.id, concurrency: 2, accounts })
  const items = listPendingItems(id)
  statuses.forEach((status, index) => finishItem(items[index]!.id, status, { success: status === 'success' }))
  markItemRunning(items[8]!.id)
  vi.spyOn(upstream, 'currentUser').mockResolvedValue(admin)
})
afterEach(() => vi.restoreAllMocks())
const counts = { success: 1, account_invalid: 1, rate_limit_active: 1, other_failed: 4, failed: 6, cancelled: 1, pending: 1115, done: 8 }

describe('job detail pagination', () => {
  it('returns a bounded page and global counts independent of that page', async () => {
    const app = await buildApp()
    try {
      const response = await app.inject({ url: '/api/test-jobs/' + id + '?page=2', cookies: { sid } })
      expect(response.statusCode).toBe(200)
      expect(response.json()).toMatchObject({ page: 2, page_size: 100, pages: 12, filtered_total: 1123, total: 1123, counts })
      expect(response.json().items).toHaveLength(100)
      expect(response.json().items[0].account_id).toBe(101)
      expect(response.json().items.at(-1).account_id).toBe(200)
    } finally { await app.close() }
  })

  it.each([['success', 1], ['account_invalid', 1], ['rate_limit_active', 1], ['other_failed', 4], ['failed', 4], ['cancelled', 1], ['done', 8]])('filters %s with global counts and server page clamping', async (filter, total) => {
    const app = await buildApp()
    try {
      const response = await app.inject({ url: '/api/test-jobs/' + id + '?filter=' + filter + '&page=999&page_size=5000', cookies: { sid } })
      expect(response.statusCode).toBe(200)
      expect(response.json()).toMatchObject({ page: 1, pages: 1, page_size: 500, filtered_total: total, counts })
      expect(response.json().items).toHaveLength(total)
    } finally { await app.close() }
  })

  it('includes running items in pending and clamps the last page', async () => {
    const app = await buildApp()
    try {
      const response = await app.inject({ url: '/api/test-jobs/' + id + '?filter=pending&page=999&page_size=500', cookies: { sid } })
      expect(response.json()).toMatchObject({ page: 3, pages: 3, filtered_total: 1115, counts })
      expect(response.json().items).toHaveLength(115)
      const first = getJobDetail(id, admin.id, { filter: 'pending', page_size: 100 })!
      expect(first.items[0]!.status).toBe('running')
    } finally { await app.close() }
  })

  it('keeps the unpaginated response and CSV complete', async () => {
    const app = await buildApp()
    try {
      const response = await app.inject({ url: '/api/test-jobs/' + id, cookies: { sid } })
      expect(response.json().items).toHaveLength(1123)
      expect(response.json().page).toBeUndefined()
      expect(response.json().counts).toEqual(counts)
      const csv = await app.inject({ url: '/api/test-jobs/' + id + '/export.csv?page=2&page_size=100', cookies: { sid } })
      expect(csv.statusCode).toBe(200)
      expect(csv.body.split(String.fromCharCode(13, 10))).toHaveLength(1124)
      expect(csv.body).toContain('detail-1123')
    } finally { await app.close() }
  })

  it('normalizes malformed pagination and rejects an unknown filter', async () => {
    const app = await buildApp()
    try {
      const response = await app.inject({ url: '/api/test-jobs/' + id + '?page=-2&page_size=Infinity', cookies: { sid } })
      expect(response.json()).toMatchObject({ page: 1, page_size: 100 })
      const invalid = await app.inject({ url: '/api/test-jobs/' + id + '?filter=unknown', cookies: { sid } })
      expect(invalid.statusCode).toBe(400)
    } finally { await app.close() }
  })

  it('enforces job ownership on paginated queries', async () => {
    const other = { ...admin, id: 9402 }
    const otherSid = createSession({ user: other, accessToken: 'OTHER_DETAIL_FIXTURE' })
    vi.mocked(upstream.currentUser).mockResolvedValue(other)
    const app = await buildApp()
    try {
      const response = await app.inject({ url: '/api/test-jobs/' + id + '?page=1', cookies: { sid: otherSid } })
      expect(response.statusCode).toBe(404)
    } finally { await app.close() }
  })
})
