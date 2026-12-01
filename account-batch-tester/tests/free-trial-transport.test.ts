import { EventEmitter } from 'node:events'
import { spawn } from 'node:child_process'
import type { ChildProcessWithoutNullStreams } from 'node:child_process'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { trialTransport } from '../src/server/free-trial-check.js'
import { config } from '../src/server/config.js'
import { createSession, getSession } from '../src/server/database.js'
import { cancelTrialScan, getTrialScan, startTrialScan, stopTrialScans, waitForTrialScan } from '../src/server/free-trial-scans.js'
import { upstream } from '../src/server/upstream.js'

vi.mock('node:child_process', () => ({ spawn: vi.fn() }))
const originalMax = config.FREE_TRIAL_MAX_CONCURRENCY
function fakeChild() {
  const child = Object.assign(new EventEmitter(), {
    stdin: Object.assign(new EventEmitter(), { end: vi.fn() }),
    stdout: new EventEmitter(),
    kill: vi.fn(() => true),
  })
  vi.mocked(spawn).mockReturnValue(child as unknown as ChildProcessWithoutNullStreams)
  return child
}
afterEach(async () => {
  await stopTrialScans(); config.FREE_TRIAL_MAX_CONCURRENCY = originalMax
  vi.restoreAllMocks(); vi.mocked(spawn).mockReset(); vi.useRealTimers()
})

describe('trial Python child shutdown', () => {
  it.each(['cancel', 'timeout', 'error', 'oversize'] as const)('keeps %s pending until close and ignores late successful output', async cause => {
    vi.useFakeTimers()
    const child = fakeChild(), controller = new AbortController()
    let settled = false
    const request = trialTransport({ token: 'FIXTURE', account_id: 'one' }, controller.signal).then(value => { settled = true; return value })
    if (cause === 'cancel') controller.abort()
    else if (cause === 'timeout') await vi.advanceTimersByTimeAsync(45_000)
    else if (cause === 'error') child.emit('error', new Error('fixture spawn error'))
    else child.stdout.emit('data', 'x'.repeat(1_048_577))
    await Promise.resolve()
    expect(settled).toBe(false)
    if (cause !== 'error') expect(child.kill).toHaveBeenCalledWith('SIGKILL')
    child.stdout.emit('data', JSON.stringify({ http_status: 200, data: {} }))
    child.emit('close', 0)
    const errors = { cancel: 'CANCELLED', timeout: 'TIMEOUT', error: 'TRANSPORT_UNAVAILABLE', oversize: 'INVALID_RESPONSE' }
    expect(await request).toEqual({ error: errors[cause] })
    expect(vi.getTimerCount()).toBe(0)
  })

  it('does not spawn for a signal cancelled before transport starts', async () => {
    const controller = new AbortController(); controller.abort()
    expect(await trialTransport({ token: 'FIXTURE', account_id: '' }, controller.signal)).toEqual({ error: 'CANCELLED' })
    expect(spawn).not.toHaveBeenCalled()
  })

  it.each(['cancel', 'timeout'] as const)('holds the global account permit through delayed child close after %s', async cause => {
    vi.useFakeTimers(); config.FREE_TRIAL_MAX_CONCURRENCY = 1
    const child = fakeChild()
    const makeSession = (id: number) => getSession(createSession({ user: { id, email: 'trial-fixture@example.com', username: 'trial', role: 'admin', status: 'active' }, accessToken: 'FIXTURE', expiresIn: 3600 }))!.idHash
    const account = vi.spyOn(upstream, 'getAccount').mockImplementation(async (_hash, id) => ({ id, name: 'one', platform: 'openai', type: 'oauth', status: 'active', schedulable: true, credentials: { plan_type: 'free' } }))
    vi.spyOn(upstream, 'exportAccountData').mockResolvedValue({ accounts: [{ name: 'one', platform: 'openai', type: 'oauth', credentials: { access_token: 'FIXTURE' } }] })
    const first = startTrialScan(makeSession(7001), 7001, [1], 1)
    const second = startTrialScan(makeSession(7002), 7002, [2], 1)
    await vi.advanceTimersByTimeAsync(0)
    expect(spawn).toHaveBeenCalledTimes(1)
    if (cause === 'cancel') cancelTrialScan(first.id, 7001)
    else await vi.advanceTimersByTimeAsync(45_000)
    let drained = false
    const done = waitForTrialScan(first.id).then(() => { drained = true })
    await vi.advanceTimersByTimeAsync(0)
    expect(drained).toBe(false); expect(account).toHaveBeenCalledTimes(1)
    expect(spawn).toHaveBeenCalledTimes(1)
    child.emit('close', null)
    await done; await vi.advanceTimersByTimeAsync(0)
    expect(spawn).toHaveBeenCalledTimes(2)
    child.stdout.emit('data', '{}'); child.emit('close', 0)
    await waitForTrialScan(second.id)
    expect(getTrialScan(first.id, 7001).status).toBe(cause === 'cancel' ? 'cancelled' : 'completed')
    expect(getTrialScan(second.id, 7002).status).toBe('completed')
    account.mockRestore()
  })
})
