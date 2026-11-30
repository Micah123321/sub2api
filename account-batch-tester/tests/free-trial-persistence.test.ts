import { DatabaseSync } from 'node:sqlite'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import type { TrialScan, TrialScanItem } from '../src/shared/free-trial.js'
import type { Account, UpstreamUser } from '../src/shared/types.js'
import { config } from '../src/server/config.js'
import * as crypto from '../src/server/crypto.js'
import { createSession, db, getSession } from '../src/server/database.js'
import { freeTrialClient } from '../src/server/free-trial-check.js'
import { cancelTrialScan, exportTrialTokens, getTrialScan, latestTrialScan, recoverTrialScans, startTrialScan, stopTrialScans, waitForTrialScan } from '../src/server/free-trial-scans.js'
import { upstream } from '../src/server/upstream.js'

const owner = 8101
const admin: UpstreamUser = { id: owner, email: 'persistence@example.com', username: 'fixture', role: 'admin', status: 'active' }
const fixtureExpiry = Math.floor(Date.now() / 1000) + 3600
const token = (id: number, expired = false) => 'header.' + Buffer.from(JSON.stringify({ exp: expired ? 1 : fixtureExpiry })).toString('base64url') + '.FIXTURE_' + id
const item = (id: number, status: TrialScanItem['status']): TrialScanItem => ({ account_id: id, account_name: 'fixture-' + id, status, message: 'fixture', checked_at: new Date().toISOString(), campaign_id: null, offer_title: null })
const response = (id: string) => ({ http_status: 200, data: { accounts: { [id]: { account: { account_id: id, plan_type: 'free' }, entitlement: { subscription_plan: 'chatgptfreeplan', has_active_subscription: false }, eligible_promo_campaigns: { plus: { id: 'fixture', metadata: { discount: { percentage: 100 } } } } } } } })
let hash = ''
beforeEach(() => {
  db.exec('DELETE FROM free_trial_scans')
  hash = getSession(createSession({ user: admin, accessToken: 'ADMIN_FIXTURE', expiresIn: 3600 }))!.idHash
  vi.spyOn(upstream, 'getAccount').mockImplementation(async (_hash, id) => ({ id, name: 'fixture-' + id, platform: 'openai', type: 'oauth', status: 'active', schedulable: true, credentials: { plan_type: 'free' } } as Account))
  vi.spyOn(upstream, 'exportAccountData').mockImplementation(async (_hash, ids) => ({ accounts: ids.map(id => ({ name: 'fixture-' + id, platform: 'openai', type: 'oauth', credentials: { access_token: token(id), chatgpt_account_id: 'chat-' + id } })) }))
  vi.spyOn(freeTrialClient, 'request').mockImplementation(async input => response(input.account_id))
})
afterEach(async () => {
  await stopTrialScans()
  db.exec('DROP TRIGGER IF EXISTS trial_item_writes; DROP TRIGGER IF EXISTS trial_meta_writes; DROP TRIGGER IF EXISTS trial_reject_result; DROP TABLE IF EXISTS trial_writes')
  vi.restoreAllMocks()
})
function seed(version: 1 | 2, id: string, statuses: TrialScanItem['status'][], status: TrialScan['status'] = 'running'): TrialScan {
  const items = statuses.map((status, index) => item(index + 1, status))
  const scan: TrialScan = { id, status, created_at: new Date().toISOString(), finished_at: status === 'running' ? null : new Date().toISOString(), total: items.length, processed: statuses.filter(s => s !== 'pending' && s !== 'scanning').length, eligible: statuses.filter(s => s === 'eligible').length, ineligible: statuses.filter(s => s === 'ineligible').length, errors: statuses.filter(s => s === 'error').length, skipped: statuses.filter(s => s === 'cancelled' || s === 'skipped').length, items }
  const { items: _items, ...summary } = scan
  const tokens = Object.fromEntries(items.filter(i => i.status === 'eligible').map(i => [String(i.account_id), token(i.account_id)]))
  db.prepare('INSERT INTO free_trial_scans (id, created_by, created_at, snapshot_json, tokens_encrypted, storage_version) VALUES (?, ?, ?, ?, ?, ?)').run(id, owner, scan.created_at, JSON.stringify(version === 1 ? scan : summary), version === 1 ? crypto.encrypt(JSON.stringify(tokens)) : '', version)
  if (version === 2) for (const [position, current] of items.entries()) db.prepare('INSERT INTO free_trial_scan_items (scan_id, account_id, position, status, item_json, token_encrypted) VALUES (?, ?, ?, ?, ?, ?)').run(id, current.account_id, position, current.status, JSON.stringify(current), current.status === 'eligible' ? crypto.encrypt(token(current.account_id)) : null)
  return scan
}
function stored(id: string) {
  return db.prepare('SELECT snapshot_json, tokens_encrypted, storage_version FROM free_trial_scans WHERE id = ?').get(id) as { snapshot_json: string; tokens_encrypted: string; storage_version: number }
}

