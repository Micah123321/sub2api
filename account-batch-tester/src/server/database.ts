import fs from 'node:fs'
import path from 'node:path'
import { DatabaseSync } from 'node:sqlite'
import type { Account, AccountFilters, AgentPortalAdminAuthStatus, JobCounts, JobDetail, JobDetailQuery, JobHistoryQuery, JobItemFilter, JobItemStatus, JobStatus, PaginatedResponse, TestJob, TestJobItem, UpstreamUser } from '../shared/types.js'
import { config } from './config.js'
import type { UsagePlan } from '../shared/usage-plans.js'
import { decrypt, encrypt, hashToken, randomToken } from './crypto.js'

fs.mkdirSync(path.dirname(config.SQLITE_PATH), { recursive: true })
export const db = new DatabaseSync(config.SQLITE_PATH)
db.exec('PRAGMA journal_mode = WAL; PRAGMA foreign_keys = ON; PRAGMA busy_timeout = 5000;')

function transaction<T>(callback: () => T, mode: 'IMMEDIATE' | 'DEFERRED' = 'IMMEDIATE'): T {
  db.exec('BEGIN ' + mode)
  try {
    const result = callback()
    db.exec('COMMIT')
    return result
  } catch (error) {
    db.exec('ROLLBACK')
    throw error
  }
}

db.exec([
  'CREATE TABLE IF NOT EXISTS sessions (',
  '  id_hash TEXT PRIMARY KEY, upstream_user_id INTEGER NOT NULL, email TEXT NOT NULL,',
  '  user_json TEXT NOT NULL, access_token_encrypted TEXT NOT NULL, refresh_token_encrypted TEXT,',
  '  token_expires_at INTEGER NOT NULL, created_at TEXT NOT NULL, last_seen_at TEXT NOT NULL,',
  '  expires_at TEXT NOT NULL, revoked_at TEXT',
  ');',
  'CREATE TABLE IF NOT EXISTS login_challenges (',
  '  id_hash TEXT PRIMARY KEY, temp_token_encrypted TEXT NOT NULL,',
  '  email_masked TEXT, created_at TEXT NOT NULL, expires_at TEXT NOT NULL',
  ');',
  'CREATE TABLE IF NOT EXISTS test_jobs (',
  '  id TEXT PRIMARY KEY, session_hash TEXT NOT NULL, created_by INTEGER NOT NULL, status TEXT NOT NULL,',
  '  concurrency INTEGER NOT NULL, total INTEGER NOT NULL DEFAULT 0, success_count INTEGER NOT NULL DEFAULT 0,',
  '  failed_count INTEGER NOT NULL DEFAULT 0, cancelled_count INTEGER NOT NULL DEFAULT 0,',
  '  cancel_requested INTEGER NOT NULL DEFAULT 0, filter_snapshot_json TEXT,',
  '  created_at TEXT NOT NULL, started_at TEXT, finished_at TEXT,',
  '  FOREIGN KEY(session_hash) REFERENCES sessions(id_hash)',
  ');',
  'CREATE TABLE IF NOT EXISTS test_job_items (',
  '  id INTEGER PRIMARY KEY AUTOINCREMENT, job_id TEXT NOT NULL, account_id INTEGER NOT NULL,',
  '  account_name TEXT NOT NULL, platform TEXT NOT NULL, account_type TEXT NOT NULL, status TEXT NOT NULL,',
  '  attempts INTEGER NOT NULL DEFAULT 0, success INTEGER, latency_ms INTEGER, message TEXT, error_type TEXT,',
  '  started_at TEXT, finished_at TEXT, FOREIGN KEY(job_id) REFERENCES test_jobs(id) ON DELETE CASCADE,',
  '  UNIQUE(job_id, account_id)',
  ');',
  'CREATE TABLE IF NOT EXISTS audit_logs (',
  '  id INTEGER PRIMARY KEY AUTOINCREMENT, admin_user_id INTEGER, action TEXT NOT NULL,',
  '  target_id TEXT, metadata_json TEXT, created_at TEXT NOT NULL',
  ');',
  'CREATE TABLE IF NOT EXISTS free_auto_active_runs (',
  '  account_id INTEGER PRIMARY KEY, account_name TEXT NOT NULL, last_run_at TEXT NOT NULL,',
  '  last_success INTEGER NOT NULL DEFAULT 0, last_message TEXT',
  ');',
  'CREATE TABLE IF NOT EXISTS plus_usage_snapshots (',
  '  id INTEGER PRIMARY KEY AUTOINCREMENT, taken_at TEXT NOT NULL, account_id INTEGER NOT NULL,',
  '  account_name TEXT NOT NULL, status TEXT NOT NULL, used_5h REAL, used_7d REAL,',
  '  reset_5h_at TEXT, reset_7d_at TEXT',
  ');',
  'CREATE TABLE IF NOT EXISTS agent_profiles (',
  '  agent_user_id INTEGER PRIMARY KEY, enabled INTEGER NOT NULL DEFAULT 1, created_by INTEGER NOT NULL,',
  '  created_at TEXT NOT NULL, updated_at TEXT NOT NULL',
  ');',
  'CREATE TABLE IF NOT EXISTS agent_user_bindings (',
  '  agent_user_id INTEGER NOT NULL, user_id INTEGER NOT NULL UNIQUE, created_by INTEGER NOT NULL, created_at TEXT NOT NULL,',
  '  PRIMARY KEY(agent_user_id, user_id)',
  ');',
  'CREATE INDEX IF NOT EXISTS idx_jobs_created_at ON test_jobs(created_at DESC);',
  'CREATE INDEX IF NOT EXISTS idx_jobs_owner_created_id ON test_jobs(created_by, created_at DESC, id DESC);',
  'CREATE INDEX IF NOT EXISTS idx_items_job_status ON test_job_items(job_id, status);',
  'CREATE INDEX IF NOT EXISTS idx_free_auto_active_runs_last ON free_auto_active_runs(last_run_at);',
  'CREATE INDEX IF NOT EXISTS idx_plus_usage_snapshots_time ON plus_usage_snapshots(taken_at);',
  'CREATE INDEX IF NOT EXISTS idx_plus_usage_snapshots_account ON plus_usage_snapshots(account_id, taken_at);',
  'CREATE INDEX IF NOT EXISTS idx_agent_bindings_agent ON agent_user_bindings(agent_user_id);'
].join('\n'))

