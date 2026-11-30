import { EventEmitter } from 'node:events'

const emitter = new EventEmitter()
emitter.setMaxListeners(200)
const timers = new Map<string, ReturnType<typeof setTimeout>>()

function clearPending(jobId: string): void {
  const timer = timers.get(jobId)
  if (timer) clearTimeout(timer)
  timers.delete(jobId)
}
export function publishJob(jobId: string, immediate = false): void {
  if (immediate) {
    clearPending(jobId)
    emitter.emit(jobId)
    return
  }
  if (!emitter.listenerCount(jobId) || timers.has(jobId)) return
  const timer = setTimeout(() => {
    timers.delete(jobId)
    emitter.emit(jobId)
  }, 250)
  timer.unref()
  timers.set(jobId, timer)
}
export function subscribeJob(jobId: string, listener: () => void): () => void {
  emitter.on(jobId, listener)
  return () => {
    emitter.off(jobId, listener)
    if (!emitter.listenerCount(jobId)) clearPending(jobId)
  }
}
