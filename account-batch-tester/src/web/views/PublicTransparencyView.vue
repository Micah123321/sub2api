<template>
  <main class="public-transparency">
    <header>
      <div>
        <p class="eyebrow">SERVICE TRANSPARENCY</p>
        <h1>服务透明度看板</h1>
      </div>
      <div class="public-heading-actions">
        <RouterLink class="button secondary" to="/pricing">模型价格表</RouterLink>
        <ThemeSelect />
        <button class="button secondary" type="button" :disabled="loading" :aria-busy="loading" @click="load()">
          <LoaderCircle v-if="loading" class="spin" :size="16" aria-hidden="true" /><RefreshCw v-else :size="16" aria-hidden="true" />{{ loading ? '加载中…' : '刷新看板' }}
        </button>
      </div>
    </header>

    <div v-if="error" class="alert error-alert" role="alert">
      <CircleAlert :size="17" aria-hidden="true" />
      <span>{{ error }}{{ snapshot ? ' 下方展示的是上一次成功加载的快照。' : '' }}</span>
    </div>
    <div v-if="snapshot?.stale" class="alert warning-alert" role="status">
      <TriangleAlert :size="17" aria-hidden="true" />
      <span>当前是旧快照（汇总时间 {{ collectedLabel }}），上游采集可能延迟，实际额度可能已经变化。</span>
    </div>

    <div v-if="loading && !snapshot" class="loading-block" role="status">
      <LoaderCircle class="spin" :size="20" aria-hidden="true" /><span>正在加载透明度看板…</span>
    </div>
    <div v-else-if="!snapshot" class="board-empty">
      <p>透明度看板暂不可用</p>
      <span>上游汇总数据尚未生成或当前不可读，请稍后刷新重试。</span>
    </div>

    <template v-else>
      <dl class="meta-strip">
        <div><dt>汇总时间</dt><dd>{{ collectedLabel }}</dd></div>
        <div><dt>时区</dt><dd>{{ zoneLabel }}</dd></div>
        <div><dt>统计日期</dt><dd>{{ dateLabel }}</dd></div>
      </dl>

      <section class="board-section" aria-labelledby="overview-heading">
        <div class="section-subheading"><h2 id="overview-heading">核心指标</h2><span>额度含 Plus / Team / Business，调用与缓存为全站</span></div>
        <div class="panel-grid">
          <div class="stat-card"><span>7d 加权用量</span><strong :class="{ 'no-data': used7dPercent == null }">{{ formatPercent(used7dPercent) }}</strong><progress v-if="used7dPercent != null" :value="used7dPercent" max="100" aria-label="7d 容量加权已用额度" /></div>
          <div class="stat-card"><span>5h 加权用量</span><strong :class="{ 'no-data': capacity?.used_5h_percent == null }">{{ formatPercent(capacity?.used_5h_percent) }}</strong><progress v-if="capacity?.used_5h_percent != null" :value="capacity.used_5h_percent" max="100" aria-label="5h 容量加权已用额度" /></div>
          <div class="stat-card"><span>{{ dayWord }}请求</span><strong :class="{ 'no-data': activity == null }">{{ formatCount(activity?.requests) }}</strong></div>
          <div class="stat-card"><span>{{ dayWord }} Token</span><strong :class="{ 'no-data': activity == null }">{{ formatCount(activity?.total_tokens) }}</strong></div>
          <div class="stat-card" :title="cacheHint"><span>{{ dayWord }}平均对话缓存率</span><strong :class="{ 'no-data': cacheHitPercent == null }">{{ formatPercent(cacheHitPercent) }}</strong><progress v-if="cacheHitPercent != null" :value="cacheHitPercent" max="100" :aria-label="dayWord + '平均对话缓存率'" /></div>
        </div>
        <p class="scope-note">额度统计纳入正常且可调度的 Plus、Team 和 Business 账号，按套餐保守容量加权；5h 用量排除 7d 已用尽账号，仅统计有效窗口。</p>
      </section>

      <section class="board-section" aria-labelledby="trend-heading">
        <div class="section-subheading"><h2 id="trend-heading">48 小时 7d 加权用量趋势</h2><span>{{ trendWindowLabel }}</span></div>
        <template v-if="trendPoints.length">
          <svg class="trend-chart" viewBox="0 0 600 160" preserveAspectRatio="none" role="img" :aria-label="trendSummary">
            <line v-for="position in gridLines" :key="position" class="trend-grid" x1="0" :y1="position" x2="600" :y2="position" />
            <polyline v-if="trendLinePoints" class="trend-area" :points="trendAreaPoints" vector-effect="non-scaling-stroke" />
            <polyline v-if="trendLinePoints" class="trend-line" :points="trendLinePoints" vector-effect="non-scaling-stroke" />
            <circle v-if="trendDot" class="trend-dot" :cx="trendDot.x" :cy="trendDot.y" r="3" vector-effect="non-scaling-stroke" />
          </svg>
          <div class="trend-axis"><span>{{ axisStartLabel }}</span><span>纵轴 0% — 100%（每格 25%，7d 容量加权已用）</span><span>{{ axisEndLabel }}</span></div>
          <p class="sr-only">{{ trendSummary }}</p>
          <details class="trend-data">
            <summary>查看趋势数据点（{{ trendPoints.length }} 个）</summary>
            <ul><li v-for="point in trendPoints" :key="point.at"><span>{{ formatStamp(point.at) }}</span><strong>{{ point.value.toFixed(1) }}%</strong></li></ul>
          </details>
        </template>
        <div v-else class="board-empty compact"><span>暂无 48 小时趋势数据。</span></div>
        <p class="scope-note">趋势包含三个套餐采样时状态正常的记录，按每小时每账号最新记录加权，不按当前调度状态回筛；历史缺失不补算，套餐覆盖变化可能影响曲线。</p>
      </section>

      <section class="board-section" aria-labelledby="models-heading">
        <div class="section-subheading"><h2 id="models-heading">AI 调用占比</h2><span>{{ modelsSummary }}</span></div>
        <div v-if="modelShares.length" class="share-list">
          <div v-for="item in modelShares" :key="item.model" class="share-row">
            <span class="share-name" :title="item.model">{{ item.model }}</span>
            <div class="share-bar" aria-hidden="true"><div class="share-fill" :style="{ width: item.width + '%' }"></div></div>
            <strong class="share-value">{{ formatShare(item.percent) }}</strong>
          </div>
        </div>
        <div v-else class="board-empty compact"><span>暂无 AI 调用占比数据。</span></div>
      </section>

      <section class="board-section" aria-labelledby="resets-heading">
        <div class="section-subheading"><h2 id="resets-heading">7d 重置窗口比例</h2><span>三个套餐 · 按账号数量统计</span></div>
        <div v-if="resetSegments.length" class="reset-bar" role="img" :aria-label="resetAriaLabel">
          <div v-for="segment in resetSegments" :key="segment.key" class="reset-segment" :style="{ width: segment.width + '%', background: segment.color }" :title="segment.label + ' ' + segment.value.toFixed(1) + '%'"></div>
        </div>
        <div class="reset-grid">
          <div v-for="item in resetDefs" :key="item.key" class="stat-card small">
            <span><i class="dot" :style="{ background: item.color }" aria-hidden="true"></i>{{ item.label }}</span>
            <strong :class="{ 'no-data': item.value == null }">{{ formatPercent(item.value) }}</strong>
          </div>
        </div>
      </section>

      <section class="board-section" aria-labelledby="coverage-heading">
        <div class="section-subheading"><h2 id="coverage-heading">用量样本覆盖率</h2><span>三个套餐 · 有效窗口账号 / 正常可调度账号</span></div>
        <div class="coverage-grid">
          <div v-for="item in coverage" :key="item.label" class="stat-card small">
            <span>{{ item.label }}</span>
            <strong :class="{ 'no-data': item.value == null }">{{ formatPercent(item.value) }}</strong>
          </div>
        </div>
      </section>

    </template>

    <nav class="board-nav" aria-label="相关页面"><RouterLink class="inline-link" to="/pricing">← 返回模型价格表</RouterLink></nav>
  </main>
