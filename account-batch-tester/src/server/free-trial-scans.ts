import { randomUUID } from 'node:crypto'
import { setMaxListeners } from 'node:events'
import { MAX_TRIAL_CONCURRENCY } from '../shared/free-trial.js'
import type { TrialPlan, TrialScan, TrialScanItem, TrialTokenExport } from '../shared/free-trial.js'
import { codexPlan } from './account-inspection.js'
import { config } from './config.js'
import { decrypt, encrypt } from './crypto.js'
import { audit, db, getSessionByHash } from './database.js'
import { checkFreeTrial, tokenClaims } from './free-trial-check.js'
import { upstream, UpstreamError } from './upstream.js'

const RETENTION_MS = 24 * 3_600_000
const iso = () => new Date().toISOString()
db.exec('CREATE TABLE IF NOT EXISTS free_trial_scans (id TEXT PRIMARY KEY, created_by INTEGER NOT NULL, created_at TEXT NOT NULL, snapshot_json TEXT NOT NULL, tokens_encrypted TEXT NOT NULL)')
db.exec('CREATE INDEX IF NOT EXISTS idx_free_trial_owner ON free_trial_scans(created_by, created_at DESC)')
// Existing snapshots stay untouched; the version distinguishes metadata from legacy full JSON.
const columns = db.prepare('PRAGMA table_info(free_trial_scans)').all() as Array<{ name: string }>
if (!columns.some(column => column.name === 'storage_version')) db.exec('ALTER TABLE free_trial_scans ADD COLUMN storage_version INTEGER NOT NULL DEFAULT 1')
db.exec(`CREATE TABLE IF NOT EXISTS free_trial_scan_items (
  scan_id TEXT NOT NULL REFERENCES free_trial_scans(id) ON DELETE CASCADE,
  account_id INTEGER NOT NULL, position INTEGER NOT NULL, status TEXT NOT NULL,
  item_json TEXT NOT NULL, token_encrypted TEXT,
  PRIMARY KEY (scan_id, account_id), UNIQUE (scan_id, position)
)`)
const flights = new Map<string, { owner: number; scan: TrialScan; controller: AbortController; done: Promise<void> }>()
// Only known failed local/recovery attempts may be healed automatically by a new start.
const recoverable = new Map<string, number>()
const persistenceError = () => new UpstreamError('扫描状态保存失败，请稍后重试', 503, 'TRIAL_SCAN_PERSISTENCE_FAILED')

// One permit covers the entire account lifecycle, including upstream reads and child shutdown.
type Release = () => void
type Waiter = { signal: AbortSignal; abort: () => void; resolve: (release: Release | undefined) => void }
let activeAccounts = 0
const accountQueue: Waiter[] = []
function releasePermit(): Release {
  let released = false
  return () => {
    if (released) return
    released = true
    activeAccounts--
    drainAccountQueue()
  }
}
function drainAccountQueue(): void {
  while (activeAccounts < config.FREE_TRIAL_MAX_CONCURRENCY && accountQueue.length) {
    const waiter = accountQueue.shift()!
    waiter.signal.removeEventListener('abort', waiter.abort)
    if (waiter.signal.aborted) { waiter.resolve(undefined); continue }
    activeAccounts++
    waiter.resolve(releasePermit())
  }
}
function acquireAccountPermit(signal: AbortSignal): Promise<Release | undefined> {
  if (signal.aborted) return Promise.resolve(undefined)
  return new Promise(resolve => {
    const waiter: Waiter = { signal, resolve, abort: () => {
      const index = accountQueue.indexOf(waiter)
      if (index >= 0) accountQueue.splice(index, 1)
      resolve(undefined)
    } }
    signal.addEventListener('abort', waiter.abort, { once: true })
    accountQueue.push(waiter)
    drainAccountQueue()
  })
}

