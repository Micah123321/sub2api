import type { PlusUsageAlert, PlusUsageAlertStatus, PlusUsageTestEmailResult } from '../shared/plus-usage-alerts.js'
import { PLUS_USAGE_ALERT_COOLDOWN_MS, PLUS_USAGE_ALERT_THRESHOLD } from '../shared/plus-usage-alerts.js'
import { currentCodexUsage, usagePanelPlan } from './account-inspection.js'
import { aggregatePlusUsage } from './plus-usage-aggregation.js'
import { z } from 'zod'
import { config } from './config.js'
import { AGENT_PORTAL_ADMIN_SESSION_HASH, audit, db, getAgentPortalAdminAuthStatus, updateSessionUser } from './database.js'
import { listUsageOauthAccounts } from './plus-usage-monitor.js'
import { upstream, UpstreamError } from './upstream.js'

db.exec(`CREATE TABLE IF NOT EXISTS plus_usage_pool_alerts (
  admin_user_id INTEGER NOT NULL, window TEXT NOT NULL, sent_at TEXT NOT NULL,
  PRIMARY KEY (admin_user_id, window)
)`)

const TEST_EMAIL_COOLDOWN_MS = 60_000
db.exec('CREATE TABLE IF NOT EXISTS plus_usage_test_email (admin_user_id INTEGER PRIMARY KEY, attempted_at_ms INTEGER NOT NULL, sent_at TEXT)')
interface TestEmailRecord { attempted_at_ms: number; sent_at: string | null }
let testEmailPending = false

const state = {
  running: false, last_checked_at: null as string | null, next_run_at: null as string | null,
  scanned_count: 0, matched_windows: 0, sent_windows: 0, last_error: null as string | null
}
let started = false
let timer: ReturnType<typeof setTimeout> | null = null
let pending: Promise<PlusUsageAlertStatus> | null = null

export function getPlusUsageAlertStatus(): PlusUsageAlertStatus {
  const auth = getAgentPortalAdminAuthStatus()
  const last = auth.user ? db.prepare("SELECT MAX(created_at) AS sent_at FROM audit_logs WHERE action = 'plus.usage_alerts.sent' AND admin_user_id = ?").get(auth.user.id) as { sent_at: string | null } : null
  const test = auth.user ? db.prepare('SELECT attempted_at_ms, sent_at FROM plus_usage_test_email WHERE admin_user_id = ?').get(auth.user.id) as unknown as TestEmailRecord | undefined : undefined
  return { ...state, last_test_sent_at: test?.sent_at ?? null,
    test_email_cooldown_seconds: test ? Math.max(0, Math.ceil((test.attempted_at_ms + TEST_EMAIL_COOLDOWN_MS - Date.now()) / 1000)) : 0, enabled: config.plusUsageAlertsEnabled, interval_ms: config.plusUsageAlertsIntervalMs,
    threshold_percent: PLUS_USAGE_ALERT_THRESHOLD, reminder_cooldown_ms: PLUS_USAGE_ALERT_COOLDOWN_MS, recipient_email: auth.email ?? null, last_sent_at: last?.sent_at ?? null }
}

