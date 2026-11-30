<template>
  <section class="pmu-panel">
    <div class="pmu-heading">
      <div class="pmu-heading-copy">
        <h2>模型用量占比</h2>
      </div>
      <button class="button secondary" type="button" :disabled="loading" @click="load"><RefreshCw :class="{ spin: loading }" :size="16"/>刷新</button>
    </div>

    <p class="pmu-brief">日志用量 · 金额非订阅现金支出</p>

    <div class="pmu-controls">
      <div class="pmu-presets" role="group" aria-label="日期范围预设">
        <button v-for="option in presetOptions" :key="option.key" class="pmu-preset-btn" :class="{ active: preset === option.key }" type="button" :disabled="loading" @click="applyPreset(option.key)">{{ option.label }}</button>
      </div>
      <div v-if="preset === 'custom'" class="pmu-date-fields">
        <label class="pmu-date-field">开始日期<input v-model="rangeStart" type="date" :max="rangeEnd || todayLocal" :disabled="loading" @change="formError = ''" /></label>
        <label class="pmu-date-field">结束日期<input v-model="rangeEnd" type="date" :min="rangeStart" :max="todayLocal" :disabled="loading" @change="formError = ''" /></label>
        <button class="button secondary pmu-apply-btn" type="button" :disabled="loading" @click="applyCustomRange">查询</button>
      </div>
    </div>
    <p v-if="formError" class="pmu-form-error">{{ formError }}</p>

    <div v-if="error" class="alert error-alert pmu-error"><CircleAlert :size="16" />{{ error }}<span v-if="data" class="pmu-error-note">以下仍为 {{ data.start_date }} ~ {{ data.end_date }} 的数据</span></div>

    <div v-if="loading && !data" class="pmu-loading"><LoaderCircle class="spin" :size="18" /><span>正在读取模型用量…</span></div>

    <template v-if="data">
      <div class="pmu-meta">
        <span><strong>{{ data.start_date }} ~ {{ data.end_date }}</strong> · {{ rangeDays }} 天</span>
        <span v-if="loading" class="pmu-reloading"><LoaderCircle class="spin" :size="13" />正在重新加载…</span>
      </div>

      <template v-if="hasUsage">
        <div class="pmu-key-summary">
          <div><span>Token 合计 · MToken</span><strong>{{ formatMToken(data.totals.total_tokens) }}</strong></div>
          <div><span>请求数</span><strong>{{ formatInt(data.totals.requests) }}</strong></div>
          <div><span>标准成本 · USD</span><strong>{{ formatUsd(data.totals.cost) }}</strong></div>
        </div>
        <p class="pmu-summary-caption">{{ data.account_count }} 个账号 · {{ data.models.length }} 个模型</p>

        <div class="pmu-prop">
          <div class="pmu-prop-head">
            <div class="pmu-group-label">模型占比</div>
            <div class="pmu-metric-switch" role="group" aria-label="占比口径">
              <button v-for="option in metricOptions" :key="option.key" class="pmu-preset-btn" :class="{ active: metric === option.key }" type="button" @click="metric = option.key">{{ option.label }}</button>
            </div>
          </div>
          <div class="pmu-prop-bar" role="img" :aria-label="'模型' + activeMetric.label + '占比分布'">
            <div v-for="segment in segments" :key="segment.model" class="pmu-prop-seg" :style="{ width: segment.width.toFixed(3) + '%', background: segment.color }" :title="segment.model + ' ' + activeMetric.format(segment.value) + '（' + safeShare(segment.share) + '）'"></div>
          </div>
          <div class="pmu-prop-rows">
            <div v-for="row in sortedRows" :key="row.model" class="pmu-prop-row">
              <span class="pmu-dot" :style="{ background: colorByModel.get(row.model) }"></span>
              <span class="pmu-model-name" :title="row.model">{{ row.model }}</span>
              <span class="pmu-prop-value">{{ activeMetric.format(activeMetric.value(row)) }}{{ metric === 'tokens' ? ' MToken' : '' }}</span>
              <strong class="pmu-prop-share">{{ safeShare(row[activeMetric.shareKey]) }}</strong>
            </div>
          </div>
        </div>

        <details class="pmu-disclosure">
          <summary>Token 细分与费用详情</summary>
          <div class="pmu-summary">            <div class="pmu-card"><span>输入</span><strong>{{ formatMToken(data.totals.input_tokens) }}</strong><em>MToken</em></div>
            <div class="pmu-card"><span>输出</span><strong>{{ formatMToken(data.totals.output_tokens) }}</strong><em>MToken</em></div>
            <div class="pmu-card"><span>缓存写入</span><strong>{{ formatMToken(data.totals.cache_creation_tokens) }}</strong><em>MToken</em></div>
            <div class="pmu-card"><span>缓存读取</span><strong>{{ formatMToken(data.totals.cache_read_tokens) }}</strong><em>MToken</em></div>
            <div class="pmu-card"><span>实际费用（账号倍率）</span><strong>{{ formatUsd(data.totals.actual_cost) }}</strong><em>实际费用/标准 {{ ratioPercent(data.totals.actual_cost, data.totals.cost) }}</em></div>
            <div class="pmu-card"><span>账号成本</span><strong :class="{ 'pmu-unknown': isUnknown(data.totals.account_cost) }">{{ formatAccountCost(data.totals.account_cost) }}</strong><em>账号成本/标准 {{ ratioPercent(data.totals.account_cost, data.totals.cost) }}</em></div></div>
          <p class="pmu-token-note">总 Token = 输入 + 输出 + 缓存写入 + 缓存读取；输入为未命中缓存的上游分量，不含缓存命中部分。1 MToken = 1,000,000 Token。</p>
        </details>
        <details class="pmu-disclosure">
          <summary>完整模型明细</summary>
          <div class="pmu-detail-head">
            <div class="pmu-group-label">模型明细</div>
            <span class="pmu-detail-note">Token 单位 MToken（1M = 1,000,000）· 金额单位 USD · 按{{ activeMetric.label }}降序</span>
          </div>
          <div class="pmu-table-wrap">
            <table class="pmu-table">
              <thead>
                <tr>
                  <th class="pmu-th-model" scope="col">请求模型</th>
                  <th scope="col">请求数</th>
                  <th scope="col">输入 (M)</th>
                  <th scope="col">输出 (M)</th>
                  <th scope="col">缓存写入 (M)</th>
                  <th scope="col">缓存读取 (M)</th>
                  <th scope="col">总 Token (M)</th>
                  <th scope="col">标准成本</th>
                  <th scope="col">实际费用（账号倍率）</th>
                  <th scope="col">账号成本</th>
                  <th scope="col">实际费用/标准</th>
                  <th scope="col">账号成本/标准</th>
                </tr>
              </thead>
              <tbody>
                <tr v-for="row in sortedRows" :key="row.model">
                  <td class="pmu-cell-model"><span class="pmu-model-name" :title="row.model">{{ row.model }}</span></td>
                  <td><span class="pmu-cell-num">{{ formatInt(row.requests) }}</span><span class="pmu-share">{{ safeShare(row.request_share) }}</span></td>
                  <td>{{ formatMToken(row.input_tokens) }}</td>
                  <td>{{ formatMToken(row.output_tokens) }}</td>
                  <td>{{ formatMToken(row.cache_creation_tokens) }}</td>
                  <td>{{ formatMToken(row.cache_read_tokens) }}</td>
                  <td><span class="pmu-cell-num">{{ formatMToken(row.total_tokens) }}</span><span class="pmu-share">{{ safeShare(row.token_share) }}</span></td>
                  <td><span class="pmu-cell-num">{{ formatUsd(row.cost) }}</span><span class="pmu-share">{{ safeShare(row.cost_share) }}</span></td>
                  <td>{{ formatUsd(row.actual_cost) }}</td>
                  <td :class="{ 'pmu-unknown-cell': isUnknown(row.account_cost) }">{{ formatAccountCost(row.account_cost) }}</td>
                  <td>{{ ratioPercent(row.actual_cost, row.cost) }}</td>
                  <td>{{ ratioPercent(row.account_cost, row.cost) }}</td>
                </tr>
              </tbody>
              <tfoot>
                <tr>
                  <td class="pmu-cell-model">合计</td>
                  <td>{{ formatInt(data.totals.requests) }}</td>
                  <td>{{ formatMToken(data.totals.input_tokens) }}</td>
                  <td>{{ formatMToken(data.totals.output_tokens) }}</td>
                  <td>{{ formatMToken(data.totals.cache_creation_tokens) }}</td>
                  <td>{{ formatMToken(data.totals.cache_read_tokens) }}</td>
                  <td>{{ formatMToken(data.totals.total_tokens) }}</td>
                  <td>{{ formatUsd(data.totals.cost) }}</td>
                  <td>{{ formatUsd(data.totals.actual_cost) }}</td>
                  <td :class="{ 'pmu-unknown-cell': isUnknown(data.totals.account_cost) }">{{ formatAccountCost(data.totals.account_cost) }}</td>
                  <td>{{ ratioPercent(data.totals.actual_cost, data.totals.cost) }}</td>
                  <td>{{ ratioPercent(data.totals.account_cost, data.totals.cost) }}</td>
                </tr>
              </tfoot>
            </table>
          </div>
        </details>
      </template>

      <div v-else class="pmu-empty">
        <Inbox :size="22" />
        <strong>所选时间范围内没有用量记录</strong>
        <span>当前 Plus、Team 与 Business OAuth 账号在 {{ data.start_date }} ~ {{ data.end_date }} 内没有产生使用日志，可尝试调整日期范围。</span>
      </div>
    </template>
    <details class="pmu-disclosure"><summary>统计口径与数据时间</summary>
    <p class="pmu-scope"><Info :size="15" /><span>统计口径：汇总当前 Plus、Team 与 Business OAuth 账号在所选日期范围内的原始使用日志，按请求模型拆分请求数、Token 与费用；通过原系统统计接口读取已记录的用量，不发送模型测试请求。Token 以 MToken 显示（1M = 1,000,000），总 Token = 输入 + 输出 + 缓存写入 + 缓存读取（输入为未命中缓存的上游分量）。这不是 5h/7d 容量百分比的换算；所有金额均非订阅现金支出。账号维度下「实际费用（账号倍率）」与「账号成本」采用同一计算式（费用 × 账号倍率），两者可能一致，不代表用户余额实际扣款；账号成本缺失时显示「未知」，不按 0 处理。</span></p>
      <p v-if="data" class="pmu-token-note">生成于 {{ formatTime(data.generated_at) }} · 时区 {{ data.timezone || '—' }}</p>
    </details>
  </section>