type ScanRow = { snapshot_json: string; created_at: string; storage_version: number }
type Counts = Pick<TrialScan, 'processed' | 'eligible' | 'ineligible' | 'errors' | 'skipped'>
function counts(status: TrialScanItem['status']): Counts {
  return { processed: Number(status !== 'pending' && status !== 'scanning'), eligible: Number(status === 'eligible'), ineligible: Number(status === 'ineligible'), errors: Number(status === 'error'), skipped: Number(status === 'skipped' || status === 'cancelled') }
}
function advanceCounts(scan: TrialScan, previous: TrialScanItem['status'], current: TrialScanItem['status']): void {
  const before = counts(previous), after = counts(current)
  for (const key of Object.keys(before) as Array<keyof Counts>) scan[key] += after[key] - before[key]
}
function transaction<T>(callback: () => T): T {
  db.exec('BEGIN IMMEDIATE')
  try { const result = callback(); db.exec('COMMIT'); return result } catch (error) { db.exec('ROLLBACK'); throw error }
}
function metadata(scan: TrialScan): string {
  const { items: _items, ...summary } = scan
  return JSON.stringify(summary)
}
function saveMetadata(scan: TrialScan): void {
  db.prepare('UPDATE free_trial_scans SET snapshot_json = ? WHERE id = ?').run(metadata(scan), scan.id)
}
function saveItem(scan: TrialScan, item: TrialScanItem, previous: TrialScanItem['status'], token?: string): void {
  const next = { ...scan }
  advanceCounts(next, previous, item.status)
  transaction(() => {
    db.prepare('UPDATE free_trial_scan_items SET status = ?, item_json = ?, token_encrypted = ? WHERE scan_id = ? AND account_id = ?')
      .run(item.status, JSON.stringify(item), token ? encrypt(token) : null, scan.id, item.account_id)
    saveMetadata(next)
  })
  Object.assign(scan, next)
}
function readScan(row: ScanRow): TrialScan {
  const scan = JSON.parse(row.snapshot_json) as TrialScan
  if (row.storage_version === 2) {
    const items = db.prepare('SELECT item_json FROM free_trial_scan_items WHERE scan_id = ? ORDER BY position').all(scan.id) as Array<{ item_json: string }>
    scan.items = items.map(item => JSON.parse(item.item_json) as TrialScanItem)
  }
  return { ...scan, plan: scan.plan ?? 'plus' }
}
export function getTrialScan(id: string, owner: number): TrialScan {
  const row = db.prepare('SELECT snapshot_json, created_at, storage_version FROM free_trial_scans WHERE id = ? AND created_by = ?').get(id, owner) as ScanRow | undefined
  if (!row) throw new UpstreamError('扫描记录不存在或已过期', 404, 'SCAN_NOT_FOUND')
  const summary = JSON.parse(row.snapshot_json) as TrialScan
  if (summary.status !== 'running' && Date.parse(summary.finished_at ?? row.created_at) < Date.now() - RETENTION_MS) throw new UpstreamError('扫描记录不存在或已过期', 404, 'SCAN_NOT_FOUND')
  return readScan(row)
}
export function latestTrialScan(owner: number): TrialScan | null {
  const rows = db.prepare('SELECT id FROM free_trial_scans WHERE created_by = ? ORDER BY created_at DESC, rowid DESC').all(owner) as Array<{ id: string }>
  for (const row of rows) {
    try { return getTrialScan(row.id, owner) } catch (error) { if (!(error instanceof UpstreamError && error.code === 'SCAN_NOT_FOUND')) throw error }
  }
  return null
}
function pruneExpiredTrialScans(): void {
  db.prepare(`DELETE FROM free_trial_scans WHERE json_extract(snapshot_json, '$.status') != 'running'
    AND julianday(COALESCE(json_extract(snapshot_json, '$.finished_at'), created_at)) < julianday(?)`).run(new Date(Date.now() - RETENTION_MS).toISOString())
}
function finishIncomplete(scan: TrialScan, status: 'cancelled' | 'interrupted', message: string): void {
  const row = db.prepare('SELECT storage_version FROM free_trial_scans WHERE id = ?').get(scan.id) as { storage_version: number }
  const next: TrialScan = { ...scan, status, finished_at: iso(), items: scan.items.map(item => ({ ...item })) }
  transaction(() => {
    for (const item of next.items) {
      if (item.status !== 'pending' && item.status !== 'scanning') continue
      const previous = item.status
      Object.assign(item, { status: status === 'cancelled' ? 'cancelled' : 'error', message })
      advanceCounts(next, previous, item.status)
      if (row.storage_version === 2) db.prepare('UPDATE free_trial_scan_items SET status = ?, item_json = ?, token_encrypted = NULL WHERE scan_id = ? AND account_id = ?').run(item.status, JSON.stringify(item), scan.id, item.account_id)
    }
    if (row.storage_version === 2) saveMetadata(next)
    else {
      // Legacy records are rewritten only when explicitly cancelled or recovered, never on reads.
      const totals: Counts = { processed: 0, eligible: 0, ineligible: 0, errors: 0, skipped: 0 }
      for (const item of next.items) { const value = counts(item.status); for (const key of Object.keys(totals) as Array<keyof Counts>) totals[key] += value[key] }
      Object.assign(next, totals)
      db.prepare('UPDATE free_trial_scans SET snapshot_json = ? WHERE id = ?').run(JSON.stringify(next), scan.id)
    }
  })
  Object.assign(scan, next)
}
export function recoverTrialScans(): void {
  const rows = db.prepare("SELECT id, created_by, snapshot_json, created_at, storage_version FROM free_trial_scans WHERE json_extract(snapshot_json, '$.status') = 'running'").all() as Array<ScanRow & { id: string; created_by: number }>
  let failed = false
  for (const row of rows) {
    if (flights.has(row.id)) continue
    try {
      finishIncomplete(readScan(row), 'interrupted', '服务重启，未完成扫描；可重新选择账号扫描')
      recoverable.delete(row.id)
    } catch { recoverable.set(row.id, row.created_by); failed = true }
  }
  pruneExpiredTrialScans()
  if (failed) throw persistenceError()
}
try { recoverTrialScans() } catch { /* Failed rows remain available for recovery, cancellation or a later start. */ }