</template>

<script setup lang="ts">
import ThemeSelect from '@/components/ThemeSelect.vue'
import type { PublicTransparency } from '@shared/public-transparency'
import { CircleAlert, LoaderCircle, RefreshCw, TriangleAlert } from 'lucide-vue-next'
import { computed, onMounted, onUnmounted, ref } from 'vue'
import { RouterLink } from 'vue-router'

const endpoint = '/api/public/transparency'
const refreshIntervalMs = 60_000
const fallbackZone = 'Asia/Shanghai'
const gridLines = [20, 55, 90, 125]
const previousTitle = document.title

const snapshot = ref<PublicTransparency | null>(null)
const loading = ref(false)
const error = ref('')
const now = ref(new Date())

let activeRequest = 0
let controller: AbortController | null = null
let autoRefreshTimer: ReturnType<typeof setInterval> | undefined
let lastLoadedAt = 0

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === 'object' && value !== null && !Array.isArray(value)
}
function readNumber(value: unknown): number | null {
  return typeof value === 'number' && Number.isFinite(value) ? value : null
}
function readString(value: unknown): string {
  return typeof value === 'string' ? value : ''
}

type CapacityResets = NonNullable<PublicTransparency['capacity']>['resets']

function normalizeResets(value: unknown): CapacityResets {
  const source = isRecord(value) ? value : {}
  return {
    within_24h_percent: readNumber(source.within_24h_percent),
    within_48h_percent: readNumber(source.within_48h_percent),
    later_percent: readNumber(source.later_percent),
    unknown_percent: readNumber(source.unknown_percent)
  }
}
function normalizeTrend(value: unknown): Array<{ taken_at: string; used_7d_percent: number }> {
  if (!Array.isArray(value)) return []
  const points: Array<{ taken_at: string; used_7d_percent: number }> = []
  for (const entry of value) {
    if (!isRecord(entry)) continue
    const takenAt = readString(entry.taken_at)
    const used = readNumber(entry.used_7d_percent)
    if (!takenAt || used === null || !Number.isFinite(Date.parse(takenAt))) continue
    points.push({ taken_at: takenAt, used_7d_percent: used })
  }
  return points.sort((a, b) => Date.parse(a.taken_at) - Date.parse(b.taken_at))
}
function normalizeModels(value: unknown): Array<{ model: string; request_share: number }> {
  if (!Array.isArray(value)) return []
  const models: Array<{ model: string; request_share: number }> = []
  for (const entry of value) {
    if (!isRecord(entry)) continue
    const model = readString(entry.model)
    const share = readNumber(entry.request_share)
    if (!model || share === null) continue
    models.push({ model, request_share: Math.max(0, share) })
  }
  return models
}
// Anything that carries none of the contract's envelope keys is not this board's payload.
const envelopeKeys = ['collected_at', 'stale', 'timezone', 'date', 'capacity', 'activity']

