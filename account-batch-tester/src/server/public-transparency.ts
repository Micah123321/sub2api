import type { FastifyInstance } from 'fastify'
import type { PublicTransparency } from '../shared/public-transparency.js'
import type { PlusUsagePanel, PlusModelUsage } from '../shared/types.js'
import { AGENT_PORTAL_ADMIN_SESSION_HASH, listPlusUsageSnapshotsSince, type PlusUsageSnapshotRow } from './database.js'
import { getPlusUsagePanel } from './plus-usage-monitor.js'
import { aggregateModelUsage } from './plus-model-usage.js'
import { upstream } from './upstream.js'
import { USAGE_PLANS } from '../shared/usage-plans.js'
import { usageCapacityWeight } from '../shared/plus-dollar-estimates.js'
import { aggregatePlusUsage } from './plus-usage-aggregation.js'

const TTL = 10 * 60_000
const MAX_AGE = 60 * 60_000
const TIMEZONE = 'Asia/Shanghai'
const round = (n: number) => Math.round(n * 10) / 10
const percent = (n: number, total: number) => total ? round(n / total * 100) : null
const validPercent = (n: number | null): n is number => n !== null && Number.isFinite(n) && n >= 0 && n <= 100
const validWindow = (n: number | null, reset: string | null, now: number, windowMs = 168 * 3600_000) =>
  validPercent(n) && reset !== null && Date.parse(reset) > now && Date.parse(reset) <= now + windowMs
const day = (now: number) => new Date(now + 8 * 3600_000).toISOString().slice(0, 10)

/** Explicit public projection: never serialize admin rows, costs or arbitrary model labels. */
export function projectCapacity(panel: PlusUsagePanel, history: PlusUsageSnapshotRow[], now: number): NonNullable<PublicTransparency['capacity']> {
  const rows = panel.accounts.filter(row => row.status === 'active' && row.schedulable)
  const with7d = rows.filter(row => validWindow(row.used_7d_percent, row.reset_7d_at, now))
  const with5h = rows.filter(row => validWindow(row.used_5h_percent, row.reset_5h_at, now, 5 * 3600_000))
  // Use the dashboard's capacity weights, but only publicly usable, current windows.
  // Coverage measures observations, so an observed exhausted account still counts.
  const summary = aggregatePlusUsage(rows.map(row => ({
    plan_type: row.plan_type,
    used_5h_percent: validWindow(row.used_5h_percent, row.reset_5h_at, now, 5 * 3600_000) ? row.used_5h_percent : null,
    used_7d_percent: validWindow(row.used_7d_percent, row.reset_7d_at, now) ? row.used_7d_percent : null
  })), true)
  const buckets = [0, 0, 0, 0]
  for (const row of rows) {
    const hours = row.reset_7d_at === null ? NaN : (Date.parse(row.reset_7d_at) - now) / 3600_000
    const index = !Number.isFinite(hours) || hours <= 0 ? 3 : hours <= 24 ? 0 : hours <= 48 ? 1 : 2
    buckets[index]! += 1
  }
  // Use the latest observation per account per hour, avoiding extra sampling bias.
  const hourly = new Map<number, Map<number, PlusUsageSnapshotRow>>()
  for (const row of history) {
    const t = Date.parse(row.taken_at)
    if (row.status !== 'active' || !Number.isFinite(t) || t < now - 48 * 3600_000 || t > now) continue
    const hour = Math.floor(t / 3600_000) * 3600_000
    const values = hourly.get(hour) ?? new Map<number, PlusUsageSnapshotRow>()
    const previous = values.get(row.account_id)
    if (!previous || Date.parse(previous.taken_at) < t) values.set(row.account_id, row)
    hourly.set(hour, values)
  }
  const trend = [...hourly].sort(([a], [b]) => a - b).flatMap(([hour, values]) => {
    const valid = [...values.values()].filter(row => validWindow(row.used_7d, row.reset_7d_at, Date.parse(row.taken_at)))
    const weight = valid.reduce((sum, row) => sum + usageCapacityWeight(row.usage_plan, '7d'), 0)
    const used = valid.reduce((sum, row) => sum + row.used_7d! * usageCapacityWeight(row.usage_plan, '7d'), 0)
    return weight > 0 ? [{ taken_at: new Date(hour).toISOString(), used_7d_percent: round(used / weight) }] : []
  })
  return {
    remaining_7d_percent: summary.sevenDay.used_percent === null ? null : round(100 - summary.sevenDay.used_percent),
    used_5h_percent: summary.fiveHour.used_percent === null ? null : round(summary.fiveHour.used_percent),
    coverage_7d_percent: percent(with7d.length, rows.length),
    coverage_5h_percent: percent(with5h.length, rows.length),
    resets: { within_24h_percent: percent(buckets[0]!, rows.length), within_48h_percent: percent(buckets[1]!, rows.length), later_percent: percent(buckets[2]!, rows.length), unknown_percent: percent(buckets[3]!, rows.length) },
    trend
  }
}