async function proxyForAccount(hash: string, proxyId: number | null | undefined, signal: AbortSignal): Promise<string | undefined> {
  if (!proxyId) return undefined
  const proxy = await upstream.getProxy(hash, proxyId, signal)
  if (proxy.status !== 'active' || !['http', 'https', 'socks5', 'socks5h'].includes(proxy.protocol) || !proxy.host || !Number.isInteger(proxy.port) || proxy.port < 1 || proxy.port > 65535) throw new UpstreamError('账号绑定代理不可用', 502, 'TRIAL_PROXY_UNAVAILABLE')
  const protocol = proxy.protocol === 'socks5' ? 'socks5h' : proxy.protocol
  const host = proxy.host.includes(':') ? '[' + proxy.host + ']' : proxy.host
  const url = new URL(protocol + '://' + host + ':' + proxy.port)
  if (proxy.username) url.username = proxy.username
  if (proxy.password) url.password = proxy.password
  return url.toString()
}

async function markInvalidTokenAccount(hash: string, owner: number, item: TrialScanItem, message: string, signal: AbortSignal): Promise<void> {
  Object.assign(item, { status: 'error', message })
  if (signal.aborted) return
  try {
    await upstream.markAccountError(hash, item.account_id, signal)
    item.message += '；账号已设为错误'
    audit(owner, 'accounts.trial_scan.token_invalid', String(item.account_id), { status: 'error' })
  } catch {
    if (!signal.aborted) item.message += '；账号状态更新失败，请重试'
  }
}

