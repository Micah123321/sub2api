import type { OperatingPriceItem, OperatingPriceRow, OperatingPricingResponse } from '../shared/operating-pricing.js'
import { imageDefaultPrice } from './image-default-pricing.js'
import { isImageGenerationModel } from '../shared/image-model.js'
import { upstreamRequest } from './upstream.js'

type Data = Record<string, unknown>
type Card = Data & { models?: string[]; platform?: string; intervals?: Card[]; time_pricing?: { timezone?: string; periods?: Data[] } }
type Group = Data & { id: number; name: string; platform: string; model_pricing?: Card[]; models_list_config?: { enabled?: boolean; models?: string[] } }
type Channel = Data & { id: number; name: string; group_ids?: number[]; model_pricing?: Card[]; model_mapping?: Record<string, Record<string, string>> }
type Catalog = Record<string, Data>
// Matches the current Sub2API applyModelSpecificPricingPolicy; keep this separate from reference prices.
const siteLongContextModels = new Set(['gpt-5.4', 'gpt-5.5', 'gpt-5.5-pro', 'gpt-5.6-sol', 'gpt-5.6-terra', 'gpt-5.6-luna', 'gpt-6.1-terra'])
export const DEFAULT_SOURCE = '项目默认价格（/api/v1/admin/channels/model-pricing，仅传 model，不传分组或渠道）'
const number = (v: unknown): number | null => typeof v === 'number' && Number.isFinite(v) && v >= 0 ? v : null
const factor = (v: unknown) => number(v) ?? 1
const norm = (s: string) => s.trim().toLowerCase()
const concrete = (s: string) => s.trim() !== '' && !s.includes('*')
function rethrowAuth(error: unknown) {
  if (error && typeof error === 'object' && 'status' in error && (error.status === 401 || error.status === 403)) throw error
}
const fields = [
  ['input', '输入', 'input_cost_per_token'], ['output', '输出', 'output_cost_per_token'],
  ['cache_write', '缓存写入', 'cache_creation_input_token_cost'], ['cache_read', '缓存读取', 'cache_read_input_token_cost'],
  ['image_input', '图片输入', 'input_cost_per_image_token'], ['image_output', '图片输出', 'output_cost_per_image_token'],
] as const

function match(cards: Card[], model: string, platform: string): Card | undefined {
  const eligible = cards.filter(c => !c.platform || c.platform === platform)
  return eligible.find(c => c.models?.some(m => norm(m) === norm(model))) ?? eligible.find(c => c.models?.some(m => m.endsWith('*') && norm(model).startsWith(norm(m).slice(0, -1))))
}
function mapped(channel: Channel | undefined, platform: string, model: string): string {
  const mapping = channel?.model_mapping?.[platform] ?? {}
  const entry = Object.entries(mapping).find(([key]) => norm(key) === norm(model)) ?? Object.entries(mapping).find(([key]) => key.endsWith('*') && norm(model).startsWith(norm(key).slice(0, -1)))
  return entry?.[1] && concrete(entry[1]) ? entry[1] : model
}
function discover(group: Group, channel: Channel | undefined, candidates: string[]) {
  const models = new Map<string, { model: string; platform: string }>()
  const add = (model: string, platform: string) => {
    if (concrete(model) && (group.platform === 'composite' || platform === group.platform)) models.set(platform + ':' + norm(model), { model, platform })
  }
  for (const card of [...(channel?.model_pricing ?? []), ...(group.model_pricing ?? [])]) for (const model of card.models ?? []) add(model, card.platform || group.platform)
  for (const [platform, mapping] of Object.entries(channel?.model_mapping ?? {})) for (const model of Object.keys(mapping)) add(model, platform)
  for (const model of [...candidates, ...(group.models_list_config?.models ?? [])]) add(model, group.platform)
  // Price configuration is not the model inventory: aliases and account candidates may use global pricing.
  return [...models.values()]
}