// Old samples predate Team support and belong to the Plus pool.
export function migrateUsageSnapshotPlans(database: DatabaseSync = db): void {
  const columns = database.prepare('PRAGMA table_info(plus_usage_snapshots)').all() as Array<{ name: string }>
  if (!columns.some(column => column.name === 'usage_plan')) {
    database.exec("ALTER TABLE plus_usage_snapshots ADD COLUMN usage_plan TEXT NOT NULL DEFAULT 'plus'")
  }
  // Keep the legacy table Plus-only so an older image can roll back without mixing pools.
  database.exec("CREATE TABLE IF NOT EXISTS subscription_usage_snapshots (id INTEGER PRIMARY KEY AUTOINCREMENT, taken_at TEXT NOT NULL, account_id INTEGER NOT NULL, account_name TEXT NOT NULL, status TEXT NOT NULL, used_5h REAL, used_7d REAL, reset_5h_at TEXT, reset_7d_at TEXT, usage_plan TEXT NOT NULL CHECK (usage_plan IN ('team','business'))); CREATE INDEX IF NOT EXISTS idx_subscription_usage_time ON subscription_usage_snapshots(usage_plan,taken_at);")
}
migrateUsageSnapshotPlans()

const nowIso = () => new Date().toISOString()
const bool = (value: unknown) => value === 1

export function reclassifyHistoricalTestResults(): void {
  transaction(() => {
    const affected = db.prepare("SELECT DISTINCT job_id AS id FROM test_job_items WHERE status = 'business_failed' AND message IS NOT NULL AND (lower(message) LIKE '%api returned 401%' OR lower(message) LIKE '%token_invalidated%' OR lower(message) LIKE '%authentication token has been invalidated%' OR lower(message) LIKE '%api returned 429%' OR lower(message) LIKE '%usage_limit_reached%' OR lower(message) LIKE '%rate limit has been reached%')").all() as Array<{ id: string }>
    db.prepare("UPDATE test_job_items SET status = 'account_invalid' WHERE status = 'business_failed' AND message IS NOT NULL AND (lower(message) LIKE '%api returned 401%' OR lower(message) LIKE '%token_invalidated%' OR lower(message) LIKE '%authentication token has been invalidated%')").run()
    db.prepare("UPDATE test_job_items SET status = 'rate_limit_active' WHERE status = 'business_failed' AND message IS NOT NULL AND (lower(message) LIKE '%api returned 429%' OR lower(message) LIKE '%usage_limit_reached%' OR lower(message) LIKE '%rate limit has been reached%')").run()
    for (const job of affected) refreshJobCounts(job.id)
  })
}
migrateJobCounts()
reclassifyHistoricalTestResults()

export const AGENT_PORTAL_ADMIN_SESSION_HASH = 'agent-portal-admin-auth'

export interface SessionRecord {
  idHash: string
  user: UpstreamUser
  accessToken: string
  refreshToken: string | null
  tokenExpiresAt: number
  expiresAt: string
}

interface SessionRow {
  id_hash: string
  upstream_user_id: number
  email: string
  user_json: string
  access_token_encrypted: string
  refresh_token_encrypted: string | null
  token_expires_at: number
  created_at: string
  last_seen_at: string
  expires_at: string
  revoked_at: string | null
}