export async function sendPlusUsageTestEmail(requestedBy: number): Promise<PlusUsageTestEmailResult> {
  const cooldown = () => new UpstreamError('请稍后再试，测试邮件每 60 秒可发送一次。', 429, 'TEST_EMAIL_COOLDOWN')
  if (testEmailPending) throw cooldown()
  testEmailPending = true
  try {
    if (!getAgentPortalAdminAuthStatus().configured) throw new UpstreamError('请先保存管理员读取授权。', 503, 'ADMIN_SESSION_REQUIRED')
    const user = await upstream.currentUser(AGENT_PORTAL_ADMIN_SESSION_HASH)
    if (user.role !== 'admin' || user.status !== 'active') throw new UpstreamError('管理员读取授权已失效，请重新保存。', 403, 'ADMIN_REQUIRED')
    updateSessionUser(AGENT_PORTAL_ADMIN_SESSION_HASH, user)
    if (!z.string().email().safeParse(user.email).success) throw new UpstreamError('请为管理员账号设置有效邮箱。', 503, 'ADMIN_EMAIL_REQUIRED')
    const now = Date.now()
    // The conditional write keeps the cooldown valid across restarts and concurrent processes.
    const claim = db.prepare('INSERT INTO plus_usage_test_email (admin_user_id, attempted_at_ms) VALUES (?, ?) ON CONFLICT(admin_user_id) DO UPDATE SET attempted_at_ms = excluded.attempted_at_ms WHERE plus_usage_test_email.attempted_at_ms <= ? RETURNING admin_user_id')
      .get(user.id, now, now - TEST_EMAIL_COOLDOWN_MS)
    if (!claim) throw cooldown()
    audit(requestedBy, 'plus.usage_alerts.test_requested', String(user.id))
    const mail = await upstream.mailDeliverySettings(AGENT_PORTAL_ADMIN_SESSION_HASH)
    if (!mail.configured) throw new UpstreamError('请先在主站系统设置中配置 SMTP。', 503, 'EMAIL_NOT_CONFIGURED')
    await upstream.sendTestEmail(AGENT_PORTAL_ADMIN_SESSION_HASH, user.email, mail.useTls)
    const sentAt = new Date().toISOString()
    db.prepare('UPDATE plus_usage_test_email SET sent_at = ? WHERE admin_user_id = ?').run(sentAt, user.id)
    audit(requestedBy, 'plus.usage_alerts.test_sent', String(user.id))
    return { sent_at: sentAt, recipient_email: user.email, message: '已提交到邮件服务器，请查收管理员邮箱。' }
  } catch (error) {
    const known = error instanceof UpstreamError && ['TEST_EMAIL_COOLDOWN', 'ADMIN_SESSION_REQUIRED', 'ADMIN_REQUIRED', 'ADMIN_EMAIL_REQUIRED', 'EMAIL_NOT_CONFIGURED'].includes(error.code ?? '')
    if (known) throw error
    const denied = error instanceof UpstreamError && [401, 403, 423].includes(error.status)
    const code = denied ? 'ADMIN_SESSION_REQUIRED' : 'EMAIL_DELIVERY_FAILED'
    audit(requestedBy, 'plus.usage_alerts.test_error', undefined, { code })
    throw new UpstreamError(denied ? '请在主站确认管理员权限并重新保存读取授权。' : '测试邮件发送失败，请检查主站邮件配置，60 秒后重试。', denied ? 503 : 502, code)
  } finally { testEmailPending = false }
}

function scheduleAfter(ms: number): void {
  if (!started || !config.plusUsageAlertsEnabled) return
  state.next_run_at = new Date(Date.now() + ms).toISOString()
  timer = setTimeout(() => { timer = null; void runPlusUsageAlertsOnce() }, ms)
  timer.unref()
}

function errorCode(error: unknown): string {
  if (error instanceof UpstreamError) {
    if (error.status === 404) return 'ALERT_ENDPOINT_UNAVAILABLE'
    if (error.status === 401) return 'ADMIN_SESSION_REQUIRED'
    if (error.status === 403) return 'ADMIN_REQUIRED'
    const reasons: Record<string, string> = { EMAIL_NOT_CONFIGURED: 'EMAIL_NOT_CONFIGURED',
      PLUS_USAGE_ALERT_SEND_FAILED: 'EMAIL_DELIVERY_FAILED', PLUS_USAGE_ALERT_RECIPIENT_INVALID: 'ADMIN_EMAIL_REQUIRED' }
    if (error.reason && reasons[error.reason]) return reasons[error.reason]!
    if (['ADMIN_SESSION_REQUIRED', 'ADMIN_REQUIRED', 'ADMIN_EMAIL_REQUIRED', 'EMAIL_NOT_CONFIGURED', 'EMAIL_DELIVERY_FAILED'].includes(error.code ?? '')) return error.code!
  }
  return 'ALERT_CHECK_FAILED'
}

