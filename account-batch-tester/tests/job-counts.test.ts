import { randomUUID } from 'node:crypto'
import { DatabaseSync } from 'node:sqlite'
import { describe, expect, it } from 'vitest'
import type { Account, UpstreamUser } from '../src/shared/types.js'
import { getLatestPlusUsageSnapshotTime, insertPlusUsageSnapshots, listPlusUsageSnapshotsSince, migrateUsageSnapshotPlans, prunePlusUsageSnapshots, cancelPendingItems, createJob, createSession, db, finishItem, getJob, getJobCounts, getJobDetail, getSession, listPendingItems, markItemRunning, markJobRunning, migrateJobCounts, recoverInterruptedJobs, resetFailedItems, resumeJobWithSession, setJobAuthRequired } from '../src/server/database.js'

const admin: UpstreamUser = { id: 9301, email: 'counts@example.com', username: 'counts', role: 'admin', status: 'active' }
function fixture(size = 4) {
  const token = createSession({ user: admin, accessToken: 'COUNTS_FIXTURE' })
  const sessionHash = getSession(token)!.idHash, id = randomUUID()
  const accounts: Account[] = Array.from({ length: size }, (_, index) => ({ id: index + 1, name: 'count-' + index, platform: 'openai', type: 'oauth', status: 'active', schedulable: true }))
  createJob({ id, sessionHash, createdBy: admin.id, concurrency: 2, accounts })
  return { id, sessionHash, items: listPendingItems(id) }
}

describe('incremental job counts', () => {
  it('accounts for old and new buckets without double counting a repeated completion', () => {
    const { id, items } = fixture()
    markItemRunning(items[0]!.id)
    expect(getJobCounts(id).pending).toBe(4)
    finishItem(items[0]!.id, 'success', { success: true })
    finishItem(items[0]!.id, 'success', { success: true })
    finishItem(items[1]!.id, 'account_invalid', { success: false })
    finishItem(items[2]!.id, 'rate_limit_active', { success: false })
    expect(getJobCounts(id)).toEqual({ success: 1, account_invalid: 1, rate_limit_active: 1, other_failed: 0, failed: 2, cancelled: 0, pending: 1, done: 3 })
    finishItem(items[1]!.id, 'http_failed', { success: false })
    finishItem(items[2]!.id, 'success', { success: true })
    expect(getJobCounts(id)).toEqual({ success: 2, account_invalid: 0, rate_limit_active: 0, other_failed: 1, failed: 1, cancelled: 0, pending: 1, done: 3 })
  })

  it('rolls back the item write when its parent counter update fails', () => {
    const { id, items } = fixture(1)
    db.exec("CREATE TEMP TRIGGER fail_job_counter BEFORE UPDATE OF success_count ON test_jobs BEGIN SELECT RAISE(ABORT, 'COUNTER_FIXTURE'); END")
    try {
      expect(() => finishItem(items[0]!.id, 'success', { success: true })).toThrow('COUNTER_FIXTURE')
      expect(getJobDetail(id)!.items[0]!.status).toBe('pending')
      expect(getJobCounts(id).success).toBe(0)
    } finally { db.exec('DROP TRIGGER fail_job_counter') }
  })

  it('preserves existing successes and cancellations on retry and session resume', () => {
    const { id, sessionHash, items } = fixture()
    finishItem(items[0]!.id, 'success', { success: true })
    finishItem(items[1]!.id, 'timeout', { success: false })
    finishItem(items[2]!.id, 'cancelled', { success: null })
    expect(resetFailedItems(id, 99999)).toBe(0)
    expect(resetFailedItems(id, admin.id)).toBe(1)
    expect(getJobCounts(id)).toMatchObject({ success: 1, cancelled: 1, failed: 0, pending: 2, done: 2 })
    expect(getJob(id)!.success_count).toBe(1)
    setJobAuthRequired(id)
    expect(resumeJobWithSession(id, sessionHash, admin.id)).toBe(true)
    expect(getJobCounts(id)).toMatchObject({ success: 1, cancelled: 1, failed: 0, pending: 2 })
    cancelPendingItems(id)
    expect(getJobCounts(id)).toMatchObject({ success: 1, cancelled: 3, pending: 0, done: 4 })
  })

  it('calibrates interrupted running items when recovering a job', () => {
    const { id, items } = fixture(3)
    finishItem(items[0]!.id, 'success', { success: true })
    markJobRunning(id)
    markItemRunning(items[1]!.id)
    recoverInterruptedJobs()
    expect(getJobCounts(id)).toMatchObject({ success: 1, other_failed: 1, failed: 1, pending: 1, done: 2 })
  })

  it('migrates an old database once and backfills historical buckets', () => {
    const legacy = new DatabaseSync(':memory:')
    try {
      legacy.exec("CREATE TABLE test_jobs (id TEXT PRIMARY KEY, success_count INTEGER DEFAULT 0, failed_count INTEGER DEFAULT 0, cancelled_count INTEGER DEFAULT 0); CREATE TABLE test_job_items (job_id TEXT, status TEXT); INSERT INTO test_jobs (id) VALUES ('legacy'); INSERT INTO test_job_items VALUES ('legacy','success'),('legacy','account_invalid'),('legacy','rate_limit_active'),('legacy','interrupted'),('legacy','cancelled')")
      migrateJobCounts(legacy)
      migrateJobCounts(legacy)
      expect(legacy.prepare('SELECT * FROM test_jobs').get()).toMatchObject({ success_count: 1, failed_count: 3, cancelled_count: 1, account_invalid_count: 1, rate_limit_active_count: 1, other_failed_count: 1 })
    } finally { legacy.close() }
  })
})