</template>

<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { CircleAlert, Inbox, Info, LoaderCircle, RefreshCw } from 'lucide-vue-next'
import { api } from '@/api'
import type { PlusModelUsage } from '@shared/types'

type ModelRow = PlusModelUsage['models'][number]
type MetricKey = 'requests' | 'tokens' | 'cost'
type PresetKey = 'today' | '7d' | '30d' | 'custom'
interface MetricOption {
  key: MetricKey
  label: string
  shareKey: 'request_share' | 'token_share' | 'cost_share'
  value: (row: ModelRow) => number
  format: (value: number) => string
}

const MAX_RANGE_DAYS = 90
const MS_PER_DAY = 86_400_000
const PALETTE = ['#0ea5e9', '#8b5cf6', '#f59e0b', '#10b981', '#ef4444', '#ec4899', '#14b8a6', '#6366f1', '#84cc16', '#f97316', '#06b6d4', '#a855f7']

const presetOptions: Array<{ key: PresetKey; label: string }> = [
  { key: 'today', label: '今天' },
  { key: '7d', label: '最近 7 天' },
  { key: '30d', label: '最近 30 天' },
  { key: 'custom', label: '自定义' }
]
const metricOptions: MetricOption[] = [
  { key: 'requests', label: '按请求数', shareKey: 'request_share', value: row => row.requests, format: formatInt },
  { key: 'tokens', label: '按 Token', shareKey: 'token_share', value: row => row.total_tokens, format: formatMToken },
  { key: 'cost', label: '按标准成本', shareKey: 'cost_share', value: row => row.cost, format: value => formatUsd(value) }
]