export function pricingRows(group: Group, channel: Channel | undefined, model: string, platform: string, defaults: Data, _catalog: Catalog = {}): OperatingPriceRow[] {
  const billingSource = String(channel?.billing_model_source || 'channel_mapped')
  const billingModel = billingSource === 'requested' ? model : mapped(channel, platform, model)
  const groupCard = match(group.model_pricing ?? [], billingModel, platform)
  const card = groupCard ?? match(channel?.model_pricing ?? [], billingModel, platform)
  const mode = String(card?.billing_mode || 'token')
  const image = mode === 'image'
  const imageModel = image || isImageGenerationModel(billingModel) || isImageGenerationModel(model)
  const token = mode === 'token'
  const source = groupCard ? 'group.model_pricing' : card ? 'channel.model_pricing' : 'billing default'
  const notes = ['站点价未乘分组、时段或高峰倍率；不含用户专属倍率、服务等级及账号路由策略。', '参考价只使用项目模型默认价格，未应用渠道/分组覆盖、倍率或浏览器手动参考值。']
  if (billingSource === 'upstream' || billingSource === 'response_model') notes.push('计费模型来源 ' + billingSource + ' 无法静态确定；当前按映射模型估算，真实费用以请求为准。')
  if (platform === 'composite') notes.push('composite 候选未确定实际请求平台与路由，当前为估算。')
  if (card) notes.push('文本与缓存空值逐字段继承 billing default；图片输出空值为零，图片输入空值/零回退文本输入价。')
  if (groupCard && token && groupCard.intervals?.length) notes.push('分组 token 自定义 intervals 按计费规则忽略。')
  if (groupCard) notes.push('命中分组定价时不应用渠道分时倍率。')
  if (channel?.restrict_models) notes.push('渠道启用模型限制；候选模型可能被调度阶段拒绝，不保证可调用。')
  const reference: Data = defaults.found === false ? {} : defaults
  if (defaults.found === false || Object.keys(defaults).length === 0) notes.push('项目未返回该模型默认价格，参考价保留未知；不使用渠道或分组价格替代。')
  if (billingModel !== model) notes.push('参考价也按计费模型 ' + billingModel + ' 对比，非请求别名的价格。')
  const base: Record<string, number | null> = {}
  for (const [key] of fields) base[key] = number(card?.[key + '_price']) ?? number(defaults[key + '_price']) ?? (card && defaults.found === false ? 0 : null)
  if (card) {
    base.image_output = number(card.image_output_price) ?? 0
    base.image_input = number(card.image_input_price) || base.input || (base.input === 0 ? 0 : null)
  }
  const validIntervals = (card?.intervals ?? []).filter(iv => ['per_request_price', ...fields.slice(0, 4).flatMap(([key]) => [key + '_price', key + '_multiplier'])].some(k => number(iv[k]) !== null))
  const tiers: { label: string; interval?: Card; officialSuffix?: string; unknownLong?: boolean; siteLong?: boolean }[] = [{ label: '基础 / 未命中档位' }]
  const intervalsEnabled = !(groupCard && token)
  if (token && intervalsEnabled && group.long_context_pricing_enabled === false) {
    tiers[0] = { label: '长上下文计费关闭 · 按 1 token 命中的最低档', interval: validIntervals.find(iv => Number(iv.min_tokens ?? 0) < 1 && (iv.max_tokens == null || Number(iv.max_tokens) >= 1)) }
    notes.push('分组关闭长上下文计费，渠道按 1 token 选择最低档；账号额外开启的情况以实际请求为准。')
  } else if (intervalsEnabled) {
    for (const iv of validIntervals) tiers.push({ label: String(iv.tier_label || ('(' + String(iv.min_tokens ?? 0) + ', ' + String(iv.max_tokens ?? '∞') + '] tokens')), interval: iv })
  }
  if (imageModel) for (const size of ['1K', '2K', '4K']) if (!tiers.some(t => t.label === size)) tiers.push({ label: size })
  if (token && !imageModel && group.long_context_pricing_enabled === true && (!intervalsEnabled || validIntervals.length === 0)) {
    // Catalog extended-context prices are references, not proof of the site's preset factors.
    const thresholds = new Set(Object.keys({}).map(k => k.match(/_above_(\d+k)_tokens$/)?.[1]).filter((v): v is string => Boolean(v)))
    if (siteLongContextModels.has(norm(billingModel))) {
      tiers[0]!.label = '标准上下文 ≤272000 tokens'
      tiers.push({ label: '长上下文 >272000 tokens', officialSuffix: '_above_272k_tokens', siteLong: true })
      notes.push('长上下文按当前 Sub2API 内置规则估算：总输入（含缓存）>272000，文本输入/缓存 ×2，输出 ×1.5；渠道自定义阶梯存在时不再叠加。')
    } else {
      for (const threshold of thresholds) tiers.push({ label: '长上下文 >' + threshold + ' tokens（站点档位待核实）', officialSuffix: '_above_' + threshold + '_tokens', unknownLong: true })
      if (!thresholds.size) tiers.push({ label: '长上下文（档位待补充）', unknownLong: true })
      notes.push('已启用长上下文定价；默认价 API 不返回该模型的阈值/倍率，未知档位保留待补充。')
    }
  }
  const times = [{ label: '常规时段', multiplier: 1 }, ...(!imageModel && !groupCard ? card?.time_pricing?.periods ?? [] : []).map(p => ({ label: String(p.start_time) + '–' + String(p.end_time) + ' ' + String(card?.time_pricing?.timezone || '时区未提供'), multiplier: factor(p.multiplier) }))]
  const peaks = [{ label: '普通', multiplier: 1 }]
  if (!imageModel && mode !== 'video' && group.subscription_type === 'subscription' && group.peak_rate_enabled === true && typeof group.peak_start === 'string' && typeof group.peak_end === 'string' && group.peak_start < group.peak_end) peaks.push({ label: '高峰 ' + group.peak_start + '–' + group.peak_end + '（服务器时区）', multiplier: factor(group.peak_rate_multiplier) })
  const groupMultiplier = factor(imageModel && group.image_rate_independent ? group.image_rate_multiplier : group.rate_multiplier)
  return tiers.flatMap((tier, ti) => times.flatMap((time, si) => peaks.map((peak, pi) => {
    const items: OperatingPriceItem[] = token ? fields.map(([key, label]) => {
      const absolute = number(tier.interval?.[key + '_price'])
      let rate = absolute ?? (base[key] === null ? null : base[key]! * factor(tier.interval?.[key + '_multiplier']))
      if (key === 'image_input' && card && !number(card.image_input_price)) rate = number(tier.interval?.input_price) ?? (base.input === null ? null : base.input! * factor(tier.interval?.input_multiplier))
      if (tier.siteLong && rate !== null) rate *= key === 'output' ? 1.5 : key.startsWith('image_') ? 1 : 2
      // A channel's arbitrary context interval is not necessarily the catalog's standard tier.
      let official = tier.unknownLong || (tier.interval && Number(tier.interval.min_tokens ?? 0) > 0) ? null : number(reference[key + '_price'])
      if (tier.siteLong && official !== null) official *= key === 'output' ? 1.5 : key.startsWith('image_') ? 1 : 2
      return { key, label, unit: '百万 tokens', site_usd: tier.unknownLong ? null : rate === null ? null : rate * 1e6, official_usd: official === null ? null : official * 1e6 }
    }) : [{ key: 'per_request', label: image ? '图片' : '按次', unit: image ? '张' : '次', site_usd: (image ? number(group['image_price_' + tier.label.toLowerCase()]) : null) ?? number(tier.interval?.per_request_price) ?? number(card?.per_request_price) ?? (card ? 0 : null), official_usd: number(reference.per_request_price) }]
    if (imageModel) {
      const size = imageModel && /^(1K|2K|4K)$/.test(tier.label) ? tier.label : '1K'
      const defaultPrice = imageDefaultPrice(billingModel, size, defaults.output_cost_per_image)
      const perRequest = number(tier.interval?.per_request_price) ?? number(card?.per_request_price)
      const configuredGroup = number(group['image_price_' + size.toLowerCase()])
      // Group model price > flat group image price > channel per-image price > image default.
      const single = (groupCard && !token ? perRequest : null) ?? configuredGroup ?? (!token ? perRequest : null) ?? defaultPrice
      const note = typeof defaults.output_cost_per_image === 'number' && defaults.output_cost_per_image > 0 ? '项目默认图片参考价' : '项目内置回退参考；非厂商实时价格'
      const item: OperatingPriceItem = {key:'image_generation',label:'生图 ' + size,unit:'张',site_usd:single,official_usd:defaultPrice,reference_note:note}
      if(image) items.splice(0,items.length,item)
      else items.push(item)
      notes.push('单张价格按项目图片生成计费路径估算；默认 1K，优先分组/渠道按张价，缺省使用项目内置图片价。默认价格接口未暴露图片目录字段时按代码回退值估算，非厂商实时报价。')
    }
    let publicCondition = tier.siteLong ? '上下文 >272000 tokens' : tier.unknownLong ? '长上下文（报价待核实）' : '未命中其他档位'
    if (tier.interval && !(token && group.long_context_pricing_enabled === false)) publicCondition = '上下文 (' + (number(tier.interval.min_tokens) ?? 0) + ', ' + (number(tier.interval.max_tokens) ?? '∞') + '] tokens'
    else if (tier.label === '标准上下文 ≤272000 tokens') publicCondition = '上下文 ≤272000 tokens'
    else if (token && group.long_context_pricing_enabled === false) publicCondition = '统一上下文价格'
    if (imageModel && /^(1K|2K|4K)$/.test(tier.label)) publicCondition = '图片 ' + tier.label
    const timeRange = time.label.match(/^(\d{2}:\d{2})–(\d{2}:\d{2})/); const peakRange = peak.label.match(/高峰 (\d{2}:\d{2})–(\d{2}:\d{2})/)
    if (timeRange) {
      let zone = '时区待核实'; try { zone = new Intl.DateTimeFormat('en', { timeZone: card?.time_pricing?.timezone || 'UTC' }).resolvedOptions().timeZone } catch {}
      publicCondition += ' · ' + timeRange[0] + ' ' + zone
    } else publicCondition += ' · 常规时段'
    publicCondition += peakRange ? ' · 高峰 ' + peakRange[1] + '–' + peakRange[2] + '（站点时区）' : ' · 非高峰'
    return { public_condition: publicCondition, id: [group.id, channel?.id ?? 0, platform, model, ti, si, pi].join(':'), group_id: group.id, group_name: group.name, channel_name: channel?.name ?? '未配置渠道', platform, model, billing_model: billingModel, billing_mode: mode, tier: [tier.label, time.label, peak.label].join(' · '), group_multiplier: groupMultiplier, time_multiplier: time.multiplier, peak_multiplier: peak.multiplier, effective_multiplier: groupMultiplier * time.multiplier * peak.multiplier, source: image && number(group['image_price_' + tier.label.toLowerCase()]) !== null ? 'group.image_price / ' + source : source, notes: [...notes], items }
  })))
}

