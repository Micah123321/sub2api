<template>
  <AppShell>
    <div class="page plus-page">
      <div class="page-heading">
        <div><h1>Plus / Team 用量面板</h1><p>统一查看 Plus、Team 与 Business 账号的用量和状态</p></div>
        <div class="heading-actions"><span class="auto-sync"><span/>每 30 秒更新</span>
          <button class="button secondary" type="button" :disabled="loading || refreshing" @click="load(false)"><RefreshCw :class="{ spin: loading }" :size="17"/>刷新</button>
          <button class="button secondary" type="button" :disabled="loading || refreshing" @click="load(true)"><LoaderCircle v-if="refreshing" class="spin" :size="16"/><DatabaseZap v-else :size="16"/>强制采样</button>
        </div>
      </div>

      <div v-if="error" class="alert error-alert"><CircleAlert :size="17"/>{{ error }}</div>

      <template v-if="panel">
        <section class="panel-grid" aria-label="号池用量概览">
          <div class="stat-card"><span>5h 加权用量</span><strong :class="hasFiveHourData ? utilTone(panel.avg_used_5h_percent) : 'no-data'">{{ hasFiveHourData ? panel.avg_used_5h_percent.toFixed(1) : '暂无数据' }}<small v-if="hasFiveHourData">%</small></strong><em>按套餐容量加权 · 排除 7d 已用尽账号</em></div>
          <div class="stat-card"><span>7d 整体利用率</span><strong :class="panel.accounts_with_7d_data ? utilTone(panel.utilization_percent) : 'no-data'">{{ panel.accounts_with_7d_data ? panel.utilization_percent.toFixed(1) : '暂无数据' }}<small v-if="panel.accounts_with_7d_data">%</small></strong><em>已用 {{ panel.used_units.toFixed(1) }} / {{ panel.capacity_units }} 单位</em></div>
          <div class="stat-card"><span>号池账号</span><strong>{{ panel.total_accounts }}<small>个</small></strong><em class="plan-breakdown">{{ planBreakdown }}</em><em>正常 {{ panel.status_counts.active }} · 限流 {{ panel.status_counts.rate_limited }} · 其他 {{ panel.status_counts.other }}</em></div>
          <div class="stat-card"><span>7d 总容量</span><strong>{{ panel.capacity_units.toFixed(0) }}<small>单位</small></strong><em>剩余 {{ panel.free_units.toFixed(1) }} 单位</em></div>
        </section>

        <div class="overview-grid">
          <section class="prediction-panel overview-card">
            <div class="section-subheading"><h2>剩余额度预测</h2><span class="forecast-state" :class="{ 'text-danger': forecastAtRisk }">{{ forecastState }}</span></div>
            <div class="forecast-value"><Gauge :size="24"/><strong :class="{ 'text-danger': forecastAtRisk }">{{ forecastValue }}</strong><span v-if="panel.prediction.hours_until_exhausted !== null">{{ panel.prediction.mode === 'partial_data' ? '已覆盖账号预计可用' : '按当前周期均速' }}</span></div>
            <div v-if="panel.accounts_with_7d_data" class="capacity-bar" role="img" :aria-label="'7d 已用 ' + panel.utilization_percent.toFixed(1) + '%' "><div class="capacity-fill" :class="utilClass(panel.utilization_percent)" :style="{ width: Math.min(100, Math.max(0, panel.utilization_percent)) + '%' }"></div></div>
            <p class="forecast-caption">估算余量 {{ (panel.prediction.estimated_free_units ?? panel.free_units).toFixed(1) }} 单位 · {{ panel.prediction.hours_until_reset === null ? '重置时间待同步' : '覆盖账号下一次重置在 ' + formatHours(panel.prediction.hours_until_reset) + '后' }}</p>
            <p class="forecast-caption">预测覆盖 {{ panel.prediction.accounted_accounts }} / {{ panel.total_accounts }} 个账号<span v-if="excludedAccounts > 0">，另 {{ excludedAccounts }} 个因数据不足或暂不参与调度而未计入</span></p>
            <details class="usage-explainer"><summary>预测与统计口径</summary><div class="explanation-body"><p>逐账号用 7d 已用比例除以该账号本周期已过时长，得到周期平均消耗速度；余量和速度均按套餐容量加权，再用同一批账号的总余量除以总速度。0% 账号计入余量，不稀释已有消耗速度。</p><p>预测覆盖 {{ panel.prediction.accounted_accounts }} 个账号，容量 {{ panel.prediction.estimated_capacity_units ?? panel.prediction.accounted_accounts * 100 }} 单位；折算整周期平均需求 {{ panel.prediction.full_cycle_usage_percent?.toFixed(1) ?? '—' }}%。缺失用量、重置未知或过期、非零用量周期不足 1 小时的账号暂不参与估算，停用或暂停调度的账号也不计入。</p><p>预测按当前周期均速及当前余量推算，只比较覆盖账号下一次已知重置，未计入后续分批重置补充。负载变化、5h 限制和分组约束仍会影响实际可用性。</p><p>按保守容量折算：Plus 的 7d 容量为 100 单位，Team / Business 为 500 单位（$350 / $70）；5h 按 $15 / $70 加权，并排除 7d 已用尽账号。权重为估算参数，各账号自身用量百分比保持原值。已知用量在对应窗口到期后归零，缺失用量保留未知；顶部刷新和强制采样读取已保存的用量。账号明细中的“刷新额度”仅查询该账号的当前额度，不消耗或重置额度。</p></div></details>
          </section>
          <section class="reset-panel overview-card">
            <div class="section-subheading"><h2>7d 重置分布</h2><span>{{ panel.total_accounts }} 个账号</span></div>
            <div class="reset-grid">
              <div><strong>{{ panel.reset_stats.buckets.lt24h }}</strong><span>24 小时内</span></div>
              <div><strong>{{ panel.reset_stats.buckets.from24to48h }}</strong><span>24–48 小时</span></div>
              <div><strong>{{ panel.reset_stats.buckets.after48h }}</strong><span>48 小时以上</span></div>
              <div><strong>{{ panel.reset_stats.buckets.unknown }}</strong><span>未知 / 已过期</span></div>
            </div>
            <div class="reset-next"><span>全号池下一次重置</span><strong>{{ formatTime(panel.reset_stats.next_7d_reset_at) }}</strong></div>
            <details class="usage-explainer"><summary>查看重置时间详情</summary><div class="explanation-body"><p>平均距下次重置：{{ panel.reset_stats.avg_hours_until_7d_reset === null ? '未知' : formatHours(panel.reset_stats.avg_hours_until_7d_reset) }}</p><p>最后一批重置：{{ formatTime(panel.reset_stats.last_7d_reset_at) }}</p></div></details>
          </section>
        </div>

        <section class="scheduler-panel overview-card" aria-label="订阅账号动态调度">
          <div class="section-subheading"><h2>订阅账号动态调度</h2><span class="pill" :class="schedulerEnabled === true ? 'pill-ok' : 'pill-muted'">{{ schedulerEnabled === true ? '已开启' : schedulerEnabled === false ? '未开启' : '状态待确认' }}</span></div>
          <p class="scheduler-description">{{ schedulerEnabled === true ? '新会话在 Plus、Team 和 Business 中优先使用更早到期的账号，再考虑 7d 零用量、重置时间和剩余额度。已有对话保持账号，继续复用缓存。' : schedulerEnabled === false ? '当前沿用原调度规则。可在主站管理设置中开启订阅账号动态调度，减少重置前的额度闲置。' : '暂未取得后端开关状态。下方显示账号的调度参考条件，实际启用状态以主站管理设置为准。' }}</p>
          <p class="scheduling-legend">到期提醒：3 天内优先使用，3–7 天关注；更晚的保留日期，按常规条件显示。</p>
          <details class="usage-explainer"><summary>查看调度与缓存保护规则</summary><div class="explanation-body"><p>开启后，同一手工优先级与能力分层内，有效到期日期越早越优先；同一到期日期先考虑 7d 零用量，再按重置时间、剩余额度和当前负载分配。缺少可用到期信息的账号继续按原规则排序。</p><p>优先使用上游订阅到期时间；仅 Plus 缺少有效字段时，按名称中独立的中文或 YYYY-MM-DD 日期加一个自然月估算，以北京时间起算，月末截到下个月最后一天。名称估算仅影响排序，不作为停用依据；未来、歧义或无效的名称日期不加急；仍属 Plus 的已过期估算保留排序优先权。</p><p>“即将到期”和“临近到期”按剩余 3 天、7 天分级提醒。提醒等级仅用于区分紧迫程度，实际分配仍按到期日期和上述规则排序；账号表按 7d 用量显示，不代表请求分配顺序。</p><p>已有对话保持原账号。短暂繁忙时优先等待，额度耗尽或持续故障时按恢复规则处理。账号级提示为参考，实际分配同时遵守分组、手工优先级、模型能力与并发限制。</p><p>用量缺失、采集超过 8 小时或重置时间已经过去时，等待有效数据，不继续加急旧周期。</p></div></details>
        </section>

        <section class="scheduler-panel overview-card" aria-labelledby="dot-heading">
          <div class="section-subheading"><h2 id="dot-heading">Dot 自动兜底</h2><span class="pill" :class="dotEnabled ? 'pill-ok' : 'pill-muted'">{{ dotEnabled === null ? '设置暂不可用' : dotEnabled ? '已开启' : '已关闭' }}</span></div>
          <p class="scheduler-description">单个账号 7d 耗尽时优先切到 Dot。排除这些账号后，全池 5h 加权用量超过 80% 时，稳定选取一半符合条件的账号切换。条件解除后自动账号回到普通模式，手动 Dot 保持不变。</p>
          <button v-if="dotEnabled !== null" class="button secondary dot-stop" type="button" :disabled="dotSaving" :aria-pressed="dotEnabled" @click="toggleDot"><Power :size="15"/>{{ dotSaving ? '正在保存…' : dotEnabled ? '关闭自动兜底' : '开启自动兜底' }}</button>
          <p v-if="dotNotice" class="scheduling-legend" role="status">{{ dotNotice }}</p>
        </section>

        <section class="accounts-panel overview-card">
          <div class="section-subheading"><h2>账号明细</h2><span>{{ panel.accounts.length }} 个账号 · 按 7d 用量排序</span></div>
          <p class="dot-caption">两种模式独立展示，切换模式不隐藏已有用量。请求、tokens（含缓存）和费用按最近 5h / 7d 滚动统计；普通额度按上游周期重置。Dot 滚动统计无固定重置时间；旧记录未确认归属时标记为历史待区分。</p>
          <button v-if="mobile" class="button secondary mobile-layout-toggle" type="button" :aria-pressed="mobileTable" @click="mobileTable = !mobileTable"><Table2 :size="15"/>{{ mobileTable ? '切换为卡片' : '切换为横向表格' }}</button>
          <div v-if="!mobile || mobileTable" class="table-wrap" role="region" aria-label="账号用量明细" tabindex="0">
            <table class="data-table usage-table">
              <thead><tr><th>账号</th><th>操作</th><th>套餐</th><th>状态</th><th>当前模式</th><th>普通模式用量</th><th>Dot 模式用量</th><th>调度参考</th><th>7d 预测</th></tr></thead>
              <tbody>
                <tr v-for="row in displayRows" :key="row.id">
                  <td class="cell-name" :title="row.name">{{ row.name }}</td>
                  <td><button type="button" class="button secondary row-refresh" :disabled="pendingRows.has(row.id)" :aria-busy="pendingRows.has(row.id)" :aria-label="row.name + '：刷新额度'" @click="refreshAccount(row.id)"><RefreshCw :size="14" :class="{ spin: pendingRows.has(row.id) }"/>{{ pendingRows.has(row.id) ? '查询中…' : '刷新额度' }}</button><small v-if="rowNotices[row.id]" class="refresh-notice" :class="rowNotices[row.id]?.tone" role="status">{{ rowNotices[row.id]?.text }}</small></td>
                  <td><span class="usage-plan" :class="row.plan">{{ row.planLabel }}</span></td>
                  <td><span class="pill" :class="row.statusClass">{{ row.statusText }}</span></td>
                  <td><span class="pill" :class="row.dotModeClass">{{ row.dotMode }}</span><small v-if="row.dotReason" class="dot-detail">{{ row.dotReason }}</small></td>
                  <td class="mode-usage"><div class="mode-window" v-for="(window, index) in row.normalWindows" :key="window.key"><div class="mode-window-heading"><b>{{ window.key }}</b><strong>{{ index === 0 ? row.fiveHour.percent : row.sevenDay.percent }}</strong><small :title="index === 0 ? row.fiveHour.resetTime : row.sevenDay.resetTime">{{ (index === 0 ? row.fiveHour.resetAt : row.sevenDay.resetAt) ? (index === 0 ? row.fiveHourCountdown : row.sevenDayCountdown) + '重置' : '无重置时间' }}</small></div><div class="mini-bar"><div class="mini-fill" :class="index === 0 ? row.fiveHour.barClass : row.sevenDay.barClass" :style="{ width: index === 0 ? row.fiveHour.width : row.sevenDay.width }"></div></div><div class="mode-window-heading"><strong>{{ window.cost }}</strong><small :title="window.tokens">{{ window.detail }}</small></div></div></td>
                  <td class="mode-usage"><div class="mode-window" v-for="window in row.dotWindows" :key="window.key"><div class="mode-window-heading"><b>{{ window.key }}</b><strong>{{ window.cost }}</strong></div><small class="dot-detail" :title="window.tokens">{{ window.detail }}</small></div></td>
                  <td><span class="scheduler-hint" :class="row.schedulingClass" :title="row.schedulingDetail">{{ row.schedulingLabel }}</span><small v-if="row.expiryLabel" class="scheduling-expiry">{{ row.expiryLabel }}</small></td>
                  <td><span class="account-forecast" :class="row.predictionTone" :title="row.predictionDetail">{{ row.predictionLabel }}</span></td>
                </tr>
              </tbody>
            </table>
          </div>
          <div v-else class="mobile-account-list">
            <article v-for="row in displayRows" :key="row.id" class="mobile-account">
              <div class="mobile-account-heading"><strong :title="row.name">{{ row.name }}</strong><span class="pill" :class="row.statusClass">{{ row.statusText }}</span></div>
              <div class="mobile-plan"><span class="usage-plan" :class="row.plan">{{ row.planLabel }}</span><button type="button" class="button secondary row-refresh" :disabled="pendingRows.has(row.id)" :aria-busy="pendingRows.has(row.id)" :aria-label="row.name + '：刷新额度'" @click="refreshAccount(row.id)"><RefreshCw :size="14" :class="{ spin: pendingRows.has(row.id) }"/>{{ pendingRows.has(row.id) ? '查询中…' : '刷新额度' }}</button></div>
              <small v-if="rowNotices[row.id]" class="refresh-notice" :class="rowNotices[row.id]?.tone" role="status">{{ rowNotices[row.id]?.text }}</small>
              <div class="mobile-scheduling"><span>当前模式</span><div><span class="pill" :class="row.dotModeClass">{{ row.dotMode }}</span><small class="dot-detail">{{ row.dotReason }}</small></div></div>
              <section class="mobile-mode"><h3>普通模式用量</h3><div class="mode-window" v-for="(window, index) in row.normalWindows" :key="window.key"><div class="mode-window-heading"><b>{{ window.key }}</b><strong>{{ index === 0 ? row.fiveHour.percent : row.sevenDay.percent }}</strong><small :title="index === 0 ? row.fiveHour.resetTime : row.sevenDay.resetTime">{{ (index === 0 ? row.fiveHour.resetAt : row.sevenDay.resetAt) ? (index === 0 ? row.fiveHourCountdown : row.sevenDayCountdown) + '重置' : '无重置时间' }}</small></div><div class="mini-bar"><div class="mini-fill" :class="index === 0 ? row.fiveHour.barClass : row.sevenDay.barClass" :style="{ width: index === 0 ? row.fiveHour.width : row.sevenDay.width }"></div></div><div class="mode-window-heading"><strong>{{ window.cost }}</strong><small :title="window.tokens">{{ window.detail }}</small></div></div></section>
              <section class="mobile-mode"><h3>Dot 模式用量</h3><div class="mode-window" v-for="window in row.dotWindows" :key="window.key"><div class="mode-window-heading"><b>{{ window.key }}</b><strong>{{ window.cost }}</strong></div><small class="dot-detail" :title="window.tokens">{{ window.detail }}</small></div></section>
              <div class="mobile-scheduling"><span>调度参考</span><div class="mobile-scheduling-detail"><span class="scheduler-hint" :class="row.schedulingClass" :title="row.schedulingDetail">{{ row.schedulingLabel }}</span><small v-if="row.expiryLabel" class="scheduling-expiry">{{ row.expiryLabel }}</small></div></div>
              <div class="mobile-exhaust"><span>7d 预测</span><strong :class="row.predictionTone" :title="row.predictionDetail">{{ row.predictionLabel }}</strong></div>
            </article>
          </div>
          <p v-if="panel.accounts.length === 0" class="hint">当前没有 Plus、Team 或 Business OAuth 账号。</p>
          <nav v-if="panel.accounts.length" class="pagination account-pagination" aria-label="账号明细分页">
            <label>每页<select v-model.number="pageSize"><option v-for="size in [20, 50, 100]" :key="size" :value="size">{{ size }}</option></select></label>
            <button class="icon-button bordered" type="button" title="上一页" aria-label="上一页" :disabled="page <= 1" @click="page--"><ChevronLeft :size="18"/></button>
            <span aria-live="polite">第 {{ page }} / {{ pageCount }} 页</span>
            <button class="icon-button bordered" type="button" title="下一页" aria-label="下一页" :disabled="page >= pageCount" @click="page++"><ChevronRight :size="18"/></button>
          </nav>
        </section>

        <details v-if="hasTrend" class="trend-panel overview-card trend-details">
          <summary><span>7d 用量趋势</span><span>{{ displayTrend.length }} 次采样</span></summary>
          <div class="trend-plans" role="group" aria-label="趋势套餐"><button v-for="plan in availableTrendPlans" :key="plan" class="button secondary" :aria-pressed="activeTrendPlan === plan" @click="trendPlan = plan">{{ usagePlanLabel(plan) }}</button></div>
          <p v-if="displayTrend.length < 2" class="forecast-caption">{{ usagePlanLabel(activeTrendPlan) }} 趋势采样不足，采样后自动展示。</p>
          <svg v-else class="trend-chart" viewBox="0 0 600 160" preserveAspectRatio="none" role="img" aria-label="7d 平均用量趋势图"><polyline class="trend-area" :points="areaPoints" /><polyline class="trend-line" :points="linePoints" /><line class="trend-grid" x1="0" y1="40" x2="600" y2="40" /><line class="trend-grid" x1="0" y1="80" x2="600" y2="80" /><line class="trend-grid" x1="0" y1="120" x2="600" y2="120" /></svg>
          <div class="trend-axis"><span>{{ formatTime(displayTrend[0]?.taken_at) }}</span><span>0% — 100%</span><span>{{ formatTime(displayTrend[displayTrend.length - 1]?.taken_at) }}</span></div>
        </details>
      </template>

      <PlusUsageAlertPanel />
      <PlusDollarUsagePanel />
      <PlusModelUsagePanel />

      <div v-if="loading && !panel" class="loading-block"><LoaderCircle class="spin" :size="20"/><span>正在读取 Plus / Team 用量…</span></div>
    </div>
  </AppShell>
