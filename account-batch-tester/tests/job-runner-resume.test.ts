import { afterAll, afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import fastify, { type FastifyInstance } from 'fastify'
import cookie from '@fastify/cookie'
import type { Account, JobStatus, UpstreamUser } from '../src/shared/types.js'
import { createJob, createSession, db, finishJob, getJob, getJobDetail, getSession, requestCancel } from '../src/server/database.js'
import { subscribeJob } from '../src/server/events.js'
import { abortJob, enqueueJob, isJobRunning } from '../src/server/job-runner.js'
import { registerApiRoutes } from '../src/server/routes.js'
import { upstream, UpstreamError, type TestPayload } from '../src/server/upstream.js'

// setup.ts supplies a unique SQLite path and blocks all unstubbed outbound HTTP.
vi.mock('../src/server/config.js', async importOriginal => {
  const actual = await importOriginal<typeof import('../src/server/config.js')>()
  return { ...actual, config: { ...actual.config, MAX_TEST_CONCURRENCY: 2 } }
})

function deferred<T>() {
  let resolve!: (value: T) => void
  let reject!: (reason: unknown) => void
  const promise = new Promise<T>((resolvePromise, rejectPromise) => { resolve = resolvePromise; reject = rejectPromise })
  return { promise, resolve, reject }
}

const admin: UpstreamUser = { id: 9611, username: 'resume-fixture', email: 'resume@example.invalid', role: 'admin', status: 'active' }
const accounts: Account[] = [1, 2].map(id => ({ id, name: 'fixture-' + id, platform: 'openai', type: 'oauth', status: 'active', schedulable: true }))
const success: TestPayload = { success: true, message: 'fixture success' }
let app: FastifyInstance
let sequence = 0
const jobs: string[] = []
const stops: Array<() => void> = []
const releases: Array<() => void> = []

function fixture() {
  const id = 'resume-fixture-' + ++sequence
  const sid = createSession({ user: admin, accessToken: 'SYNTHETIC_SESSION_' + sequence })
  const hash = getSession(sid)!.idHash
  createJob({ id, sessionHash: hash, createdBy: admin.id, concurrency: 2, accounts })
  jobs.push(id)
  return { id, sid, hash }
}

function burst(id: string) {
  for (let index = 0; index < 20; index++) enqueueJob(id)
}

beforeEach(async () => {
  vi.spyOn(upstream, 'currentUser').mockResolvedValue(admin)
  app = fastify()
  await app.register(cookie)
  await registerApiRoutes(app)
  await app.ready()
  vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout'] })
  vi.spyOn(Math, 'random').mockReturnValue(0)
})

afterEach(async () => {
  stops.splice(0).forEach(stop => stop())
  for (const id of jobs.splice(0)) { requestCancel(id, admin.id); abortJob(id) }
  releases.splice(0).forEach(release => release())
  await vi.runAllTimersAsync()
  await app.close()
  vi.useRealTimers()
  vi.restoreAllMocks()
})

afterAll(() => db.close())

async function resumeBeforeDrain(retry: 'result' | 'error' = 'result') {
  const { id, hash } = fixture()
  const replacementSid = createSession({ user: admin, accessToken: 'SYNTHETIC_REPLACEMENT_' + sequence })
  const replacementHash = getSession(replacementSid)!.idHash
  const authorization = deferred<TestPayload>()
  const completion = deferred<TestPayload>()
  releases.push(() => authorization.resolve(success), () => completion.resolve(success))
  const oldSignals = new Set<AbortSignal>()
  const newSignals = new Set<AbortSignal>()
  const calls: Array<{ hash: string; account: number }> = []
  const active = new Set<number>()
  const overlaps: number[] = []
  vi.spyOn(upstream, 'testAccount').mockImplementation(async (sessionHash, account, signal) => {
    calls.push({ hash: sessionHash, account })
    if (active.has(account)) overlaps.push(account)
    active.add(account)
    try {
      if (sessionHash === hash) {
        oldSignals.add(signal!)
        if (account === 1) return await authorization.promise
        if (retry === 'error') throw new UpstreamError('fixture retry', 503, 'RETRY', true)
        return { success: false, message: 'connection reset by peer' }
      }
      newSignals.add(signal!)
      return await completion.promise
    } finally { active.delete(account) }
  })
  const resumed = deferred<number>()
  let resumeStarted = false
  stops.push(subscribeJob(id, () => {
    if (getJob(id)?.status !== 'auth_required' || resumeStarted) return
    resumeStarted = true
    // The same immediate event drives SSE; request resume before the retry timer drains.
    void app.inject({ method: 'POST', url: '/api/test-jobs/' + id + '/resume', cookies: { sid: replacementSid } })
      .then(response => resumed.resolve(response.statusCode), resumed.reject)
  }))
  burst(id)
  await vi.advanceTimersByTimeAsync(0)
  expect(calls).toEqual([{ hash, account: 1 }, { hash, account: 2 }])
  expect(oldSignals.size).toBe(1)
  expect(vi.getTimerCount()).toBe(2) // One notification and B's 300 ms retry delay.
  authorization.reject(new UpstreamError('fixture session expired', 401, 'AUTH_REQUIRED'))
  expect(await resumed.promise).toBe(200)
  await vi.advanceTimersByTimeAsync(0)
  burst(id)
  await vi.advanceTimersByTimeAsync(0)
  expect(getJob(id)?.status).toBe('queued')
  expect(isJobRunning(id)).toBe(true)
  expect([...oldSignals][0]!.aborted).toBe(true)
  expect(calls).toHaveLength(2)
  expect(getJobDetail(id)!.items.map(item => item.status)).toEqual(['pending', 'running'])
  return { id, calls, newSignals, overlaps, completion, replacementHash }
}

describe('job resume ownership handoff', () => {
  it.each(['result', 'error'] as const)('resumes exactly once after a pending %s retry drains', async retry => {
    const state = await resumeBeforeDrain(retry)
    await vi.advanceTimersByTimeAsync(299)
    expect(state.calls).toHaveLength(2)
    expect(getJob(state.id)?.status).toBe('queued')
    await vi.advanceTimersByTimeAsync(1)
    expect(state.calls.slice(2)).toEqual([
      { hash: state.replacementHash, account: 1 }, { hash: state.replacementHash, account: 2 }
    ])
    expect(state.newSignals.size).toBe(1)
    expect([...state.newSignals][0]!.aborted).toBe(false)
    expect(state.overlaps).toEqual([])
    burst(state.id)
    await vi.advanceTimersByTimeAsync(0)
    expect(state.calls).toHaveLength(4)
    state.completion.resolve(success)
    await vi.advanceTimersByTimeAsync(0)
    expect(getJobDetail(state.id)).toMatchObject({ status: 'completed', success_count: 2 })
    expect(getJobDetail(state.id)!.items.map(item => item.attempts)).toEqual([2, 2])
    expect(isJobRunning(state.id)).toBe(false)
    const finished = getJobDetail(state.id)
    burst(state.id)
    await vi.advanceTimersByTimeAsync(1000)
    expect(getJobDetail(state.id)).toEqual(finished)
    expect(state.calls).toHaveLength(4)
  })

  it('discards a pending resume when cancelled before the old retry drains', async () => {
    const state = await resumeBeforeDrain()
    expect(requestCancel(state.id, admin.id)).toBe(true)
    abortJob(state.id)
    burst(state.id)
    await vi.advanceTimersByTimeAsync(300)
    expect(getJobDetail(state.id)).toMatchObject({ status: 'cancelled', cancelled_count: 2 })
    expect(isJobRunning(state.id)).toBe(false)
    burst(state.id)
    await vi.advanceTimersByTimeAsync(0)
    expect(state.calls).toHaveLength(2)
    expect(getJob(state.id)?.status).toBe('cancelled')
  })

  it.each(['completed', 'failed', 'partial_failed', 'cancelled', 'auth_required'] satisfies JobStatus[])(
    'drops the pending handoff if persisted status becomes %s before drain', async status => {
      const state = await resumeBeforeDrain()
      finishJob(state.id, status)
      const snapshot = getJob(state.id)
      burst(state.id)
      await vi.advanceTimersByTimeAsync(300)
      expect(getJob(state.id)).toEqual(snapshot)
      expect(isJobRunning(state.id)).toBe(false)
      expect(state.calls).toHaveLength(2)
      expect(state.newSignals.size).toBe(0)
    }
  )

  it('keeps the new controller reachable after the old run releases ownership', async () => {
    const state = await resumeBeforeDrain()
    await vi.advanceTimersByTimeAsync(300)
    expect(state.calls).toHaveLength(4)
    const signal = [...state.newSignals][0]!
    expect(signal.aborted).toBe(false)
    expect(requestCancel(state.id, admin.id)).toBe(true)
    abortJob(state.id)
    expect(signal.aborted).toBe(true)
    state.completion.reject(new UpstreamError('fixture cancelled', 499, 'CANCELLED'))
    burst(state.id)
    await vi.advanceTimersByTimeAsync(0)
    expect(getJobDetail(state.id)).toMatchObject({ status: 'cancelled', cancelled_count: 2 })
    expect(isJobRunning(state.id)).toBe(false)
    expect(state.calls).toHaveLength(4)
    expect(state.overlaps).toEqual([])
  })

  it.each(['completed', 'failed', 'partial_failed', 'cancelled', 'auth_required', 'cancelling'] satisfies JobStatus[])(
    'does not revive a %s job even when pending items remain', async status => {
      const { id } = fixture()
      finishJob(id, status)
      const snapshot = getJobDetail(id)
      const test = vi.spyOn(upstream, 'testAccount').mockResolvedValue(success)
      burst(id)
      await vi.advanceTimersByTimeAsync(0)
      burst(id)
      await vi.advanceTimersByTimeAsync(0)
      expect(getJobDetail(id)).toEqual(snapshot)
      expect(isJobRunning(id)).toBe(false)
      expect(test).not.toHaveBeenCalled()
    }
  )

  it('rechecks persisted status when a scheduled enqueue loses a race with cancellation', async () => {
    const { id } = fixture()
    const test = vi.spyOn(upstream, 'testAccount').mockResolvedValue(success)
    burst(id)
    expect(requestCancel(id, admin.id)).toBe(true)
    await vi.advanceTimersByTimeAsync(0)
    expect(getJobDetail(id)).toMatchObject({ status: 'cancelled', cancelled_count: 2 })
    expect(isJobRunning(id)).toBe(false)
    expect(test).not.toHaveBeenCalled()
  })
})
