<template>
  <section class="dollar-panel">
    <div class="dollar-heading"><div><h2>5h / 7d 金额估算</h2><p>各账号当前周期 · 标准 USD</p></div><button class="button secondary" :disabled="loading" @click="load"><RefreshCw :size="16" :class="{ spin: loading }" />刷新金额</button></div>
    <p class="estimate-label">估算金额 · 非订阅现金额度</p>
    <p class="hint default-capacity">Plus 未知容量按默认总额：5h {{ usd(DEFAULT_PLUS_5H_TOTAL_USD) }} · 7d {{ usd(DEFAULT_PLUS_7D_TOTAL_USD) }}；Team / Business 保守总额：5h {{ usd(DEFAULT_TEAM_5H_TOTAL_USD) }} · 7d {{ usd(DEFAULT_TEAM_7D_TOTAL_USD) }}，日志推算更低时取低值。</p>
    <div v-if="error" role="alert" class="alert error-alert">{{ error }}</div>
    <p v-if="loading" role="status">正在读取各账号周期日志…</p>
    <template v-if="data">
      <div class="dollar-primary">
        <div class="remaining five-hour-estimate" aria-label="5h 预计剩余可用金额"><span>5h 预计剩余可用金额</span><strong>{{ usd(data.five_hour?.estimated_remaining_usd) }}</strong><small>计入 {{ data.five_hour?.remaining_known_accounts ?? 0 }} / {{ data.account_count }} 个账号 · 默认估算 {{ data.five_hour?.defaulted_accounts ?? 0 }} 个</small><small>已按 7d 余量取较小值 · {{ data.five_hour?.limited_by_7d_accounts ?? 0 }} 个受周额度约束</small></div>
        <div class="remaining" aria-label="7d 预计剩余金额"><span>7d 预计剩余</span><strong>{{ usd(data.estimated_remaining_usd) }}</strong><small>计入 {{ data.remaining_known_accounts ?? data.estimable_accounts }} / {{ data.account_count }} 个账号 · 默认估算 {{ data.defaulted_accounts ?? 0 }} 个</small></div>
      </div>
      <p v-if="data.five_hour?.weekly_remaining_unknown_accounts" class="hint weekly-unknown">{{ data.five_hour.weekly_remaining_unknown_accounts }} 个账号的 7d 美元余量未知，仅按 5h 窗口估算；仍可能受周额度限制。</p>
      <p v-if="data.assumed_unused_accounts || data.five_hour?.assumed_unused_accounts" class="hint default-assumption">已用比例缺失：5h {{ data.five_hour?.assumed_unused_accounts ?? 0 }} 个、7d {{ data.assumed_unused_accounts ?? 0 }} 个，暂按默认全额剩余估算。</p>
      <div class="dollar-secondary">
        <div><span>5h 已用金额</span><strong>{{ usd(data.five_hour?.used_usd) }}</strong><small>当前窗口日志覆盖 {{ data.five_hour?.covered_accounts ?? 0 }} / {{ data.account_count }} 个账号</small></div>
        <div><span>5h 预计总额</span><strong>{{ usd(data.five_hour?.estimated_total_usd) }}</strong><small>{{ data.five_hour?.estimable_accounts ?? 0 }} 个账号 · 其中默认 {{ data.five_hour?.defaulted_accounts ?? 0 }} 个</small></div>
        <div><span>7d 已用金额</span><strong>{{ usd(data.used_usd) }}</strong><small>日志覆盖 {{ data.covered_accounts }} / {{ data.account_count }} 个账号</small></div>
        <div><span>7d 预计总额</span><strong>{{ usd(data.estimated_total_usd) }}</strong><small>包含默认容量估算</small></div>
        <div><span>7d 平均账号可用余额</span><strong>{{ usd((data.remaining_known_accounts ?? data.estimable_accounts) > 0 && data.estimated_remaining_usd !== null ? data.estimated_remaining_usd / (data.remaining_known_accounts ?? data.estimable_accounts) : null) }}</strong><small>包含默认容量估算</small></div>
        <div><span>7d 按默认容量估算</span><strong>{{ data.defaulted_accounts ?? 0 }} 个账号</strong><small>余额未知 {{ data.unknown_accounts }} 个 · 按各套餐容量估算</small></div>
      </div>
      <p class="hint">统计截至 {{ time(data.generated_at) }}（本地时间）</p>
      <details class="dollar-disclosure"><summary>5h 账号金额明细 · {{ data.account_count }} 个账号</summary>
        <div class="dollar-table"><table><thead><tr><th scope="col">账号</th><th scope="col">5h 已用</th><th scope="col">窗口起点 / 重置（本地时间）</th><th scope="col">5h 已用 USD</th><th scope="col">5h 预计总额 USD</th><th scope="col">5h 预计剩余可用 USD</th><th scope="col">说明</th></tr></thead><tbody>
          <tr v-for="row in data.accounts" :key="row.account_id"><td>{{ row.account_name }}<small>{{ usagePlanLabel(row.plan_type) }} · #{{ row.account_id }}</small></td><td>{{ row.five_hour?.used_percent == null ? '未知' : row.five_hour.used_percent.toFixed(2) + '%' }}</td><td>{{ time(row.five_hour?.cycle_start_at) }}<small>{{ time(row.five_hour?.reset_at) }}</small></td><td>{{ usd(row.five_hour?.used_usd) }}</td><td>{{ usd(row.five_hour?.estimated_total_usd) }}</td><td>{{ usd(row.five_hour?.estimated_remaining_usd) }}</td><td class="reason">{{ row.five_hour?.limited_by_7d ? '受 7d 剩余额度约束。' : '' }}{{ row.five_hour?.weekly_remaining_unknown ? '7d 美元余量未知，仅按 5h 估算。' : '' }}{{ row.five_hour?.reason || '基于当前 5h 窗口日志成本推算' }}</td></tr>
        </tbody></table></div>
      </details>
      <details class="dollar-disclosure"><summary>7d 账号金额明细 · {{ data.account_count }} 个账号</summary>
      <div class="dollar-table"><table><thead><tr><th scope="col">账号</th><th scope="col">7d 已用</th><th scope="col">周期起点 / 重置（本地时间）</th><th scope="col">已用金额 USD</th><th scope="col">预计总金额 USD</th><th scope="col">预计可用金额(7d) USD</th><th scope="col">说明</th></tr></thead>
        <tbody><tr v-for="row in data.accounts" :key="row.account_id"><td>{{ row.account_name }}<small>{{ usagePlanLabel(row.plan_type) }} · #{{ row.account_id }}</small></td><td>{{ row.used_7d_percent === null ? '未知' : row.used_7d_percent.toFixed(2) + '%' }}</td><td>{{ time(row.cycle_start_at) }}<small>{{ time(row.reset_at) }}</small></td><td>{{ usd(row.used_usd) }}</td><td>{{ usd(row.estimated_total_usd) }}</td><td>{{ usd(row.estimated_remaining_usd) }}</td><td class="reason">{{ row.reason || '基于已记录标准成本推算' }}</td></tr></tbody></table></div>
      </details>
      <p v-if="!data.account_count" class="hint">当前没有 Plus、Team 或 Business OAuth 账号。</p>
    </template>
    <details class="dollar-disclosure"><summary>估算公式与覆盖说明</summary>
      <p class="hint">日志完整且已用比例大于 0% 时，预计总额 = 当前窗口已用标准成本 ÷（已用% ÷ 100）。5h 窗口从绝对重置时间 − 5 小时起算，7d 从绝对重置时间 − 168 小时起算；两者均按日志时间精确筛选。</p>
      <p class="hint">Plus 容量暂时无法从日志推算时，使用每账号默认总额：5h {{ usd(DEFAULT_PLUS_5H_TOTAL_USD) }}、7d {{ usd(DEFAULT_PLUS_7D_TOTAL_USD) }}。剩余 = 总额 ×（1 − 已用% ÷ 100）；已用比例也缺失时，暂按 0% 已用、全额剩余估算，并单独标注。</p>
      <p class="hint">Team / Business 的 7d 总额按样本约 $373 下调为 {{ usd(DEFAULT_TEAM_7D_TOTAL_USD) }}；5h {{ usd(DEFAULT_TEAM_5H_TOTAL_USD) }} 为暂定保守参数，并非截图反推值。日志推算容量与保守总额取较小值，剩余同时扣除已记录成本；用量比例缺失时余额保留未知。</p>
      <p class="hint">默认估算计入合计和平均余额，已用金额仍只显示实际日志成本，可能与按百分比估算的消耗不同。窗口到期后已知用量归零；当前 100% 用量保留 $0.00。5h 可用金额取 5h 和 7d 剩余额度中的较小值，包含默认估算。</p>
      <p class="hint">各账号重置时间不同，金额不是未来连续 5 小时或 7 天保证可用额度，也不判断调度状态。日志缺失、外部消费和用量采样滞后会影响结果；所有金额均为标准 USD 估算，非订阅现金额度。</p>
    </details>
  </section>