const data = ref<PlusModelUsage | null>(null)
const loading = ref(false)
const error = ref('')
const formError = ref('')
const preset = ref<PresetKey>('7d')
const metric = ref<MetricKey>('tokens')
const rangeStart = ref('')
const rangeEnd = ref('')
let requestSeq = 0

function toLocalDateKey(date: Date): string {
  return date.getFullYear() + '-' + String(date.getMonth() + 1).padStart(2, '0') + '-' + String(date.getDate()).padStart(2, '0')
}
function addDays(date: Date, days: number): Date {
  const next = new Date(date)
  next.setDate(next.getDate() + days)
  return next
}
function parseDateKey(key: string): Date | null {
  const match = /^(\d{4})-(\d{2})-(\d{2})$/.exec(key.trim())
  if (!match) return null
  const year = Number(match[1])
  const month = Number(match[2])
  const day = Number(match[3])
  const date = new Date(year, month - 1, day)
  if (date.getFullYear() !== year || date.getMonth() !== month - 1 || date.getDate() !== day) return null
  return date
}
function daysInclusive(start: Date, end: Date): number { return Math.round((end.getTime() - start.getTime()) / MS_PER_DAY) + 1 }
function browserTimezone(): string { try { return Intl.DateTimeFormat().resolvedOptions().timeZone ?? '' } catch { return '' } }

