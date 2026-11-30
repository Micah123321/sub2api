import type { Account, BulkAccountUpdatePayload } from '../shared/types.js'
import { codexPlan, codexWindowResetAt, isExpiredPlusAccount } from './account-inspection.js'
import { config } from './config.js'
import { AGENT_PORTAL_ADMIN_SESSION_HASH, audit, getAgentPortalAdminAuthStatus, updateSessionUser } from './database.js'
import { upstream, UpstreamError } from './upstream.js'

const planKeys = ['plan_type', 'chatgpt_plan_type', 'subscription_tier', 'subscription_type']
const plusLabel = /(^|\s)plus(?=\s|$)/gi
export function removePlusLabel(name: string): string {
  return name.replace(plusLabel, '$1').replace(/\s{2,}/g, ' ').trim()
}

export function needsPlusExpiryReconciliation(account: Account, now = Date.now()): boolean {
  if (isExpiredPlusAccount(account, now)) return true
  // Token refresh may already have corrected the tier, leaving the name/models stale.
  if (account.platform !== 'openai' || account.type !== 'oauth' || account.parent_account_id != null || codexPlan(account) !== 'free') return false
  const reset = codexWindowResetAt(account, '7d', now)
  return /(^|\s)plus(?=\s|$)/i.test(account.name) && reset !== null && reset > now + 7 * 86_400_000
}

export function freeAccountPatch(account: Account): BulkAccountUpdatePayload {
  const credentials: Record<string, unknown> = { plan_type: 'free', model_mapping: Object.fromEntries(config.plusExpiryFreeModels.map(model => [model, model])) }
  const extra: Record<string, unknown> = {}
  for (const key of planKeys) {
    if (account.credentials && key in account.credentials) credentials[key] = 'free'
    if (account.extra && key in account.extra) extra[key] = 'free'
  }
  return { account_ids: [account.id], name: removePlusLabel(account.name) || 'account-' + account.id, credentials,
    ...(Object.keys(extra).length ? { extra } : {}) }
}

const state = {
  enabled: config.plusExpiryEnabled, running: false, interval_ms: config.plusExpiryIntervalMs,
  last_started_at: null as string | null, last_finished_at: null as string | null, next_run_at: null as string | null,
  scanned_count: 0, matched_count: 0, success_count: 0, failed_count: 0, skipped_count: 0,
  last_error: null as string | null, failures: [] as Array<{ account_id: number; code: string }>
}
let timer: ReturnType<typeof setTimeout> | null = null
let started = false
let pending: Promise<typeof state> | null = null

function scheduleAfter(ms: number): void {
  if (!started || !state.enabled) return
  state.next_run_at = new Date(Date.now() + ms).toISOString()
  timer = setTimeout(() => { void runPlusExpiryOnce() }, ms)
}
export function getPlusExpiryState() { return { ...state, failures: state.failures.map(item => ({ ...item })) } }

async function reconcile(): Promise<typeof state> {
  if (timer) clearTimeout(timer)
  timer = null
  Object.assign(state, { running: true, last_started_at: new Date().toISOString(), last_finished_at: null, next_run_at: null,
    scanned_count: 0, matched_count: 0, success_count: 0, failed_count: 0, skipped_count: 0, last_error: null, failures: [] })
  try {
    const hash = AGENT_PORTAL_ADMIN_SESSION_HASH
    if (!getAgentPortalAdminAuthStatus().configured) throw new UpstreamError('Admin authorization missing', 503, 'ADMIN_SESSION_REQUIRED')
    const user = await upstream.currentUser(hash)
    if (user.role !== 'admin' || user.status === 'disabled') throw new UpstreamError('Admin authorization required', 403, 'ADMIN_REQUIRED')
    updateSessionUser(hash, user)
    const accounts = new Map<number, Account>()
    for (let page = 1, pages = 1; page <= pages; page += 1) {
      const result = await upstream.listAccounts(hash, new URLSearchParams({ page: String(page), page_size: '100', platform: 'openai', type: 'oauth' }))
      for (const account of result.items) accounts.set(account.id, account)
      pages = result.pages
    }
    const targets = [...accounts.values()].filter(account => needsPlusExpiryReconciliation(account))
    state.scanned_count = accounts.size
    state.matched_count = targets.length
    for (const target of targets) {
      try {
        // Re-read just before writing; a renewal or manual correction invalidates the scan.
        const account = await upstream.getAccount(hash, target.id)
        if (!needsPlusExpiryReconciliation(account)) { state.skipped_count += 1; continue }
        const patch = freeAccountPatch(account)
        const metadata = { reason: '7d_reset_exceeds_seven_days', reset_at: codexWindowResetAt(account, '7d'),
          before: { name: account.name, plan: codexPlan(account), model_mapping: account.credentials?.model_mapping ?? null },
          after: { name: patch.name, plan: 'free', model_mapping: patch.credentials!.model_mapping } }
        audit(null, 'plus.expiry.prepare', String(account.id), metadata)
        // Bulk update merges only these credential keys, preserving tokens and other settings.
        const result = await upstream.bulkUpdateAccounts(hash, patch)
        if (result.success !== 1 || result.failed !== 0) throw new UpstreamError('Account update failed', 502, 'UPDATE_FAILED')
        const updated = await upstream.getAccount(hash, account.id)
        const mapping = updated.credentials?.model_mapping
        if (codexPlan(updated) !== 'free' || updated.name !== patch.name || !mapping || typeof mapping !== 'object'
          || JSON.stringify(Object.entries(mapping).sort()) !== JSON.stringify(Object.entries(patch.credentials!.model_mapping as Record<string, string>).sort())) {
          throw new UpstreamError('Account verification failed', 502, 'VERIFY_FAILED')
        }
        state.success_count += 1
        audit(null, 'plus.expiry.applied', String(account.id), metadata)
      } catch (error) {
        state.failed_count += 1
        const code = error instanceof UpstreamError ? error.code ?? 'UPSTREAM_ERROR' : 'RECONCILE_FAILED'
        if (state.failures.length < 20) state.failures.push({ account_id: target.id, code })
        audit(null, 'plus.expiry.failed', String(target.id), { code })
      }
    }
    audit(null, 'plus.expiry.run', undefined, { scanned: state.scanned_count, matched: state.matched_count, success: state.success_count, failed: state.failed_count })
  } catch (error) {
    state.last_error = error instanceof UpstreamError ? error.code ?? 'UPSTREAM_ERROR' : 'RECONCILE_FAILED'
    audit(null, 'plus.expiry.error', undefined, { code: state.last_error })
  } finally {
    state.running = false
    state.last_finished_at = new Date().toISOString()
    scheduleAfter(state.interval_ms)
  }
  return getPlusExpiryState()
}

export function runPlusExpiryOnce(): Promise<typeof state> {
  if (!state.enabled) return Promise.resolve(getPlusExpiryState())
  if (!pending) pending = reconcile().finally(() => { pending = null })
  return pending
}
export function startPlusExpiryScheduler(): void {
  if (started) return
  started = true
  scheduleAfter(config.plusExpiryStartDelayMs)
}
export function stopPlusExpiryScheduler(): void {
  started = false
  if (timer) clearTimeout(timer)
  timer = null
  state.next_run_at = null
}
