import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import type { Account, UpstreamUser } from '../src/shared/types.js'
import { buildApp } from '../src/server/app.js'
import { createSession, db, getSession } from '../src/server/database.js'
import { decrypt, encrypt } from '../src/server/crypto.js'
import { config } from '../src/server/config.js'
import { cancelTrialScan, exportTrialTokens, getTrialScan, latestTrialScan, recoverTrialScans, startTrialScan, stopTrialScans, waitForTrialScan } from '../src/server/free-trial-scans.js'
import { checkFreeTrial, freeTrialClient, parseTrialEligibility } from '../src/server/free-trial-check.js'
import { upstream } from '../src/server/upstream.js'
import { api } from '../src/web/api.js'

const admin: UpstreamUser = { id: 2001, email: 'trial-admin@example.com', username: 'trial', role: 'admin', status: 'active' }
const fixtureExpiry = Math.floor(Date.now() / 1000) + 3600
const token = (id: string, exp = fixtureExpiry) => 'header.' + Buffer.from(JSON.stringify({ exp, 'https://api.openai.com/auth': { chatgpt_account_id: id } })).toString('base64url') + '.SECRET_FIXTURE'
const data = (id: string, percentage: unknown = 100, plan = 'free') => ({ accounts: { [id]: { account: { account_id: id, plan_type: plan }, entitlement: { subscription_plan: plan === 'free' ? 'chatgptfreeplan' : 'chatgptplusplan', has_active_subscription: false }, eligible_promo_campaigns: { plus: { id: 'campaign-fixture', metadata: { title: 'Plus trial', discount: { percentage } } } } } } })
const row = (id: number, overrides: Partial<Account> = {}): Account => ({ id, name: 'account-' + id, platform: 'openai', type: 'oauth', status: 'active', schedulable: true, credentials: { plan_type: 'free' }, ...overrides })
const trialDefaults = { FREE_TRIAL_CONCURRENCY: config.FREE_TRIAL_CONCURRENCY, FREE_TRIAL_MAX_CONCURRENCY: config.FREE_TRIAL_MAX_CONCURRENCY }
const delay = () => new Promise<void>(resolve => setTimeout(resolve, 2))
function sessionHash(owner: number): string {
  return getSession(createSession({ user: { ...admin, id: owner }, accessToken: 'ADMIN_FIXTURE', expiresIn: 3600 }))!.idHash
}
let sid = '', hash = ''
beforeEach(() => {
  db.exec('DELETE FROM free_trial_scans')
  sid = createSession({ user: admin, accessToken: 'ADMIN_FIXTURE', expiresIn: 3600 })
  hash = getSession(sid)!.idHash
  vi.spyOn(upstream, 'currentUser').mockResolvedValue(admin)
})
afterEach(async () => { await stopTrialScans(); Object.assign(config, trialDefaults); vi.restoreAllMocks(); vi.useRealTimers() })
function fixtures(accounts: Account[]) {
  const store = new Map(accounts.map(account => [account.id, account]))
  vi.spyOn(upstream, 'getAccount').mockImplementation(async (_hash, id) => store.get(id)!)
  const exported = vi.spyOn(upstream, 'exportAccountData').mockImplementation(async (_hash, ids) => ({ accounts: ids.map(id => ({ name: 'duplicate-name', platform: 'openai', type: 'oauth', credentials: { access_token: token('chat-' + id), chatgpt_account_id: 'chat-' + id } })) }))
  const client = vi.spyOn(freeTrialClient, 'request').mockImplementation(async input => ({ http_status: 200, data: data(input.account_id) }))
  const marked = vi.spyOn(upstream, 'markAccountError').mockImplementation(async (_hash, id) => ({ ...store.get(id)!, status: 'error' }))
  return { store, exported, client, marked }
}