const todayLocal = computed(() => toLocalDateKey(new Date()))
const activeMetric = computed(() => metricOptions.find(option => option.key === metric.value) ?? metricOptions[0])

const hasUsage = computed(() => {
  if (!data.value) return false
  const totals = data.value.totals
  return data.value.models.length > 0 && (totals.requests > 0 || totals.total_tokens > 0 || totals.cost > 0 || totals.actual_cost > 0)
})
const rangeDays = computed(() => {
  if (!data.value) return 0
  const start = parseDateKey(data.value.start_date)
  const end = parseDateKey(data.value.end_date)
  if (!start || !end) return 0
  return daysInclusive(start, end)
})
const sortedRows = computed(() => {
  if (!data.value) return []
  return [...data.value.models].sort((a, b) => activeMetric.value.value(b) - activeMetric.value.value(a))
})
const colorByModel = computed(() => {
  const map = new Map<string, string>()
  data.value?.models.forEach((row, index) => map.set(row.model, PALETTE[index % PALETTE.length]))
  return map
})
const segments = computed(() => {
  const rows = sortedRows.value
  const total = rows.reduce((sum, row) => sum + activeMetric.value.value(row), 0)
  return rows.map(row => {
    const value = activeMetric.value.value(row)
    return {
      model: row.model,
      color: colorByModel.value.get(row.model) ?? '#94a3b8',
      value,
      share: row[activeMetric.value.shareKey],
      width: total > 0 ? (value / total) * 100 : 0
    }
  })
})

function safeNumber(value: number | null | undefined): number { return typeof value === 'number' && Number.isFinite(value) ? value : 0 }
function isUnknown(value: number | null | undefined): boolean { return value === undefined || value === null || !Number.isFinite(value) }
function formatInt(value: number | null | undefined): string { return safeNumber(value).toLocaleString('zh-CN') }
function formatMToken(value: number | null | undefined): string {
  return (safeNumber(value) / 1_000_000).toLocaleString('zh-CN', { minimumFractionDigits: 2, maximumFractionDigits: 2 })
}
function formatUsd(value: number | null | undefined): string {
  const amount = safeNumber(value)
  return '$' + amount.toLocaleString('zh-CN', { minimumFractionDigits: 2, maximumFractionDigits: 2 })
}
function formatAccountCost(value: number | null | undefined): string { return isUnknown(value) ? '未知' : formatUsd(value) }
function safeShare(value: number | null | undefined): string { return typeof value === 'number' && Number.isFinite(value) ? value.toFixed(2) + '%' : '—' }
function ratioPercent(numerator: number | null | undefined, denominator: number | null | undefined): string {
  if (isUnknown(numerator) || isUnknown(denominator)) return '—'
  const den = denominator as number
  if (den === 0) return '—'
  return (((numerator as number) / den) * 100).toFixed(2) + '%'
}
function formatTime(value: string | null | undefined): string { return value ? new Date(value).toLocaleString('zh-CN', { hour12: false }) : '—' }