</template>

<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref, shallowRef, watch } from 'vue'
import { ChevronLeft, ChevronRight, CircleAlert, DatabaseZap, Gauge, LoaderCircle, Power, RefreshCw, Table2 } from 'lucide-vue-next'
import AppShell from '@/components/AppShell.vue'
import PlusModelUsagePanel from '@/components/PlusModelUsagePanel.vue'
import PlusDollarUsagePanel from '@/components/PlusDollarUsagePanel.vue'
import PlusUsageAlertPanel from '@/components/PlusUsageAlertPanel.vue'
import { api } from '@/api'
import type { DotUsageWindow, PlusUsageAccountRow, PlusUsagePanel } from '@shared/types'
import { plusSchedulingDisplay } from '@shared/plus-scheduling-display'
import { USAGE_PLANS, usagePlanLabel, type UsagePlan } from '@shared/usage-plans'

const panel = shallowRef<PlusUsagePanel | null>(null)
const mobileTable = ref(false)
const dotEnabled = ref<boolean | null>(null)
const dotSaving = ref(false)
const dotNotice = ref('')
let dotRevision = 0
const schedulerEnabled = ref<boolean | null>(null)
const loading = ref(false)
const refreshing = ref(false)
const error = ref('')
const pendingRows = ref(new Set<number>())
const rowNotices = ref<Record<number, { tone: 'text-muted' | 'text-warning' | 'text-danger'; text: string }>>({})
let panelRead = 0
const now = ref(Date.now())
let clock: number | undefined
let refreshTimer: number | undefined
let nextResetAt = Infinity
let refreshOnResume = false
let disposed = false
let layoutQuery: MediaQueryList | undefined
const mobile = ref(false)
const page = ref(1)
const pageSize = ref(50)
const pageCount = computed(() => Math.max(1, Math.ceil((panel.value?.accounts.length ?? 0) / pageSize.value)))
watch(pageCount, count => { page.value = Math.min(page.value, count) })

