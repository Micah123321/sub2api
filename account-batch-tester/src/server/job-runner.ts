import { config } from './config.js'
import { getJob, getJobSessionHash, getSessionByHash, isCancelRequested, listPendingItems, markItemRunning, markJobRunning, finishItem, finishJob, cancelPendingItems, resetItemPending, setJobAuthRequired } from './database.js'
import { publishJob } from './events.js'
import { upstream, UpstreamError } from './upstream.js'
import type { JobItemStatus } from '../shared/types.js'

export class CancellablePermitQueue {
  private active = 0
  private readonly waiting: Array<() => void> = []
  constructor(private readonly limit: number) {}
  get idle(): boolean { return this.active === 0 && this.waiting.length === 0 }
  acquire(signal: AbortSignal): Promise<(() => void) | null> {
    if (signal.aborted) return Promise.resolve(null)
    return new Promise(resolve => {
      const cancel = () => {
        const index = this.waiting.indexOf(grant)
        if (index >= 0) this.waiting.splice(index, 1)
        signal.removeEventListener('abort', cancel)
        resolve(null)
      }
      const grant = () => {
        signal.removeEventListener('abort', cancel)
        this.active += 1
        let released = false
        resolve(() => {
          if (released) return
          released = true
          this.active -= 1
          this.waiting.shift()?.()
        })
      }
      if (this.active < this.limit) grant()
      else { this.waiting.push(grant); signal.addEventListener('abort', cancel, { once: true }) }
    })
  }
}

const running = new Set<string>()
const pendingEnqueues = new Set<string>()
const controllers = new Map<string, AbortController>()
const accountLocks = new Map<number, CancellablePermitQueue>()
const permits = new CancellablePermitQueue(config.MAX_TEST_CONCURRENCY)
const delay = (ms: number) => new Promise((resolve) => setTimeout(resolve, ms))
const retryableTestFailurePatterns = [
  'i/o timeout', 'socks connect', 'proxyconnect tcp', 'dial tcp', 'connection timed out',
  'connection reset by peer', 'connection refused', 'network is unreachable', 'no such host',
  'tls handshake timeout', 'context deadline exceeded', 'unexpected eof', 'temporary failure'
]
export function isRetryableTestFailure(message: string): boolean {
  const normalized = message.toLowerCase()
  return retryableTestFailurePatterns.some((pattern) => normalized.includes(pattern))
}

export function classifyTestFailure(message: string): JobItemStatus {
  const normalized = message.toLowerCase()
  if (normalized.includes('api returned 401') || normalized.includes('token_invalidated') || normalized.includes('authentication token has been invalidated')) return 'account_invalid'
  if (normalized.includes('api returned 429') || normalized.includes('usage_limit_reached') || normalized.includes('rate limit has been reached')) return 'rate_limit_active'
  return 'business_failed'
}
async function acquireAccount(accountId: number, signal: AbortSignal): Promise<(() => void) | null> {
  const lock = accountLocks.get(accountId) ?? new CancellablePermitQueue(1)
  accountLocks.set(accountId, lock)
  const release = await lock.acquire(signal)
  const cleanup = () => { if (lock.idle && accountLocks.get(accountId) === lock) accountLocks.delete(accountId) }
  if (!release) { cleanup(); return null }
  return () => { release(); cleanup() }
}