function sessionFromRow(row: SessionRow | undefined): SessionRecord | null {
  if (!row || row.revoked_at || Date.parse(row.expires_at) <= Date.now()) return null
  return {
    idHash: row.id_hash,
    user: JSON.parse(row.user_json) as UpstreamUser,
    accessToken: decrypt(row.access_token_encrypted),
    refreshToken: row.refresh_token_encrypted ? decrypt(row.refresh_token_encrypted) : null,
    tokenExpiresAt: row.token_expires_at,
    expiresAt: row.expires_at
  }
}

export function createSession(input: { user: UpstreamUser; accessToken: string; refreshToken?: string; expiresIn?: number }): string {
  const token = randomToken()
  const idHash = hashToken(token)
  const now = nowIso()
  const sessionExpires = new Date(Date.now() + config.SESSION_TTL_HOURS * 3_600_000).toISOString()
  const tokenExpires = Date.now() + (input.expiresIn ?? 900) * 1000
  db.prepare('INSERT INTO sessions (id_hash, upstream_user_id, email, user_json, access_token_encrypted, refresh_token_encrypted, token_expires_at, created_at, last_seen_at, expires_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)')
    .run(idHash, input.user.id, input.user.email, JSON.stringify(input.user), encrypt(input.accessToken), input.refreshToken ? encrypt(input.refreshToken) : null, tokenExpires, now, now, sessionExpires)
  return token
}

export function getSession(token: string | undefined): SessionRecord | null {
  if (!token) return null
  const idHash = hashToken(token)
  const row = db.prepare('SELECT * FROM sessions WHERE id_hash = ?').get(idHash) as SessionRow | undefined
  const session = sessionFromRow(row)
  if (session) db.prepare('UPDATE sessions SET last_seen_at = ? WHERE id_hash = ?').run(nowIso(), idHash)
  return session
}

export function getSessionByHash(idHash: string): SessionRecord | null {
  const row = db.prepare('SELECT * FROM sessions WHERE id_hash = ?').get(idHash) as SessionRow | undefined
  return sessionFromRow(row)
}

export function updateSessionTokens(idHash: string, accessToken: string, refreshToken: string | null, expiresIn: number): void {
  db.prepare('UPDATE sessions SET access_token_encrypted = ?, refresh_token_encrypted = ?, token_expires_at = ?, last_seen_at = ? WHERE id_hash = ?')
    .run(encrypt(accessToken), refreshToken ? encrypt(refreshToken) : null, Date.now() + expiresIn * 1000, nowIso(), idHash)
}

export function updateSessionUser(idHash: string, user: UpstreamUser): void {
  db.prepare('UPDATE sessions SET upstream_user_id = ?, email = ?, user_json = ?, last_seen_at = ? WHERE id_hash = ?')
    .run(user.id, user.email, JSON.stringify(user), nowIso(), idHash)
}

export function revokeSession(idHash: string): void {
  db.prepare('UPDATE sessions SET revoked_at = ? WHERE id_hash = ?').run(nowIso(), idHash)
}

export function createLoginChallenge(tempToken: string, emailMasked?: string): string {
  const token = randomToken()
  db.prepare('INSERT INTO login_challenges (id_hash, temp_token_encrypted, email_masked, created_at, expires_at) VALUES (?, ?, ?, ?, ?)')
    .run(hashToken(token), encrypt(tempToken), emailMasked ?? null, nowIso(), new Date(Date.now() + 5 * 60_000).toISOString())
  return token
}

export function getLoginChallenge(token: string): { tempToken: string } | null {
  const idHash = hashToken(token)
  const row = db.prepare('SELECT * FROM login_challenges WHERE id_hash = ?').get(idHash) as { temp_token_encrypted: string; expires_at: string } | undefined
  if (!row || Date.parse(row.expires_at) <= Date.now()) {
    db.prepare('DELETE FROM login_challenges WHERE id_hash = ?').run(idHash)
    return null
  }
  return { tempToken: decrypt(row.temp_token_encrypted) }
}

export function deleteLoginChallenge(token: string): void {
  db.prepare('DELETE FROM login_challenges WHERE id_hash = ?').run(hashToken(token))
}

export function audit(adminUserId: number | null, action: string, targetId?: string, metadata?: unknown): void {
  db.prepare('INSERT INTO audit_logs (admin_user_id, action, target_id, metadata_json, created_at) VALUES (?, ?, ?, ?, ?)')
    .run(adminUserId, action, targetId ?? null, metadata === undefined ? null : JSON.stringify(metadata), nowIso())
}

export interface PlusUsageSnapshotRow {
  usage_plan?: UsagePlan
  id: number; taken_at: string; account_id: number; account_name: string; status: string
  used_5h: number | null; used_7d: number | null; reset_5h_at: string | null; reset_7d_at: string | null
}