describe('zero-cost promotion classification', () => {
  it('requires a Free personal account and an explicit 100 percent discount', () => {
    expect(parseTrialEligibility(data('personal'), 'personal').status).toBe('eligible')
    for (const value of [0, 50, 99.9]) expect(parseTrialEligibility(data('personal', value), 'personal').status).toBe('ineligible')
    expect(parseTrialEligibility(data('personal', '100'), 'personal').status).toBe('eligible')
    for (const value of [null, '', 'unknown', 101, -1]) expect(parseTrialEligibility(data('personal', value), 'personal').status).toBe('error')
    expect(parseTrialEligibility(data('personal', 100, 'plus'), 'personal').status).toBe('ineligible')
    const active = data('personal'); active.accounts.personal!.entitlement.has_active_subscription = true
    expect(parseTrialEligibility(active, 'personal').status).toBe('ineligible')
  })
  it('uses the current Free tier even when inactive historical entitlement still says Plus', () => {
    const historical = data('personal')
    historical.accounts.personal!.entitlement.subscription_plan = 'chatgptplusplan'
    expect(parseTrialEligibility(historical, 'personal').status).toBe('eligible')
    delete (historical.accounts.personal! as { eligible_promo_campaigns?: unknown }).eligible_promo_campaigns
    expect(parseTrialEligibility(historical, 'personal')).toMatchObject({ status: 'ineligible', message: '无 Plus 试用资格' })
    const paid = data('personal', 100, 'plus'); paid.accounts.personal!.entitlement.subscription_plan = 'chatgptfreeplan'
    expect(parseTrialEligibility(paid, 'personal').status).toBe('ineligible')
  })
  it('does not pick a different workspace campaign or infer eligibility from JWT tier', () => {
    expect(parseTrialEligibility(data('workspace'), 'personal').status).toBe('error')
    expect(parseTrialEligibility({ accounts: { default: data('workspace').accounts.workspace } }, 'personal').status).toBe('error')
    expect(parseTrialEligibility({ accounts: { default: data('personal').accounts.personal } }, 'personal').status).toBe('eligible')
    expect(parseTrialEligibility({ accounts: { a: data('a').accounts.a, b: data('b').accounts.b } }).status).toBe('error')
    expect(parseTrialEligibility({}).status).toBe('error')
    const no = data('personal'); delete (no.accounts.personal as { eligible_promo_campaigns?: unknown }).eligible_promo_campaigns
    expect(parseTrialEligibility(no, 'personal').status).toBe('ineligible')
    const missing = data('personal'); delete (missing.accounts.personal!.eligible_promo_campaigns.plus.metadata as { discount?: unknown }).discount
    expect(parseTrialEligibility(missing, 'personal').status).toBe('error')
  })
  it('keeps expired tokens, forbidden, rate-limited and transport failures separate from no trial', async () => {
    const client = vi.spyOn(freeTrialClient, 'request')
    const signal = new AbortController().signal
    expect((await checkFreeTrial(token('a', 1), '', undefined, signal)).status).toBe('error')
    expect(client).not.toHaveBeenCalled()
    for (const result of [{ http_status: 401 }, { http_status: 403 }, { http_status: 429 }, { http_status: 500 }, { error: 'NETWORK_ERROR' }, { error: 'PRIVATE_TOKEN_FIXTURE' }, { http_status: 200, data: '<html>' }]) {
      client.mockResolvedValueOnce(result)
      const checked = await checkFreeTrial(token('a'), '', undefined, signal)
      expect(checked.status).toBe('error');expect(JSON.stringify(checked)).not.toContain('PRIVATE_TOKEN_FIXTURE')
    }
  })
})

describe('Team trial classification', () => {
  const campaigns = (plus: unknown, team: unknown) => {
    const response = data('personal')
    Object.assign(response.accounts.personal!.eligible_promo_campaigns, { plus, team })
    return response
  }
  const promo = (percentage: unknown = 100) => ({ id: 'team-campaign', metadata: { title: 'Team offer', discount: { percentage }, duration: { num_periods: 1, period: 'month' } } })
  it('classifies only the selected plan and displays the explicit free period', () => {
    const response = campaigns(promo(100), promo(50))
    expect(parseTrialEligibility(response, 'personal').status).toBe('eligible')
    expect(parseTrialEligibility(response, 'personal', 'team').status).toBe('ineligible')
    Object.assign(response.accounts.personal!.eligible_promo_campaigns, { plus: promo(50), team: promo('100') })
    expect(parseTrialEligibility(response, 'personal').status).toBe('ineligible')
    expect(parseTrialEligibility(response, 'personal', 'team')).toMatchObject({ status: 'eligible', campaign_id: 'team-campaign', message: 'Team：免费/1个月', offer_title: 'Team offer' })
  })
  it('does not round near-free decimal strings into a free offer', () => {
    expect(parseTrialEligibility(campaigns(promo(), promo('99.999999999999999')), 'personal', 'team').status).toBe('ineligible')
    expect(parseTrialEligibility(campaigns(promo(), promo('0x64')), 'personal', 'team').status).toBe('error')
    expect(parseTrialEligibility(campaigns(promo(), promo('100.00')), 'personal', 'team').status).toBe('eligible')
  })
  it('recognizes Team plan aliases and metadata without borrowing Business or Plus offers', () => {
    for (const [key, campaign] of [['chatgptteamplan', promo()], ['offer-key', { ...promo(), metadata: { ...promo().metadata, plan_name: 'ChatGPT_Team_Plan' } }]] as const) {
      const response = data('personal')
      Object.assign(response.accounts.personal!, { eligible_promo_campaigns: { [key]: campaign } })
      expect(parseTrialEligibility(response, 'personal', 'team').status).toBe('eligible')
    }
    const response = campaigns(promo(), { ...promo(), metadata: { ...promo().metadata, plan_name: 'business' } })
    expect(parseTrialEligibility(response, 'personal', 'team').status).toBe('ineligible')
    expect(parseTrialEligibility(campaigns(promo(), null), 'personal', 'team').status).toBe('ineligible')
  })
  it('retains unknown results for malformed Team discounts and rejects other workspaces', () => {
    for (const team of [true, 'trial', { id: 'offer' }, { metadata: {} }, promo(null), promo(false), promo(101)]) {
      expect(parseTrialEligibility(campaigns(promo(), team), 'personal', 'team').status).toBe('error')
    }
    expect(parseTrialEligibility(campaigns(promo(), promo()), 'other', 'team').status).toBe('error')
    const response = campaigns(promo(), promo()); response.accounts.personal!.account.plan_type = 'team'
    expect(parseTrialEligibility(response, 'personal', 'team').status).toBe('ineligible')
  })
})