async function runScan(scan: TrialScan, hash: string, owner: number, signal: AbortSignal): Promise<void> {
  let cursor = 0
  try {
    const workers = Array.from({ length: Math.min(scan.concurrency ?? config.FREE_TRIAL_CONCURRENCY, config.FREE_TRIAL_MAX_CONCURRENCY, scan.total) }, async () => {
      while (cursor < scan.items.length && !signal.aborted && scan.status === 'running') {
        const item = scan.items[cursor++]!
        const release = await acquireAccountPermit(signal)
        if (!release) break
        let persistedStatus = item.status
        let eligibleToken: string | undefined
        try {
          if (signal.aborted || scan.status !== 'running') break
          item.status = 'scanning'; item.message = '正在查询'; saveItem(scan, item, persistedStatus)
          persistedStatus = item.status
          const session = getSessionByHash(hash)
          if (!session || session.user.id !== owner || session.user.role !== 'admin' || session.user.status === 'disabled') throw new UpstreamError('授权失效', 401, 'AUTH_REQUIRED')
          const account = await upstream.getAccount(hash, item.account_id, signal)
          if (signal.aborted) break
          item.account_name = account.name
          if (account.platform !== 'openai' || account.type !== 'oauth' || account.parent_account_id != null || codexPlan(account) !== 'free') {
            Object.assign(item, { status: 'skipped', message: '仅扫描 OpenAI OAuth Free 账号' }); continue
          }
          // One ID per export prevents ambiguous matching when account names are duplicated.
          const exported = await upstream.exportAccountData(hash, [account.id], signal)
          if (signal.aborted) break
          if (exported.accounts.length !== 1 || exported.accounts[0]!.platform !== 'openai' || exported.accounts[0]!.type !== 'oauth') throw new UpstreamError('账号凭据读取不匹配', 502, 'TRIAL_CREDENTIALS_MISMATCH')
          const credentials = exported.accounts[0]!.credentials ?? {}
          const token = typeof credentials.access_token === 'string' ? credentials.access_token.trim() : ''
          if (!token || /\s/.test(token) || token.includes('***')) throw new UpstreamError('无可用 Token', 400, 'TRIAL_TOKEN_MISSING')
          const claims = tokenClaims(token)
          if (claims.expired) { await markInvalidTokenAccount(hash, owner, item, 'Access Token 已过期，请先刷新账号再扫描', signal); continue }
          const chatgptId = typeof credentials.chatgpt_account_id === 'string' ? credentials.chatgpt_account_id : claims.accountId
          const proxy = await proxyForAccount(hash, account.proxy_id, signal)
          if (signal.aborted) break
          const { token_invalid, ...checked } = await checkFreeTrial(token, chatgptId, proxy, signal, scan.plan ?? 'plus')
          if (signal.aborted || scan.status !== 'running') break
          if (token_invalid) { await markInvalidTokenAccount(hash, owner, item, checked.message, signal); continue }
          Object.assign(item, checked)
          if (checked.status === 'eligible') eligibleToken = token
        } catch (error) {
          if (signal.aborted) break
          const code = error instanceof UpstreamError ? error.code : undefined
          const messages: Record<string, string> = { AUTH_REQUIRED: '管理员授权已失效，请重新登录后扫描', TRIAL_PROXY_UNAVAILABLE: '账号绑定代理不可用', TRIAL_TOKEN_MISSING: '账号缺少可用 Access Token', TRIAL_CREDENTIALS_MISMATCH: '账号凭据不匹配，已跳过查询' }
          Object.assign(item, { status: 'error', message: messages[code ?? ''] ?? '读取账号或查询失败，请稍后重试' })
        } finally {
          try {
            if (scan.status === 'running' && !signal.aborted) { item.checked_at = iso(); saveItem(scan, item, persistedStatus, eligibleToken) }
          } finally { release() }
        }
      }
    })
    // Keep flight ownership until every worker has drained, even if persistence fails.
    const results = await Promise.allSettled(workers)
    if (results.some(result => result.status === 'rejected')) throw new Error('Scan worker failed')
    if (!signal.aborted && scan.status === 'running') {
      const completed: TrialScan = { ...scan, status: 'completed', finished_at: iso() }
      saveMetadata(completed)
      Object.assign(scan, completed)
    }
  } catch {
    // No exception text is persisted: upstream failures may contain credentials.
    if (!signal.aborted && scan.status === 'running') {
      // Reload once on failure: an item in memory may not have committed its final state.
      const persisted = getTrialScan(scan.id, owner)
      if (persisted.status === 'running') finishIncomplete(persisted, 'interrupted', '扫描中断，请重试')
      Object.assign(scan, persisted)
    }
  } finally {
    // Read only bounded fields for the final audit, including cancellation/shutdown counters.
    const final = db.prepare(`SELECT json_extract(snapshot_json, '$.status') AS status,
      json_extract(snapshot_json, '$.finished_at') AS finished_at, json_extract(snapshot_json, '$.plan') AS plan,
      json_extract(snapshot_json, '$.total') AS total, json_extract(snapshot_json, '$.processed') AS processed,
      json_extract(snapshot_json, '$.eligible') AS eligible, json_extract(snapshot_json, '$.ineligible') AS ineligible,
      json_extract(snapshot_json, '$.errors') AS errors, json_extract(snapshot_json, '$.skipped') AS skipped
      FROM free_trial_scans WHERE id = ? AND created_by = ?`).get(scan.id, owner) as (Counts & Pick<TrialScan, 'status' | 'finished_at' | 'plan' | 'total'>) | undefined
    if (final) {
      Object.assign(scan, final, { plan: final.plan ?? 'plus' })
      if (final.status === 'running') recoverable.set(scan.id, owner)
      else {
        recoverable.delete(scan.id)
        audit(owner, 'accounts.trial_scan.finished', scan.id, { plan: scan.plan, total: final.total, eligible: final.eligible, errors: final.errors, skipped: final.skipped, status: final.status })
      }
    }
  }
}