export function insertPlusUsageSnapshots(takenAt: string, rows: Array<{ plan?: UsagePlan; accountId: number; accountName: string; status: string; used5h: number | null; used7d: number | null; reset5hAt: number | null; reset7dAt: number | null }>): void {
  if (rows.length === 0) return
  transaction(() => {
    const statement = db.prepare('INSERT INTO plus_usage_snapshots (taken_at, account_id, account_name, status, used_5h, used_7d, reset_5h_at, reset_7d_at, usage_plan) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)')
    const subscription = db.prepare('INSERT INTO subscription_usage_snapshots (taken_at, account_id, account_name, status, used_5h, used_7d, reset_5h_at, reset_7d_at, usage_plan) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)')
    for (const row of rows) (row.plan && row.plan !== 'plus' ? subscription : statement).run(takenAt, row.accountId, row.accountName, row.status, row.used5h, row.used7d, row.reset5hAt === null ? null : new Date(row.reset5hAt).toISOString(), row.reset7dAt === null ? null : new Date(row.reset7dAt).toISOString(), row.plan ?? 'plus')
  })
}

export function listPlusUsageSnapshotsSince(sinceIso: string, plans: UsagePlan[] = ['plus']): PlusUsageSnapshotRow[] {
  if (!plans.length) return []
  return db.prepare('SELECT * FROM (SELECT * FROM plus_usage_snapshots UNION ALL SELECT * FROM subscription_usage_snapshots) WHERE taken_at >= ? AND usage_plan IN (' + plans.map(() => '?').join(',') + ') ORDER BY taken_at ASC, id ASC').all(sinceIso, ...plans) as unknown as PlusUsageSnapshotRow[]
}

export function getLatestPlusUsageSnapshotTime(plan: UsagePlan = 'plus'): string | null {
  const table = plan === 'plus' ? 'plus_usage_snapshots' : 'subscription_usage_snapshots'
  const row = db.prepare('SELECT MAX(taken_at) AS latest FROM ' + table + ' WHERE usage_plan = ?').get(plan) as { latest: string | null } | undefined
  return row?.latest ?? null
}

export function prunePlusUsageSnapshots(keepDays = 30): void {
  db.prepare('DELETE FROM subscription_usage_snapshots WHERE taken_at < ?').run(new Date(Date.now() - keepDays * 24 * 3_600_000).toISOString())
  db.prepare('DELETE FROM plus_usage_snapshots WHERE taken_at < ?').run(new Date(Date.now() - keepDays * 24 * 3_600_000).toISOString())
}

export function listRecentFreeAutoActiveAccountIds(sinceIso: string): Set<number> {
  const rows = db.prepare('SELECT account_id FROM free_auto_active_runs WHERE last_run_at > ?').all(sinceIso) as Array<{ account_id: number }>
  return new Set(rows.map((row) => row.account_id))
}

export function recordFreeAutoActiveRun(input: { accountId: number; accountName: string; success: boolean; message?: string | null; ranAt?: string }): void {
  const ranAt = input.ranAt ?? nowIso()
  db.prepare('INSERT INTO free_auto_active_runs (account_id, account_name, last_run_at, last_success, last_message) VALUES (?, ?, ?, ?, ?) ON CONFLICT(account_id) DO UPDATE SET account_name = excluded.account_name, last_run_at = excluded.last_run_at, last_success = excluded.last_success, last_message = excluded.last_message')
    .run(input.accountId, input.accountName, ranAt, input.success ? 1 : 0, input.message ?? null)
}

export function isAgentUser(userId: number): boolean {
  const row = db.prepare('SELECT enabled FROM agent_profiles WHERE agent_user_id = ?').get(userId) as { enabled: number } | undefined
  return row?.enabled === 1
}

export function setAgentEnabled(agentUserId: number, adminUserId: number, enabled: boolean): void {
  const now = nowIso()
  db.prepare('INSERT INTO agent_profiles (agent_user_id, enabled, created_by, created_at, updated_at) VALUES (?, ?, ?, ?, ?) ON CONFLICT(agent_user_id) DO UPDATE SET enabled = excluded.enabled, updated_at = excluded.updated_at')
    .run(agentUserId, enabled ? 1 : 0, adminUserId, now, now)
}

export class AgentBindingRuleError extends Error {
  constructor(public code: 'AGENT_SELF_BIND' | 'THIRD_LEVEL_BLOCKED', message: string) { super(message) }
}

export function bindUserToAgent(agentUserId: number, userId: number, adminUserId: number): void {
  transaction(() => {
    if (agentUserId === userId) throw new AgentBindingRuleError('AGENT_SELF_BIND', '代理不能绑定自己')
    const parent = db.prepare('SELECT agent_user_id FROM agent_user_bindings WHERE user_id = ?').get(agentUserId) as { agent_user_id: number } | undefined
    if (parent) throw new AgentBindingRuleError('THIRD_LEVEL_BLOCKED', '该代理已经归属于其他代理，不能再绑定下级用户')
    const childCount = db.prepare('SELECT COUNT(*) count FROM agent_user_bindings WHERE agent_user_id = ?').get(userId) as { count: number }
    if (childCount.count > 0) throw new AgentBindingRuleError('THIRD_LEVEL_BLOCKED', '目标用户已有下级用户，不能再绑定为其他代理的下级')
    db.prepare('INSERT INTO agent_user_bindings (agent_user_id, user_id, created_by, created_at) VALUES (?, ?, ?, ?) ON CONFLICT(user_id) DO UPDATE SET agent_user_id = excluded.agent_user_id, created_by = excluded.created_by, created_at = excluded.created_at')
      .run(agentUserId, userId, adminUserId, nowIso())
  })
}