// Only fixed public categories leave the server; aliases never become display labels.
export function classifyPublicAI(model: string): string {
  const name = model.trim().toLowerCase().split('/').pop() ?? ''
  if (/^(?:gpt(?:-|[0-9])|chatgpt(?:-|$)|o[1-9](?:-|$)|codex(?:-|$)|dall-e(?:-|$)|sora(?:-|$)|text-embedding(?:-|$)|whisper(?:-|$)|tts(?:-|$)|omni-moderation(?:-|$))/.test(name) || /^openai[/:]/i.test(model)) return 'OpenAI'
  if (/^claude(?:-|$)/.test(name) || /^anthropic[/:]/i.test(model)) return 'Claude'
  if (/^deepseek(?:-|$)/.test(name)) return 'DeepSeek'
  if (/^(?:gemini|gemma|imagen|veo)(?:-|$)/.test(name)) return 'Gemini'
  if (/^grok(?:-|$)/.test(name)) return 'Grok'
  if (/^(?:qwen|qwq)(?:[0-9.-]|$)/.test(name)) return 'Qwen'
  if (/^(?:kimi|moonshot)(?:-|$)/.test(name)) return 'Kimi'
  if (/^glm(?:-|[0-9]|$)/.test(name)) return 'GLM'
  return '其他 AI'
}

export function projectActivity(usage: Pick<PlusModelUsage, 'totals' | 'models'>): NonNullable<PublicTransparency['activity']> {
  const models = new Map<string, number>()
  for (const row of usage.models) {
    const name = classifyPublicAI(row.model)
    models.set(name, (models.get(name) ?? 0) + row.requests)
  }
  // Upstream stores uncached input separately from cache reads and cache writes.
  // Match the dashboard's token-weighted cache hit rate; an empty day is unknown.
  const { input_tokens: input, cache_read_tokens: read, cache_creation_tokens: write } = usage.totals
  const valid = [input, read, write].every(n => typeof n === 'number' && Number.isFinite(n) && n >= 0)
  const cacheHit = valid ? percent(read, input + read + write) : null
  return { requests: usage.totals.requests, total_tokens: usage.totals.total_tokens, cache_hit_percent: cacheHit,
    models: [...models].map(([model, requests]) => ({ model, request_share: percent(requests, usage.totals.requests) ?? 0 })).sort((a, b) => b.request_share - a.request_share) }
}

export function createTransparencyReader(deps: {
  capacity: () => Promise<NonNullable<PublicTransparency['capacity']>>
  activity: (date: string) => Promise<NonNullable<PublicTransparency['activity']>>
  now?: () => number
}) {
  const now = deps.now ?? Date.now
  let cache: PublicTransparency | null = null
  let nextAttempt = 0
  let pending: Promise<PublicTransparency | null> | null = null
  async function refresh(): Promise<PublicTransparency | null> {
    const started = now()
    const date = day(started)
    const [capacity, activity] = await Promise.allSettled([deps.capacity(), deps.activity(date)])
    nextAttempt = now() + TTL
    if (capacity.status === 'rejected' && activity.status === 'rejected') return null
    // Never attach an older section to a newly timestamped snapshot.
    cache = { collected_at: new Date(started).toISOString(), date, timezone: TIMEZONE, stale: false,
      capacity: capacity.status === 'fulfilled' ? capacity.value : null,
      activity: activity.status === 'fulfilled' ? activity.value : null }
    return cache
  }
  return async (): Promise<PublicTransparency | null> => {
    if (now() >= nextAttempt) {
      if (!pending) pending = refresh().finally(() => { pending = null })
      // Serve an existing snapshot while refreshing; slow per-account statistics must
      // not hold every anonymous reader open. Initial reads have a bounded wait.
      if (!cache || now() - Date.parse(cache.collected_at) > MAX_AGE) {
        let timer: ReturnType<typeof setTimeout> | undefined
        try {
          await Promise.race([pending, new Promise<void>(resolve => { timer = setTimeout(resolve, 5000) })])
        } finally { clearTimeout(timer) }
      }
    }
    if (!cache || now() - Date.parse(cache.collected_at) > MAX_AGE) return null
    return { ...cache, stale: now() - Date.parse(cache.collected_at) >= TTL || cache.date !== day(now()) }
  }
}

export async function registerPublicTransparencyRoutes(app: FastifyInstance) {
  const read = createTransparencyReader({
    capacity: async () => {
      const panel = await getPlusUsagePanel({ includeTeam: true })
      const now = Date.now()
      return projectCapacity(panel, listPlusUsageSnapshotsSince(new Date(now - 48 * 3600_000).toISOString(), USAGE_PLANS), now)
    },
    activity: async date => {
      const data = await upstream.getDashboardModelStats(AGENT_PORTAL_ADMIN_SESSION_HASH, new URLSearchParams({ start_date: date, end_date: date, timezone: TIMEZONE }))
      if (data.models !== null && !Array.isArray(data.models)) throw new Error('Invalid model statistics')
      return projectActivity(aggregateModelUsage(data.models ?? []))
    }
  })
  app.get('/api/public/transparency', { config: { rateLimit: { max: 30, timeWindow: '1 minute' } } }, async (_request, reply) => {
    reply.header('Cache-Control', 'no-store')
    const snapshot = await read()
    if (!snapshot) return reply.code(503).send({ error: { code: 'TRANSPARENCY_UNAVAILABLE', message: '公开统计暂时不可用，请稍后重试' } })
    return snapshot
  })
}
