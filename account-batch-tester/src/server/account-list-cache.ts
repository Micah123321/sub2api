import type { Account } from '../shared/types.js'

interface Snapshot {
  promise: Promise<Account[]>
  expiresAt: number
  size: number
}

export class AccountListCache {
  private readonly snapshots = new Map<string, Snapshot>()
  private activeBuilds = 0
  constructor(private readonly ttlMs = 10_000, private readonly maxEntries = 32, private readonly maxAccounts = 100_000) {}

  invalidate(): void { this.snapshots.clear() }

  async get(sessionHash: string, params: URLSearchParams, build: () => Promise<Account[]>, fresh = false): Promise<Account[]> {
    const normalized = new URLSearchParams(params)
    normalized.delete('page')
    normalized.delete('page_size')
    normalized.sort()
    const key = JSON.stringify([sessionHash, normalized.toString()])
    const now = Date.now()
    for (const [existingKey, snapshot] of this.snapshots) {
      if (snapshot.expiresAt <= now) this.snapshots.delete(existingKey)
    }
    const existing = fresh ? undefined : this.snapshots.get(key)
    if (existing) {
      this.snapshots.delete(key)
      this.snapshots.set(key, existing)
      return existing.promise
    }
    if (this.activeBuilds >= this.maxEntries) throw new Error('Too many account snapshots are being built')
    this.activeBuilds += 1
    const snapshot: Snapshot = { promise: Promise.resolve([]), expiresAt: Infinity, size: 0 }
    // Identity checks prevent an invalidated or evicted in-flight read from filling the cache.
    snapshot.promise = Promise.resolve().then(build).then(accounts => {
      if (!fresh && this.snapshots.get(key) === snapshot) {
        snapshot.size = accounts.length
        snapshot.expiresAt = Date.now() + this.ttlMs
        let total = Array.from(this.snapshots.values()).reduce((sum, value) => sum + value.size, 0)
        while (this.snapshots.size > this.maxEntries || total > this.maxAccounts) {
          const oldestKey = this.snapshots.keys().next().value
          if (oldestKey === undefined) break
          total -= this.snapshots.get(oldestKey)!.size
          this.snapshots.delete(oldestKey)
        }
      }
      return accounts
    }).catch(error => {
      if (this.snapshots.get(key) === snapshot) this.snapshots.delete(key)
      throw error
    }).finally(() => { this.activeBuilds -= 1 })
    if (!fresh) {
      this.snapshots.set(key, snapshot)
      while (this.snapshots.size > this.maxEntries) this.snapshots.delete(this.snapshots.keys().next().value!)
    }
    return snapshot.promise
  }
}

export const accountListCache = new AccountListCache()