async function checkUsage(): Promise<PlusUsageAlertStatus> {
  if (timer) clearTimeout(timer)
  timer = null
  Object.assign(state, { running: true, last_checked_at: new Date().toISOString(), next_run_at: null,
    scanned_count: 0, matched_windows: 0, sent_windows: 0, last_error: null })
  try {
    const hash = AGENT_PORTAL_ADMIN_SESSION_HASH
    if (!getAgentPortalAdminAuthStatus().configured) throw new UpstreamError('Admin authorization missing', 503, 'ADMIN_SESSION_REQUIRED')
    const user = await upstream.currentUser(hash)
    if (user.role !== 'admin' || user.status !== 'active') throw new UpstreamError('Admin authorization required', 403, 'ADMIN_REQUIRED')
    updateSessionUser(hash, user)
    if (!user.email || !/^[^\s@]+@[^\s@]+\.[^\s@]+$/.test(user.email)) throw new UpstreamError('Admin email missing', 503, 'ADMIN_EMAIL_REQUIRED')
    const accounts = await listUsageOauthAccounts(hash)
    state.scanned_count = accounts.length
    const now = Date.now()
    const summary = aggregatePlusUsage(accounts.map(account => {
      const { used5h, used7d } = currentCodexUsage(account, now)
      return { plan_type: usagePanelPlan(account)!, used_5h_percent: used5h, used_7d_percent: used7d }
    }), true)
    const alerts: PlusUsageAlert[] = []
    for (const usage of [summary.fiveHour, summary.sevenDay]) {
      if (usage.used_percent === null || !Number.isFinite(usage.used_percent) || usage.used_percent < PLUS_USAGE_ALERT_THRESHOLD) continue
      alerts.push({ ...usage, used_percent: usage.used_percent })
    }
    state.matched_windows = alerts.length
    const last = db.prepare('SELECT MAX(sent_at) AS sent_at FROM plus_usage_pool_alerts WHERE admin_user_id = ?').get(user.id) as { sent_at: string | null }
    const cooldownExpired = last.sent_at === null || Date.now() - Date.parse(last.sent_at) >= PLUS_USAGE_ALERT_COOLDOWN_MS
    if (alerts.length && cooldownExpired) {
      await upstream.sendPlusUsageAlerts(hash, alerts)
      const sentAt = new Date().toISOString()
      const save = db.prepare('INSERT INTO plus_usage_pool_alerts (admin_user_id, window, sent_at) VALUES (?, ?, ?) ON CONFLICT(admin_user_id, window) DO UPDATE SET sent_at = excluded.sent_at')
      // Both windows share one persisted hourly limit for this administrator.
      db.exec('BEGIN IMMEDIATE')
      try {
        for (const alert of alerts) save.run(user.id, alert.window, sentAt)
        db.exec('COMMIT')
      } catch (error) { db.exec('ROLLBACK'); throw error }
      state.sent_windows = alerts.length
      audit(user.id, 'plus.usage_alerts.sent', undefined, { scope: 'pool', windows: alerts.length })
    }
    audit(null, 'plus.usage_alerts.run', undefined, { scanned: state.scanned_count, matched: state.matched_windows, sent: state.sent_windows })
  } catch (error) {
    state.last_error = errorCode(error)
    audit(null, 'plus.usage_alerts.error', undefined, { code: state.last_error })
  } finally {
    state.running = false
    scheduleAfter(config.plusUsageAlertsIntervalMs)
  }
  return getPlusUsageAlertStatus()
}

export function runPlusUsageAlertsOnce(): Promise<PlusUsageAlertStatus> {
  if (!config.plusUsageAlertsEnabled) return Promise.resolve(getPlusUsageAlertStatus())
  if (!pending) pending = checkUsage().finally(() => { pending = null })
  return pending
}

export function startPlusUsageAlertsScheduler(): void {
  if (started) return
  started = true
  scheduleAfter(config.plusUsageAlertsStartDelayMs)
}

export async function stopPlusUsageAlertsScheduler(): Promise<void> {
  started = false
  if (timer) clearTimeout(timer)
  timer = null
  state.next_run_at = null
  await pending
}
