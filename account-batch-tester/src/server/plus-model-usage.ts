import { z } from 'zod'
import type { ModelStat, PlusModelUsage } from '../shared/types.js'
import { listUsageOauthAccounts } from './plus-usage-monitor.js'
import { upstream, UpstreamError } from './upstream.js'

const date = z.string().regex(/^[0-9]{4}-[0-9]{2}-[0-9]{2}$/).refine(value => {
  const ms = Date.parse(value + 'T00:00:00Z')
  return Number.isFinite(ms) && new Date(ms).toISOString().slice(0, 10) === value
}, '日期无效')
export const modelUsageQuery = z.object({
  start_date: date, end_date: date,
  timezone: z.string().max(100).default('UTC').refine(value => { try { new Intl.DateTimeFormat('en', { timeZone: value }); return true } catch { return false } }, '时区无效')
}).strict().refine(value => {
  const days = (Date.parse(value.end_date) - Date.parse(value.start_date)) / 86400000
  return days >= 0 && days < 90
}, '统计范围必须为 1 至 90 天')

const fields = ['requests', 'input_tokens', 'output_tokens', 'cache_creation_tokens', 'cache_read_tokens', 'total_tokens', 'cost', 'actual_cost'] as const
function empty(model: string): ModelStat {
  return { model, requests: 0, input_tokens: 0, output_tokens: 0, cache_creation_tokens: 0, cache_read_tokens: 0, total_tokens: 0, cost: 0, actual_cost: 0, account_cost: 0 }
}
function add(target: ModelStat, source: ModelStat): void {
  for (const key of fields) {
    const value = source[key]
    if (typeof value !== 'number' || !Number.isFinite(value) || value < 0) throw new UpstreamError('模型统计数据不完整，请重试', 502, 'INVALID_MODEL_STATS')
    target[key] += value
  }
  if (typeof source.account_cost !== 'number' || !Number.isFinite(source.account_cost) || source.account_cost < 0) delete target.account_cost
  else if (target.account_cost !== undefined) target.account_cost += source.account_cost
}
export function aggregateModelUsage(source: ModelStat[]): Pick<PlusModelUsage, 'totals' | 'models'> {
  const totals = empty('全部模型')
  const grouped = new Map<string, ModelStat>()
  for (const row of source) {
    if (typeof row.model !== 'string') throw new UpstreamError('模型统计数据不完整', 502, 'INVALID_MODEL_STATS')
    const model = grouped.get(row.model) ?? empty(row.model)
    add(model, row); add(totals, row); grouped.set(row.model, model)
  }
  const share = (n: number, total: number) => total > 0 ? n / total * 100 : 0
  const models = [...grouped.values()].sort((a, b) => b.total_tokens - a.total_tokens || a.model.localeCompare(b.model)).map(row => ({ ...row,
    request_share: share(row.requests, totals.requests), token_share: share(row.total_tokens, totals.total_tokens), cost_share: share(row.cost, totals.cost) }))
  return { totals, models }
}

export async function getPlusModelUsage(sessionHash: string, query: unknown): Promise<PlusModelUsage> {
  const range = modelUsageQuery.parse(query)
  const accounts = await listUsageOauthAccounts(sessionHash)
  const results: ModelStat[][] = new Array(accounts.length)
  let cursor = 0
  let failed: unknown = null
  await Promise.all(Array.from({ length: Math.min(4, accounts.length) }, async () => {
    while (!failed && cursor < accounts.length) {
      const index = cursor++
      try {
        const data = await upstream.getAccountModelStats(sessionHash, accounts[index]!.id, new URLSearchParams(range))
        if (data.models !== null && !Array.isArray(data.models)) throw new Error('invalid response')
        results[index] = data.models ?? []
      } catch { failed = new UpstreamError('部分 Plus / Team 账号用量读取失败，本次未生成汇总，请重试', 502, 'MODEL_USAGE_UNAVAILABLE') }
    }
  }))
  if (failed) throw failed
  return { ...range, generated_at: new Date().toISOString(), account_count: accounts.length, ...aggregateModelUsage(results.flat()) }
}
