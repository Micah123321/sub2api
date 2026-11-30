<template>
  <section v-if="scan || creating || restoring || actionError || restoreError" class="trial-scan-panel" :aria-label="scanTitle">
    <div class="trial-panel-heading">
      <div class="trial-panel-title"><h2>{{ scanTitle }}</h2><span v-if="scan" class="status-badge" :class="scan.status === 'running' ? 'info' : scan.status === 'completed' ? 'success' : 'warning'">{{ scanStatusLabel }}</span></div>
      <div class="trial-panel-actions">
        <button v-if="scan?.status === 'running'" class="button secondary" type="button" :disabled="cancelling || creating" @click="cancel"><LoaderCircle v-if="cancelling" class="spin" :size="16"/><X v-else :size="16"/>{{ cancelling ? '正在取消' : '取消扫描' }}</button>
        <button v-if="scan" class="button secondary" type="button" :disabled="scan.eligible <= 0 || exporting || creating || restoring || cancelling" @click="exportTokens"><LoaderCircle v-if="exporting" class="spin" :size="16"/><FileDown v-else :size="16"/>{{ exporting ? '正在导出' : '导出命中 Token' }}</button>
      </div>
    </div>
    <p v-if="scan?.concurrency" class="trial-state">本次扫描 {{ scan.concurrency }} 路并发</p>
    <p v-if="restoring || creating" class="trial-state" role="status"><LoaderCircle class="spin" :size="16"/>{{ restoring ? '正在恢复最近扫描…' : '正在创建 ' + TRIAL_PLAN_LABELS[requestedPlan] + ' 扫描…' }}</p>
    <div v-if="restoreError" class="alert error-alert" role="alert"><span>{{ restoreError }}</span><button class="button secondary" type="button" :disabled="restoring || creating" @click="restoreLatest">重试</button></div>
    <div v-if="actionError" class="alert error-alert" role="alert">{{ actionError }}</div>
    <div v-if="pollError" class="alert warning-alert" role="status">{{ pollError }}</div>
    <template v-if="scan">
      <dl class="trial-metrics">
        <div><dt>总数</dt><dd>{{ scan.total }}</dd></div><div><dt>已完成</dt><dd>{{ scan.processed }}</dd></div>
        <div><dt>有试用</dt><dd class="text-success">{{ scan.eligible }}</dd></div><div><dt>无试用</dt><dd>{{ scan.ineligible }}</dd></div>
        <div><dt>失败</dt><dd :class="{ 'text-danger': scan.errors > 0 }">{{ scan.errors }}</dd></div><div><dt>跳过</dt><dd>{{ scan.skipped }}</dd></div>
      </dl>
      <progress class="trial-progress" :value="scan.processed" :max="Math.max(scan.total, 1)" aria-label="扫描进度"/>
      <p class="trial-state" role="status">{{ scanMessage }}</p>
      <p v-if="exportNotice" class="text-success" role="status">{{ exportNotice }}</p>
      <div class="trial-results-toolbar">
        <label>结果<select v-model="resultFilter" aria-label="筛选扫描结果"><option value="all">全部</option><option value="eligible">有试用</option><option value="ineligible">无试用</option><option value="error">失败</option></select></label>
        <button class="button secondary" type="button" :aria-expanded="!collapsed" @click="collapsed = !collapsed">{{ collapsed ? '展开结果' : '收起结果' }}</button>
      </div>
      <template v-if="!collapsed">
        <div class="table-wrap"><table class="data-table trial-results-table"><thead><tr><th>账号</th><th>结果</th><th>说明</th></tr></thead><tbody>
          <tr v-for="item in pageItems" :key="item.account_id"><td><div class="primary-cell"><strong>{{ item.account_name }}</strong><span>#{{ item.account_id }}</span></div></td><td><span class="status-badge" :class="itemStatusClass(item.status)">{{ itemStatusLabel[item.status] }}</span></td><td class="trial-result-message"><div>{{ item.message || '—' }}</div><div v-if="item.offer_title && item.offer_title !== item.message" class="trial-offer-title">{{ item.offer_title }}</div></td></tr>
          <tr v-if="pageItems.length === 0"><td class="empty-cell" colspan="3">暂无此类结果</td></tr>
        </tbody></table></div>
        <div class="pagination trial-pagination"><span>{{ filteredItems.length }} 条结果 · 每页 {{ pageSize }} 条</span><button class="icon-button bordered" type="button" title="上一页结果" :disabled="currentPage <= 1" @click="page = currentPage - 1"><ChevronLeft :size="18"/></button><span>第 {{ currentPage }} / {{ totalPages }} 页</span><button class="icon-button bordered" type="button" title="下一页结果" :disabled="currentPage >= totalPages" @click="page = currentPage + 1"><ChevronRight :size="18"/></button></div>
      </template>
    </template>
  </section>
