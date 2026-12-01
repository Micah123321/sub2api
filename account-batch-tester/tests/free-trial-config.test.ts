import { afterEach, describe, expect, it, vi } from 'vitest'

afterEach(() => { vi.unstubAllEnvs(); vi.resetModules() })
describe('free trial concurrency environment', () => {
  it('defaults to 10 workers and a shared ceiling of 50', async () => {
    vi.stubEnv('FREE_TRIAL_CONCURRENCY', undefined); vi.stubEnv('FREE_TRIAL_MAX_CONCURRENCY', undefined)
    vi.resetModules()
    const { config } = await import('../src/server/config.js')
    expect(config.FREE_TRIAL_CONCURRENCY).toBe(10)
    expect(config.FREE_TRIAL_MAX_CONCURRENCY).toBe(50)
  })
  it.each([1, 50])('accepts the boundary %s for both settings', async value => {
    vi.stubEnv('FREE_TRIAL_CONCURRENCY', String(value)); vi.stubEnv('FREE_TRIAL_MAX_CONCURRENCY', String(value))
    vi.resetModules()
    const { config } = await import('../src/server/config.js')
    expect(config.FREE_TRIAL_CONCURRENCY).toBe(value); expect(config.FREE_TRIAL_MAX_CONCURRENCY).toBe(value)
  })
  it.each([
    ['FREE_TRIAL_CONCURRENCY', '0'], ['FREE_TRIAL_CONCURRENCY', '51'], ['FREE_TRIAL_CONCURRENCY', '1.5'],
    ['FREE_TRIAL_MAX_CONCURRENCY', '0'], ['FREE_TRIAL_MAX_CONCURRENCY', '51'], ['FREE_TRIAL_MAX_CONCURRENCY', '1.5'],
  ])('rejects invalid %s=%s', async (key, value) => {
    vi.stubEnv(key, value); vi.resetModules()
    await expect(import('../src/server/config.js')).rejects.toThrow()
  })
})