export function unbindUserFromAgent(agentUserId: number, userId: number): void {
  db.prepare('DELETE FROM agent_user_bindings WHERE agent_user_id = ? AND user_id = ?').run(agentUserId, userId)
}

export function listBoundUserIds(agentUserId: number): number[] {
  return (db.prepare('SELECT user_id FROM agent_user_bindings WHERE agent_user_id = ? ORDER BY created_at DESC').all(agentUserId) as Array<{ user_id: number }>).map((row) => row.user_id)
}

export function getBindingAgent(userId: number): number | null {
  const row = db.prepare('SELECT agent_user_id FROM agent_user_bindings WHERE user_id = ?').get(userId) as { agent_user_id: number } | undefined
  return row?.agent_user_id ?? null
}

export function listAgentProfileIds(): number[] {
  return (db.prepare('SELECT agent_user_id FROM agent_profiles WHERE enabled = 1 ORDER BY updated_at DESC').all() as Array<{ agent_user_id: number }>).map((row) => row.agent_user_id)
}

export function agentCounts(): Map<number, number> {
  const rows = db.prepare('SELECT agent_user_id, COUNT(*) count FROM agent_user_bindings GROUP BY agent_user_id').all() as Array<{ agent_user_id: number; count: number }>
  return new Map(rows.map((row) => [row.agent_user_id, row.count]))
}

export function enrichUsersWithAgentState<T extends { id: number }>(users: T[]): Array<T & { agent_enabled: boolean; bound_agent_id: number | null; binding_count: number }> {
  const counts = agentCounts()
  return users.map((user) => ({
    ...user,
    agent_enabled: isAgentUser(user.id),
    bound_agent_id: getBindingAgent(user.id),
    binding_count: counts.get(user.id) ?? 0
  }))
}


export function upsertAgentPortalAdminAuth(input: { user: UpstreamUser; accessToken: string; refreshToken?: string | null; expiresIn?: number; updatedBy: number }): AgentPortalAdminAuthStatus {
  const now = nowIso()
  const sessionExpires = new Date(Date.now() + 3650 * 24 * 3_600_000).toISOString()
  const tokenExpires = Date.now() + (input.expiresIn ?? 900) * 1000
  db.prepare('INSERT INTO sessions (id_hash, upstream_user_id, email, user_json, access_token_encrypted, refresh_token_encrypted, token_expires_at, created_at, last_seen_at, expires_at, revoked_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, NULL) ON CONFLICT(id_hash) DO UPDATE SET upstream_user_id = excluded.upstream_user_id, email = excluded.email, user_json = excluded.user_json, access_token_encrypted = excluded.access_token_encrypted, refresh_token_encrypted = excluded.refresh_token_encrypted, token_expires_at = excluded.token_expires_at, last_seen_at = excluded.last_seen_at, expires_at = excluded.expires_at, revoked_at = NULL')
    .run(AGENT_PORTAL_ADMIN_SESSION_HASH, input.user.id, input.user.email, JSON.stringify(input.user), encrypt(input.accessToken), input.refreshToken ? encrypt(input.refreshToken) : null, tokenExpires, now, now, sessionExpires)
  audit(input.updatedBy, 'agent.portal_admin_auth.save', String(input.user.id))
  return getAgentPortalAdminAuthStatus()
}

export function getAgentPortalAdminAuthStatus(): AgentPortalAdminAuthStatus {
  const row = db.prepare('SELECT * FROM sessions WHERE id_hash = ?').get(AGENT_PORTAL_ADMIN_SESSION_HASH) as SessionRow | undefined
  const session = sessionFromRow(row)
  if (!row || !session || session.user.role !== 'admin' || session.user.status === 'disabled') return { configured: false }
  return { configured: true, email: row.email, user: session.user, updated_at: row.last_seen_at, token_expires_at: row.token_expires_at }
}

export function clearAgentPortalAdminAuth(adminUserId: number): void {
  revokeSession(AGENT_PORTAL_ADMIN_SESSION_HASH)
  audit(adminUserId, 'agent.portal_admin_auth.clear')
}

export function findAdminSessionHashes(preferredHash?: string): string[] {
  const rows = db.prepare('SELECT * FROM sessions WHERE revoked_at IS NULL AND expires_at > ? ORDER BY CASE WHEN id_hash = ? THEN 0 WHEN id_hash = ? THEN 1 ELSE 2 END, last_seen_at DESC').all(nowIso(), preferredHash ?? '', AGENT_PORTAL_ADMIN_SESSION_HASH) as unknown as SessionRow[]
  const result: string[] = []
  for (const row of rows) {
    const session = sessionFromRow(row)
    if (session?.user.role === 'admin' && session.user.status !== 'disabled') result.push(session.idHash)
  }
  return result
}