function detectPreset(): PresetKey {
  const today = toLocalDateKey(new Date())
  if (rangeStart.value === today && rangeEnd.value === today) return 'today'
  if (rangeStart.value === toLocalDateKey(addDays(new Date(), -6)) && rangeEnd.value === today) return '7d'
  if (rangeStart.value === toLocalDateKey(addDays(new Date(), -29)) && rangeEnd.value === today) return '30d'
  return 'custom'
}
function applyPreset(next: PresetKey) {
  preset.value = next
  if (next === 'custom') return
  const today = new Date()
  if (next === 'today') { rangeStart.value = toLocalDateKey(today); rangeEnd.value = toLocalDateKey(today) }
  else if (next === '7d') { rangeStart.value = toLocalDateKey(addDays(today, -6)); rangeEnd.value = toLocalDateKey(today) }
  else if (next === '30d') { rangeStart.value = toLocalDateKey(addDays(today, -29)); rangeEnd.value = toLocalDateKey(today) }
  void load()
}
function applyCustomRange() { preset.value = detectPreset(); void load() }

function validateRange(): { start: string; end: string } | string {
  const start = parseDateKey(rangeStart.value)
  const end = parseDateKey(rangeEnd.value)
  if (!rangeStart.value || !rangeEnd.value || !start || !end) return '请选择完整的开始与结束日期（YYYY-MM-DD）'
  if (start.getTime() > end.getTime()) return '开始日期不能晚于结束日期'
  if (end.getTime() > parseDateKey(todayLocal.value)!.getTime()) return '结束日期不能晚于今天'
  const days = daysInclusive(start, end)
  if (days > MAX_RANGE_DAYS) return '日期范围不能超过 ' + MAX_RANGE_DAYS + ' 天（当前 ' + days + ' 天）'
  return { start: rangeStart.value.trim(), end: rangeEnd.value.trim() }
}

async function load() {
  if (loading.value) return
  const validation = validateRange()
  if (typeof validation === 'string') { formError.value = validation; return }
  formError.value = ''
  const seq = ++requestSeq
  loading.value = true
  error.value = ''
  try {
    const result = await api.plusModelUsage({ start_date: validation.start, end_date: validation.end, timezone: browserTimezone() || undefined })
    if (seq !== requestSeq) return
    data.value = result
  } catch (cause) {
    if (seq !== requestSeq) return
    error.value = cause instanceof Error ? cause.message : '读取模型用量失败'
  } finally {
    if (seq === requestSeq) loading.value = false
  }
}

function initDefaultRange() {
  const today = new Date()
  rangeStart.value = toLocalDateKey(addDays(today, -6))
  rangeEnd.value = toLocalDateKey(today)
  preset.value = '7d'
}

onMounted(() => { initDefaultRange(); void load() })
</script>