</template>

<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref, shallowRef, watch } from 'vue'
import { ChevronLeft, ChevronRight, FileDown, LoaderCircle, X } from 'lucide-vue-next'
import { TRIAL_PLAN_LABELS, type TrialItemStatus, type TrialPlan, type TrialScan, type TrialSelection } from '@shared/free-trial'
import { api } from '@/api'

const emit = defineEmits<{ busy: [value: boolean]; finished: [] }>()
const scan = shallowRef<TrialScan | null>(null)
const requestedPlan = ref<TrialPlan>('plus')
const scanPlan = computed(() => scan.value?.plan ?? 'plus')
const planLabel = computed(() => TRIAL_PLAN_LABELS[scan.value ? scanPlan.value : requestedPlan.value])
const scanTitle = computed(() => planLabel.value + ' 0元试用扫描')
const restoring = ref(true)
const creating = ref(false)
const cancelling = ref(false)
const exporting = ref(false)
const actionError = ref('')
const restoreError = ref('')
const pollError = ref('')
const exportNotice = ref('')
const collapsed = ref(false)
const resultFilter = ref<'all' | 'eligible' | 'ineligible' | 'error'>('all')
const page = ref(1)
const pageSize = 50
let disposed = false
let revision = 0
let pollTimer: ReturnType<typeof setTimeout> | undefined
const downloadUrls = new Map<string, ReturnType<typeof setTimeout>>()
const busy = computed(() => restoring.value || creating.value || cancelling.value || scan.value?.status === 'running')
watch(busy, value => emit('busy', value), { immediate: true })
watch(scan, (current, previous) => {
  if (previous?.status === 'running' && current?.id === previous.id && current.status !== 'running') emit('finished')
})
watch(resultFilter, () => { page.value = 1 })
const filteredItems = computed(() => (scan.value?.items ?? []).filter(item => resultFilter.value === 'all' || item.status === resultFilter.value))
const totalPages = computed(() => Math.max(1, Math.ceil(filteredItems.value.length / pageSize)))
const currentPage = computed(() => Math.min(page.value, totalPages.value))
const pageItems = computed(() => filteredItems.value.slice((currentPage.value - 1) * pageSize, currentPage.value * pageSize))
const scanStatusLabel = computed(() => scan.value ? { running: '扫描中', completed: '已完成', cancelled: '已取消', interrupted: '已中断' }[scan.value.status] : '')
const scanMessage = computed(() => {
  const current = scan.value
  if (!current) return ''
  if (current.status === 'running') return '正在扫描，已完成 ' + current.processed + ' / ' + current.total + '。'
  if (current.status === 'cancelled' || current.status === 'interrupted') return (current.status === 'cancelled' ? '扫描已取消' : '上次扫描已中断') + '；未完成账号未判定，已检测结果保留，可重新发起扫描。'
  if (current.total === 0) return '扫描完成，没有可扫描的账号。'
  if (current.eligible > 0) return '扫描完成，发现 ' + current.eligible + ' 个账号有 ' + planLabel.value + ' 0元试用。' + (current.errors ? '另有 ' + current.errors + ' 个账号检测失败。' : '')
  if (current.ineligible === 0) return current.errors ? '扫描完成，检测失败或跳过的账号无法判定，暂无有效检测结果。' : '扫描完成，所选账号均已跳过，未执行试用检测。'
  return current.errors ? '扫描完成，已成功检测的账号未发现 ' + planLabel.value + ' 0元试用；' + current.errors + ' 个账号检测失败，不能判定。' : '扫描完成，已检测账号未发现 ' + planLabel.value + ' 0元试用。'
})
const itemStatusLabel: Record<TrialItemStatus, string> = { pending: '待扫描', scanning: '扫描中', eligible: '有试用', ineligible: '无试用', error: '失败', skipped: '已跳过', cancelled: '已取消' }
function itemStatusClass(status: TrialItemStatus) {
  return status === 'eligible' ? 'success' : status === 'error' ? 'danger' : status === 'scanning' ? 'info' : status === 'cancelled' ? 'warning' : 'neutral'
}
function valid(request: number) { return !disposed && revision === request }
function stopPolling() { if (pollTimer !== undefined) clearTimeout(pollTimer); pollTimer = undefined }
function schedulePoll(request: number) {
  stopPolling()
  if (!valid(request) || scan.value?.status !== 'running') return
  const id = scan.value.id
  pollTimer = setTimeout(() => { pollTimer = undefined; void refreshScan(id, request) }, 2000)
}
async function refreshScan(id: string, request: number) {
  try {
    const result = await api.trialScan(id)
    if (!valid(request)) return
    scan.value = result; pollError.value = ''
  } catch (cause) {
    if (valid(request)) pollError.value = '进度刷新失败，将自动重试：' + (cause instanceof Error ? cause.message : '网络请求失败')
  } finally { if (valid(request)) schedulePoll(request) }
}
async function restoreLatest() {
  if (creating.value || disposed) return
  stopPolling()
  const request = ++revision
  restoring.value = true; restoreError.value = ''
  try {
    const result = await api.latestTrialScan()
    if (!valid(request)) return
    scan.value = result; pollError.value = ''
  } catch (cause) {
    if (valid(request)) restoreError.value = '恢复最近扫描失败：' + (cause instanceof Error ? cause.message : '网络请求失败')
  } finally {
    if (valid(request)) { restoring.value = false; schedulePoll(request) }
  }
}
async function start(selection: TrialSelection) {
  if (busy.value || disposed) return
  stopPolling()
  const request = ++revision
  requestedPlan.value = selection.plan ?? 'plus'
  creating.value = true; actionError.value = ''; restoreError.value = ''; pollError.value = ''; exportNotice.value = ''
  try {
    const result = await api.createTrialScan(selection)
    if (!valid(request)) return
    scan.value = result; resultFilter.value = 'all'; page.value = 1; collapsed.value = false
  } catch (cause) {
    if (valid(request)) actionError.value = '创建扫描失败：' + (cause instanceof Error ? cause.message : '网络请求失败')
  } finally {
    if (valid(request)) { creating.value = false; schedulePoll(request) }
  }
}
async function cancel() {
  if (scan.value?.status !== 'running' || cancelling.value || disposed) return
  const id = scan.value.id
  stopPolling()
  const request = ++revision
  cancelling.value = true; actionError.value = ''
  try {
    const result = await api.cancelTrialScan(id)
    if (!valid(request)) return
    scan.value = result; pollError.value = ''
  } catch (cause) {
    if (valid(request)) actionError.value = '取消失败：' + (cause instanceof Error ? cause.message : '网络请求失败')
  } finally {
    if (valid(request)) { cancelling.value = false; schedulePoll(request) }
  }
}
async function exportTokens() {
  if (!scan.value || scan.value.eligible <= 0 || exporting.value || creating.value || restoring.value || cancelling.value || disposed) return
  const id = scan.value.id
  exporting.value = true; actionError.value = ''; exportNotice.value = ''
  try {
    const result = await api.exportTrialTokens(id)
    if (disposed || scan.value?.id !== id) return
    if (!result.tokens.length) { actionError.value = '命中账号当前没有可导出的 Token' + (result.missing.length ? '，' + result.missing.length + ' 个账号缺少 Token。' : '。'); return }
    const url = URL.createObjectURL(new Blob([result.tokens.join('\n') + '\n'], { type: 'text/plain;charset=utf-8' }))
    const anchor = document.createElement('a')
    anchor.href = url; anchor.download = scanPlan.value + '-free-trial-tokens-' + new Date().toISOString().slice(0, 10) + '.txt'
    document.body.appendChild(anchor); anchor.click(); anchor.remove()
    downloadUrls.set(url, setTimeout(() => { URL.revokeObjectURL(url); downloadUrls.delete(url) }, 1000))
    exportNotice.value = '已导出 ' + result.tokens.length + ' 个命中 Token，每行一个。' + (result.missing.length ? result.missing.length + ' 个命中账号缺少 Token，已跳过。' : '')
  } catch (cause) {
    if (!disposed && scan.value?.id === id) actionError.value = '导出失败：' + (cause instanceof Error ? cause.message : '网络请求失败')
  } finally { if (!disposed) exporting.value = false }
}
onMounted(() => { void restoreLatest() })
onUnmounted(() => {
  disposed = true; revision++; stopPolling()
  for (const [url, timer] of downloadUrls) { clearTimeout(timer); URL.revokeObjectURL(url) }
  downloadUrls.clear()
})
defineExpose({ start })
</script>