describe('background scans and bound token export', () => {
  it('persists the Team scan plan and exports only Team hits through the HTTP API', async () => {
    const { client } = fixtures([row(1), row(2)])
    client.mockImplementation(async input => {
      const response = data(input.account_id)
      Object.assign(response.accounts[input.account_id]!.eligible_promo_campaigns, { team: { id: 'team-only', metadata: { discount: { percentage: input.account_id === 'chat-1' ? 100 : 50 }, duration: { num_periods: 1, period: 'month' } } } })
      return { http_status: 200, data: response }
    })
    const app = await buildApp()
    try {
      const created = await app.inject({ method: 'POST', url: '/api/accounts/trial-scans', cookies: { sid }, payload: { account_ids: [1, 2], plan: 'team' } })
      expect(created.statusCode).toBe(202)
      const id = created.json().id; await waitForTrialScan(id)
      expect(getTrialScan(id, admin.id)).toMatchObject({ plan: 'team', status: 'completed', total: 2, eligible: 1, ineligible: 1 })
      expect(latestTrialScan(admin.id)?.plan).toBe('team')
      expect(exportTrialTokens(id, admin.id)).toEqual({ tokens: [token('chat-1')], missing: [], total: 1 })
      const invalid = await app.inject({ method: 'POST', url: '/api/accounts/trial-scans', cookies: { sid }, payload: { account_ids: [1], plan: 'business' } })
      expect(invalid.statusCode).toBe(400)
      const legacy = await app.inject({ method: 'POST', url: '/api/accounts/trial-scans', cookies: { sid }, payload: { account_ids: [1] } })
      expect(legacy.json().plan).toBe('plus'); await waitForTrialScan(legacy.json().id)
    } finally { await app.close() }
  })
  it('re-reads selected IDs, skips non-Free and shadow accounts and encrypts only matching tokens', async () => {
    const { exported, client } = fixtures([row(1), row(2), row(3, { credentials: { plan_type: 'plus' } }), row(4, { parent_account_id: 9 }), row(5, { platform: 'anthropic' })])
    client.mockImplementation(async input => ({ http_status: 200, data: data(input.account_id, input.account_id === 'chat-1' ? 100 : 50) }))
    const job = startTrialScan(hash, admin.id, [1, 2, 3, 4, 5, 1])
    await waitForTrialScan(job.id)
    const done = getTrialScan(job.id, admin.id)
    expect(done).toMatchObject({ status: 'completed', total: 5, processed: 5, eligible: 1, ineligible: 1, errors: 0, skipped: 3 })
    expect(exported.mock.calls.map(call => call[1])).toEqual([[1], [2]])
    expect(client).toHaveBeenCalledTimes(2)
    expect(JSON.stringify(done)).not.toContain('SECRET_FIXTURE')
    const stored = db.prepare('SELECT tokens_encrypted, snapshot_json FROM free_trial_scans WHERE id = ?').get(job.id) as { tokens_encrypted: string; snapshot_json: string }
    expect(JSON.stringify(stored)).not.toContain('SECRET_FIXTURE')
    expect(stored.tokens_encrypted).toBe('')
    expect(JSON.parse(stored.snapshot_json).items).toBeUndefined()
    const tokenRows = db.prepare('SELECT account_id, token_encrypted FROM free_trial_scan_items WHERE scan_id = ? AND token_encrypted IS NOT NULL').all(job.id) as Array<{ account_id: number; token_encrypted: string }>
    expect(tokenRows.map(item => item.account_id)).toEqual([1])
    expect(decrypt(tokenRows[0]!.token_encrypted)).toBe(token('chat-1'))
    expect(exportTrialTokens(job.id, admin.id)).toEqual({ tokens: [token('chat-1')], missing: [], total: 1 })
    expect(latestTrialScan(admin.id)?.id).toBe(job.id)
    expect(() => getTrialScan(job.id, 9999)).toThrow(/不存在/)
    expect(() => exportTrialTokens(job.id, 9999)).toThrow(/不存在/)
  })
  it.each(['plus', 'team'] as const)('marks expired tokens and upstream 401 accounts as error during %s scans', async plan => {
    const { client, exported, marked } = fixtures([row(1), row(2), row(3)])
    exported.mockResolvedValueOnce({ accounts: [{ name: 'expired', platform: 'openai', type: 'oauth', credentials: { access_token: token('chat-1', 1), chatgpt_account_id: 'chat-1' } }] })
    client.mockResolvedValueOnce({ http_status: 401 })
    const scan = startTrialScan(hash, admin.id, [1, 2, 3], 1, plan); await waitForTrialScan(scan.id)
    expect(marked.mock.calls.map(call => call[1])).toEqual([1, 2])
    expect(marked.mock.calls.every(call => call[0] === hash && call[2] instanceof AbortSignal)).toBe(true)
    const result = getTrialScan(scan.id, admin.id)
    expect(result).toMatchObject({ status: 'completed', errors: 2, processed: 3 })
    expect(result.items.slice(0, 2).every(item => item.message.includes('账号已设为错误'))).toBe(true)
    expect(result.items[2]!.status).not.toBe('error')
    expect(client).toHaveBeenCalledTimes(2)
    expect(JSON.stringify(result)).not.toContain('token_invalid')
    expect(exportTrialTokens(scan.id, admin.id).tokens).not.toContain(token('chat-1', 1))
    expect(exportTrialTokens(scan.id, admin.id).tokens).not.toContain(token('chat-2'))
  })
  it('does not change account status for forbidden, rate-limited, transport or missing-token failures', async () => {
    const { client, exported, marked } = fixtures([row(1), row(2), row(3), row(4)])
    exported.mockResolvedValueOnce({ accounts: [{ name: 'missing', platform: 'openai', type: 'oauth', credentials: {} }] })
    client.mockResolvedValueOnce({ http_status: 403 }).mockResolvedValueOnce({ http_status: 429 }).mockResolvedValueOnce({ error: 'NETWORK_ERROR' })
    const scan = startTrialScan(hash, admin.id, [1, 2, 3, 4], 1, 'team'); await waitForTrialScan(scan.id)
    expect(getTrialScan(scan.id, admin.id)).toMatchObject({ status: 'completed', errors: 4 })
    expect(marked).not.toHaveBeenCalled()
  })
  it('reports status update failures without leaking upstream errors and continues the scan', async () => {
    const { client, marked } = fixtures([row(1), row(2)])
    client.mockResolvedValueOnce({ http_status: 401 })
    marked.mockRejectedValueOnce(new Error('PRIVATE_STATUS_FIXTURE'))
    const scan = startTrialScan(hash, admin.id, [1, 2], 1); await waitForTrialScan(scan.id)
    const result = getTrialScan(scan.id, admin.id)
    expect(result).toMatchObject({ status: 'completed', errors: 1, eligible: 1 })
    expect(result.items[0]!.message).toContain('账号状态更新失败')
    expect(JSON.stringify(result)).not.toContain('PRIVATE_STATUS_FIXTURE')
  })
  it('propagates cancellation to account status updates and skips subsequent accounts', async () => {
    const { client, marked } = fixtures([row(1), row(2)])
    client.mockResolvedValue({ http_status: 401 })
    let updateSignal: AbortSignal | undefined
    marked.mockImplementation((_hash, id, signal) => new Promise(resolve => {
      updateSignal = signal
      signal!.addEventListener('abort', () => resolve(row(id)), { once: true })
    }))
    const scan = startTrialScan(hash, admin.id, [1, 2], 1, 'team')
    await vi.waitFor(() => expect(marked).toHaveBeenCalledTimes(1))
    cancelTrialScan(scan.id, admin.id); await waitForTrialScan(scan.id)
    expect(updateSignal?.aborted).toBe(true)
    expect(getTrialScan(scan.id, admin.id)).toMatchObject({ status: 'cancelled', eligible: 0 })
    expect(client).toHaveBeenCalledTimes(1)
  })
  it('uses the configured account proxy without leaking its credentials into results or storage', async () => {
    const { client } = fixtures([row(1, { proxy_id: 8 })])
    vi.spyOn(upstream, 'getProxy').mockResolvedValue({ protocol: 'socks5', host: 'proxy.example.com', port: 1080, username: 'name@host', password: 'PASSWORD_FIXTURE', status: 'active' })
    const job = startTrialScan(hash, admin.id, [1]); await waitForTrialScan(job.id)
    expect(client.mock.calls[0]![0].proxy).toBe('socks5h://name%40host:PASSWORD_FIXTURE@proxy.example.com:1080')
    expect(JSON.stringify(getTrialScan(job.id, admin.id))).not.toContain('PASSWORD_FIXTURE')
  })
  it('keeps individual query and missing-token failures distinct and continues the batch', async () => {
    const { client, exported } = fixtures([row(1), row(2), row(3)])
    client.mockResolvedValueOnce({ http_status: 403 })
    exported.mockResolvedValueOnce({ accounts: [{ name: 'a', platform: 'openai', type: 'oauth', credentials: {} }] })
    const job = startTrialScan(hash, admin.id, [1, 2, 3]); await waitForTrialScan(job.id)
    expect(getTrialScan(job.id, admin.id)).toMatchObject({ status: 'completed', eligible: 1, errors: 2, ineligible: 0 })
    expect(exportTrialTokens(job.id, admin.id).tokens).toHaveLength(1)
  })
  it('cancels queued and in-flight requests and cannot be overwritten by a late result', async () => {
    const { client } = fixtures([row(1), row(2), row(3)])
    let began!: () => void
    const started = new Promise<void>(resolve => { began = resolve })
    client.mockImplementation((_input, signal) => new Promise(resolve => { began(); signal.addEventListener('abort', () => resolve({ http_status: 200, data: data('chat-1') }), { once: true }) }))
    const job = startTrialScan(hash, admin.id, [1, 2, 3]); await started
    expect(() => startTrialScan(hash, admin.id, [1])).toThrow(/已有/)
    cancelTrialScan(job.id, admin.id); await waitForTrialScan(job.id)
    expect(getTrialScan(job.id, admin.id)).toMatchObject({ status: 'cancelled', eligible: 0, processed: 3, skipped: 3 })
    expect(exportTrialTokens(job.id, admin.id).tokens).toEqual([])
  })
  it.each(['cancel', 'stop'] as const)('audits the persisted terminal state and counts after %s', async action => {
    const { client } = fixtures([row(1), row(2), row(3)])
    let scanId = ''
    let atAbort: ReturnType<typeof getTrialScan> | undefined
    client.mockImplementation((input, signal) => input.account_id === 'chat-1' ? Promise.resolve({ http_status: 200, data: data(input.account_id) }) : new Promise(resolve => {
      signal.addEventListener('abort', () => { atAbort = getTrialScan(scanId, admin.id); resolve({ http_status: 200, data: data(input.account_id) }) }, { once: true })
    }))
    const scan = startTrialScan(hash, admin.id, [1, 2, 3], 1)
    scanId = scan.id
    await vi.waitFor(() => expect(client).toHaveBeenCalledTimes(2))
    recoverTrialScans()
    expect(getTrialScan(scan.id, admin.id)).toMatchObject({ status: 'running', eligible: 1, processed: 1 })
    if (action === 'cancel') cancelTrialScan(scan.id, admin.id)
    else await stopTrialScans()
    await waitForTrialScan(scan.id)
    const expected = { status: action === 'cancel' ? 'cancelled' : 'interrupted', total: 3, eligible: 1, errors: action === 'cancel' ? 0 : 2, skipped: action === 'cancel' ? 2 : 0 }
    expect(atAbort).toMatchObject({ ...expected, processed: 3 })
    const audits = db.prepare("SELECT metadata_json FROM audit_logs WHERE target_id = ? AND action = 'accounts.trial_scan.finished'").all(scan.id) as Array<{ metadata_json: string }>
    expect(audits).toHaveLength(1)
    expect(JSON.parse(audits[0]!.metadata_json)).toMatchObject(expected)
    expect(JSON.stringify(audits)).not.toContain('SECRET_FIXTURE')
    expect(client).toHaveBeenCalledTimes(2)
    expect(exportTrialTokens(scan.id, admin.id).tokens).toEqual([token('chat-1')])
  })

  it('keeps an immediately cancelled flight owned until its runner drains', async () => {
    const { client, exported } = fixtures([row(1)])
    const scan = startTrialScan(hash, admin.id, [1], 1)
    cancelTrialScan(scan.id, admin.id)
    expect(() => startTrialScan(hash, admin.id, [1], 1)).toThrowError(expect.objectContaining({ code: 'SCAN_RUNNING' }))
    await waitForTrialScan(scan.id)
    expect(client).not.toHaveBeenCalled()
    expect(exported).not.toHaveBeenCalled()
    const finished = db.prepare("SELECT metadata_json FROM audit_logs WHERE target_id = ? AND action = 'accounts.trial_scan.finished'").get(scan.id) as { metadata_json: string }
    expect(JSON.parse(finished.metadata_json)).toMatchObject({ status: 'cancelled', eligible: 0, errors: 0, skipped: 1 })
    const next = startTrialScan(hash, admin.id, [1], 1)
    await waitForTrialScan(next.id)
    expect(getTrialScan(next.id, admin.id)).toMatchObject({ status: 'completed', eligible: 1 })
  })

  it('keeps scans older than 24 hours cancellable and excludes them from retention cleanup', async () => {
    const { client } = fixtures([row(1)])
    let began!: () => void
    const started = new Promise<void>(resolve => { began = resolve })
    client.mockImplementation((_input, signal) => new Promise(resolve => { began(); signal.addEventListener('abort', () => resolve({ error: 'CANCELLED' }), { once: true }) }))
    const job = startTrialScan(hash, admin.id, [1]); await started
    const running = getTrialScan(job.id, admin.id); running.created_at = '2000-01-01T00:00:00Z'
    db.prepare('UPDATE free_trial_scans SET created_at = ?, snapshot_json = ? WHERE id = ?').run(running.created_at, JSON.stringify(running), job.id)
    const other = startTrialScan(hash, admin.id + 1, [1])
    expect(getTrialScan(job.id, admin.id).status).toBe('running')
    expect(latestTrialScan(admin.id)?.id).toBe(job.id)
    cancelTrialScan(job.id, admin.id); await waitForTrialScan(job.id)
    expect(getTrialScan(job.id, admin.id).status).toBe('cancelled')
    cancelTrialScan(other.id, admin.id + 1); await waitForTrialScan(other.id)
  })
  it('recovers interrupted scans without replaying account requests and enforces result expiry', async () => {
    const { client } = fixtures([row(1)])
    const job = startTrialScan(hash, admin.id, [1]); await waitForTrialScan(job.id)
    const stored = getTrialScan(job.id, admin.id);stored.status = 'running';stored.items[0]!.status = 'scanning'
    db.prepare('UPDATE free_trial_scans SET snapshot_json = ?, storage_version = 1, tokens_encrypted = ? WHERE id = ?').run(JSON.stringify(stored), encrypt('{}'), job.id)
    recoverTrialScans()
    expect(getTrialScan(job.id, admin.id)).toMatchObject({ status: 'interrupted', errors: 1 })
    expect(client).toHaveBeenCalledTimes(1)
    const expired = getTrialScan(job.id, admin.id); expired.finished_at = '2000-01-01T00:00:00Z'
    db.prepare('UPDATE free_trial_scans SET snapshot_json = ? WHERE id = ?').run(JSON.stringify(expired), job.id)
    expect(() => exportTrialTokens(job.id, admin.id)).toThrow(/过期/)
  })
})