describe('production snapshot table compatibility', () => {
  it('keeps Plus in the legacy table and Team/Business independently readable and prunable', () => {
    const plans = ['plus', 'team', 'business'] as const
    const recent = new Date().toISOString()
    const old = new Date(Date.now() - 40 * 86400000).toISOString()
    const rows = plans.map((plan, index) => ({ plan, accountId: 99000 + index, accountName: 'snapshot-' + plan, status: 'active', used5h: 20, used7d: 40, reset5hAt: null, reset7dAt: null }))
    insertPlusUsageSnapshots(old, rows)
    insertPlusUsageSnapshots(recent, rows)
    expect(db.prepare('SELECT DISTINCT usage_plan FROM plus_usage_snapshots').all()).toEqual([{ usage_plan: 'plus' }])
    expect(db.prepare('SELECT DISTINCT usage_plan FROM subscription_usage_snapshots ORDER BY usage_plan').all()).toEqual([{ usage_plan: 'business' }, { usage_plan: 'team' }])
    expect(listPlusUsageSnapshotsSince(old)).toHaveLength(2)
    for (const plan of plans) {
      expect(listPlusUsageSnapshotsSince(old, [plan]).map(row => row.usage_plan)).toEqual([plan, plan])
      expect(getLatestPlusUsageSnapshotTime(plan)).toBe(recent)
    }
    prunePlusUsageSnapshots(30)
    expect(listPlusUsageSnapshotsSince(old, [...plans])).toHaveLength(3)
    expect(listPlusUsageSnapshotsSince(old, [])).toEqual([])
  })

  it('preserves legacy Plus rows while creating the separate subscription table idempotently', () => {
    const legacy = new DatabaseSync(':memory:')
    try {
      legacy.exec("CREATE TABLE plus_usage_snapshots (id INTEGER PRIMARY KEY, taken_at TEXT); INSERT INTO plus_usage_snapshots VALUES (1, '2026-01-01T00:00:00Z')")
      migrateUsageSnapshotPlans(legacy)
      migrateUsageSnapshotPlans(legacy)
      expect(legacy.prepare('SELECT * FROM plus_usage_snapshots').all()).toEqual([{ id: 1, taken_at: '2026-01-01T00:00:00Z', usage_plan: 'plus' }])
      expect(legacy.prepare('SELECT * FROM subscription_usage_snapshots').all()).toEqual([])
    } finally { legacy.close() }
  })
})