<style scoped>
.pmu-panel { margin-top: 26px; display: grid; gap: 14px; }
.pmu-heading { display: flex; align-items: flex-start; justify-content: space-between; gap: 16px; }
.pmu-heading-copy { min-width: 0; }
.pmu-heading h2 { margin: 0; font-size: 17px; line-height: 1.3; }
.pmu-heading p { margin: 4px 0 0; color: var(--muted); font-size: 13px; }
.pmu-scope { display: flex; align-items: flex-start; gap: 8px; margin: 0; padding: 10px 12px; border: 1px solid var(--border); background: var(--surface-subtle); color: var(--text-secondary); font-size: 13px; line-height: 1.65; }
.pmu-scope svg { flex: 0 0 auto; margin-top: 2px; color: var(--info); }
.pmu-controls { display: flex; align-items: flex-end; justify-content: space-between; gap: 12px; flex-wrap: wrap; padding: 10px 12px; border: 1px solid var(--border); background: var(--surface); }
.pmu-presets { display: inline-flex; gap: 4px; padding: 4px; border: 1px solid var(--border); background: var(--surface); }
.pmu-preset-btn { min-height: 30px; border: 0; border-radius: 8px; padding: 0 12px; background: transparent; color: var(--muted); font-size: 13px; font-weight: 600; cursor: pointer; white-space: nowrap; }
.pmu-preset-btn:hover:not(:disabled) { color: var(--text); background: var(--surface-hover); }
.pmu-preset-btn.active { background: var(--accent-soft); color: var(--accent); font-weight: 700; }
.pmu-date-fields { display: flex; align-items: flex-end; gap: 8px; flex-wrap: wrap; }
.pmu-date-field { display: grid; gap: 4px; color: var(--muted); font-size: 13px; font-weight: 700; }
.pmu-date-field input { width: 150px; min-height: 34px; font-size: 13px; }
.pmu-apply-btn { min-height: 34px; padding: 0 12px; font-size: 13px; }
.pmu-form-error { margin: 0; color: var(--danger); font-size: 13px; }
.pmu-error { flex-wrap: wrap; }
.pmu-error-note { flex: 1 1 100%; color: var(--danger); font-size: 13px; }
.pmu-loading { display: flex; align-items: center; gap: 10px; padding: 18px 2px; color: var(--muted); }
.pmu-meta { display: flex; align-items: center; gap: 6px 16px; flex-wrap: wrap; color: var(--muted); font-size: 13px; }
.pmu-meta strong { color: var(--text); }
.pmu-reloading { display: inline-flex; align-items: center; gap: 6px; }
.pmu-summary-group { display: grid; gap: 8px; }
.pmu-group-label { color: var(--text-secondary); font-size: 13px; font-weight: 700; }
.pmu-summary { display: grid; grid-template-columns: repeat(auto-fit, minmax(150px, 1fr)); gap: 10px; }
.pmu-card { display: grid; gap: 5px; padding: 12px 14px; border: 1px solid var(--border); background: var(--surface); }
.pmu-card span { color: var(--muted); font-size: 13px; }
.pmu-card strong { font-size: 19px; line-height: 1.2; font-variant-numeric: tabular-nums; }
.pmu-card em { color: var(--muted); font-size: 13px; font-style: normal; }
.pmu-token-note { margin: 0; color: var(--muted); font-size: 13px; }
.pmu-unknown { color: var(--muted); }
.pmu-prop { display: grid; gap: 8px; }
.pmu-prop-head { display: flex; align-items: center; justify-content: space-between; gap: 12px; flex-wrap: wrap; }
.pmu-metric-switch { display: inline-flex; gap: 4px; padding: 4px; border: 1px solid var(--border); background: var(--surface); }
.pmu-prop-bar { display: flex; height: 26px; border: 1px solid var(--border); background: var(--surface); overflow: hidden; }
.pmu-prop-seg { height: 100%; min-width: 0; }
.pmu-prop-rows { border: 1px solid var(--border); border-top: 0; background: var(--surface); }
.pmu-prop-row { display: grid; grid-template-columns: 14px minmax(140px, 1.5fr) minmax(110px, 1fr) 64px; align-items: center; gap: 10px; padding: 8px 12px; border-bottom: 1px solid var(--surface-hover); font-size: 13px; }
.pmu-prop-row:last-child { border-bottom: 0; }
.pmu-dot { width: 10px; height: 10px; border-radius: 2px; }
.pmu-model-name { min-width: 0; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; font-family: ui-monospace, SFMono-Regular, Consolas, monospace; font-size: 13px; }
.pmu-prop-value { text-align: right; font-variant-numeric: tabular-nums; }
.pmu-prop-share { text-align: right; color: var(--muted); font-variant-numeric: tabular-nums; }
.pmu-detail { display: grid; gap: 8px; }
.pmu-detail-head { display: flex; align-items: baseline; justify-content: space-between; gap: 12px; flex-wrap: wrap; }
.pmu-detail-note { color: var(--muted); font-size: 13px; }
.pmu-table-wrap { width: 100%; overflow: auto; border: 1px solid var(--border); background: var(--surface); }
.pmu-table { width: 100%; min-width: 1120px; border-collapse: collapse; }
.pmu-overview-table { min-width: 820px; }
.pmu-overview-table th:first-child, .pmu-overview-table td:first-child { text-align: left; }
.pmu-overview-model { font-family: ui-monospace, SFMono-Regular, Consolas, monospace; }
.pmu-overview-model .pmu-dot { display: inline-block; margin-right: 8px; }
.pmu-table th { height: 40px; padding: 0 10px; border-bottom: 1px solid var(--border); background: var(--surface-subtle); color: var(--muted); font-size: 13px; font-weight: 700; text-align: right; white-space: nowrap; }
.pmu-table td { padding: 7px 10px; border-bottom: 1px solid var(--surface-hover); color: var(--text-secondary); font-size: 13px; text-align: right; white-space: nowrap; font-variant-numeric: tabular-nums; }
.pmu-table tbody tr:last-child td { border-bottom: 0; }
.pmu-table tbody tr:hover { background: var(--surface-subtle); }
.pmu-table tfoot td { background: var(--surface-subtle); border-top: 1px solid var(--border-strong); font-weight: 700; }
.pmu-th-model, .pmu-cell-model { text-align: left; }
.pmu-cell-model { min-width: 150px; }
.pmu-cell-num { display: inline-block; }
.pmu-share { margin-left: 6px; color: var(--muted); font-size: 13px; }
.pmu-unknown-cell { color: var(--muted); }
.pmu-empty { display: grid; justify-items: center; gap: 7px; min-height: 150px; align-content: center; padding: 22px; border: 1px dashed var(--border-strong); background: var(--surface); color: var(--muted); text-align: center; }
.pmu-empty svg { color: #9ba6a2; }
.pmu-empty strong { color: var(--text); font-size: 14px; }
.pmu-empty span { font-size: 13px; line-height: 1.6; }
@media (max-width: 980px) {
  .pmu-controls { align-items: stretch; flex-direction: column; }
  .pmu-date-fields { width: 100%; }
  .pmu-date-field { flex: 1; min-width: 130px; }
  .pmu-date-field input { width: 100%; }
  .pmu-prop-row { grid-template-columns: 14px minmax(0, 1fr) auto auto; }
}
@media (max-width: 620px) {
  .pmu-heading { align-items: stretch; flex-direction: column; gap: 10px; }
  .pmu-presets { width: 100%; overflow-x: auto; }
  .pmu-date-fields { flex-wrap: wrap; }
  .pmu-apply-btn { flex: 1; }
  .pmu-summary { grid-template-columns: repeat(2, minmax(0, 1fr)); }
  .pmu-card strong { font-size: 17px; }
  .pmu-meta { align-items: flex-start; flex-direction: column; gap: 4px; }
}
.pmu-card, .pmu-table-wrap, .pmu-empty { border-radius: 16px; box-shadow: var(--shadow-card); }
.pmu-scope, .pmu-controls, .pmu-presets, .pmu-metric-switch { border-radius: 12px; }
.pmu-prop-bar { border-radius: 12px 12px 0 0; }
.pmu-prop-rows { border-radius: 0 0 12px 12px; overflow: hidden; }

.pmu-panel { min-width: 0; padding: 24px; border: 1px solid var(--border); border-radius: 16px; background: var(--surface); color: var(--text); gap: 20px; font-size: 14px; }
.pmu-panel > *, .pmu-prop > *, .pmu-summary > * { min-width: 0; }
.pmu-heading h2 { font-size: 20px; }
.pmu-heading p { margin-top: 6px; }
.pmu-brief, .pmu-summary-caption { margin: 0; font-size: 13px; color: var(--muted); }
.pmu-controls { padding: 14px; gap: 16px; background: var(--surface-subtle); }
.pmu-presets, .pmu-metric-switch { flex-wrap: wrap; max-width: 100%; }
.pmu-preset-btn { min-height: 38px; font-size: 14px; padding: 0 10px; }
.pmu-date-field { min-width: 0; }
.pmu-date-field input { min-height: 40px; font-size: 14px; max-width: 100%; }
.pmu-key-summary { display: grid; grid-template-columns: repeat(3, minmax(0, 1fr)); gap: 24px; padding: 8px 0; }
.pmu-key-summary > div { display: grid; gap: 10px; min-width: 0; }
.pmu-key-summary span { color: var(--muted); font-size: 14px; }
.pmu-key-summary strong { font-size: 28px; line-height: 1.25; overflow-wrap: anywhere; font-variant-numeric: tabular-nums; }
.pmu-key-summary > div:first-child strong { color: var(--accent); }
.pmu-prop { gap: 14px; }
.pmu-group-label { font-size: 16px; color: var(--text); }
.pmu-prop-bar { border-radius: 8px; height: 18px; }
.pmu-prop-rows { border: 0; border-radius: 0; }
.pmu-prop-row { grid-template-columns: 10px minmax(0, 1fr) auto auto; padding: 14px 0; gap: 12px; font-size: 14px; border-bottom: 1px solid var(--border); }
.pmu-model-name { font-size: 14px; }
.pmu-prop-share { color: var(--text); min-width: 65px; }
.pmu-disclosure { min-width: 0; border-top: 1px solid var(--border); padding-top: 16px; }
.pmu-disclosure > summary { cursor: pointer; font-size: 14px; font-weight: 600; line-height: 1.7; }
.pmu-disclosure > summary::marker { color: var(--accent); }
.pmu-disclosure > summary:focus-visible { outline: 2px solid var(--accent); outline-offset: 4px; }
.pmu-disclosure[open] > summary { margin-bottom: 16px; }
.pmu-disclosure .pmu-token-note { margin-top: 14px; line-height: 1.7; }
.pmu-summary { grid-template-columns: repeat(auto-fit, minmax(180px, 1fr)); gap: 14px; }
.pmu-card { padding: 16px; background: var(--surface-subtle); }
.pmu-card span { font-size: 14px; }
.pmu-card strong { font-size: 24px; overflow-wrap: anywhere; }
.pmu-detail-head { margin-bottom: 14px; }
.pmu-table-wrap { min-width: 0; max-width: 100%; }
.pmu-table th, .pmu-table td { font-size: 14px; padding: 14px 12px; }
.pmu-scope { font-size: 13px; line-height: 1.8; }
@media (max-width: 600px) {
  .pmu-panel { padding: 18px; }
  .pmu-heading { flex-direction: row; align-items: center; }
  .pmu-presets { display: grid; grid-template-columns: repeat(4, minmax(0, 1fr)); }
  .pmu-presets .pmu-preset-btn { min-width: 0; padding: 0 4px; }
  .pmu-key-summary { grid-template-columns: 1fr 1fr; gap: 20px; }
  .pmu-key-summary > div:first-child { grid-column: 1 / -1; }
  .pmu-date-fields { width: 100%; display: grid; grid-template-columns: minmax(0, 1fr); gap: 12px; }
  .pmu-date-field input { width: 100%; box-sizing: border-box; }
  .pmu-prop-row { grid-template-columns: 10px minmax(0, 1fr) auto; gap: 8px; }
  .pmu-prop-row .pmu-model-name { white-space: normal; overflow-wrap: anywhere; }
  .pmu-prop-value { grid-column: 2; text-align: left; font-size: 13px; color: var(--muted); }
  .pmu-prop-share { grid-column: 3; grid-row: 1 / span 2; }
}
</style>