describe('scan concurrency and cancellation limits', () => {
  it('runs 50 accounts together without AbortSignal listener warnings or combined credential exports', async () => {
    const ids = Array.from({ length: 50 }, (_, i) => i + 1)
    const { client, exported } = fixtures(ids.map(id => row(id)))
    config.FREE_TRIAL_MAX_CONCURRENCY = 50
    const warnings = vi.spyOn(process, 'emitWarning')
    const releases: Array<() => void> = []
    client.mockImplementation((input, signal) => new Promise(resolve => {
      const finish = () => { signal.removeEventListener('abort', finish); resolve({ http_status: 200, data: data(input.account_id) }) }
      signal.addEventListener('abort', finish, { once: true })
      releases.push(finish)
    }))
    const scan = startTrialScan(hash, admin.id, ids, 50)
    await vi.waitFor(() => expect(client).toHaveBeenCalledTimes(50))
    expect(getTrialScan(scan.id, admin.id).concurrency).toBe(50)
    releases.forEach(release => release())
    await waitForTrialScan(scan.id)
    expect(getTrialScan(scan.id, admin.id).eligible).toBe(50)
    expect(exported.mock.calls.every(call => call[1].length === 1)).toBe(true)
    expect(warnings.mock.calls.some(call => String(call[0]).includes('MaxListenersExceededWarning'))).toBe(false)
  })

  it('shares a full-lifecycle limit across four administrators and retains the task cap', async () => {
    config.FREE_TRIAL_CONCURRENCY = 3; config.FREE_TRIAL_MAX_CONCURRENCY = 3
    const { exported, client } = fixtures(Array.from({ length: 24 }, (_, i) => row(i + 1, { proxy_id: 8 })))
    let active = 0, peak = 0
    vi.mocked(upstream.getAccount).mockImplementation(async (_hash, id) => {
      active++; peak = Math.max(peak, active); await delay(); return row(id, { proxy_id: 8 })
    })
    const originalExport = exported.getMockImplementation()!
    exported.mockImplementation(async (...args) => { await delay(); return originalExport(...args) })
    vi.spyOn(upstream, 'getProxy').mockImplementation(async () => { await delay(); return { protocol: 'http', host: 'proxy.example.com', port: 8080, status: 'active' } })
    client.mockImplementation(async input => { await delay(); active--; return { http_status: 200, data: data(input.account_id) } })
    const scans = Array.from({ length: 4 }, (_, i) => startTrialScan(sessionHash(admin.id + i), admin.id + i, Array.from({ length: 6 }, (_, j) => i * 6 + j + 1), 50))
    expect(() => startTrialScan(sessionHash(admin.id + 4), admin.id + 4, [1])).toThrow(/任务较多/)
    await Promise.all(scans.map(scan => waitForTrialScan(scan.id)))
    expect(peak).toBe(3); expect(active).toBe(0)
    scans.forEach((scan, i) => expect(getTrialScan(scan.id, admin.id + i)).toMatchObject({ status: 'completed', concurrency: 3, eligible: 6 }))
  })

  it('validates explicit concurrency, uses the env default and tolerates old records without concurrency', async () => {
    fixtures([row(1)])
    for (const value of [0, -1, 1.5, 51, NaN, Infinity, '10', null]) expect(() => startTrialScan(hash, admin.id, [1], value as number)).toThrow(/并发/)
    config.FREE_TRIAL_CONCURRENCY = 12; config.FREE_TRIAL_MAX_CONCURRENCY = 50
    const defaulted = startTrialScan(hash, admin.id, [1]); await waitForTrialScan(defaulted.id)
    expect(getTrialScan(defaulted.id, admin.id).concurrency).toBe(12)
    const legacy = getTrialScan(defaulted.id, admin.id); delete legacy.concurrency; delete legacy.plan
    db.prepare('UPDATE free_trial_scans SET snapshot_json = ?, storage_version = 1, tokens_encrypted = ? WHERE id = ?').run(JSON.stringify(legacy), encrypt('{}'), legacy.id)
    expect(getTrialScan(legacy.id, admin.id).concurrency).toBeUndefined()
    expect(getTrialScan(legacy.id, admin.id).plan).toBe('plus')
    expect(latestTrialScan(admin.id)?.id).toBe(legacy.id)
    config.FREE_TRIAL_MAX_CONCURRENCY = 7
    const capped = startTrialScan(hash, admin.id, [1]); await waitForTrialScan(capped.id)
    expect(getTrialScan(capped.id, admin.id).concurrency).toBe(7)
  })

  it('cancels queued work immediately without reading accounts or waiting for occupied permits', async () => {
    config.FREE_TRIAL_MAX_CONCURRENCY = 1
    const { client } = fixtures([row(1), row(2), row(3)])
    client.mockImplementation((input, signal) => new Promise(resolve => signal.addEventListener('abort', () => resolve({ http_status: 200, data: data(input.account_id) }), { once: true })))
    const first = startTrialScan(hash, admin.id, [1, 2], 50)
    await vi.waitFor(() => expect(client).toHaveBeenCalledTimes(1))
    const second = startTrialScan(sessionHash(admin.id + 1), admin.id + 1, [2, 3], 50)
    await delay()
    expect(getTrialScan(second.id, admin.id + 1).items.every(item => item.status === 'pending')).toBe(true)
    cancelTrialScan(second.id, admin.id + 1); await waitForTrialScan(second.id)
    expect(upstream.getAccount).toHaveBeenCalledTimes(1)
    expect(getTrialScan(first.id, admin.id).status).toBe('running')
    cancelTrialScan(first.id, admin.id); await waitForTrialScan(first.id)
    expect(getTrialScan(first.id, admin.id)).toMatchObject({ status: 'cancelled', eligible: 0, skipped: 2 })
    expect(getTrialScan(second.id, admin.id + 1)).toMatchObject({ status: 'cancelled', eligible: 0, skipped: 2 })
    expect(client).toHaveBeenCalledTimes(1)
    expect(exportTrialTokens(first.id, admin.id).tokens).toEqual([])
  })

  it.each(['getAccount', 'exportAccountData', 'getProxy'] as const)('propagates cancellation during %s and starts no later requests', async stage => {
    const { client, exported } = fixtures([row(1, { proxy_id: 8 }), row(2)])
    const proxy = vi.spyOn(upstream, 'getProxy').mockResolvedValue({ protocol: 'http', host: 'proxy.example.com', port: 8080, status: 'active' })
    const blocked = vi.mocked(upstream[stage])
    const value = stage === 'getAccount' ? row(1, { proxy_id: 8 }) : stage === 'getProxy' ? { protocol: 'http', host: 'proxy.example.com', port: 8080, status: 'active' } : { accounts: [{ name: 'one', platform: 'openai', type: 'oauth', credentials: { access_token: token('chat-1') } }] }
    let receivedSignal: AbortSignal | undefined
    blocked.mockImplementation(((_hash: string, _id: unknown, signal?: AbortSignal) => new Promise(resolve => {
      receivedSignal = signal
      signal?.addEventListener('abort', () => resolve(value), { once: true })
    })) as never)
    const scan = startTrialScan(hash, admin.id, [1, 2], 1)
    await vi.waitFor(() => expect(blocked).toHaveBeenCalledTimes(1))
    cancelTrialScan(scan.id, admin.id); await waitForTrialScan(scan.id)
    expect(receivedSignal?.aborted).toBe(true)
    expect(upstream.getAccount).toHaveBeenCalledTimes(1)
    if (stage === 'getAccount') expect(exported).not.toHaveBeenCalled()
    if (stage !== 'getProxy') expect(proxy).not.toHaveBeenCalled()
    expect(client).not.toHaveBeenCalled()
    expect(getTrialScan(scan.id, admin.id)).toMatchObject({ status: 'cancelled', eligible: 0, skipped: 2 })
  })

  it('releases permits after read exceptions, query timeouts and thrown transports', async () => {
    config.FREE_TRIAL_MAX_CONCURRENCY = 1
    const { exported, client } = fixtures([row(1), row(2), row(3), row(4)])
    exported.mockRejectedValueOnce(new Error('private fixture'))
    client.mockResolvedValueOnce({ error: 'TIMEOUT' }).mockRejectedValueOnce(new Error('private fixture'))
    const scan = startTrialScan(hash, admin.id, [1, 2, 3, 4], 50); await waitForTrialScan(scan.id)
    expect(getTrialScan(scan.id, admin.id)).toMatchObject({ status: 'completed', errors: 3, eligible: 1, processed: 4 })
  })
})