async function testOne(jobId: string, sessionHash: string, item: ReturnType<typeof listPendingItems>[number], signal: AbortSignal): Promise<'ok' | 'auth_required'> {
  const maxAttempts = 2
  for (let attempt = 1; attempt <= maxAttempts; attempt += 1) {
    if (isCancelRequested(jobId) || signal.aborted) { resetItemPending(item.id); return 'ok' }
    markItemRunning(item.id)
    publishJob(jobId)
    const started = Date.now()
    try {
      const result = await upstream.testAccount(sessionHash, item.account_id, signal)
      if (!result.success && isRetryableTestFailure(result.message) && attempt < maxAttempts) {
        if (isCancelRequested(jobId) || signal.aborted) { resetItemPending(item.id); return 'ok' }
        await delay(300 + Math.floor(Math.random() * 500))
        if (isCancelRequested(jobId) || signal.aborted) { resetItemPending(item.id); return 'ok' }
        continue
      }
      const status = result.success ? 'success' : classifyTestFailure(result.message)
      finishItem(item.id, status, {
        success: result.success, latencyMs: result.latency_ms ?? Date.now() - started, message: result.message
      })
      publishJob(jobId)
      return 'ok'
    } catch (error) {
      const upstreamError = error instanceof UpstreamError ? error : new UpstreamError('未知测试错误', 500)
      const classified = upstreamError.status === 429 ? 'rate_limit_active' : classifyTestFailure(upstreamError.message)
      if (classified !== 'business_failed') {
        finishItem(item.id, classified, { success: false, latencyMs: Date.now() - started, message: upstreamError.message, errorType: upstreamError.code })
        publishJob(jobId)
        return 'ok'
      }
      if (upstreamError.code === 'CANCELLED' || isCancelRequested(jobId) || signal.aborted) {
        resetItemPending(item.id)
        publishJob(jobId)
        return 'ok'
      }
      if (upstreamError.code === 'AUTH_REQUIRED' || upstreamError.status === 401) {
        resetItemPending(item.id)
        setJobAuthRequired(jobId)
        publishJob(jobId, true)
        return 'auth_required'
      }
      if (upstreamError.retryable && attempt < maxAttempts) {
        if (isCancelRequested(jobId) || signal.aborted) { resetItemPending(item.id); return 'ok' }
        await delay(300 + Math.floor(Math.random() * 500))
        if (isCancelRequested(jobId) || signal.aborted) { resetItemPending(item.id); return 'ok' }
        continue
      }
      finishItem(item.id, upstreamError.code === 'TIMEOUT' ? 'timeout' : 'http_failed', {
        success: false, latencyMs: Date.now() - started, message: upstreamError.message, errorType: upstreamError.code
      })
      publishJob(jobId)
      return 'ok'
    }
  }
  return 'ok'
}

async function run(jobId: string): Promise<void> {
  if (running.has(jobId)) return
  pendingEnqueues.delete(jobId)
  running.add(jobId)
  const controller = new AbortController()
  controllers.set(jobId, controller)
  try {
    const job = getJob(jobId)
    if (!job) return
    if (job.status === 'cancelling' && isCancelRequested(jobId)) {
      cancelPendingItems(jobId)
      finishJob(jobId, 'cancelled')
      publishJob(jobId, true)
      return
    }
    const sessionHash = getJobSessionHash(jobId)
    if (job.status !== 'queued' || isCancelRequested(jobId) || !sessionHash) return
    if (!getSessionByHash(sessionHash)) {
      setJobAuthRequired(jobId)
      publishJob(jobId, true)
      return
    }
    markJobRunning(jobId)
    publishJob(jobId)
    const items = listPendingItems(jobId)
    let cursor = 0
    let authRequired = false
    const worker = async () => {
      while (!authRequired && !controller.signal.aborted) {
        if (isCancelRequested(jobId)) return
        const item = items[cursor++]
        if (!item) return
        const releaseAccount = await acquireAccount(item.account_id, controller.signal)
        if (!releaseAccount) return
        let releasePermit: (() => void) | null = null
        try {
          releasePermit = await permits.acquire(controller.signal)
          if (!releasePermit || authRequired || controller.signal.aborted || isCancelRequested(jobId)) return
          const outcome = await testOne(jobId, sessionHash, item, controller.signal)
          if (outcome === 'auth_required') {
            authRequired = true
            controller.abort(new DOMException('Authorization required', 'AbortError'))
          }
        } finally {
          releasePermit?.()
          releaseAccount()
        }
      }
    }
    await Promise.all(Array.from({ length: Math.min(job.concurrency, Math.max(items.length, 1)) }, () => worker()))
    if (authRequired && !isCancelRequested(jobId)) { publishJob(jobId, true); return }
    if (isCancelRequested(jobId)) {
      cancelPendingItems(jobId)
      finishJob(jobId, 'cancelled')
    } else {
      finishJob(jobId)
    }
    publishJob(jobId, true)
  } finally {
    running.delete(jobId)
    if (controllers.get(jobId) === controller) controllers.delete(jobId)
    // Resume may enqueue while aborted workers still hold permits or await retry delays.
    // Hand off only after they drain, and only if the persisted job still wants to run.
    if (pendingEnqueues.delete(jobId) && getJob(jobId)?.status === 'queued' && !isCancelRequested(jobId)) enqueueJob(jobId)
  }
}

export function abortJob(jobId: string): void { controllers.get(jobId)?.abort(new DOMException('Cancelled', 'AbortError')) }
export function enqueueJob(jobId: string): void {
  if (pendingEnqueues.has(jobId)) return
  pendingEnqueues.add(jobId)
  if (!running.has(jobId)) queueMicrotask(() => void run(jobId))
}
export function isJobRunning(jobId: string): boolean { return running.has(jobId) }
