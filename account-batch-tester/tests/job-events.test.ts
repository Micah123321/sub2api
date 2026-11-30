import { afterEach, describe, expect, it, vi } from 'vitest'
import { publishJob, subscribeJob } from '../src/server/events.js'
import { CancellablePermitQueue } from '../src/server/job-runner.js'
import { EventEmitter } from 'node:events'
import type { FastifyInstance } from 'fastify'
import { createJob, createSession, getSession } from '../src/server/database.js'
import { registerApiRoutes } from '../src/server/routes.js'

afterEach(() => vi.useRealTimers())
describe('coalesced job events', () => {
  it('merges bursts per job across subscribers within 250 milliseconds', () => {
    vi.useFakeTimers()
    const first = vi.fn(), second = vi.fn(), other = vi.fn()
    const stop = [subscribeJob('burst', first), subscribeJob('burst', second), subscribeJob('other', other)]
    try {
      for (let index = 0; index < 1000; index++) publishJob('burst')
      publishJob('other')
      vi.advanceTimersByTime(249)
      expect(first).not.toHaveBeenCalled()
      vi.advanceTimersByTime(1)
      expect(first).toHaveBeenCalledTimes(1)
      expect(second).toHaveBeenCalledTimes(1)
      expect(other).toHaveBeenCalledTimes(1)
      expect(vi.getTimerCount()).toBe(0)
    } finally { stop.forEach(unsubscribe => unsubscribe()) }
  })

  it('flushes terminal or auth-required events immediately and clears the pending timer', () => {
    vi.useFakeTimers()
    const listener = vi.fn(), stop = subscribeJob('immediate', listener)
    try {
      publishJob('immediate')
      publishJob('immediate', true)
      expect(listener).toHaveBeenCalledTimes(1)
      expect(vi.getTimerCount()).toBe(0)
      vi.advanceTimersByTime(1000)
      expect(listener).toHaveBeenCalledTimes(1)
    } finally { stop() }
  })

  it('cleans up the final subscriber timer without disturbing other subscribers', () => {
    vi.useFakeTimers()
    const first = vi.fn(), second = vi.fn()
    const stopFirst = subscribeJob('cleanup', first), stopSecond = subscribeJob('cleanup', second)
    publishJob('cleanup')
    stopFirst()
    vi.advanceTimersByTime(250)
    expect(first).not.toHaveBeenCalled()
    expect(second).toHaveBeenCalledTimes(1)
    publishJob('cleanup')
    stopSecond()
    expect(vi.getTimerCount()).toBe(0)
    publishJob('cleanup')
    expect(vi.getTimerCount()).toBe(0)
  })
})

describe('cancellable permit queue', () => {
  it('hands off FIFO without polling and removes cancelled waiters', async () => {
    vi.useFakeTimers()
    const queue = new CancellablePermitQueue(1)
    const first = await queue.acquire(new AbortController().signal)
    const cancelled = new AbortController(), order: string[] = []
    const pending = queue.acquire(cancelled.signal)
    const second = queue.acquire(new AbortController().signal).then(release => { order.push('second'); return release })
    const third = queue.acquire(new AbortController().signal).then(release => { order.push('third'); return release })
    cancelled.abort()
    expect(await pending).toBeNull()
    expect(vi.getTimerCount()).toBe(0)
    first!()
    const releaseSecond = await second
    expect(order).toEqual(['second'])
    first!()
    expect(order).toEqual(['second'])
    releaseSecond!()
    const releaseThird = await third
    expect(order).toEqual(['second', 'third'])
    releaseThird!()
    expect(queue.idle).toBe(true)
  })

  it('does not reserve capacity for a pre-aborted caller', async () => {
    const queue = new CancellablePermitQueue(1), controller = new AbortController()
    controller.abort()
    expect(await queue.acquire(controller.signal)).toBeNull()
    expect(queue.idle).toBe(true)
  })
})

describe('SSE connection lifecycle', () => {
  it('cleans heartbeat and pending notifications on response close', async () => {
    vi.useFakeTimers()
    let handler!: (request: unknown, reply: unknown) => Promise<unknown>
    const app = {
      get: (url: string, _options: unknown, callback: typeof handler) => { if (url === '/api/test-jobs/:id/events') handler = callback },
      post: () => {}, addHook: () => {}
    }
    await registerApiRoutes(app as unknown as FastifyInstance)
    const user = { id: 9501, username: 'events', email: 'events@example.com', role: 'admin' as const, status: 'active' }
    const sid = createSession({ user, accessToken: 'EVENTS_FIXTURE' }), id = 'events-disconnect-fixture'
    createJob({ id, sessionHash: getSession(sid)!.idHash, createdBy: user.id, concurrency: 1, accounts: [] })
    const incoming = new EventEmitter(), outgoing = Object.assign(new EventEmitter(), { writeHead: vi.fn(), write: vi.fn() })
    await handler({ params: { id }, cookies: { sid }, raw: incoming }, { hijack: vi.fn(), raw: outgoing })
    expect(outgoing.write).toHaveBeenCalledTimes(1)
    publishJob(id)
    expect(vi.getTimerCount()).toBe(2)
    incoming.emit('close')
    expect(vi.getTimerCount()).toBe(2)
    outgoing.emit('close')
    expect(vi.getTimerCount()).toBe(0)
    publishJob(id)
    vi.advanceTimersByTime(15000)
    expect(outgoing.write).toHaveBeenCalledTimes(1)
  })
})