describe('trial upstream cancellation compatibility', () => {
  it('updates only the selected account status through the admin API', async () => {
    const fetcher = vi.spyOn(globalThis, 'fetch').mockResolvedValue(new Response(JSON.stringify({ code: 0, data: row(7, { status: 'error' }) }), { status: 200 }))
    const signal = new AbortController().signal
    await upstream.markAccountError(hash, 7, signal)
    expect(fetcher.mock.calls[0]![0]).toBe(config.upstreamApiBase + '/admin/accounts/7')
    expect(fetcher.mock.calls[0]![1]).toMatchObject({ method: 'PUT', body: JSON.stringify({ status: 'error' }) })
    const controller = new AbortController(); controller.abort()
    await expect(upstream.markAccountError(hash, 8, controller.signal)).rejects.toMatchObject({ code: 'CANCELLED' })
    expect(fetcher).toHaveBeenCalledTimes(1)
  })
  it.each(['account', 'export', 'proxy'] as const)('aborts %s reads, suppresses pre-cancelled requests and preserves old calls', async kind => {
    const request = (signal?: AbortSignal) => kind === 'account' ? upstream.getAccount(hash, 1, signal) : kind === 'export' ? upstream.exportAccountData(hash, [1], signal) : upstream.getProxy(hash, 8, signal)
    const fetcher = vi.spyOn(globalThis, 'fetch').mockResolvedValue(new Response(JSON.stringify({ code: 0, data: {} }), { status: 200 }))
    const cancelled = new AbortController(); cancelled.abort()
    await expect(request(cancelled.signal)).rejects.toMatchObject({ code: 'CANCELLED' })
    expect(fetcher).not.toHaveBeenCalled()
    await request(); expect(fetcher).toHaveBeenCalledTimes(1)
    fetcher.mockImplementation((_url, init) => new Promise((_resolve, reject) => init?.signal?.addEventListener('abort', () => reject(init.signal?.reason), { once: true })))
    const controller = new AbortController()
    const pending = expect(request(controller.signal)).rejects.toMatchObject({ code: 'CANCELLED' })
    await vi.waitFor(() => expect(fetcher).toHaveBeenCalledTimes(2))
    controller.abort(); await pending
    expect(fetcher.mock.calls[1]![1]!.signal!.aborted).toBe(true)
  })
})