async function mapLimit<T, R>(items: T[], fn: (item: T) => Promise<R>): Promise<R[]> {
  const result: R[] = new Array(items.length)
  let cursor = 0
  await Promise.all(Array.from({ length: Math.min(6, items.length) }, async () => {
    while (cursor < items.length) { const index = cursor++; result[index] = await fn(items[index]!) }
  }))
  return result
}

export async function getOperatingPricing(sessionHash: string): Promise<OperatingPricingResponse> {
  const get = <T>(path: string) => upstreamRequest<T>(path, { authSessionHash: sessionHash, timeoutMs: 8000 })
  async function list<T>(path: string): Promise<T[]> {
    const result: T[] = []
    for (let page = 1; ; page++) {
      const data = await get<T[] | { items: T[]; pages?: number; total?: number }>(path + '?page=' + page + '&page_size=100')
      if (Array.isArray(data)) return data
      result.push(...data.items)
      if (data.pages !== undefined ? page >= data.pages : data.total !== undefined ? result.length >= data.total : data.items.length < 100) return result
      if (!data.items.length || page >= 1000) throw new Error('定价配置分页不完整')
    }
  }
  const [groups, channels] = await Promise.all([list<Group>('/admin/groups'), list<Channel>('/admin/channels')])
  const warnings: string[] = []
  const memo = new Map<string, Promise<Data>>()
  const defaults = (model: string) => {
    if (!memo.has(model)) memo.set(model, get<Data>('/admin/channels/model-pricing?model=' + encodeURIComponent(model)).catch((error: unknown) => { rethrowAuth(error); warnings.push('模型 ' + model + ' 的站点默认价读取失败，缺失字段保留未知。'); return {} }))
    return memo.get(model)!
  }
  const rows = (await mapLimit(groups.filter(g => g.status === 'active'), async group => {
    let candidates: string[] = []
    try { candidates = (await get<{ models: string[] }>('/admin/groups/' + group.id + '/models-list-candidates')).models ?? [] }
    catch (error) { rethrowAuth(error); warnings.push('分组 ' + group.name + ' 的账号模型候选读取失败，已保留配置模型。') }
    const historical = new Set<string>()
    try {
      const end = new Date(); const start = new Date(end.getTime() - 29 * 86400_000)
      const query = new URLSearchParams({ group_id: String(group.id), model_source: 'requested', start_date: start.toISOString().slice(0, 10), end_date: end.toISOString().slice(0, 10) })
      const usage = await get<{ models: { model: string }[] }>('/admin/dashboard/models?' + query)
      for (const entry of usage.models ?? []) if (typeof entry.model === 'string' && concrete(entry.model)) historical.add(entry.model)
      candidates = [...new Set([...candidates, ...historical])]
    } catch (error) { rethrowAuth(error); warnings.push('分组 ' + group.name + ' 的近30天请求模型读取失败；保留配置和账号候选，不代表完整库存。') }
    const associated = channels.filter(c => c.status === 'active' && c.group_ids?.includes(group.id))
    if (candidates.length) warnings.push('分组 ' + group.name + ' 的候选含平台默认模型；可调度性及 composite 路由需以实际请求核实。')
    const result: OperatingPriceRow[] = []
    for (const channel of associated.length ? associated : [undefined]) {
      const discovered = discover(group, channel, candidates)
      if (!discovered.length) warnings.push('分组 ' + group.name + ' 未发现具体模型；通配配置无法枚举未知模型。')
      // Group workers bound upstream concurrency; defaults are memoized per response.
      for (const { model, platform } of discovered) {
        const billingModel = channel?.billing_model_source === 'requested' ? model : mapped(channel, platform, model)
        const prices = pricingRows(group, channel, model, platform, await defaults(billingModel))
        if (historical.has(model)) for (const price of prices) price.notes.push('该模型在本分组近30天请求记录中出现；历史使用不保证当前可调度。')
        result.push(...prices)
      }
    }
    return result
  })).flat()
  const inventory = groups.map(group => ({ id: group.id, name: group.name, status: String(group.status ?? 'unknown'), platform: group.platform, model_count: new Set(rows.filter(row => row.group_id === group.id).map(row => norm(row.model))).size }))
  for (const group of inventory) if (!group.model_count) warnings.push('分组 ' + group.name + '（' + group.status + '）未生成模型报价；分组仍保留在筛选器中，请核对状态、模型候选接口与渠道关联。')
  return { fetched_at: new Date().toISOString(), incomplete: false, rows, groups: inventory, warnings: [...new Set(warnings)], official_source: DEFAULT_SOURCE }
}