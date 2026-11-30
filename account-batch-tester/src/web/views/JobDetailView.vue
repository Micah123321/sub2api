<template>
  <AppShell>
    <div v-if="job" class="page">
      <div class="page-heading">
        <div class="heading-with-back"><RouterLink to="/jobs" class="icon-button bordered" title="返回任务历史"><ArrowLeft :size="18"/></RouterLink><div><h1>测试任务</h1><p>{{ job.id }}</p></div></div>
        <div class="heading-actions"><a class="button secondary" :href="'/api/test-jobs/' + job.id + '/export.csv'"><Download :size="17"/>导出 CSV</a><button v-if="canCancel" class="button danger" type="button" :disabled="acting" @click="cancel"><Square :size="16"/>取消任务</button><button v-if="canRetry" class="button secondary" type="button" :disabled="acting" @click="retry"><RotateCcw :size="17"/>重试失败项</button></div>
      </div>
      <div v-if="error" class="alert error-alert"><CircleAlert :size="17"/>{{ error }}</div>
      <div v-if="job.status === 'auth_required'" class="alert warning-alert"><KeyRound :size="18"/><span>上游授权已失效。</span><button class="button warning" type="button" @click="reauthorize">重新登录</button><button class="button secondary" type="button" :disabled="acting" @click="resume">已登录，继续任务</button></div>
      <div class="job-overview"><div><span>状态</span><StatusBadge :status="job.status"/></div><div><span>总数</span><strong>{{ job.total }}</strong></div><div><span>成功</span><strong class="text-success">{{ counts.success }}</strong></div><div><span>失败</span><strong class="text-danger">{{ counts.failed }}</strong></div><div><span>待执行</span><strong>{{ counts.pending }}</strong></div><div><span>并发</span><strong>{{ job.concurrency }}</strong></div></div>
      <div class="main-progress"><span :style="{ width: progress + '%' }"></span></div><div class="progress-caption"><span>{{ counts.done }} / {{ job.total }}</span><strong>{{ progress }}%</strong></div>
      <div class="result-toolbar"><div class="tab-group"><button v-for="tab in tabs" :key="tab.value" type="button" :class="{ active: filter === tab.value }" @click="changeFilter(tab.value)">{{ tab.label }}<span>{{ tab.count }}</span></button></div><span class="live-indicator" :class="{ live: isLive }"><span></span>{{ isLive ? '实时更新' : '任务已结束' }}</span></div>
      <div class="table-wrap" :aria-busy="loading"><table class="data-table"><thead><tr><th>账号</th><th>平台</th><th>类型</th><th>结果</th><th>延迟</th><th>尝试</th><th>信息</th></tr></thead><tbody><tr v-for="item in job.items" :key="item.id"><td><div class="primary-cell"><strong>{{ item.account_name }}</strong><span>#{{ item.account_id }}</span></div></td><td>{{ item.platform }}</td><td>{{ item.account_type }}</td><td><StatusBadge :status="item.status"/></td><td>{{ item.latency_ms == null ? '-' : item.latency_ms + ' ms' }}</td><td>{{ item.attempts }}</td><td><span class="message-cell" :title="item.message || ''">{{ item.message || '-' }}</span></td></tr><tr v-if="job.items.length === 0"><td colspan="7" class="empty-cell">当前筛选没有结果</td></tr></tbody></table></div>
      <div class="pagination account-pagination"><span>共 {{ job.filtered_total ?? job.total }} 条</span><label>每页<select v-model.number="pageSize" @change="goPage(1)"><option :value="100">100</option><option :value="200">200</option><option :value="300">300</option><option :value="500">500</option></select></label><button class="icon-button bordered" type="button" title="上一页" :disabled="page <= 1 || loading" @click="goPage(page - 1)"><ChevronLeft :size="18"/></button><span>第 {{ page }} / {{ job.pages ?? 1 }} 页</span><button class="icon-button bordered" type="button" title="下一页" :disabled="page >= (job.pages ?? 1) || loading" @click="goPage(page + 1)"><ChevronRight :size="18"/></button></div>
    </div>
    <div v-else-if="error" class="page"><div class="alert error-alert"><CircleAlert :size="17"/>{{ error }}</div></div>
    <div v-else class="page loading-page"><LoaderCircle class="spin" :size="24"/>正在加载任务</div>
  </AppShell>