describe('scan HTTP endpoints', () => {
  it('returns authenticated server defaults and clamps requested concurrency through the HTTP API', async () => {
    fixtures([row(1)])
    config.FREE_TRIAL_CONCURRENCY = 12; config.FREE_TRIAL_MAX_CONCURRENCY = 7
    const app = await buildApp()
    try {
      expect((await app.inject('/api/trial-scans/config')).statusCode).toBe(401)
      const settings = await app.inject({ url: '/api/trial-scans/config', cookies: { sid } })
      expect(settings.statusCode).toBe(200)
      expect(settings.headers['cache-control']).toBe('private, no-store')
      expect(settings.json()).toEqual({ default_concurrency: 7, max_concurrency: 7 })
      const created = await app.inject({ method: 'POST', url: '/api/accounts/trial-scans', cookies: { sid }, payload: { account_ids: [1], concurrency: 25 } })
      expect(created.statusCode).toBe(202)
      expect(created.json().concurrency).toBe(7)
      await waitForTrialScan(created.json().id)
      expect(getTrialScan(created.json().id, admin.id)).toMatchObject({ status: 'completed', concurrency: 7, eligible: 1 })
    } finally { await app.close() }
  })
  it('accepts a 50-worker selection and retains legacy requests without a concurrency field', async () => {
    fixtures([row(1)])
    config.FREE_TRIAL_CONCURRENCY = 10; config.FREE_TRIAL_MAX_CONCURRENCY = 50
    const app = await buildApp()
    try {
      for (const concurrency of [50, undefined]) {
        const created = await app.inject({ method: 'POST', url: '/api/accounts/trial-scans', cookies: { sid }, payload: { account_ids: [1], ...(concurrency === undefined ? {} : { concurrency }) } })
        expect(created.statusCode).toBe(202)
        expect(created.json().concurrency).toBe(concurrency ?? 10)
        await waitForTrialScan(created.json().id)
      }
    } finally { await app.close() }
  })
  it.each([0, 51, 1.5, '25'])('rejects invalid HTTP scan concurrency %s before starting work', async concurrency => {
    const { client } = fixtures([row(1)])
    const app = await buildApp()
    try {
      const response = await app.inject({ method: 'POST', url: '/api/accounts/trial-scans', cookies: { sid }, payload: { account_ids: [1], concurrency } })
      expect(response.statusCode).toBe(400)
      expect(client).not.toHaveBeenCalled()
      expect(latestTrialScan(admin.id)).toBeNull()
    } finally { await app.close() }
  })
  it('sends explicit JSON from the real export and cancel clients through the HTTP parser', async () => {
    fixtures([row(1)])
    const scan = startTrialScan(hash, admin.id, [1]); await waitForTrialScan(scan.id)
    const app = await buildApp()
    const requests: RequestInit[] = []
    vi.spyOn(globalThis, 'fetch').mockImplementation(async (url, init = {}) => {
      requests.push(init)
      const headers = Object.fromEntries(new Headers(init.headers))
      expect(headers['content-type']).toBe('application/json')
      expect(init.body).toBe('{}')
      const response = await app.inject({ method: 'POST', url: String(url), headers, cookies: { sid }, payload: String(init.body) })
      return new Response(response.body, { status: response.statusCode, headers: { 'Content-Type': 'application/json' } })
    })
    try {
      expect((await api.exportTrialTokens(scan.id)).tokens).toEqual([token('chat-1')])
      expect((await api.cancelTrialScan(scan.id)).status).toBe('completed')
      expect(requests).toHaveLength(2)
    } finally { await app.close() }
  })
  it('requires admin ownership, honors real selected IDs, and returns no-store exports containing only hits', async () => {
    fixtures([row(1), row(2)])
    const app = await buildApp()
    try {
      expect((await app.inject({ method: 'POST', url: '/api/accounts/trial-scans', payload: { account_ids: [1] } })).statusCode).toBe(401)
      expect((await app.inject('/api/trial-scans/latest')).statusCode).toBe(401)
      const created = await app.inject({ method: 'POST', url: '/api/accounts/trial-scans', cookies: { sid }, payload: { account_ids: [1, 1] } })
      expect(created.statusCode).toBe(202)
      const id = created.json().id;await waitForTrialScan(id)
      const response = await app.inject({ method: 'POST', url: '/api/trial-scans/' + id + '/export-tokens', cookies: { sid } })
      expect(response.statusCode).toBe(200);expect(response.headers['cache-control']).toBe('private, no-store')
      expect(response.json().tokens).toEqual([token('chat-1')])
      const other = createSession({ user: { ...admin, id: 2002 }, accessToken: 'OTHER_ADMIN', expiresIn: 3600 })
      vi.mocked(upstream.currentUser).mockResolvedValue({ ...admin, id: 2002 })
      expect((await app.inject({ method: 'POST', url: '/api/trial-scans/' + id + '/export-tokens', cookies: { sid: other } })).statusCode).toBe(404)
      vi.mocked(upstream.currentUser).mockResolvedValue(admin)
      expect((await app.inject({ method: 'POST', url: '/api/accounts/trial-scans', cookies: { sid }, payload: { account_ids: [] } })).statusCode).toBe(400)
      expect((await app.inject({ method: 'POST', url: '/api/accounts/trial-scans', cookies: { sid }, headers: { 'sec-fetch-site': 'cross-site' }, payload: { account_ids: [1] } })).statusCode).toBe(403)
    } finally { await app.close() }
  })
  it('resolves all selected filtered Free accounts across pages on the server', async () => {
    fixtures([row(1), row(2), row(3, { credentials: { plan_type: 'plus' } })])
    const listing = vi.spyOn(upstream, 'listAccounts').mockImplementation(async (_hash, query) => Number(query.get('page')) === 1 ? { items: [row(1), row(3, { credentials: { plan_type: 'plus' } })], total: 3, page: 1, page_size: 2, pages: 2 } : { items: [row(2)], total: 3, page: 2, page_size: 2, pages: 2 })
    const app = await buildApp()
    try {
      const response = await app.inject({ method: 'POST', url: '/api/accounts/trial-scans', cookies: { sid }, payload: { select_all: true, filters: { platform: 'openai', codex_plan: 'free' } } })
      expect(response.statusCode).toBe(202);const id = response.json().id;await waitForTrialScan(id)
      expect(getTrialScan(id, admin.id)).toMatchObject({ total: 2, eligible: 2 })
      expect(listing).toHaveBeenCalledTimes(2)
    } finally { await app.close() }
  })
})