const timeFormatter = new Intl.DateTimeFormat('zh-CN', {
  year: 'numeric', month: 'numeric', day: 'numeric', hour: 'numeric', minute: 'numeric', second: 'numeric', hour12: false
})
const expiryFormatter = new Intl.DateTimeFormat('zh-CN', {
  timeZone: 'Asia/Shanghai', year: 'numeric', month: '2-digit', day: '2-digit'
})
const pageRows = computed(() => {
  const start = (page.value - 1) * pageSize.value
  return panel.value?.accounts.slice(start, start + pageSize.value).map(prepareRow) ?? []
})
const displayRows = computed(() => {
  const time = now.value
  const enabled = schedulerEnabled.value
  return pageRows.value.map(({ account, schedulingSuffix, ...view }) => {
    const hint = plusSchedulingDisplay(account, time, enabled)
    return {
      ...view, fiveHourCountdown: resetCountdown(view.fiveHour.resetAt, time),
      sevenDayCountdown: resetCountdown(view.sevenDay.resetAt, time),
      schedulingLabel: hint.label, schedulingClass: 'text-' + hint.tone, schedulingDetail: hint.label + schedulingSuffix
    }
  })
})

const trendPlan = ref<UsagePlan>('plus')
const availableTrendPlans = computed(() => USAGE_PLANS.filter(plan => (panel.value?.plan_counts?.[plan] ?? 0) > 0 || (panel.value?.trend_by_plan?.[plan]?.length ?? (plan === 'plus' ? panel.value?.trend.length : 0) ?? 0) > 0))
const activeTrendPlan = computed(() => availableTrendPlans.value.includes(trendPlan.value) ? trendPlan.value : availableTrendPlans.value[0] ?? 'plus')
const displayTrend = computed(() => panel.value?.trend_by_plan?.[activeTrendPlan.value] ?? (activeTrendPlan.value === 'plus' ? panel.value?.trend ?? [] : []))
const hasTrend = computed(() => USAGE_PLANS.some(plan => (panel.value?.trend_by_plan?.[plan]?.length ?? (plan === 'plus' ? panel.value?.trend.length : 0) ?? 0) >= 2))

