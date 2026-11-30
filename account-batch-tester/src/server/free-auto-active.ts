import type { Account, FreeAutoActiveStatus } from '../shared/types.js'
import { isFreeZeroSevenDayUsageAccount } from './account-inspection.js'
import { config } from './config.js'
import { AGENT_PORTAL_ADMIN_SESSION_HASH, audit, getAgentPortalAdminAuthStatus, listRecentFreeAutoActiveAccountIds, recordFreeAutoActiveRun, updateSessionUser } from './database.js'
import { upstream, UpstreamError } from './upstream.js'

type FreeAutoActiveState = FreeAutoActiveStatus

const MAX_FAILURES = 20
const state: FreeAutoActiveState = {
  enabled: config.freeAutoActiveEnabled,
  running: false,
  interval_ms: config.freeAutoActiveIntervalMs,
  cooldown_ms: config.freeAutoActiveCooldownMs,
  model: config.FREE_AUTO_ACTIVE_MODEL,
  context_chars: config.freeAutoActiveContextChars,
  last_started_at: null,
  last_finished_at: null,
  next_run_at: null,
  scanned_count: 0,
  matched_count: 0,
  cooldown_skipped_count: 0,
  success_count: 0,
  failed_count: 0,
  skipped_reason: null,
  last_error: null,
  failures: []
}
let timer: ReturnType<typeof setTimeout> | null = null
let started = false

function isoAfter(ms: number): string { return new Date(Date.now() + ms).toISOString() }
function scheduleAfter(ms: number): void {
  if (!state.enabled) return
  state.next_run_at = isoAfter(ms)
  timer = setTimeout(() => { void runFreeAutoActiveOnce() }, ms)
}

function autoActivePrompt(chars: number): string {
  const seed = 'usage refresh sentinel '
  const targetChars = Math.max(4000, Math.min(200000, chars))
  const repeats = Math.ceil(targetChars / seed.length)
  return seed.repeat(repeats).slice(0, targetChars)
}

async function listAllAccounts(sessionHash: string): Promise<Account[]> {
  const result: Account[] = []
  let page = 1
  let pages = 1
  do {
    const params = new URLSearchParams({ page: String(page), page_size: '100', platform: 'openai', type: 'oauth' })
    const response = await upstream.listAccounts(sessionHash, params)
    result.push(...response.items)
    pages = response.pages
    page += 1
  } while (page <= pages)
  return result
}

async function assertPortalAdminAuth(): Promise<string> {
  const status = getAgentPortalAdminAuthStatus()
  if (!status.configured) throw new UpstreamError('未配置代理看板读取授权，无法执行 Free 自动活跃', 503, 'ADMIN_SESSION_REQUIRED')
  const user = await upstream.currentUser(AGENT_PORTAL_ADMIN_SESSION_HASH)
  if (user.role !== 'admin' || user.status === 'disabled') throw new UpstreamError('代理看板读取授权不是可用管理员，无法执行 Free 自动活跃', 403, 'ADMIN_REQUIRED')
  updateSessionUser(AGENT_PORTAL_ADMIN_SESSION_HASH, user)
  return AGENT_PORTAL_ADMIN_SESSION_HASH
}

async function runLimited<T>(items: T[], concurrency: number, worker: (item: T) => Promise<void>): Promise<void> {
  let cursor = 0
  const workers = Array.from({ length: Math.min(concurrency, items.length) }, async () => {
    while (cursor < items.length) {
      const item = items[cursor++]!
      await worker(item)
    }
  })
  await Promise.all(workers)
}

export async function runFreeAutoActiveOnce(): Promise<FreeAutoActiveState> {
  if (!state.enabled) return getFreeAutoActiveState()
  if (state.running) return getFreeAutoActiveState()
  if (timer) { clearTimeout(timer); timer = null }
  state.running = true
  state.last_started_at = new Date().toISOString()
  state.last_finished_at = null
  state.next_run_at = null
  state.scanned_count = 0
  state.matched_count = 0
  state.cooldown_skipped_count = 0
  state.success_count = 0
  state.failed_count = 0
  state.skipped_reason = null
  state.last_error = null
  state.failures = []
  try {
    const sessionHash = await assertPortalAdminAuth()
    const accounts = await listAllAccounts(sessionHash)
    const candidates = accounts.filter(isFreeZeroSevenDayUsageAccount)
    const cooldownSince = new Date(Date.now() - state.cooldown_ms).toISOString()
    const recentlyRun = listRecentFreeAutoActiveAccountIds(cooldownSince)
    const targets = candidates.filter((account) => !recentlyRun.has(account.id))
    state.scanned_count = accounts.length
    state.cooldown_skipped_count = candidates.length - targets.length
    state.matched_count = targets.length
    if (candidates.length === 0) state.skipped_reason = '没有 Free 且 7d 用量为 0% 的节点'
    else if (targets.length === 0) state.skipped_reason = '命中的 Free 0% 节点均在 48 小时冷却内'
    const prompt = autoActivePrompt(state.context_chars)
    await runLimited(targets, config.FREE_AUTO_ACTIVE_CONCURRENCY, async (account) => {
      try {
        const result = await upstream.testAccount(sessionHash, account.id, undefined, { modelId: state.model, prompt, mode: 'default' })
        recordFreeAutoActiveRun({ accountId: account.id, accountName: account.name, success: result.success, message: result.message })
        if (result.success) state.success_count += 1
        else {
          state.failed_count += 1
          if (state.failures.length < MAX_FAILURES) state.failures.push({ account_id: account.id, account_name: account.name, message: result.message })
        }
      } catch (error) {
        state.failed_count += 1
        const message = error instanceof Error ? error.message : '测试失败'
        recordFreeAutoActiveRun({ accountId: account.id, accountName: account.name, success: false, message })
        if (state.failures.length < MAX_FAILURES) state.failures.push({ account_id: account.id, account_name: account.name, message })
      }
    })
    audit(null, 'free.auto_active.run', undefined, { scanned: state.scanned_count, matched: state.matched_count, cooldown_skipped: state.cooldown_skipped_count, success: state.success_count, failed: state.failed_count, model: state.model })
  } catch (error) {
    state.last_error = error instanceof Error ? error.message : 'Free 自动活跃执行失败'
    audit(null, 'free.auto_active.error', undefined, { message: state.last_error })
  } finally {
    state.running = false
    state.last_finished_at = new Date().toISOString()
    scheduleAfter(state.interval_ms)
  }
  return getFreeAutoActiveState()
}

export function startFreeAutoActiveScheduler(): void {
  if (started) return
  started = true
  if (!state.enabled) return
  scheduleAfter(config.freeAutoActiveStartDelayMs)
}

export function stopFreeAutoActiveScheduler(): void {
  if (timer) clearTimeout(timer)
  timer = null
  state.next_run_at = null
  started = false
}

export function getFreeAutoActiveState(): FreeAutoActiveState {
  return { ...state, failures: state.failures.map((failure) => ({ ...failure })) }
}