</template>
<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref, watch } from 'vue'
import { useRoute, useRouter, RouterLink } from 'vue-router'
import { ArrowLeft, ChevronLeft, ChevronRight, CircleAlert, Download, KeyRound, LoaderCircle, RotateCcw, Square } from 'lucide-vue-next'
import type { JobCounts, JobDetail, JobItemFilter } from '@shared/types'
import { api } from '@/api'
import AppShell from '@/components/AppShell.vue'
import StatusBadge from '@/components/StatusBadge.vue'
import { useAuthStore } from '@/stores/auth'

const route = useRoute(), router = useRouter(), auth = useAuthStore()
const id = computed(() => String(route.params.id))
const job = ref<JobDetail | null>(null), error = ref(''), acting = ref(false), loading = ref(false)
const filter = ref<JobItemFilter>('all'), page = ref(1), pageSize = ref(100)
let source: EventSource | null = null, request: AbortController | null = null
let sequence = 0, disposed = false, updateQueued = false
const terminal = ['completed', 'partial_failed', 'failed', 'cancelled']
const isLive = computed(() => job.value ? !terminal.includes(job.value.status) && job.value.status !== 'auth_required' : false)
const canCancel = computed(() => job.value ? ['queued', 'running', 'cancelling'].includes(job.value.status) : false)
const emptyCounts: JobCounts = { success: 0, account_invalid: 0, rate_limit_active: 0, other_failed: 0, failed: 0, pending: 0, cancelled: 0, done: 0 }
const counts = computed(() => job.value?.counts ?? emptyCounts)
const canRetry = computed(() => counts.value.failed > 0 && !isLive.value)
const progress = computed(() => job.value?.total ? Math.round(counts.value.done / job.value.total * 100) : 0)
const tabs = computed<Array<{ value: JobItemFilter; label: string; count: number }>>(() => [
  { value: 'all', label: '全部', count: job.value?.total ?? 0 },
  { value: 'success', label: '成功', count: counts.value.success },
  { value: 'account_invalid', label: '账号失效', count: counts.value.account_invalid },
  { value: 'rate_limit_active', label: '还在限流中', count: counts.value.rate_limit_active },
  { value: 'other_failed', label: '其他失败', count: counts.value.other_failed },
  { value: 'pending', label: '待执行', count: counts.value.pending },
  { value: 'cancelled', label: '已取消', count: counts.value.cancelled }
])
function closeEvents() { source?.close(); source = null }
function ensureEvents() {
  if (!isLive.value || source || disposed) return
  source = new EventSource('/api/test-jobs/' + encodeURIComponent(id.value) + '/events')
  source.addEventListener('update', () => void load())
  source.onerror = () => { if (!isLive.value) closeEvents() }
}
async function load(replace = false) {
  if (disposed) return
  if (request && !replace) { updateQueued = true; return }
  request?.abort()
  const current = ++sequence, controller = new AbortController()
  request = controller
  updateQueued = false
  loading.value = true
  try {
    const detail = await api.job(id.value, { page: page.value, page_size: pageSize.value, filter: filter.value }, controller.signal)
    if (disposed || current !== sequence) return
    job.value = detail
    page.value = detail.page ?? 1
    error.value = ''
    if (isLive.value) ensureEvents(); else closeEvents()
  } catch (cause) {
    if (!disposed && current === sequence && !controller.signal.aborted) error.value = cause instanceof Error ? cause.message : '加载任务失败'
  } finally {
    if (current === sequence) {
      request = null
      loading.value = false
      if (!disposed && updateQueued) { updateQueued = false; queueMicrotask(() => void load()) }
    }
  }
}
function goPage(next: number) { page.value = Math.max(1, next); void load(true) }
function changeFilter(next: JobItemFilter) { filter.value = next; goPage(1) }
async function action(fn: () => Promise<unknown>) {
  acting.value = true
  error.value = ''
  try { await fn(); await load(true) }
  catch (cause) { if (!disposed) error.value = cause instanceof Error ? cause.message : '操作失败' }
  finally { acting.value = false }
}
const cancel = () => action(() => api.cancelJob(id.value))
const retry = () => action(() => api.retryJob(id.value))
const resume = () => action(() => api.resumeJob(id.value))
async function reauthorize() { await auth.logout(); await router.push({ name: 'login', query: { redirect: route.fullPath } }) }
watch(id, () => { closeEvents(); job.value = null; filter.value = 'all'; page.value = 1; void load(true) })
onMounted(() => void load())
onUnmounted(() => { disposed = true; sequence += 1; updateQueued = false; request?.abort(); request = null; closeEvents() })
</script>