const planBreakdown = computed(() => USAGE_PLANS.map(plan => usagePlanLabel(plan) + ' ' + (panel.value?.plan_counts?.[plan] ?? panel.value?.accounts.filter(row => (row.plan_type ?? 'plus') === plan).length ?? 0)).join(' · '))

const excludedAccounts = computed(() => panel.value ? panel.value.prediction.excluded_accounts ?? Math.max(0, panel.value.total_accounts - panel.value.prediction.accounted_accounts) : 0)
const forecastAtRisk = computed(() => {
  const prediction = panel.value?.prediction
  return prediction?.hours_until_exhausted != null && prediction.hours_until_reset !== null
    && prediction.hours_until_exhausted < prediction.hours_until_reset
})
const hasFiveHourData = computed(() => panel.value?.accounts.some(row =>
  row.used_5h_percent !== null && (row.used_7d_percent === null || row.used_7d_percent < 100)
) ?? false)

const forecastState = computed(() => {
  switch (panel.value?.prediction.mode) {
    case 'cycle_exhaust': return '预计早于下一次重置用尽'
    case 'cycle_safe': return '可覆盖下一次已知重置'
    case 'partial_data': return forecastAtRisk.value ? '部分账号预计提前用尽' : '部分账号估算'
    case 'no_consumption': return '暂无消耗'
    default: return '等待有效周期数据'
  }
})
const forecastValue = computed(() => {
  const prediction = panel.value?.prediction
  if (!prediction) return '暂无估算'
  if (prediction.hours_until_exhausted === 0) return '已用尽'
  if (prediction.hours_until_exhausted !== null) return formatHours(prediction.hours_until_exhausted)
  return prediction.burn_rate_percent_per_hour === 0 ? '暂无消耗' : '暂无估算'
})