// Each block degrades on its own: a missing or malformed block becomes null (暂无数据) instead of failing the whole board.
function normalize(raw: unknown): PublicTransparency | null {
  if (!isRecord(raw) || !envelopeKeys.some(key => key in raw)) return null
  const capacitySource = raw.capacity
  const activitySource = raw.activity
  const requests = isRecord(activitySource) ? readNumber(activitySource.requests) : null
  const totalTokens = isRecord(activitySource) ? readNumber(activitySource.total_tokens) : null
  // 旧的缺少该字段的负载容忍为 null（暂无数据），不视为 0。
  const cacheHit = isRecord(activitySource) ? readNumber(activitySource.cache_hit_percent) : null
  const capacity = isRecord(capacitySource) ? {
    remaining_7d_percent: readNumber(capacitySource.remaining_7d_percent),
    used_5h_percent: readNumber(capacitySource.used_5h_percent),
    coverage_7d_percent: readNumber(capacitySource.coverage_7d_percent),
    coverage_5h_percent: readNumber(capacitySource.coverage_5h_percent),
    resets: normalizeResets(capacitySource.resets),
    trend: normalizeTrend(capacitySource.trend)
  } : null
  const activity = requests !== null && totalTokens !== null ? { requests, total_tokens: totalTokens, models: normalizeModels(isRecord(activitySource) ? activitySource.models : null), cache_hit_percent: cacheHit !== null && cacheHit >= 0 && cacheHit <= 100 ? cacheHit : null } : null
  return {
    collected_at: readString(raw.collected_at),
    stale: raw.stale === true,
    timezone: readString(raw.timezone),
    date: readString(raw.date),
    capacity,
    activity
  }
}

const capacity = computed(() => snapshot.value?.capacity ?? null)
const used7dPercent = computed(() => {
  const remaining = capacity.value?.remaining_7d_percent
  return remaining == null ? null : 100 - remaining
})
const activity = computed(() => snapshot.value?.activity ?? null)
const cacheHitPercent = computed(() => activity.value?.cache_hit_percent ?? null)
const cacheHint = '按 Token 加权的缓存命中率：缓存命中 Token ÷ 总输入 Token（全站当日），不是逐请求平均'
const zoneLabel = computed(() => safeZone(snapshot.value?.timezone ?? ''))

