import { spawn } from 'node:child_process'
import path from 'node:path'
import { TRIAL_PLAN_LABELS, type TrialPlan, type TrialScanItem } from '../shared/free-trial.js'
import { config } from './config.js'

const record = (value: unknown): value is Record<string, unknown> => !!value && typeof value === 'object' && !Array.isArray(value)
const text = (value: unknown) => typeof value === 'string' ? value : ''
export type TrialCheck = Pick<TrialScanItem, 'status' | 'message' | 'campaign_id' | 'offer_title'> & { token_invalid?: boolean }
export function trialError(message: string): TrialCheck { return { status: 'error', message, campaign_id: null, offer_title: null } }
export function tokenClaims(token: string): { accountId: string; expired: boolean } {
  try {
    const payload = JSON.parse(Buffer.from(token.split('.')[1]!, 'base64url').toString('utf8'))
    const auth = payload['https://api.openai.com/auth']
    return { accountId: record(auth) ? text(auth.chatgpt_account_id) : '', expired: typeof payload.exp === 'number' && payload.exp * 1000 <= Date.now() }
  } catch { return { accountId: '', expired: false } }
}

/** Never borrow a promotion from another workspace in the multi-account response. */
export function parseTrialEligibility(raw: unknown, expectedAccountId = '', trialPlan: TrialPlan = 'plus'): TrialCheck {
  if (!record(raw) || !record(raw.accounts)) return trialError('查询响应缺少账号信息')
  const accounts = raw.accounts
  let item: Record<string, unknown> | undefined
  if (expectedAccountId) {
    const byKey = accounts[expectedAccountId]
    if (record(byKey)) item = byKey
    else item = Object.values(accounts).find(value => record(value) && record(value.account) && value.account.account_id === expectedAccountId) as Record<string, unknown> | undefined
  } else if (record(accounts.default)) item = accounts.default
  else {
    const entries = Object.values(accounts).filter(record)
    if (entries.length === 1) item = entries[0]
  }
  if (!item || !record(item.account)) return trialError('响应账号不匹配或无法确定当前账号')
  if (expectedAccountId && typeof item.account.account_id === 'string' && item.account.account_id !== expectedAccountId) return trialError('响应账号与所选账号不匹配')
  const entitlement = record(item.entitlement) ? item.entitlement : {}
  const plan = text(item.account.plan_type).trim().toLowerCase()
  const subscription = text(entitlement.subscription_plan).trim().toLowerCase()
  if (!plan && !subscription) return trialError('未能确认当前订阅类型')
  const no = (message: string): TrialCheck => ({ status: 'ineligible', message, campaign_id: null, offer_title: null })
  // Inactive past subscriptions can still say chatgptplusplan for current Free users.
  // Prefer the current account tier; only fall back to entitlement when it is absent.
  if ((plan && plan !== 'free') || entitlement.has_active_subscription === true) return no('当前已不是 Free 账号')
  if (plan !== 'free' && subscription !== 'chatgptfreeplan') return trialError('无法确定 Free 订阅')
  const campaigns = item.eligible_promo_campaigns
  if (campaigns != null && !record(campaigns)) return trialError('试用活动数据格式异常')
  const label = TRIAL_PLAN_LABELS[trialPlan]
  const matching = record(campaigns) ? Object.entries(campaigns).filter(([key, campaign]) => {
    const metadata = record(campaign) && record(campaign.metadata) ? campaign.metadata : {}
    const name = (text(metadata.plan_name).trim() || key).toLowerCase().replace(/[\s_-]/g, '')
    return name === trialPlan || name === 'chatgpt' + trialPlan + 'plan'
  }).map(([, campaign]) => campaign) : []
  const classify = (campaign: unknown): TrialCheck => {
    if (campaign == null || (record(campaign) && Object.keys(campaign).length === 0)) return no('无 ' + label + ' 试用资格')
    if (!record(campaign) || !record(campaign.metadata)) return trialError('有促销活动，但无法确认是否为 0 元试用')
    const discount = campaign.metadata.discount
    if (!record(discount)) return trialError('活动缺少折扣信息，暂不能确认 0 元')
    const decimal = typeof discount.percentage === 'string' ? discount.percentage.trim() : null
    const percentage = typeof discount.percentage === 'number' ? discount.percentage : decimal && /^\d+(?:\.\d+)?$/.test(decimal) ? Number(decimal) : NaN
    if (!Number.isFinite(percentage) || percentage < 0 || percentage > 100) return trialError('活动折扣信息无效')
    // Compare decimal text too: converting 99.999999999999999 rounds it to 100.
    if (percentage !== 100 || (decimal !== null && !/^0*100(?:\.0+)?$/.test(decimal))) return no('有 ' + label + ' 促销优惠，但不是 0 元试用')
    const duration = campaign.metadata.duration
    const units: Record<string, string> = { month: '个月', year: '年', week: '周', day: '天' }
    const periods = record(duration) && (typeof duration.num_periods === 'number' || typeof duration.num_periods === 'string') ? Number(duration.num_periods) : NaN
    const unit = record(duration) ? units[text(duration.period).toLowerCase()] : undefined
    const durationLabel = Number.isSafeInteger(periods) && periods > 0 && unit ? '/' + periods + unit : '（100% 折扣）'
    return { status: 'eligible', message: label + '：免费' + durationLabel, campaign_id: text(campaign.id).slice(0, 200) || null, offer_title: text(campaign.metadata.title).slice(0, 200) || null }
  }
  const results = matching.map(classify)
  return results.find(result => result.status === 'eligible') ?? results.find(result => result.status === 'error') ?? results[0] ?? no('无 ' + label + ' 试用资格')
}