const linePoints = computed(() => {
  const points = displayTrend.value
  if (points.length < 2) return ''
  return points.map((point, index) => {
    const x = (index / (points.length - 1)) * 600
    const y = 160 - Math.min(100, Math.max(0, point.avg_used_7d_percent)) * 1.4
    return x.toFixed(1) + ',' + y.toFixed(1)
  }).join(' ')
})

const areaPoints = computed(() => {
  const points = displayTrend.value
  if (points.length < 2) return ''
  return '0,160 ' + linePoints.value + ' 600,160'
})

function pct(value: number | null): string { return Math.min(100, Math.max(0, value ?? 0)) + '%' }
function utilClass(value: number): string { return value >= 90 ? 'danger' : value >= 70 ? 'warn' : 'ok' }
function utilTone(value: number): string { return value >= 90 ? 'text-danger' : value >= 70 ? 'text-warning' : '' }
function statusLabel(status: string): string { return status === 'active' ? '正常' : status === 'rate_limited' ? '限流中' : status === 'inactive' ? '未启用' : status === 'error' ? '错误' : status }
function formatTime(value: string | null | undefined): string {
  return formatTimestamp(value ? Date.parse(value) : NaN, timeFormatter)
}
function formatTimestamp(timestamp: number, formatter: Intl.DateTimeFormat): string {
  return Number.isFinite(timestamp) ? formatter.format(timestamp) : '—'
}
function formatHours(hours: number): string {
  if (hours < 1) return Math.max(0, Math.round(hours * 60)) + ' 分钟'
  if (hours < 48) return hours.toFixed(1) + ' 小时'
  return (hours / 24).toFixed(1) + ' 天'
}
function resetCountdown(reset: number, time: number): string {
  if (!Number.isFinite(reset)) return '—'
  if (reset <= time) return '已重置'
  return formatHours((reset - time) / 3_600_000) + '后'
}
function prepareWindow(used: number | null, reset: string | null) {
  const resetAt = reset ? Date.parse(reset) : NaN
  return {
    percent: used === null ? '—' : used.toFixed(0) + '%', width: pct(used),
    barClass: utilClass(used ?? 0), tone: utilTone(used ?? 0), resetAt, resetTime: formatTimestamp(resetAt, timeFormatter)
  }
}
const dotMoney = new Intl.NumberFormat('en-US', { style: 'currency', currency: 'USD', maximumFractionDigits: 4 })
const dotCounts = new Intl.NumberFormat('zh-CN', { notation: 'compact', maximumFractionDigits: 1 })
function dotWindow(key: string, value?: DotUsageWindow) {
  if (!value) return { key, cost: '暂不可用', detail: '', tokens: '' }
  return {
    key, cost: value.requests === 0 && (value.unclassified_requests ?? 0) > 0 ? '历史待区分' : value.cost_usd > 0 && value.cost_usd < 0.0001 ? '<$0.0001' : dotMoney.format(value.cost_usd),
    detail: value.requests.toLocaleString('zh-CN') + ' 次 · ' + dotCounts.format(value.total_tokens ?? (value.input_tokens + value.output_tokens)) + ' tokens' + ((value.unclassified_requests ?? 0) > 0 ? ' · 另 ' + value.unclassified_requests + ' 笔历史待区分' : ''),
    tokens: '输入 ' + value.input_tokens.toLocaleString('zh-CN') + ' / 输出 ' + value.output_tokens.toLocaleString('zh-CN') + ' tokens'
  }
}
function prepareRow(account: PlusUsageAccountRow) {
  const noFiveHour = account.five_hour_limit === 'weekly_only' || account.five_hour_limit === 'absent'
  const fiveHour = prepareWindow(noFiveHour ? null : account.used_5h_percent, noFiveHour ? null : account.reset_5h_at)
  if (noFiveHour) fiveHour.percent = account.five_hour_limit === 'weekly_only' ? '仅周额度' : '无 5h 窗口'
  const scheduling = account.scheduling
  const estimated = scheduling?.expiry_source === 'name_estimate'
  const expiryLabel = scheduling?.expires_at
    ? (estimated ? '预计到期 ' : '订阅到期 ') + formatTimestamp(Date.parse(scheduling.expires_at), expiryFormatter) : ''
  const remaining = scheduling?.remaining_percent
  const schedulingSuffix = '；' + (remaining == null ? '' : '7d 剩余 ' + remaining.toFixed(1) + '%；')
    + (expiryLabel ? expiryLabel + (estimated ? '（名称日期加一个自然月估算）' : '（上游订阅信息）') + '；' : '')
    + '新会话分配参考，已有对话优先保留账号'
  const predictionLabel = accountPredictionLabel(account)
  return {
    account, id: account.account_id, name: account.account_name, plan: account.plan_type, planLabel: usagePlanLabel(account.plan_type),
    statusText: statusLabel(account.status), statusClass: account.status === 'active' ? 'pill-ok' : account.status === 'rate_limited' ? 'pill-warn' : 'pill-muted',
    fiveHour, sevenDay: prepareWindow(account.used_7d_percent, account.reset_7d_at),
    dotMode: account.mode === 'manual_dot' ? '手动 Dot' : account.mode === 'auto_dot' ? '自动 Dot' : account.mode === 'normal' ? '普通' : '模式未知',
    dotModeClass: account.mode === 'auto_dot' ? 'pill-warn' : account.mode === 'manual_dot' ? 'pill-ok' : 'pill-muted',
    dotReason: account.reason === '7d_exhausted' ? '7d 已耗尽' : account.reason === '5h_pool_pressure' ? '全池 5h 高用量' : '',
    normalWindows: [dotWindow('5h', account.dot_usage?.normal?.five_hour), dotWindow('7d', account.dot_usage?.normal?.seven_day)],
    dotWindows: [dotWindow('5h', account.dot_usage?.five_hour), dotWindow('7d', account.dot_usage?.seven_day)],
    expiryLabel, schedulingSuffix, predictionLabel, predictionTone: accountPredictionTone(account), predictionDetail: accountPredictionDetail(account, predictionLabel)
  }
}