export function findAdminSessionHash(preferredHash?: string): string | null {
  return findAdminSessionHashes(preferredHash)[0] ?? null
}

interface JobRow {
  id: string; status: JobStatus; concurrency: number; total: number; success_count: number; failed_count: number
  cancelled_count: number; cancel_requested: number; filter_snapshot_json: string | null
  created_at: string; started_at: string | null; finished_at: string | null
}
interface ItemRow {
  id: number; job_id: string; account_id: number; account_name: string; platform: string; account_type: string
  status: JobItemStatus; attempts: number; success: number | null; latency_ms: number | null; message: string | null
  error_type: string | null; started_at: string | null; finished_at: string | null
}
const mapJob = (row: JobRow): TestJob => ({ ...row, cancel_requested: bool(row.cancel_requested), filter_snapshot: row.filter_snapshot_json ? JSON.parse(row.filter_snapshot_json) as AccountFilters : null })
const mapItem = (row: ItemRow): TestJobItem => ({ ...row, success: row.success === null ? null : bool(row.success) })

export function createJob(input: { id: string; sessionHash: string; createdBy: number; concurrency: number; accounts: Account[]; filters?: AccountFilters }): TestJob {
  const createdAt = nowIso()
  transaction(() => {
    db.prepare('INSERT INTO test_jobs (id, session_hash, created_by, status, concurrency, total, filter_snapshot_json, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)')
      .run(input.id, input.sessionHash, input.createdBy, 'queued', input.concurrency, input.accounts.length, input.filters ? JSON.stringify(input.filters) : null, createdAt)
    const statement = db.prepare('INSERT INTO test_job_items (job_id, account_id, account_name, platform, account_type, status) VALUES (?, ?, ?, ?, ?, ?)')
    for (const account of input.accounts) statement.run(input.id, account.id, account.name, account.platform, account.type, 'pending')
  })
  return getJob(input.id) as TestJob
}