function selectsSnapshot(sql: string): boolean {
  const projection = /^\s*SELECT\s+([\s\S]+?)\s+FROM\b/i.exec(sql)?.[1] ?? ''
  return /(?:^|,)\s*(?:\w+\.)?snapshot_json\b/i.test(projection)
}

describe('incremental trial persistence', () => {
  it('distinguishes full snapshot projections from JSON predicates and scalar fields', () => {
    expect(selectsSnapshot('SELECT snapshot_json FROM free_trial_scans')).toBe(true)
    expect(selectsSnapshot('SELECT id, s.snapshot_json, storage_version FROM free_trial_scans s')).toBe(true)
    expect(selectsSnapshot("SELECT id FROM free_trial_scans WHERE json_extract(snapshot_json, '$.status') = 'running'")).toBe(false)
    expect(selectsSnapshot("SELECT json_extract(snapshot_json, '$.status') AS status FROM free_trial_scans")).toBe(false)
  })

  it('writes only the transitioning item, bounded metadata and one encrypted token per hit', async () => {
    db.exec(`CREATE TEMP TABLE trial_writes (kind TEXT, account_id INTEGER, payload TEXT);
      CREATE TEMP TRIGGER trial_item_writes AFTER UPDATE ON free_trial_scan_items BEGIN
        INSERT INTO trial_writes VALUES ('item', NEW.account_id, NEW.item_json);
      END;
      CREATE TEMP TRIGGER trial_meta_writes AFTER UPDATE ON free_trial_scans BEGIN
        INSERT INTO trial_writes VALUES ('meta', NULL, NEW.snapshot_json);
      END;`)
    const encrypt = vi.spyOn(crypto, 'encrypt')
    const prepare = vi.spyOn(db, 'prepare')
    const ids = Array.from({ length: 32 }, (_, i) => i + 1)
    const scan = startTrialScan(hash, owner, ids, 4)
    await waitForTrialScan(scan.id)
    const queries = prepare.mock.calls.map(([sql]) => sql)
    expect(queries.filter(sql => /^SELECT/i.test(sql) && /free_trial_scan_items/.test(sql))).toEqual([])
    expect(queries.filter(selectsSnapshot)).toEqual([])
    const tokenEncryptions = encrypt.mock.calls.filter(([value]) => value.startsWith('header.'))
    expect(tokenEncryptions).toHaveLength(ids.length)
    expect(encrypt.mock.calls.some(([value]) => value.includes('FIXTURE_') && !value.startsWith('header.'))).toBe(false)
    const writes = db.prepare('SELECT kind, account_id, payload FROM trial_writes ORDER BY rowid').all() as Array<{ kind: string; account_id: number; payload: string }>
    const itemWrites = writes.filter(w => w.kind === 'item')
    expect(itemWrites).toHaveLength(ids.length * 2)
    for (const id of ids) expect(itemWrites.filter(w => w.account_id === id).map(w => JSON.parse(w.payload).status)).toEqual(['scanning', 'eligible'])
    const summaries = writes.filter(w => w.kind === 'meta').map(w => JSON.parse(w.payload) as TrialScan)
    expect(summaries).toHaveLength(ids.length * 2 + 1)
    let completed = 0
    for (const write of writes) {
      if (write.kind === 'item' && JSON.parse(write.payload).status === 'eligible') completed++
      if (write.kind === 'meta') {
        expect(JSON.parse(write.payload)).toMatchObject({ processed: completed, eligible: completed, errors: 0, ineligible: 0, skipped: 0 })
        expect(write.payload.length).toBeLessThan(600)
        expect(JSON.parse(write.payload).items).toBeUndefined()
      }
    }
    expect(getTrialScan(scan.id, owner)).toMatchObject({ status: 'completed', total: ids.length, eligible: ids.length })
    expect(stored(scan.id).tokens_encrypted).toBe('')
  })

  it('commits a completed token immediately and keeps it across cancellation and shutdown', async () => {
    vi.mocked(freeTrialClient.request).mockImplementation((input, signal) => input.account_id === 'chat-1' ? Promise.resolve(response(input.account_id)) : new Promise(resolve => signal.addEventListener('abort', () => resolve(response(input.account_id)), { once: true })))
    const scan = startTrialScan(hash, owner, [1, 2, 3], 1)
    await vi.waitFor(() => expect(freeTrialClient.request).toHaveBeenCalledTimes(2))
    const observer = new DatabaseSync(config.SQLITE_PATH, { readOnly: true })
    try {
      const row = observer.prepare('SELECT token_encrypted, status FROM free_trial_scan_items WHERE scan_id = ? AND account_id = 1').get(scan.id) as { token_encrypted: string; status: string }
      expect(row.status).toBe('eligible')
      expect(crypto.decrypt(row.token_encrypted)).toBe(token(1))
      const summary = observer.prepare('SELECT snapshot_json FROM free_trial_scans WHERE id = ?').get(scan.id) as { snapshot_json: string }
      expect(JSON.parse(summary.snapshot_json)).toMatchObject({ status: 'running', processed: 1, eligible: 1 })
    } finally { observer.close() }
    expect(exportTrialTokens(scan.id, owner).tokens).toEqual([token(1)])
    expect(cancelTrialScan(scan.id, owner)).toMatchObject({ status: 'cancelled', processed: 3, eligible: 1, skipped: 2 })
    await waitForTrialScan(scan.id)
    await stopTrialScans()
    recoverTrialScans()
    expect(exportTrialTokens(scan.id, owner)).toEqual({ tokens: [token(1)], missing: [], total: 1 })
  })

  it('stops active work without losing a committed token or double-counting recovery', async () => {
    vi.mocked(freeTrialClient.request).mockImplementation((input, signal) => input.account_id === 'chat-1' ? Promise.resolve(response(input.account_id)) : new Promise(resolve => signal.addEventListener('abort', () => resolve(response(input.account_id)), { once: true })))
    const scan = startTrialScan(hash, owner, [1, 2, 3], 1)
    await vi.waitFor(() => expect(freeTrialClient.request).toHaveBeenCalledTimes(2))
    await stopTrialScans()
    expect(getTrialScan(scan.id, owner)).toMatchObject({ status: 'interrupted', processed: 3, eligible: 1, errors: 2, skipped: 0 })
    expect(exportTrialTokens(scan.id, owner)).toEqual({ tokens: [token(1)], missing: [], total: 1 })
    const before = stored(scan.id)
    recoverTrialScans()
    expect(stored(scan.id)).toEqual(before)
    expect(upstream.getAccount).toHaveBeenCalledTimes(2)
  })

  it('rolls back the result and token when the counter update fails', async () => {
    db.exec(`CREATE TEMP TRIGGER trial_reject_result BEFORE UPDATE ON free_trial_scans
      WHEN json_extract(NEW.snapshot_json, '$.eligible') > 0 BEGIN SELECT RAISE(ABORT, 'fixture failure'); END;`)
    const scan = startTrialScan(hash, owner, [1], 1)
    await waitForTrialScan(scan.id)
    expect(getTrialScan(scan.id, owner)).toMatchObject({ status: 'interrupted', processed: 1, eligible: 0, errors: 1 })
    const row = db.prepare('SELECT status, token_encrypted FROM free_trial_scan_items WHERE scan_id = ?').get(scan.id)
    expect(row).toMatchObject({ status: 'error', token_encrypted: null })
    expect(exportTrialTokens(scan.id, owner).tokens).toEqual([])
  })

  it('keeps a runner active when cancellation rolls back and commits before aborting on retry', async () => {
    let signal: AbortSignal | undefined
    let observedAtAbort: TrialScan | undefined
    let scanId = ''
    vi.mocked(freeTrialClient.request).mockImplementation((input, currentSignal) => input.account_id === 'chat-1' ? Promise.resolve(response(input.account_id)) : new Promise(resolve => {
      signal = currentSignal
      currentSignal.addEventListener('abort', () => { observedAtAbort = getTrialScan(scanId, owner); resolve(response(input.account_id)) }, { once: true })
    }))
    const scan = startTrialScan(hash, owner, [1, 2, 3], 1)
    scanId = scan.id
    await vi.waitFor(() => expect(freeTrialClient.request).toHaveBeenCalledTimes(2))
    const before = stored(scan.id)
    db.exec(`CREATE TEMP TRIGGER trial_reject_result BEFORE UPDATE ON free_trial_scans
      WHEN json_extract(NEW.snapshot_json, '$.status') = 'cancelled' BEGIN SELECT RAISE(ABORT, 'SECRET_FIXTURE'); END;`)
    expect(() => cancelTrialScan(scan.id, owner)).toThrowError(expect.objectContaining({ code: 'TRIAL_SCAN_PERSISTENCE_FAILED' }))
    expect(signal?.aborted).toBe(false)
    expect(stored(scan.id)).toEqual(before)
    expect(getTrialScan(scan.id, owner).items.map(item => item.status)).toEqual(['eligible', 'scanning', 'pending'])
    expect(() => startTrialScan(hash, owner, [4], 1)).toThrowError(expect.objectContaining({ code: 'SCAN_RUNNING' }))
    db.exec('DROP TRIGGER trial_reject_result')
    expect(cancelTrialScan(scan.id, owner)).toMatchObject({ status: 'cancelled', eligible: 1, processed: 3, skipped: 2 })
    expect(signal?.aborted).toBe(true)
    expect(observedAtAbort).toMatchObject({ status: 'cancelled', eligible: 1, processed: 3, skipped: 2 })
    await waitForTrialScan(scan.id)
    expect(exportTrialTokens(scan.id, owner).tokens).toEqual([token(1)])
  })

  it.each(['recover', 'cancel', 'start'] as const)('contains repeated background write failures and allows a later %s', async action => {
    db.exec(`CREATE TEMP TRIGGER trial_reject_result BEFORE UPDATE ON free_trial_scans
      WHEN json_extract(NEW.snapshot_json, '$.eligible') > 0 OR json_extract(NEW.snapshot_json, '$.status') = 'interrupted'
      BEGIN SELECT RAISE(ABORT, 'SECRET_FIXTURE'); END;`)
    const scan = startTrialScan(hash, owner, [1], 1)
    // Leave the detached flight unobserved for a turn so Vitest can detect an unhandled rejection.
    await new Promise<void>(resolve => setImmediate(resolve))
    await expect(waitForTrialScan(scan.id)).resolves.toBeUndefined()
    expect(getTrialScan(scan.id, owner)).toMatchObject({ status: 'running', processed: 0, eligible: 0 })
    expect(db.prepare('SELECT status, token_encrypted FROM free_trial_scan_items WHERE scan_id = ?').get(scan.id)).toMatchObject({ status: 'scanning', token_encrypted: null })
    expect(db.prepare("SELECT id FROM audit_logs WHERE target_id = ? AND action = 'accounts.trial_scan.finished'").all(scan.id)).toEqual([])
    expect(() => recoverTrialScans()).toThrowError(expect.objectContaining({ code: 'TRIAL_SCAN_PERSISTENCE_FAILED' }))
    db.exec('DROP TRIGGER trial_reject_result')
    if (action === 'recover') recoverTrialScans()
    else if (action === 'cancel') cancelTrialScan(scan.id, owner)
    else {
      const next = startTrialScan(hash, owner, [2], 1)
      await waitForTrialScan(next.id)
      expect(getTrialScan(next.id, owner)).toMatchObject({ status: 'completed', eligible: 1 })
    }
    expect(getTrialScan(scan.id, owner)).toMatchObject({ status: action === 'cancel' ? 'cancelled' : 'interrupted', processed: 1, eligible: 0, errors: action === 'cancel' ? 0 : 1, skipped: action === 'cancel' ? 1 : 0 })
    expect(JSON.stringify(stored(scan.id))).not.toContain('SECRET_FIXTURE')
    expect(freeTrialClient.request).toHaveBeenCalledTimes(action === 'start' ? 2 : 1)
  })

  it('continues recovery after one failed row and heals only that known row on the next start', async () => {
    const first = seed(2, 'recovery-fails', ['scanning'])
    const second = seed(2, 'recovery-succeeds', ['pending'])
    db.exec(`CREATE TEMP TRIGGER trial_reject_result BEFORE UPDATE ON free_trial_scans
      WHEN NEW.id = 'recovery-fails' BEGIN SELECT RAISE(ABORT, 'SECRET_FIXTURE'); END;`)
    expect(() => recoverTrialScans()).toThrowError(expect.objectContaining({ code: 'TRIAL_SCAN_PERSISTENCE_FAILED' }))
    expect(getTrialScan(first.id, owner)).toMatchObject({ status: 'running', processed: 0 })
    expect(getTrialScan(second.id, owner)).toMatchObject({ status: 'interrupted', processed: 1, errors: 1 })
    db.exec('DROP TRIGGER trial_reject_result')
    const next = startTrialScan(hash, owner, [2], 1)
    await waitForTrialScan(next.id)
    expect(getTrialScan(first.id, owner)).toMatchObject({ status: 'interrupted', processed: 1, errors: 1 })
    expect(getTrialScan(next.id, owner)).toMatchObject({ status: 'completed', eligible: 1 })
    expect(upstream.getAccount).toHaveBeenCalledTimes(1)
  })

  it('does not take over an unknown running row when a new scan starts', () => {
    const foreign = seed(2, 'other-process-running', ['scanning', 'pending'])
    const before = stored(foreign.id)
    expect(() => startTrialScan(hash, owner, [3], 1)).toThrowError(expect.objectContaining({ code: 'SCAN_RUNNING' }))
    expect(stored(foreign.id)).toEqual(before)
    expect(upstream.getAccount).not.toHaveBeenCalled()
    cancelTrialScan(foreign.id, owner)
  })

  it('aborts and drains every flight before reporting a single shutdown write failure', async () => {
    const otherOwner = owner + 1
    const otherHash = getSession(createSession({ user: { ...admin, id: otherOwner }, accessToken: 'ADMIN_FIXTURE', expiresIn: 3600 }))!.idHash
    const aborted: string[] = []
    const drains = new Map<string, () => void>()
    vi.mocked(freeTrialClient.request).mockImplementation((input, signal) => new Promise(resolve => {
      signal.addEventListener('abort', () => { aborted.push(input.account_id); drains.set(input.account_id, () => resolve(response(input.account_id))) }, { once: true })
    }))
    const first = startTrialScan(hash, owner, [1], 1)
    const second = startTrialScan(otherHash, otherOwner, [2], 1)
    try {
      await vi.waitFor(() => expect(freeTrialClient.request).toHaveBeenCalledTimes(2))
      db.exec(`CREATE TEMP TRIGGER trial_reject_result BEFORE UPDATE ON free_trial_scans
        WHEN NEW.created_by = 8101 AND json_extract(NEW.snapshot_json, '$.status') = 'interrupted'
        BEGIN SELECT RAISE(ABORT, 'SECRET_FIXTURE'); END;`)
      let settled = false
      const stopping = stopTrialScans()
      void stopping.then(() => { settled = true }, () => { settled = true })
      const checked = expect(stopping).rejects.toMatchObject({ code: 'TRIAL_SCAN_PERSISTENCE_FAILED' })
      expect(aborted.sort()).toEqual(['chat-1', 'chat-2'])
      expect(settled).toBe(false)
      expect(() => startTrialScan(hash, owner, [3], 1)).toThrowError(expect.objectContaining({ code: 'SCAN_RUNNING' }))
      drains.get('chat-1')!()
      await waitForTrialScan(first.id)
      expect(settled).toBe(false)
      drains.get('chat-2')!()
      await checked
      expect(getTrialScan(first.id, owner).status).toBe('running')
      expect(getTrialScan(second.id, otherOwner)).toMatchObject({ status: 'interrupted', errors: 1, processed: 1 })
      db.exec('DROP TRIGGER trial_reject_result')
      vi.mocked(freeTrialClient.request).mockImplementation(async input => response(input.account_id))
      const next = startTrialScan(hash, owner, [3], 1)
      await waitForTrialScan(next.id)
      expect(getTrialScan(first.id, owner)).toMatchObject({ status: 'interrupted', processed: 1, errors: 1 })
      expect(getTrialScan(next.id, owner)).toMatchObject({ status: 'completed', eligible: 1 })
    } finally {
      db.exec('DROP TRIGGER IF EXISTS trial_reject_result')
      for (const drain of drains.values()) drain()
    }
  })

  it('exports healthy item tokens when another encrypted item is corrupt', () => {
    const scan = seed(2, 'one-corrupt-token', ['eligible', 'eligible', 'eligible'], 'completed')
    db.prepare('UPDATE free_trial_scan_items SET token_encrypted = ? WHERE scan_id = ? AND account_id = 2').run('CORRUPT_SECRET_FIXTURE', scan.id)
    expect(exportTrialTokens(scan.id, owner)).toEqual({ tokens: [token(1), token(3)], missing: ['fixture-2'], total: 3 })
    expect(getTrialScan(scan.id, owner).eligible).toBe(3)
  })

  it.each(['ciphertext', 'json', 'shape'] as const)('reports a damaged legacy %s block with a sanitized error', kind => {
    const scan = seed(1, 'legacy-corrupt-' + kind, ['eligible', 'eligible'], 'completed')
    const value = kind === 'ciphertext' ? 'CORRUPT_SECRET_FIXTURE' : crypto.encrypt(kind === 'json' ? 'SECRET_FIXTURE' : 'null')
    db.prepare('UPDATE free_trial_scans SET tokens_encrypted = ? WHERE id = ?').run(value, scan.id)
    const before = stored(scan.id)
    expect(() => exportTrialTokens(scan.id, owner)).toThrowError(expect.objectContaining({ code: 'TRIAL_TOKEN_STORAGE_INVALID', message: expect.not.stringContaining('SECRET_FIXTURE') }))
    expect(stored(scan.id)).toEqual(before)
  })

  it.each([1, 2] as const)('recovers format %s without replay and preserves completed exports', version => {
    const scan = seed(version, 'restart-' + version, ['eligible', 'scanning', 'pending', 'ineligible', 'skipped', 'error'])
    const encrypted = stored(scan.id).tokens_encrypted
    recoverTrialScans()
    expect(getTrialScan(scan.id, owner)).toMatchObject({ status: 'interrupted', total: 6, processed: 6, eligible: 1, errors: 3, skipped: 1, ineligible: 1, plan: 'plus' })
    expect(exportTrialTokens(scan.id, owner)).toEqual({ tokens: [token(1)], missing: [], total: 1 })
    expect(stored(scan.id).tokens_encrypted).toBe(encrypted)
    expect(upstream.getAccount).not.toHaveBeenCalled()
    const recovered = stored(scan.id)
    recoverTrialScans()
    expect(stored(scan.id)).toEqual(recovered)
  })

  it.each([1, 2] as const)('cancels format %s and reports missing or expired exports', version => {
    const scan = seed(version, 'cancel-' + version, ['eligible', 'eligible', 'eligible', 'pending'])
    if (version === 1) db.prepare('UPDATE free_trial_scans SET tokens_encrypted = ? WHERE id = ?').run(crypto.encrypt(JSON.stringify({ '1': token(1), '2': token(2, true) })), scan.id)
    else {
      db.prepare('UPDATE free_trial_scan_items SET token_encrypted = ? WHERE scan_id = ? AND account_id = 2').run(crypto.encrypt(token(2, true)), scan.id)
      db.prepare('UPDATE free_trial_scan_items SET token_encrypted = NULL WHERE scan_id = ? AND account_id = 3').run(scan.id)
    }
    expect(cancelTrialScan(scan.id, owner)).toMatchObject({ status: 'cancelled', processed: 4, eligible: 3, skipped: 1 })
    expect(exportTrialTokens(scan.id, owner)).toEqual({ tokens: [token(1)], missing: ['fixture-2', 'fixture-3'], total: 3 })
    expect(() => exportTrialTokens(scan.id, owner + 1)).toThrow(/不存在/)
  })

  it('keeps legacy JSON byte-for-byte on reads and creation of new scans', async () => {
    const legacy = seed(1, 'legacy-read', ['eligible'], 'completed')
    const before = stored(legacy.id)
    expect(getTrialScan(legacy.id, owner).plan).toBe('plus')
    expect(latestTrialScan(owner)?.id).toBe(legacy.id)
    expect(exportTrialTokens(legacy.id, owner).tokens).toEqual([token(1)])
    const next = startTrialScan(hash, owner, [2], 1)
    await waitForTrialScan(next.id)
    expect(stored(legacy.id)).toEqual(before)
    expect(stored(next.id).storage_version).toBe(2)
    expect(db.prepare('SELECT account_id FROM free_trial_scan_items WHERE scan_id = ?').all(legacy.id)).toEqual([])
  })

  it.each([1, 2] as const)('expires format %s and removes its child rows', version => {
    const scan = seed(version, 'expired-' + version, ['eligible'], 'completed')
    const snapshot = JSON.parse(stored(scan.id).snapshot_json)
    snapshot.finished_at = '2000-01-01T00:00:00Z'
    db.prepare('UPDATE free_trial_scans SET snapshot_json = ? WHERE id = ?').run(JSON.stringify(snapshot), scan.id)
    expect(() => exportTrialTokens(scan.id, owner)).toThrow(/过期/)
    recoverTrialScans()
    expect(stored(scan.id)).toBeUndefined()
    expect(db.prepare('SELECT account_id FROM free_trial_scan_items WHERE scan_id = ?').all(scan.id)).toEqual([])
  })
})