function accountPredictionLabel(row: PlusUsageAccountRow): string {
  switch (row.prediction_state) {
    case 'exhausted': return '已用尽'
    case 'reset_first': return '重置前够用'
    case 'no_consumption': return '暂无消耗'
    case 'warming_up': return '周期不足 1 小时'
    case 'before_reset': return formatHours(row.predicted_exhaustion_hours!) + '后用尽'
    default: return row.predicted_exhaustion_hours !== null ? formatHours(row.predicted_exhaustion_hours) + '后用尽'
      : row.used_7d_percent === null ? '用量待同步' : '周期数据不足'
  }
}
function accountPredictionTone(row: PlusUsageAccountRow): string {
  return row.prediction_state === 'exhausted' || (row.prediction_state !== 'reset_first' && row.predicted_exhaustion_hours !== null && row.predicted_exhaustion_hours < 24) ? 'text-danger' : 'text-muted'
}
function accountPredictionDetail(row: PlusUsageAccountRow, label: string): string {
  if (row.prediction_state === 'reset_first') return '按当前周期均速，余量约可用 ' + formatHours(row.predicted_exhaustion_hours!) + '，本周期重置会先到达'
  if (row.prediction_state === 'missing_data') return '需要有效的 7d 用量及未来 7 天内的重置时间'
  if (row.prediction_state === 'no_consumption') return '当前周期已知用量为 0%，暂未观察到消耗速度'
  return label
}

function findNextReset(after: number): number {
  let next = Infinity
  for (const row of panel.value?.accounts ?? []) {
    const fiveHour = row.reset_5h_at ? Date.parse(row.reset_5h_at) : NaN
    const sevenDay = row.reset_7d_at ? Date.parse(row.reset_7d_at) : NaN
    if (fiveHour > after && fiveHour < next) next = fiveHour
    if (sevenDay > after && sevenDay < next) next = sevenDay
  }
  return next
}

async function refreshAccount(id: number) {
  if (pendingRows.value.has(id)) return
  pendingRows.value.add(id)
  delete rowNotices.value[id]
  try {
    const result = await api.refreshPlusUsageAccount(id)
    if (disposed) return
    let text = result.usage_snapshot_persisted ? '额度已同步' : '额度快照未同步'
    if (result.rate_limit_cleared) text += '，旧冷却已解除'
    if (!result.ok && result.usage_snapshot_persisted) text += '，部分更新未完成'
    const changed = result.usage_snapshot_persisted || result.rate_limit_cleared
    const reloaded = changed ? await load(false, true) : undefined
    if (!disposed) rowNotices.value[id] = {
      tone: !result.ok || reloaded === false ? 'text-warning' : 'text-muted',
      text: text + (reloaded === false ? '；面板重读失败，仍显示上次数据' : '')
    }
  } catch (cause) {
    if (!disposed) rowNotices.value[id] = { tone: 'text-danger', text: cause instanceof Error ? cause.message : '额度查询失败' }
  } finally { pendingRows.value.delete(id) }
}

async function dotSettings(enabled?: boolean): Promise<boolean | null> {
  const response = await fetch('/api/agent-admin/dot-fallback-settings', {
    credentials: 'same-origin', cache: 'no-store',
    ...(typeof enabled === 'boolean' && { method: 'PUT', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ enabled }) })
  })
  if (response.status === 401) window.dispatchEvent(new CustomEvent('plugin-auth-expired'))
  if (!response.ok) throw new Error('Dot 设置请求失败（HTTP ' + response.status + '）')
  const data = await response.json()
  return typeof data?.enabled === 'boolean' ? data.enabled : null
}
async function readDotSettings() {
  if (dotSaving.value) return
  const revision = ++dotRevision
  const enabled = await dotSettings().catch(() => null)
  if (!disposed && revision === dotRevision) dotEnabled.value = enabled
}
async function toggleDot() {
  if (dotSaving.value || dotEnabled.value === null) return
  const desired = !dotEnabled.value
  ++dotRevision
  dotSaving.value = true
  dotNotice.value = ''
  try {
    const enabled = await dotSettings(desired)
    if (enabled !== desired) throw new Error('后端未确认 Dot 自动兜底设置')
    if (!disposed) {
      dotEnabled.value = desired
      dotNotice.value = desired ? '自动兜底已开启，后台将在一分钟内检查切换条件。' : '自动兜底已关闭，后台将在一分钟内恢复普通模式，手动 Dot 不受影响。'
      void load(false, true)
    }
  } catch (cause) {
    if (!disposed) {
      dotEnabled.value = null
      dotNotice.value = cause instanceof Error ? cause.message : '保存失败，请刷新确认状态。'
    }
  } finally { dotSaving.value = false }
}

async function load(force: boolean, afterWrite = false) {
  if (disposed || (!afterWrite && (document.hidden || loading.value || refreshing.value))) return
  // A read begun before a confirmed write must not replace a newer panel or its timer.
  void readDotSettings()
  const revision = ++panelRead
  window.clearTimeout(refreshTimer)
  refreshOnResume = false
  const started = Date.now()
  now.value = started
  refreshing.value = force
  loading.value = !force
  error.value = ''
  try {
    const [usage, scheduling] = await Promise.allSettled([api.plusUsagePanel(force), api.plusUsageSchedulerStatus()])
    if (disposed || revision !== panelRead) return
    if (usage.status === 'rejected') throw usage.reason
    panel.value = usage.value
    schedulerEnabled.value = scheduling.status === 'fulfilled' ? scheduling.value.enabled : null
    return true
  } catch (cause) {
    if (disposed || revision !== panelRead) return
    error.value = cause instanceof Error ? cause.message : '读取 Plus 用量面板失败'
    return false
  } finally {
    if (!disposed && revision === panelRead) {
      loading.value = false
      refreshing.value = false
      if (!document.hidden) {
        const finished = Date.now()
        now.value = finished
        // A snapshot requested before a reset can still describe the previous window.
        const crossedReset = nextResetAt > started && nextResetAt <= finished
        nextResetAt = findNextReset(started)
        const dueAt = Math.min(started + 30_000, nextResetAt)
        const delay = crossedReset || refreshOnResume ? 0 : Math.max(0, dueAt - finished)
        refreshTimer = window.setTimeout(() => void load(false), delay)
      }
    }
  }
}