export interface TrialTransportInput { token: string; account_id: string; proxy?: string }
export function trialTransport(input: TrialTransportInput, signal: AbortSignal): Promise<unknown> {
  return new Promise(resolve => {
    if (signal.aborted) { resolve({ error: 'CANCELLED' }); return }
    // Tokens and proxy credentials never appear in process arguments or logs.
    const child = spawn(config.FREE_TRIAL_PYTHON, [path.join(config.projectRoot, 'scripts/check_free_trial.py')], { stdio: ['pipe', 'pipe', 'ignore'], windowsHide: true })
    let output = ''
    let failure: string | undefined
    const terminate = (error: string) => {
      if (failure) return
      failure = error
      child.kill('SIGKILL')
    }
    const abort = () => terminate('CANCELLED')
    const timer = setTimeout(() => terminate('TIMEOUT'), 45_000)
    signal.addEventListener('abort', abort, { once: true })
    // Node emits close after error, including a failed spawn. Only close releases the caller's permit.
    child.once('error', () => { failure ??= 'TRANSPORT_UNAVAILABLE' })
    child.stdin.on('error', () => {})
    child.stdout.on('data', chunk => {
      if (failure) return
      output += chunk.toString()
      if (output.length > 1_048_576) terminate('INVALID_RESPONSE')
    })
    child.once('close', () => {
      clearTimeout(timer)
      signal.removeEventListener('abort', abort)
      if (failure) { resolve({ error: failure }); return }
      try { resolve(JSON.parse(output)) } catch { resolve({ error: 'TRANSPORT_ERROR' }) }
    })
    if (signal.aborted) abort()
    else child.stdin.end(JSON.stringify(input))
  })
}

// Object seam lets tests verify the full runner without making external account requests.
export const freeTrialClient = { request: trialTransport }
export async function checkFreeTrial(token: string, chatgptAccountId: string, proxy: string | undefined, signal: AbortSignal, plan: TrialPlan = 'plus'): Promise<TrialCheck> {
  const claims = tokenClaims(token)
  if (claims.expired) return { ...trialError('Access Token 已过期，请先刷新账号再扫描'), token_invalid: true }
  const expected = chatgptAccountId || claims.accountId
  const raw = await freeTrialClient.request({ token, account_id: expected, proxy }, signal)
  if (!record(raw)) return trialError('查询响应格式异常')
  if (raw.error) {
    const errors: Record<string, string> = { CANCELLED: '扫描已取消', TIMEOUT: '试用查询超时，可重试', TRANSPORT_UNAVAILABLE: '试用查询组件未安装或不可用', NETWORK_ERROR: '试用查询网络失败，可重试', INVALID_RESPONSE: '上游返回非预期响应', TRANSPORT_ERROR: '试用查询组件执行失败' }
    return trialError(errors[text(raw.error)] ?? '试用查询失败，可重试')
  }
  if (raw.http_status === 401) return { ...trialError('Access Token 失效，请先刷新账号再扫描'), token_invalid: true }
  if (raw.http_status === 403) return trialError('试用查询被上游拒绝（403），请检查账号代理或授权')
  if (raw.http_status === 429) return trialError('试用查询限流（429），请稍后重试')
  if (raw.http_status !== 200) return trialError('试用查询失败（HTTP ' + (typeof raw.http_status === 'number' ? raw.http_status : '未知') + '）')
  return parseTrialEligibility(raw.data, expected, plan)
}