export function startTrialScan(hash: string, owner: number, ids: number[], requestedConcurrency?: number, plan: TrialPlan = 'plus'): TrialScan {
  if (plan !== 'plus' && plan !== 'team') throw new UpstreamError('扫描套餐必须为 Plus 或 Team', 400, 'INVALID_TRIAL_PLAN')
  if (!ids.length) throw new UpstreamError('至少选择一个账号', 400, 'NO_ACCOUNTS')
  if (requestedConcurrency !== undefined && (!Number.isInteger(requestedConcurrency) || requestedConcurrency < 1 || requestedConcurrency > MAX_TRIAL_CONCURRENCY)) throw new UpstreamError('扫描并发必须为 1 到 ' + MAX_TRIAL_CONCURRENCY + ' 的整数', 400, 'INVALID_CONCURRENCY')
  const concurrency = Math.min(requestedConcurrency ?? config.FREE_TRIAL_CONCURRENCY, config.FREE_TRIAL_MAX_CONCURRENCY)
  const running = db.prepare("SELECT id FROM free_trial_scans WHERE created_by = ? AND json_extract(snapshot_json, '$.status') = 'running'").all(owner) as Array<{ id: string }>
  if ([...flights.values()].some(flight => flight.owner === owner) || running.some(row => recoverable.get(row.id) !== owner)) throw new UpstreamError('当前已有扫描任务，请先等待或取消', 409, 'SCAN_RUNNING')
  for (const row of running) {
    try {
      finishIncomplete(getTrialScan(row.id, owner), 'interrupted', '扫描中断，请重试')
      recoverable.delete(row.id)
    } catch { throw persistenceError() }
  }
  if (flights.size >= 4) throw new UpstreamError('当前扫描任务较多，请稍后再试', 429, 'SCAN_LIMIT')
  pruneExpiredTrialScans()
  const items: TrialScanItem[] = [...new Set(ids)].map(id => ({ account_id: id, account_name: '#' + id, status: 'pending', message: '等待扫描', checked_at: null, campaign_id: null, offer_title: null }))
  const scan: TrialScan = { id: randomUUID(), plan, status: 'running', created_at: iso(), finished_at: null, concurrency, total: items.length, processed: 0, eligible: 0, ineligible: 0, errors: 0, skipped: 0, items }
  transaction(() => {
    db.prepare('INSERT INTO free_trial_scans (id, created_by, created_at, snapshot_json, tokens_encrypted, storage_version) VALUES (?, ?, ?, ?, ?, 2)').run(scan.id, owner, scan.created_at, metadata(scan), '')
    const insert = db.prepare('INSERT INTO free_trial_scan_items (scan_id, account_id, position, status, item_json) VALUES (?, ?, ?, ?, ?)')
    items.forEach((item, position) => insert.run(scan.id, item.account_id, position, item.status, JSON.stringify(item)))
  })
  const controller = new AbortController()
  // This bounded task signal intentionally fans out to up to 50 workers and queued permits.
  setMaxListeners(0, controller.signal)
  // Register ownership before starting so simultaneous clicks cannot create two scans.
  const flight = { owner, scan, controller, done: Promise.resolve() }
  flights.set(scan.id, flight)
  flight.done = Promise.resolve().then(() => runScan(scan, hash, owner, controller.signal))
    .finally(() => { flights.delete(scan.id) })
    .catch(() => { if (scan.status === 'running') recoverable.set(scan.id, owner) })
  audit(owner, 'accounts.trial_scan.created', scan.id, { plan, total: scan.total })
  return structuredClone(scan)
}
export function cancelTrialScan(id: string, owner: number): TrialScan {
  const scan = getTrialScan(id, owner)
  if (scan.status !== 'running') return scan
  const flight = flights.get(id)
  // This synchronous commit and abort share one tick; a failed commit leaves the runner active.
  try { finishIncomplete(scan, 'cancelled', '扫描已取消') } catch { throw persistenceError() }
  if (flight) { Object.assign(flight.scan, scan); flight.controller.abort() }
  recoverable.delete(id)
  audit(owner, 'accounts.trial_scan.cancelled', id)
  return scan
}
export async function waitForTrialScan(id: string): Promise<void> { await flights.get(id)?.done }
export async function stopTrialScans(): Promise<void> {
  const entries = [...flights.entries()]
  let failed = false
  for (const [id, flight] of entries) {
    try {
      const scan = getTrialScan(id, flight.owner)
      if (scan.status === 'running') finishIncomplete(scan, 'interrupted', '服务停止，未完成扫描')
      Object.assign(flight.scan, scan)
    } catch { recoverable.set(id, flight.owner); failed = true }
    finally { flight.controller.abort() }
  }
  await Promise.allSettled(entries.map(([, flight]) => flight.done))
  if (failed) throw persistenceError()
}
export function exportTrialTokens(id: string, owner: number): TrialTokenExport {
  const scan = getTrialScan(id, owner)
  const row = db.prepare('SELECT tokens_encrypted, storage_version FROM free_trial_scans WHERE id = ? AND created_by = ?').get(id, owner) as { tokens_encrypted: string; storage_version: number }
  const stored: Record<string, string> = {}
  if (row.storage_version === 2) {
    const items = db.prepare("SELECT account_id, token_encrypted FROM free_trial_scan_items WHERE scan_id = ? AND status = 'eligible' AND token_encrypted IS NOT NULL ORDER BY position").all(id) as Array<{ account_id: number; token_encrypted: string }>
    for (const item of items) {
      try { stored[String(item.account_id)] = decrypt(item.token_encrypted) } catch { /* One corrupt token is reported as missing below. */ }
    }
  } else {
    try {
      const legacy: unknown = JSON.parse(decrypt(row.tokens_encrypted))
      if (!legacy || typeof legacy !== 'object' || Array.isArray(legacy)) throw new Error('Invalid token storage')
      Object.assign(stored, legacy)
    } catch { throw new UpstreamError('扫描 Token 数据损坏，请重新扫描', 500, 'TRIAL_TOKEN_STORAGE_INVALID') }
  }
  const tokens: string[] = [], missing: string[] = []
  for (const item of scan.items.filter(item => item.status === 'eligible')) {
    const token = stored[String(item.account_id)]
    if (typeof token === 'string' && token && !tokenClaims(token).expired && item.checked_at && Date.parse(item.checked_at) >= Date.now() - RETENTION_MS) tokens.push(token)
    else missing.push(item.account_name)
  }
  audit(owner, 'accounts.trial_scan.export_tokens', id, { total: scan.eligible, exported: tokens.length, missing: missing.length })
  return { tokens, missing, total: scan.eligible }
}