function stopTimers() {
  window.clearInterval(clock)
  window.clearTimeout(refreshTimer)
}
function onVisibilityChange() {
  stopTimers()
  if (document.hidden) return
  now.value = Date.now()
  clock = window.setInterval(() => { now.value = Date.now() }, 15_000)
  if (loading.value || refreshing.value) refreshOnResume = true
  else void load(false)
}
function onLayoutChange(event: MediaQueryListEvent) { mobile.value = event.matches }
onMounted(() => {
  layoutQuery = window.matchMedia('(max-width: 680px)')
  mobile.value = layoutQuery.matches
  layoutQuery.addEventListener('change', onLayoutChange)
  document.addEventListener('visibilitychange', onVisibilityChange)
  onVisibilityChange()
})
onUnmounted(() => {
  disposed = true
  stopTimers()
  layoutQuery?.removeEventListener('change', onLayoutChange)
  document.removeEventListener('visibilitychange', onVisibilityChange)
})
</script>

<style scoped>
.stat-card strong.no-data { font-size: 22px; color: var(--muted); }
.plus-page { display: grid; gap: 24px; max-width: 1600px; margin: 0 auto; }
.plus-page > .page-heading { margin-bottom: 0; align-items: center; gap: 20px; }
.page-heading h1 { font-size: 28px; letter-spacing: -.03em; }
.page-heading p { font-size: 14px; margin-top: 8px; }
.heading-actions { align-items: center; }
.auto-sync { display: inline-flex; align-items: center; gap: 7px; padding-right: 6px; color: var(--muted); font-size: 13px; }
.auto-sync > span { width: 7px; height: 7px; border-radius: 50%; background: var(--accent); }
.panel-grid { gap: 16px; }
.stat-card { min-width: 0; padding: 24px; gap: 12px; box-shadow: none; border-radius: 16px; }
.stat-card > span { font-size: 14px; color: var(--text-secondary); }
.stat-card strong { font-size: 36px; font-weight: 650; letter-spacing: -.035em; }
.stat-card strong small { font-size: 17px; margin-left: 5px; color: var(--muted); font-weight: 500; letter-spacing: 0; }
.stat-card em { font-size: 13px; line-height: 1.5; }
.plan-breakdown { overflow-wrap: anywhere; }
.usage-plan { display: inline-flex; align-items: center; padding: 3px 8px; border-radius: 6px; background: var(--surface-subtle); color: var(--text-secondary); font-size: 12px; font-weight: 600; }
.usage-plan.team, .usage-plan.business { background: var(--accent-soft); color: var(--accent); }
.mobile-plan { display: flex; align-items: center; justify-content: space-between; gap: 12px; margin-top: 8px; }
.row-refresh { min-width: 94px; min-height: 32px; padding: 5px 10px; font-size: 13px; white-space: nowrap; }
.refresh-notice { display: block; max-width: 18em; margin-top: 5px; white-space: normal; overflow-wrap: anywhere; font-size: 12px; line-height: 1.5; }
.mobile-account .refresh-notice { margin-left: auto; text-align: right; }
.mobile-account .row-refresh { min-height: 40px; }
.overview-grid { display: grid; grid-template-columns: 1fr 1fr; gap: 20px; align-items: start; }
.overview-card { min-width: 0; margin-top: 0; padding: 24px; border: 1px solid var(--border); border-radius: 16px; background: var(--surface); }
.section-subheading { padding: 0; min-height: auto; margin-bottom: 22px; align-items: center; }
.section-subheading h2 { font-size: 18px; font-weight: 650; }
.section-subheading > span { font-size: 13px; line-height: 1.5; }
.forecast-state { text-align: right; }
.account-forecast { white-space: nowrap; font-size: 13px; }
.forecast-value { display: flex; flex-wrap: wrap; align-items: baseline; gap: 10px; }
.forecast-value svg { align-self: center; color: var(--muted); }
.forecast-value strong { font-size: 30px; font-weight: 650; letter-spacing: -.025em; font-variant-numeric: tabular-nums; }
.forecast-value > span { color: var(--muted); font-size: 14px; }
.capacity-bar { height: 8px; margin-top: 20px; border: 0; background: var(--surface-hover); }
.forecast-caption { margin: 12px 0 0; color: var(--muted); font-size: 14px; line-height: 1.6; }
.usage-explainer { margin-top: 20px; padding-top: 16px; border-top: 1px solid var(--border); }
.usage-explainer summary { width: fit-content; cursor: pointer; color: var(--muted); font-size: 13px; line-height: 1.5; }
.usage-explainer summary:focus-visible, .trend-details > summary:focus-visible { outline: 2px solid var(--accent); outline-offset: 5px; border-radius: 4px; }
.explanation-body { color: var(--muted); font-size: 14px; line-height: 1.8; padding-top: 4px; }
.explanation-body p { margin: 12px 0 0; }
.reset-grid { grid-template-columns: repeat(4, minmax(0, 1fr)); gap: 12px; padding: 4px 0 20px; }
.reset-grid > div { display: grid; gap: 10px; text-align: center; }
.reset-grid > div + div { border-left: 1px solid var(--border); }
.reset-grid strong { font-size: 28px; font-weight: 600; font-variant-numeric: tabular-nums; }
.reset-grid span { color: var(--muted); font-size: 13px; white-space: nowrap; }
.reset-next { display: flex; flex-wrap: wrap; justify-content: space-between; gap: 10px; font-size: 14px; margin-top: 3px; line-height: 1.6; }
.reset-next > span { color: var(--muted); }
.reset-next strong { font-weight: 500; }
.scheduler-panel .section-subheading { margin-bottom: 14px; }
.scheduler-description { margin: 0; color: var(--text-secondary); font-size: 14px; line-height: 1.8; }
.scheduling-legend { margin: 10px 0 0; color: var(--muted); font-size: 13px; line-height: 1.7; }
.scheduler-hint { white-space: nowrap; font-size: 13px; }
.scheduler-hint.text-warning { color: var(--warning); font-weight: 600; }
.scheduler-panel .text-accent, .scheduler-hint.text-accent { color: var(--accent); }
.accounts-panel { padding-bottom: 10px; }
.accounts-panel .table-wrap { width: calc(100% + 48px); margin: 0 -24px; border: 0; border-top: 1px solid var(--border); border-radius: 0; box-shadow: none; }
.scheduling-expiry { display: block; margin-top: 5px; font-size: 12px; color: var(--muted); white-space: nowrap; }
.mobile-scheduling-detail { text-align: right; }
.dot-stop { margin-top: 12px; }
.dot-caption { margin: -8px 0 16px; color: var(--muted); font-size: 13px; line-height: 1.65; }
.dot-cell strong { font-weight: 600; font-variant-numeric: tabular-nums; }
.dot-detail { display: block; color: var(--muted); margin-top: 4px; font-size: 12px; line-height: 1.5; }
.mobile-layout-toggle { margin: 0 0 16px; }
.usage-table { min-width: 1530px; table-layout: auto; font-size: 14px; }
.usage-table th { height: 46px; padding: 0 18px; font-size: 13px; font-weight: 500; }
.usage-table td { height: 62px; padding: 12px 18px; }
.usage-table th, .usage-table td { white-space: nowrap; }
.usage-table th:first-child, .usage-table td:first-child { padding-left: 24px; }
.usage-table .cell-name { max-width: 300px; min-width: 230px; }
.usage-table .pill { font-size: 13px; padding: 4px 9px; font-weight: 500; }
.usage-cell { gap: 10px; min-width: 120px; }
.usage-cell > span { min-width: 35px; text-align: right; font-variant-numeric: tabular-nums; }
.mini-bar { height: 6px; }
.trend-details > summary { display: flex; gap: 12px; align-items: center; justify-content: space-between; cursor: pointer; font-size: 18px; font-weight: 600; list-style: none; }
.trend-details > summary::-webkit-details-marker { display: none; }
.trend-details > summary > span:last-child { font-size: 13px; color: var(--muted); font-weight: 400; margin-left: auto; }
.trend-details > summary::after { content: '+'; color: var(--muted); font-size: 22px; font-weight: 400; }
.trend-details[open] > summary::after { content: '−'; }
.trend-plans { display: flex; flex-wrap: wrap; gap: 8px; margin-top: 20px; }
.trend-plans button[aria-pressed="true"] { color: var(--accent); border-color: var(--accent); background: var(--accent-soft); }
.trend-chart { margin-top: 24px; border: 0; box-shadow: none; border-radius: 0; }
.trend-line { stroke: var(--accent); }
.trend-area { fill: var(--accent-soft); }
.trend-axis { font-size: 13px; margin-top: 12px; line-height: 1.6; }
.plus-page :deep(.usage-alert-card), .plus-page :deep(.dollar-panel), .plus-page :deep(.pmu-panel) { margin-top: 0; }
@media (max-width: 1100px) { .stat-card { padding: 20px; } .stat-card strong { font-size: 30px; } .overview-grid { grid-template-columns: 1fr; } }
@media (max-width: 680px) {
  .plus-page { gap: 18px; }
  .plus-page > .page-heading { flex-direction: column; align-items: stretch; gap: 16px; }
  .page-heading h1 { font-size: 25px; }
  .heading-actions { justify-content: flex-start; flex-wrap: nowrap; }
  .heading-actions .auto-sync { margin-right: auto; padding: 0; font-size: 13px; }
  .panel-grid { grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 12px; }
  .stat-card { padding: 18px 16px; gap: 10px; }
  .stat-card strong { font-size: 30px; }
  .stat-card strong small { font-size: 14px; }
  .stat-card em { font-size: 13px; }
  .overview-grid { gap: 18px; }
  .overview-card { padding: 20px 16px; }
  .section-subheading { gap: 10px; margin-bottom: 20px; }
  .section-subheading h2 { font-size: 18px; white-space: nowrap; }
  .forecast-value strong { font-size: 28px; }
  .reset-grid { gap: 4px; }
  .reset-grid span { font-size: 13px; white-space: normal; }
  .reset-grid strong { font-size: 25px; }
  .accounts-panel .table-wrap { width: calc(100% + 32px); margin: 0 -16px; }
  .mobile-dot-windows { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 16px; padding: 12px 0; margin-top: 12px; border-block: 1px solid var(--border); }
  .mobile-dot-windows .dot-cell { display: grid; align-content: start; gap: 4px; overflow-wrap: anywhere; }
  .mobile-dot-windows .dot-cell > span { font-size: 12px; color: var(--muted); }
  .mobile-dot-windows .dot-detail { margin: 0; }
  .mobile-account-list { display: grid; margin: 0 -16px; }
  .mobile-account { padding: 20px 16px; border-top: 1px solid var(--border); }
  .mobile-account-heading { display: flex; align-items: flex-start; gap: 12px; }
  .mobile-account-heading > strong { flex: 1; min-width: 0; overflow-wrap: anywhere; font-size: 14px; line-height: 1.7; font-weight: 550; }
  .mobile-account .pill { flex-shrink: 0; font-size: 13px; font-weight: 500; padding: 4px 9px; }
  .mobile-windows { display: grid; grid-template-columns: 1fr 1fr; gap: 24px; margin-top: 18px; }
  .mobile-window-value { display: flex; align-items: center; justify-content: space-between; gap: 10px; font-size: 13px; color: var(--muted); }
  .mobile-window-value strong { font-size: 19px; color: var(--text); font-variant-numeric: tabular-nums; }
  .mobile-windows .mini-bar { margin-top: 10px; min-width: 0; }
  .mobile-windows p { margin: 8px 0 0; color: var(--muted); font-size: 13px; }
  .mobile-scheduling { display: flex; align-items: center; justify-content: space-between; gap: 12px; margin-top: 18px; color: var(--muted); font-size: 13px; }
  .mobile-exhaust { display: flex; align-items: center; justify-content: space-between; gap: 12px; margin-top: 18px; font-size: 13px; color: var(--muted); }
  .mobile-exhaust strong { font-weight: 500; color: var(--text); }
  .usage-table th:first-child, .usage-table td:first-child { padding-left: 16px; }
  .accounts-panel .section-subheading { flex-wrap: wrap; }
}
.mode-usage { min-width: 250px; white-space: normal; }
.mode-window + .mode-window { margin-top: 12px; padding-top: 10px; border-top: 1px solid var(--border-color, #334155); }
.mode-window-heading { display: flex; align-items: baseline; gap: 8px; flex-wrap: wrap; line-height: 1.65; }
.mode-window-heading small { color: var(--text-secondary, #94a3b8); font-size: 11px; }
.mode-window .mini-bar { width: 100%; margin: 4px 0; }
.mobile-mode { margin-top: 14px; padding: 12px; border: 1px solid var(--border-color, #334155); border-radius: 10px; }
.mobile-mode h3 { margin: 0 0 10px; font-size: 13px; }
.mobile-mode .dot-detail { white-space: normal; overflow-wrap: anywhere; }
</style>
