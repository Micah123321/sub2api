import type { Account, AccountFilters, BulkAccountUpdatePayload } from '../shared/types.js'

type Scope = 'all' | 'oauth' | 'openai' | 'apikey'
export interface BulkFieldValues {
  name: string
  status: string
  schedulable: boolean
  proxy_id: number
  concurrency: number
  priority: number
  rate_multiplier: number
  load_factor: number
  group_ids: string
  upstream_billing_probe_enabled: boolean
  codex_fingerprint_mode: string
  plan_type: string
  openai_compact_mode: string
  codex_cli_only: boolean
  codex_cli_only_allow_app_server: boolean
  openai_passthrough: boolean
}
export type BulkFieldKey = keyof BulkFieldValues
export interface BulkFieldDefinition {
  key: BulkFieldKey
  label: string
  group: 'codex' | 'basic'
  scope: Scope
  hint: string
  defaultLabel: string
  options?: Array<{ value: string | boolean; label: string }>
  min?: number
  max?: number
  step?: number
}
const toggleOptions = [{ value: false, label: '关闭（默认）' }, { value: true, label: '开启' }]
export const bulkFieldDefinitions: BulkFieldDefinition[] = [
  { key: 'codex_fingerprint_mode', label: 'Codex 指纹收敛', group: 'codex', scope: 'oauth', defaultLabel: '关闭（透传）', hint: '将设备、会话标识收敛到账号级。默认透传客户端标识；部分账号开启后出现过额度缩水，请按实测选择。', options: [{ value: 'off', label: '关闭（透传，默认）' }, { value: 'device', label: '仅设备' }, { value: 'session', label: '设备 + 会话' }, { value: 'full', label: '完全收敛' }] },
  { key: 'plan_type', label: '订阅档位（手动覆盖）', group: 'codex', scope: 'oauth', defaultLabel: '自动识别', hint: '仅适用于非影子 OpenAI OAuth 账号。令牌刷新或 429 限流时，真实档位会覆盖此设置。', options: [{ value: '', label: '清空（自动识别，默认）' }, { value: 'free', label: 'Free' }, { value: 'plus', label: 'Plus' }, { value: 'pro', label: 'Pro' }] },
  { key: 'openai_compact_mode', label: 'Compact 模式', group: 'codex', scope: 'openai', defaultLabel: '自动', hint: '控制 /responses/compact 调度：自动跟随探测结果，强制开启允许参与，强制关闭排除。', options: [{ value: 'auto', label: '自动（跟随探测，默认）' }, { value: 'force_on', label: '强制开启' }, { value: 'force_off', label: '强制关闭' }] },
  { key: 'codex_cli_only', label: '仅允许 Codex 官方客户端', group: 'codex', scope: 'oauth', defaultLabel: '关闭', hint: '开启后，仅允许 Codex 官方客户端家族访问此 OAuth 账号。', options: toggleOptions },
  { key: 'codex_cli_only_allow_app_server', label: '允许 Codex app-server 客户端', group: 'codex', scope: 'oauth', defaultLabel: '关闭', hint: '需同时勾选并开启“仅允许 Codex 官方客户端”。与全局 app-server 开关取 OR，客户端仍需通过全局指纹检查。', options: toggleOptions },
  { key: 'openai_passthrough', label: 'OpenAI 自动透传', group: 'codex', scope: 'openai', defaultLabel: '关闭', hint: '开启后，模型白名单和映射不生效。适用于 OpenAI OAuth / API Key。', options: toggleOptions },
  { key: 'name', label: '名称', group: 'basic', scope: 'all', defaultLabel: '保留各账号名称', hint: '勾选后将所有所选账号改为同一名称。' },
  { key: 'status', label: '状态', group: 'basic', scope: 'all', defaultLabel: '正常', hint: '限流状态由系统维护；可手动设为正常、停用或异常。', options: [{ value: 'active', label: '正常' }, { value: 'inactive', label: '停用' }, { value: 'error', label: '异常' }] },
  { key: 'schedulable', label: '可调度', group: 'basic', scope: 'all', defaultLabel: '是', hint: '关闭后，账号不再参与调度。', options: [{ value: true, label: '是（默认）' }, { value: false, label: '否' }] },
  { key: 'proxy_id', label: '代理 ID', group: 'basic', scope: 'all', defaultLabel: '0（清除代理）', hint: '输入有效代理 ID；0 表示清除已有代理。', min: 0, step: 1 },
  { key: 'concurrency', label: '并发', group: 'basic', scope: 'all', defaultLabel: '1', hint: '账号最大并发请求数，至少为 1。', min: 1, step: 1 },
  { key: 'priority', label: '优先级', group: 'basic', scope: 'all', defaultLabel: '1', hint: '数值越小，调度优先级越高。', step: 1 },
  { key: 'rate_multiplier', label: '计费倍率', group: 'basic', scope: 'all', defaultLabel: '1', hint: '账号成本倍率；0 表示不计成本。', min: 0, step: 0.01 },
  { key: 'load_factor', label: '负载', group: 'basic', scope: 'all', defaultLabel: '0（自动）', hint: '0 表示自动跟随并发数；正整数指定负载计算基数，最多 10000。', min: 0, max: 10000, step: 1 },
  { key: 'group_ids', label: '分组 ID', group: 'basic', scope: 'all', defaultLabel: '留空（清空分组）', hint: '用逗号分隔正整数 ID。勾选并留空会清空分组。' },
  { key: 'upstream_billing_probe_enabled', label: '账单自动探测', group: 'basic', scope: 'apikey', defaultLabel: '关闭', hint: '仅适用于 API Key 账号，控制上游账单自动探测。', options: toggleOptions }
]
export function createBulkFieldValues(): BulkFieldValues {
  return { name: '', status: 'active', schedulable: true, proxy_id: 0, concurrency: 1, priority: 1, rate_multiplier: 1, load_factor: 0, group_ids: '', upstream_billing_probe_enabled: false, codex_fingerprint_mode: 'off', plan_type: '', openai_compact_mode: 'auto', codex_cli_only: false, codex_cli_only_allow_app_server: false, openai_passthrough: false }
}
export function supportsBulkField(field: BulkFieldDefinition, accounts: Account[] | null, filters: AccountFilters = {}): boolean {
  if (field.scope === 'all') return true
  const matches = (a: Pick<Account, 'platform' | 'type' | 'parent_account_id'>) => {
    if (field.scope === 'apikey') return a.type === 'apikey'
    if (a.platform !== 'openai') return false
    if (field.scope === 'oauth') return a.type === 'oauth' && (field.key !== 'plan_type' || !a.parent_account_id)
    return a.type === 'oauth' || a.type === 'apikey'
  }
  // A page of results cannot prove the type of every account in a filtered selection.
  if (accounts === null) return field.key !== 'plan_type' && matches({ platform: filters.platform ?? '', type: filters.type ?? '' })
  return accounts.length > 0 && accounts.every(matches)
}
function fieldValue(account: Account, key: BulkFieldKey): unknown {
  const defaults = createBulkFieldValues()
  if (key === 'group_ids') return [...(account.group_ids ?? account.groups?.map(group => group.id) ?? [])].sort((a, b) => a - b).join(', ')
  if (key === 'plan_type') return account.credentials?.plan_type ?? ''
  if (key in account) return account[key as keyof Account] ?? defaults[key]
  if (key === 'openai_passthrough') return account.extra?.openai_passthrough ?? account.extra?.openai_oauth_passthrough ?? false
  return account.extra?.[key] ?? defaults[key]
}
export function initializeBulkFields(accounts: Account[] | null) {
  const values = createBulkFieldValues()
  const current: Partial<Record<BulkFieldKey, string>> = {}
  for (const field of bulkFieldDefinitions) {
    if (!accounts?.length) { current[field.key] = '全选筛选结果，保留各账号原值'; continue }
    const samples = accounts.map(account => fieldValue(account, field.key))
    if (!samples.every(value => value === samples[0])) { current[field.key] = '多个不同值'; continue }
    const value = samples[0]
    const option = field.options?.find(option => option.value === value)
    current[field.key] = option?.label ?? (value === '' ? '空' : value === 0 && ['load_factor', 'proxy_id'].includes(field.key) ? field.defaultLabel : String(value))
    if (field.options && !option && field.key !== 'plan_type') continue
    if (typeof value === typeof values[field.key]) Object.assign(values, { [field.key]: value })
  }
  return { values, current }
}
export function parseBulkJson(text: string, label: string): Record<string, unknown> {
  let parsed: unknown
  try { parsed = JSON.parse(text.trim() || '{}') } catch { throw new Error(label + ' 格式错误，请输入有效 JSON 对象') }
  if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) throw new Error(label + ' 必须是 JSON 对象')
  return parsed as Record<string, unknown>
}
export function buildBulkFieldUpdates(values: BulkFieldValues, enabled: Partial<Record<BulkFieldKey, boolean>>, accounts: Account[] | null, filters: AccountFilters = {}, rawExtra: Record<string, unknown> = {}, rawCredentials: Record<string, unknown> = {}): BulkAccountUpdatePayload {
  const updates: BulkAccountUpdatePayload = {}
  const extra = { ...rawExtra }, credentials = { ...rawCredentials }
  for (const field of bulkFieldDefinitions) {
    if (!enabled[field.key]) continue
    if (!supportsBulkField(field, accounts, filters)) throw new Error(field.label + ' 不适用于当前所选账号，请按平台和类型筛选后重试')
    const value = values[field.key]
    const existingPlan = field.key === 'plan_type' && typeof value === 'string' && accounts?.length && accounts.every(account => account.credentials?.plan_type === value)
    if (field.options && !existingPlan && !field.options.some(option => option.value === value)) throw new Error('请选择有效的' + field.label)
    if (field.key === 'codex_cli_only_allow_app_server' && (!enabled.codex_cli_only || !values.codex_cli_only)) throw new Error('请同时勾选并开启“仅允许 Codex 官方客户端”')
    if (field.key === 'group_ids') {
      const parts = String(value).trim() ? String(value).split(/[,，\s]+/).filter(Boolean) : []
      if (parts.some(part => !/^\d+$/.test(part) || !Number.isSafeInteger(Number(part)) || Number(part) < 1)) throw new Error('分组 ID 必须为逗号分隔的正整数')
      updates.group_ids = [...new Set(parts.map(Number))]
    } else if (field.key === 'name') {
      const name = String(value).trim()
      if (!name || name.length > 300) throw new Error('账号名称需为 1–300 个字符')
      updates.name = name
    } else if (typeof createBulkFieldValues()[field.key] === 'number') {
      if (value === '' || typeof value !== 'number' || !Number.isFinite(value) || (field.step === 1 && !Number.isSafeInteger(value)) || (field.min !== undefined && value < field.min) || (field.max !== undefined && value > field.max)) throw new Error(field.label + '需填写有效' + (field.step === 1 ? '整数' : '数字') + (field.min === undefined ? '' : '，最小为 ' + field.min))
      Object.assign(updates, { [field.key]: value })
    } else if (field.key === 'plan_type') {
      credentials.plan_type = value
    } else if (field.group === 'codex') {
      // Bulk JSONB updates merge keys; explicit off/false must overwrite an earlier opt-in.
      extra[field.key] = value
      if (field.key === 'openai_passthrough' && value === false) extra.openai_oauth_passthrough = false
    } else {
      Object.assign(updates, { [field.key]: value })
    }
  }
  if (accounts?.some(account => account.parent_account_id) && (Object.keys(credentials).length || updates.proxy_id !== undefined)) throw new Error('所选含影子账号，凭据、模型限制和代理继承自父账号，请先移除影子账号')
  if (Object.keys(credentials).length) updates.credentials = credentials
  if (Object.keys(extra).length) updates.extra = extra
  return updates
}