function safeZone(zone: string): string {
  if (!zone) return fallbackZone
  try { new Intl.DateTimeFormat('en-CA', { timeZone: zone }).format(0); return zone } catch { return fallbackZone }
}
function zoneDateKey(at: number): string {
  try { return new Intl.DateTimeFormat('en-CA', { timeZone: zoneLabel.value, year: 'numeric', month: '2-digit', day: '2-digit' }).format(at) } catch { return '' }
}
function formatStamp(at: number): string {
  if (!Number.isFinite(at)) return '时间未知'
  try {
    return new Intl.DateTimeFormat('zh-CN', { timeZone: zoneLabel.value, year: 'numeric', month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit', hour12: false }).format(at).replace(/\//g, '-')
  } catch { return '时间未知' }
}

const intFormatter = new Intl.NumberFormat('zh-CN')
function formatPercent(value: number | null | undefined): string {
  return value === null || value === undefined || !Number.isFinite(value) ? '暂无数据' : value.toFixed(1) + '%'
}
function formatCount(value: number | null | undefined): string {
  return value === null || value === undefined || !Number.isFinite(value) ? '暂无数据' : intFormatter.format(Math.round(value))
}
function formatShare(percent: number): string {
  return percent.toFixed(percent < 10 ? 2 : 1) + '%'
}

const collectedLabel = computed(() => snapshot.value ? formatStamp(Date.parse(snapshot.value.collected_at)) : '时间未知')
const dateLabel = computed(() => snapshot.value?.date || '未知')
// 只有统计日期等于目标时区的今天时才允许标成「今日」。
const dateIsToday = computed(() => {
  const date = snapshot.value?.date ?? ''
  return date !== '' && date === zoneDateKey(now.value.getTime())
})
const dayWord = computed(() => dateIsToday.value ? '今日' : '当日')

const trendPoints = computed(() => {
  const points = (capacity.value?.trend ?? [])
    .map(point => ({ at: Date.parse(point.taken_at), value: point.used_7d_percent }))
    .filter(point => Number.isFinite(point.at) && Number.isFinite(point.value))
    .sort((a, b) => a.at - b.at)
  const unique = points.filter((point, index) => index === 0 || point.at !== points[index - 1]!.at)
  if (!unique.length) return []
  const latest = unique[unique.length - 1]!.at
  const windowed = unique.filter(point => point.at >= latest - 48 * 3_600_000)
  return windowed.length ? windowed : unique
})
const trendLinePoints = computed(() => {
  const points = trendPoints.value
  if (points.length < 2) return ''
  const first = points[0]!.at
  const span = (points[points.length - 1]!.at - first) || 1
  return points.map(point => (((point.at - first) / span) * 600).toFixed(1) + ',' + scaleY(point.value).toFixed(1)).join(' ')
})
const trendAreaPoints = computed(() => trendLinePoints.value ? '0,160 ' + trendLinePoints.value + ' 600,160' : '')
const trendDot = computed(() => trendPoints.value.length === 1 ? { x: 300, y: scaleY(trendPoints.value[0]!.value) } : null)
function scaleY(value: number): number { return 160 - Math.min(100, Math.max(0, value)) * 1.4 }
const axisStartLabel = computed(() => trendPoints.value.length ? formatStamp(trendPoints.value[0]!.at) : '暂无数据')
const axisEndLabel = computed(() => trendPoints.value.length ? formatStamp(trendPoints.value[trendPoints.value.length - 1]!.at) : '暂无数据')
const trendWindowLabel = computed(() => trendPoints.value.length ? trendPoints.value.length + ' 个采样点 · ' + axisStartLabel.value + ' 至 ' + axisEndLabel.value : '暂无数据')
const trendSummary = computed(() => {
  const points = trendPoints.value
  if (!points.length) return '暂无 48 小时 7d 容量加权已用量趋势数据。'
  const values = points.map(point => point.value)
  const first = points[0]!
  const last = points[points.length - 1]!
  return '48 小时 7d 容量加权已用量趋势图：从 ' + formatStamp(first.at) + ' 的 ' + first.value.toFixed(1) + '% 变化到 ' + formatStamp(last.at) + ' 的 ' + last.value.toFixed(1) + '%，区间最低 ' + Math.min(...values).toFixed(1) + '%，最高 ' + Math.max(...values).toFixed(1) + '%，共 ' + points.length + ' 个采样点，纵轴为 0% 到 100% 的 7d 容量加权已用百分比。'
})

const modelShares = computed(() => {
  const models = activity.value?.models ?? []
  if (!models.length) return []
  // Duplicate model names are merged so every row stays unique.
  const grouped = new Map<string, number>()
  for (const model of models) grouped.set(model.model, (grouped.get(model.model) ?? 0) + model.request_share)
  // request_share is already a percentage of that day's requests, so it is used as-is.
  return [...grouped.entries()]
    .map(([model, share]) => ({ model, percent: Math.min(100, Math.max(0, share)) }))
    .sort((a, b) => b.percent - a.percent || a.model.localeCompare(b.model))
    .map(item => ({ ...item, width: item.percent }))
})
const modelsSummary = computed(() => {
  if (!activity.value) return '调用数据暂缺'
  return modelShares.value.length + ' 个分类 · 全站' + dayWord.value + ' ' + formatCount(activity.value.requests) + ' 次请求'
})

const resetDefs = computed(() => {
  const resets = capacity.value?.resets
  return [
    { key: 'within24h', label: '24 小时内', value: resets?.within_24h_percent ?? null, color: '#16a34a' },
    { key: 'within48h', label: '24–48 小时', value: resets?.within_48h_percent ?? null, color: '#0d9488' },
    { key: 'later', label: '48 小时以后', value: resets?.later_percent ?? null, color: '#d97706' },
    { key: 'unknown', label: '未知/已过期', value: resets?.unknown_percent ?? null, color: '#94a3b8' }
  ]
})
// Segments are normalized to the reported sum so the bar always reads as a composition; the exact values stay in the legend.
const resetSegments = computed(() => {
  const reported = resetDefs.value.filter(item => item.value !== null && item.value > 0)
    .map(item => ({ key: item.key, label: item.label, color: item.color, value: item.value as number }))
  const total = reported.reduce((sum, item) => sum + item.value, 0)
  if (total <= 0) return []
  return reported.map(item => ({ ...item, width: (item.value / total) * 100 }))
})
const resetAriaLabel = computed(() => '7d 重置窗口比例：' + resetDefs.value.map(item => item.label + ' ' + formatPercent(item.value)).join('，'))

const coverage = computed(() => [
  { label: '5h 覆盖率', value: capacity.value?.coverage_5h_percent ?? null },
  { label: '7d 覆盖率', value: capacity.value?.coverage_7d_percent ?? null }
])

async function load(auto = false) {
  if (auto && loading.value) return
  const token = ++activeRequest
  controller?.abort()
  const request = new AbortController()
  controller = request
  loading.value = true
  error.value = ''
  try {
    const response = await fetch(endpoint, { credentials: 'omit', cache: 'no-store', headers: { Accept: 'application/json' }, signal: request.signal })
    if (token !== activeRequest) return
    if (response.status === 503) { error.value = '透明度看板暂不可用：上游汇总数据当前不可读，请稍后重试。'; return }
    if (!response.ok) { error.value = '透明度看板加载失败，请稍后重试。'; return }
    let payload: unknown
    try { payload = await response.json() } catch { payload = null }
    if (token !== activeRequest) return
    const parsed = normalize(payload)
    if (!parsed) { error.value = '透明度看板返回的数据无法识别，请稍后重试。'; return }
    snapshot.value = parsed
    now.value = new Date()
    lastLoadedAt = Date.now()
  } catch {
    if (token !== activeRequest || request.signal.aborted) return
    error.value = '无法连接透明度看板，请检查网络后重试。'
  } finally {
    if (token === activeRequest) { loading.value = false; controller = null }
  }
}

function refreshIfStale() {
  if (document.hidden) return
  now.value = new Date()
  if (Date.now() - lastLoadedAt >= refreshIntervalMs) void load(true)
}

onMounted(() => {
  document.title = '服务透明度看板'
  void load()
  autoRefreshTimer = setInterval(refreshIfStale, refreshIntervalMs)
  document.addEventListener('visibilitychange', refreshIfStale)
})
onUnmounted(() => {
  document.title = previousTitle
  activeRequest++
  controller?.abort()
  controller = null
  if (autoRefreshTimer !== undefined) clearInterval(autoRefreshTimer)
  document.removeEventListener('visibilitychange', refreshIfStale)
})
</script>

<style scoped>
progress { display: block; width: 100%; height: 7px; margin-top: 12px; accent-color: var(--accent); }
.public-transparency { max-width: 1180px; margin: auto; padding: 48px 24px; }
header { display: flex; justify-content: space-between; align-items: center; gap: 24px; margin-bottom: 24px; }
h1 { font-size: 32px; margin: 8px 0; }
header p { color: var(--muted); line-height: 1.7; }
.eyebrow { letter-spacing: 2px; font-size: 12px; color: var(--accent) !important; }
.public-heading-actions { display: flex; align-items: center; gap: 10px; flex-wrap: wrap; }
.meta-strip { display: grid; grid-template-columns: repeat(3, minmax(0, 1fr)); gap: 12px; margin: 0 0 18px; }
.meta-strip > div { padding: 12px 16px; border: 1px solid var(--border); border-radius: 16px; background: var(--surface); box-shadow: var(--shadow-card); }
.meta-strip dt { color: var(--muted); font-size: 11px; }
.meta-strip dd { margin: 6px 0 0; font-size: 14px; font-weight: 600; font-variant-numeric: tabular-nums; overflow-wrap: anywhere; }
.board-section { margin-top: 18px; }
.scope-note { margin: 12px 0 0; color: var(--muted); font-size: 12px; line-height: 1.8; }
.section-subheading { flex-wrap: wrap; gap: 8px 16px; }
.section-subheading > span { line-height: 1.6; }
.board-empty { padding: 48px 20px; border: 1px solid var(--border); border-radius: 16px; background: var(--surface); color: var(--muted); text-align: center; box-shadow: var(--shadow-card); }
.board-empty p { margin: 0 0 6px; color: var(--text); font-size: 16px; font-weight: 700; }
.board-empty.compact { padding: 22px 16px; font-size: 13px; }
.no-data { color: var(--muted) !important; font-size: 18px !important; }
.sr-only { position: absolute; width: 1px; height: 1px; margin: -1px; padding: 0; overflow: hidden; clip: rect(0 0 0 0); clip-path: inset(50%); white-space: nowrap; border: 0; }
.panel-grid { grid-template-columns: repeat(auto-fit, minmax(180px, 1fr)); }
.trend-dot { fill: var(--accent); stroke: var(--accent); }
.trend-data { margin-top: 10px; font-size: 12px; color: var(--muted); }
.trend-data summary { cursor: pointer; }
.trend-data ul { display: grid; gap: 2px; max-height: 220px; overflow: auto; margin: 10px 0 0; padding: 0; list-style: none; }
.trend-data li { display: flex; justify-content: space-between; gap: 12px; padding: 4px 0; border-bottom: 1px dashed var(--border); }
.share-list { display: grid; gap: 9px; max-height: 60vh; overflow: auto; padding: 16px; border: 1px solid var(--border); border-radius: 16px; background: var(--surface); box-shadow: var(--shadow-card); }
.share-row { display: grid; grid-template-columns: minmax(120px, 260px) minmax(0, 1fr) 68px; align-items: center; gap: 12px; }
.share-name { overflow: hidden; text-overflow: ellipsis; white-space: nowrap; font-family: ui-monospace, SFMono-Regular, Consolas, monospace; font-size: 12px; }
.share-bar { height: 10px; overflow: hidden; border-radius: 999px; background: var(--surface-hover); }
.share-fill { height: 100%; border-radius: 999px; background: var(--accent); }
.share-value { text-align: right; font-size: 13px; font-variant-numeric: tabular-nums; }
.reset-bar { display: flex; height: 22px; margin-bottom: 12px; overflow: hidden; border: 1px solid var(--border); border-radius: 999px; background: var(--surface); }
.reset-segment { height: 100%; }
.coverage-grid { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 12px; }
.dot { display: inline-block; width: 8px; height: 8px; margin-right: 6px; border-radius: 50%; }
.board-nav { margin-top: 14px; }
.inline-link { color: var(--accent); font-weight: 600; }
.inline-link:hover { color: var(--accent-hover); text-decoration: underline; }
@media (max-width: 900px) { .meta-strip { grid-template-columns: 1fr; } .share-row { grid-template-columns: minmax(90px, 160px) minmax(0, 1fr) 62px; } }
@media (max-width: 620px) { .panel-grid { grid-template-columns: 1fr; } }
@media (max-width: 650px) {
  .public-transparency { padding: 24px 12px; }
  header { align-items: flex-start; flex-wrap: wrap; }
  h1 { font-size: 25px; }
  .coverage-grid { grid-template-columns: 1fr; }
  .share-row { grid-template-columns: minmax(0, 1fr) 58px; }
  .share-bar { grid-column: 1 / -1; grid-row: 2; }
}
</style>