<style scoped>
.trial-scan-panel { display: grid; gap: 12px; margin: 14px 0; padding: 16px; border: 1px solid var(--border); border-radius: 12px; background: var(--surface); box-shadow: var(--shadow-card); }
.trial-panel-heading, .trial-panel-title, .trial-panel-actions, .trial-results-toolbar { display: flex; align-items: center; flex-wrap: wrap; gap: 10px; }
.trial-panel-heading, .trial-results-toolbar { justify-content: space-between; }
.trial-panel-title h2 { margin: 0; font-size: 16px; }
.trial-metrics { display: grid; grid-template-columns: repeat(6, minmax(0, 1fr)); gap: 10px; margin: 0; }
.trial-metrics > div { padding: 12px; background: var(--surface-subtle); border-radius: 8px; }
.trial-metrics dt { color: var(--muted); font-size: 12px; }
.trial-metrics dd { margin: 5px 0 0; color: var(--text); font-size: 22px; font-weight: 700; }
.trial-progress { display: block; width: 100%; height: 8px; accent-color: var(--accent); }
.trial-state { display: flex; align-items: center; gap: 7px; margin: 0; color: var(--muted); font-size: 13px; line-height: 1.6; }
.trial-results-toolbar label { display: flex; align-items: center; gap: 8px; color: var(--muted); font-size: 13px; }
.trial-results-table { min-width: 560px; }
.trial-results-table th:first-child { width: 30%; }.trial-results-table th:nth-child(2) { width: 100px; }
.trial-result-message { overflow-wrap: anywhere; }
.trial-offer-title { margin-top: 4px; color: var(--muted); font-size: 12px; }
.trial-pagination { flex-wrap: wrap; margin: 0; }
.alert { overflow-wrap: anywhere; }.alert > span { flex: 1; }
@media (max-width: 760px) { .trial-metrics { grid-template-columns: repeat(3, minmax(0, 1fr)); }.trial-panel-actions { width: 100%; }.trial-panel-actions .button { flex: 1; }.trial-pagination { justify-content: center; } }
</style>