</template>

<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { RefreshCw } from 'lucide-vue-next'
import { api } from '@/api'
import type { PlusDollarUsage } from '@shared/types'
import { DEFAULT_PLUS_5H_TOTAL_USD, DEFAULT_PLUS_7D_TOTAL_USD, DEFAULT_TEAM_5H_TOTAL_USD, DEFAULT_TEAM_7D_TOTAL_USD } from '@shared/plus-dollar-estimates'
import { usagePlanLabel } from '@shared/usage-plans'
const data = ref<PlusDollarUsage | null>(null)
const loading = ref(false)
const error = ref('')
const usd = (value: number | null | undefined) => value == null || !Number.isFinite(value) ? '未知' : '$' + value.toFixed(2)
const time = (value: string | null | undefined) => value ? new Date(value).toLocaleString() : '未知'
async function load() {
  if (loading.value) return
  loading.value = true
  error.value = ''
  try { data.value = await api.plusDollarUsage() }
  catch { error.value = '金额读取失败，请重试；百分比容量和模型用量可独立使用。' }
  finally { loading.value = false }
}
onMounted(load)
</script>

<style scoped>
.dollar-panel { min-width: 0; border: 1px solid var(--border); border-radius: 16px; background: var(--surface); color: var(--text); padding: 24px; display: grid; gap: 20px; font-size: 14px; }
.dollar-panel > *, .dollar-primary > *, .dollar-secondary > * { min-width: 0; }
.dollar-heading { display: flex; justify-content: space-between; align-items: center; gap: 16px; }
h2 { margin: 0; font-size: 20px; line-height: 1.4; }
p { margin: 0; }
.hint, .dollar-heading p, small { color: var(--muted); font-size: 13px; line-height: 1.7; }
.dollar-heading p { margin-top: 6px; }
.estimate-label { justify-self: start; border-radius: 6px; padding: 6px 10px; background: var(--accent-soft); color: var(--accent); font-weight: 600; font-size: 13px; }
.dollar-primary { display: grid; grid-template-columns: 1fr 1fr; gap: 20px; align-items: stretch; }
.dollar-primary > div { display: grid; gap: 10px; padding: 12px; }
.dollar-primary .remaining { align-content: start; padding: 22px; border-radius: 12px; background: var(--accent-soft); border: 1px solid var(--accent-border); }
.remaining > span { color: var(--accent); font-weight: 600; }
strong { font-size: 28px; line-height: 1.25; font-variant-numeric: tabular-nums; overflow-wrap: anywhere; }
small { display: block; }
.dollar-secondary { display: grid; grid-template-columns: 1fr 1fr; gap: 24px; border-top: 1px solid var(--border); padding-top: 20px; }
.dollar-secondary > div { display: flex; gap: 8px 16px; align-items: baseline; flex-wrap: wrap; }
.dollar-secondary strong { font-size: 20px; }
.dollar-secondary small { flex-basis: 100%; }
.dollar-disclosure { min-width: 0; border-top: 1px solid var(--border); padding-top: 16px; }
summary { cursor: pointer; font-size: 14px; font-weight: 600; line-height: 1.7; }
summary::marker { color: var(--accent); }
summary:focus-visible { outline: 2px solid var(--accent); outline-offset: 4px; }
.dollar-disclosure[open] > summary { margin-bottom: 16px; }
.dollar-disclosure .hint + .hint { margin-top: 12px; }
.dollar-table { max-width: 100%; overflow-x: auto; }
table { width: 100%; border-collapse: collapse; font-size: 14px; }
th, td { padding: 14px 12px; text-align: left; border-bottom: 1px solid var(--border); white-space: nowrap; font-variant-numeric: tabular-nums; }
th { background: var(--surface-subtle); }
.reason { white-space: normal; min-width: 180px; }
.weekly-unknown { padding: 10px 12px; border-left: 3px solid var(--accent); background: var(--surface-subtle); }
@media (max-width: 760px) { .dollar-primary { grid-template-columns: 1fr; gap: 12px; } }
@media (max-width: 520px) { .dollar-panel { padding: 18px; } .dollar-heading { align-items: start; flex-direction: column; } .dollar-secondary { grid-template-columns: 1fr; gap: 18px; } .dollar-primary > div { padding: 6px; } }
</style>