export function listJobs(createdBy: number, limit = 50): TestJob[] {
  const rows = db.prepare('SELECT * FROM test_jobs WHERE created_by = ? ORDER BY created_at DESC, id DESC LIMIT ?').all(createdBy, limit) as unknown as JobRow[]
  return rows.map(mapJob)
}
export function listJobsPage(createdBy: number, query: JobHistoryQuery): PaginatedResponse<TestJob> {
  const pageSize = Number.isSafeInteger(query.page_size) && query.page_size > 0 ? Math.min(500, query.page_size) : 50
  const requested = Number.isSafeInteger(query.page) && query.page > 0 ? query.page : 1
  // Count and read from the same snapshot without reserving a writer lock.
  return transaction(() => {
    const { total } = db.prepare('SELECT COUNT(*) AS total FROM test_jobs WHERE created_by = ?').get(createdBy) as { total: number }
    const pages = Math.max(1, Math.ceil(total / pageSize))
    const page = Math.min(requested, pages)
    const rows = db.prepare(
      'SELECT id, status, concurrency, total, success_count, failed_count, cancelled_count, cancel_requested, filter_snapshot_json, created_at, started_at, finished_at ' +
      'FROM test_jobs WHERE created_by = ? ORDER BY created_at DESC, id DESC LIMIT ? OFFSET ?'
    ).all(createdBy, pageSize, (page - 1) * pageSize) as unknown as JobRow[]
    return { items: rows.map(mapJob), total, page, page_size: pageSize, pages }
  }, 'DEFERRED')
}
export function getJob(id: string, createdBy?: number): TestJob | null {
  const row = createdBy === undefined
    ? db.prepare('SELECT * FROM test_jobs WHERE id = ?').get(id) as JobRow | undefined
    : db.prepare('SELECT * FROM test_jobs WHERE id = ? AND created_by = ?').get(id, createdBy) as JobRow | undefined
  return row ? mapJob(row) : null
}
const otherFailureSql = "'business_failed','http_failed','timeout','interrupted'"
const itemFilterSql: Record<JobItemFilter, string> = {
  all: '1 = 1', success: "status = 'success'", account_invalid: "status = 'account_invalid'",
  rate_limit_active: "status = 'rate_limit_active'", other_failed: "status IN (" + otherFailureSql + ")",
  pending: "status IN ('pending','running')", cancelled: "status = 'cancelled'", done: "status NOT IN ('pending','running')"
}
export function getJobCounts(id: string): JobCounts {
  const row = db.prepare('SELECT total, success_count, failed_count, cancelled_count, account_invalid_count, rate_limit_active_count, other_failed_count FROM test_jobs WHERE id = ?').get(id) as unknown as JobRow & { account_invalid_count: number; rate_limit_active_count: number; other_failed_count: number }
  const done = row.success_count + row.failed_count + row.cancelled_count
  return { success: row.success_count, account_invalid: row.account_invalid_count, rate_limit_active: row.rate_limit_active_count, other_failed: row.other_failed_count, failed: row.failed_count, pending: row.total - done, cancelled: row.cancelled_count, done }
}
export function getJobDetail(id: string, createdBy?: number, query?: JobDetailQuery): JobDetail | null {
  const job = getJob(id, createdBy)
  if (!job) return null
  const counts = getJobCounts(id)
  if (!query) {
    const items = (db.prepare('SELECT * FROM test_job_items WHERE job_id = ? ORDER BY id').all(id) as unknown as ItemRow[]).map(mapItem)
    return { ...job, items, counts }
  }
  const filter = query.filter ?? 'all'
  const filteredTotal = filter === 'all' ? job.total : counts[filter]
  const pageSize = Number.isSafeInteger(query.page_size) && query.page_size! > 0 ? Math.min(500, query.page_size!) : 100
  const pages = Math.max(1, Math.ceil(filteredTotal / pageSize))
  const page = Math.min(pages, Number.isSafeInteger(query.page) && query.page! > 0 ? query.page! : 1)
  const items = (db.prepare('SELECT * FROM test_job_items WHERE job_id = ? AND ' + itemFilterSql[filter] + ' ORDER BY id LIMIT ? OFFSET ?').all(id, pageSize, (page - 1) * pageSize) as unknown as ItemRow[]).map(mapItem)
  return { ...job, items, counts, page, page_size: pageSize, pages, filtered_total: filteredTotal, filter }
}
export function getJobSessionHash(id: string): string | null {
  const row = db.prepare('SELECT session_hash FROM test_jobs WHERE id = ?').get(id) as { session_hash: string } | undefined
  return row?.session_hash ?? null
}
export function listRunnableJobIds(): string[] {
  return (db.prepare("SELECT id FROM test_jobs WHERE status IN ('queued', 'running') ORDER BY created_at").all() as Array<{ id: string }>).map((row) => row.id)
}
export function listPendingItems(jobId: string): TestJobItem[] {
  return (db.prepare("SELECT * FROM test_job_items WHERE job_id = ? AND status = 'pending' ORDER BY id").all(jobId) as unknown as ItemRow[]).map(mapItem)
}
export function markJobRunning(id: string): void {
  db.prepare("UPDATE test_jobs SET status = 'running', started_at = COALESCE(started_at, ?) WHERE id = ?").run(nowIso(), id)
}
export function markItemRunning(id: number): void {
  db.prepare("UPDATE test_job_items SET status = 'running', attempts = attempts + 1, started_at = ?, finished_at = NULL WHERE id = ? AND status IN ('pending','running')").run(nowIso(), id)
}
function statusCounts(status: JobItemStatus): number[] {
  const invalid = Number(status === 'account_invalid'), limited = Number(status === 'rate_limit_active')
  const other = Number(['business_failed', 'http_failed', 'timeout', 'interrupted'].includes(status))
  return [Number(status === 'success'), invalid + limited + other, Number(status === 'cancelled'), invalid, limited, other]
}
export function finishItem(id: number, status: JobItemStatus, result: { success: boolean | null; latencyMs?: number; message?: string; errorType?: string }): void {
  transaction(() => {
    const previous = db.prepare('SELECT job_id, status FROM test_job_items WHERE id = ?').get(id) as { job_id: string; status: JobItemStatus } | undefined
    if (!previous) return
    db.prepare('UPDATE test_job_items SET status = ?, success = ?, latency_ms = ?, message = ?, error_type = ?, finished_at = ? WHERE id = ?')
      .run(status, result.success === null ? null : result.success ? 1 : 0, result.latencyMs ?? null, result.message?.slice(0, 2000) ?? null, result.errorType ?? null, nowIso(), id)
    const before = statusCounts(previous.status), after = statusCounts(status)
    const delta = after.map((count, index) => count - before[index]!)
    db.prepare('UPDATE test_jobs SET success_count = success_count + ?, failed_count = failed_count + ?, cancelled_count = cancelled_count + ?, account_invalid_count = account_invalid_count + ?, rate_limit_active_count = rate_limit_active_count + ?, other_failed_count = other_failed_count + ? WHERE id = ?')
      .run(...delta, previous.job_id)
  })
}
export function resetItemPending(id: number): void {
  db.prepare("UPDATE test_job_items SET status = 'pending', started_at = NULL WHERE id = ? AND status IN ('pending','running')").run(id)
}
function calibrateJobCounts(database: DatabaseSync, id: string): void {
  const rows = database.prepare('SELECT status, COUNT(*) AS count FROM test_job_items WHERE job_id = ? GROUP BY status').all(id) as Array<{ status: JobItemStatus; count: number }>
  const counts = [0, 0, 0, 0, 0, 0]
  for (const row of rows) statusCounts(row.status).forEach((value, index) => { counts[index] = counts[index]! + value * row.count })
  database.prepare('UPDATE test_jobs SET success_count = ?, failed_count = ?, cancelled_count = ?, account_invalid_count = ?, rate_limit_active_count = ?, other_failed_count = ? WHERE id = ?').run(...counts, id)
}
export function refreshJobCounts(id: string): void { calibrateJobCounts(db, id) }
export function migrateJobCounts(database: DatabaseSync = db): void {
  const columns = new Set((database.prepare('PRAGMA table_info(test_jobs)').all() as Array<{ name: string }>).map(column => column.name))
  const missing = ['account_invalid_count', 'rate_limit_active_count', 'other_failed_count'].filter(name => !columns.has(name))
  if (!missing.length) return
  database.exec('BEGIN IMMEDIATE')
  try {
    for (const name of missing) database.exec('ALTER TABLE test_jobs ADD COLUMN ' + name + ' INTEGER NOT NULL DEFAULT 0')
    for (const row of database.prepare('SELECT id FROM test_jobs').all() as Array<{ id: string }>) calibrateJobCounts(database, row.id)
    database.exec('COMMIT')
  } catch (error) { database.exec('ROLLBACK'); throw error }
}
export function requestCancel(id: string, createdBy: number): boolean {
  const result = db.prepare("UPDATE test_jobs SET cancel_requested = 1, status = 'cancelling' WHERE id = ? AND created_by = ? AND status IN ('queued','running','cancelling')").run(id, createdBy)
  return result.changes > 0
}
export function isCancelRequested(id: string): boolean {
  const row = db.prepare('SELECT cancel_requested FROM test_jobs WHERE id = ?').get(id) as { cancel_requested: number } | undefined
  return bool(row?.cancel_requested)
}
export function cancelPendingItems(id: string): void {
  db.prepare("UPDATE test_job_items SET status = 'cancelled', finished_at = ? WHERE job_id = ? AND status = 'pending'").run(nowIso(), id)
  refreshJobCounts(id)
}
export function finishJob(id: string, forcedStatus?: JobStatus): void {
  refreshJobCounts(id)
  const counts = getJobCounts(id)
  const status = forcedStatus ?? (counts.failed > 0 ? (counts.success > 0 ? 'partial_failed' : 'failed') : 'completed')
  db.prepare('UPDATE test_jobs SET status = ?, finished_at = ? WHERE id = ?').run(status, nowIso(), id)
}
export function setJobAuthRequired(id: string): void { db.prepare("UPDATE test_jobs SET status = 'auth_required' WHERE id = ?").run(id) }
export function resumeJobWithSession(id: string, sessionHash: string, createdBy: number): boolean {
  const result = db.prepare("UPDATE test_jobs SET session_hash = ?, status = 'queued', cancel_requested = 0 WHERE id = ? AND created_by = ? AND status = 'auth_required'").run(sessionHash, id, createdBy)
  if (result.changes > 0) refreshJobCounts(id)
  return result.changes > 0
}
export function resetFailedItems(id: string, createdBy: number): number {
  return transaction(() => {
    const result = db.prepare("UPDATE test_job_items SET status = 'pending', success = NULL, latency_ms = NULL, message = NULL, error_type = NULL, started_at = NULL, finished_at = NULL WHERE job_id = ? AND status IN ('account_invalid','rate_limit_active','business_failed','http_failed','timeout','interrupted') AND EXISTS (SELECT 1 FROM test_jobs WHERE id = ? AND created_by = ?)").run(id, id, createdBy)
    if (result.changes > 0) {
      db.prepare("UPDATE test_jobs SET status = 'queued', cancel_requested = 0, started_at = NULL, finished_at = NULL WHERE id = ?").run(id)
      refreshJobCounts(id)
    }
    return Number(result.changes)
  })
}
export function recoverInterruptedJobs(): void {
  transaction(() => {
    const affected = db.prepare("SELECT DISTINCT job_id AS id FROM test_job_items WHERE status = 'running'").all() as Array<{ id: string }>
    db.prepare("UPDATE test_job_items SET status = 'interrupted', success = NULL, error_type = 'INTERRUPTED', message = '插件服务重启，测试结果未知，请手动重试', finished_at = ? WHERE status = 'running'").run(nowIso())
    const cancelling = db.prepare("SELECT id FROM test_jobs WHERE status = 'cancelling'").all() as Array<{ id: string }>
    for (const job of cancelling) {
      cancelPendingItems(job.id)
      finishJob(job.id, 'cancelled')
    }
    for (const job of affected) refreshJobCounts(job.id)
    db.prepare("UPDATE test_jobs SET status = 'queued' WHERE status = 'running'").run()
    db.prepare('DELETE FROM login_challenges WHERE expires_at <= ?').run(nowIso())
  })
}
