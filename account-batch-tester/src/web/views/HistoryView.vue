<template><AppShell><div class="page"><div class="page-heading"><div><h1>任务历史</h1><p>最近 {{ jobs.length }} 个任务</p></div><button class="button secondary" type="button" :disabled="loading" @click="load"><RefreshCw :class="{ spin: loading }" :size="17"/>刷新</button></div><div v-if="error" class="alert error-alert"><CircleAlert :size="17"/>{{ error }}</div><div class="table-wrap"><table class="data-table"><thead><tr><th>创建时间</th><th>状态</th><th>进度</th><th>成功</th><th>失败</th><th>并发</th><th></th></tr></thead><tbody><tr v-if="loading && jobs.length === 0"><td colspan="7" class="empty-cell"><LoaderCircle class="spin" :size="20"/>正在加载</td></tr><tr v-else-if="jobs.length === 0"><td colspan="7" class="empty-cell">暂无测试任务</td></tr><tr v-for="job in jobs" :key="job.id"><td><div class="primary-cell"><strong>{{ formatTime(job.created_at) }}</strong><span>{{ job.id.slice(0, 8) }}</span></div></td><td><StatusBadge :status="job.status"/></td><td><div class="progress-cell"><div class="mini-progress"><span :style="{ width: progress(job) + '%' }"></span></div><span>{{ done(job) }} / {{ job.total }}</span></div></td><td class="text-success">{{ job.success_count }}</td><td :class="job.failed_count ? 'text-danger' : 'text-muted'">{{ job.failed_count }}</td><td>{{ job.concurrency }}</td><td class="action-cell"><RouterLink class="icon-button bordered" :to="'/jobs/' + job.id" title="查看任务"><ArrowRight :size="17"/></RouterLink></td></tr></tbody></table></div></div></AppShell></template>
<script setup lang="ts">
import { onMounted, onUnmounted, ref } from 'vue'; import { RouterLink } from 'vue-router'; import { ArrowRight, CircleAlert, LoaderCircle, RefreshCw } from 'lucide-vue-next'; import type { TestJob } from '@shared/types'; import { api } from '@/api'; import AppShell from '@/components/AppShell.vue'; import StatusBadge from '@/components/StatusBadge.vue'
const jobs = ref<TestJob[]>([])
const loading = ref(false)
const error = ref('')
const timeFormatter = new Intl.DateTimeFormat('zh-CN', { dateStyle: 'short', timeStyle: 'medium' })
let timer: number | undefined
let disposed = false

function done(job: TestJob) { return job.success_count + job.failed_count + job.cancelled_count }
function progress(job: TestJob) { return job.total ? Math.round(done(job) / job.total * 100) : 0 }
function formatTime(value: string) { return timeFormatter.format(new Date(value)) }

function stopTimer() {
  window.clearTimeout(timer)
  timer = undefined
}
async function load() {
  if (disposed || document.hidden || loading.value) return
  stopTimer()
  loading.value = true
  error.value = ''
  try {
    const result = await api.jobs()
    if (!disposed) jobs.value = result
  } catch (cause) {
    if (!disposed) error.value = cause instanceof Error ? cause.message : '加载失败'
  } finally {
    if (!disposed) {
      loading.value = false
      if (!document.hidden) timer = window.setTimeout(load, 5000)
    }
  }
}
function onVisibilityChange() {
  if (document.hidden) stopTimer()
  else void load()
}
onMounted(() => {
  document.addEventListener('visibilitychange', onVisibilityChange)
  void load()
})
onUnmounted(() => {
  disposed = true
  stopTimer()
  document.removeEventListener('visibilitychange', onVisibilityChange)
})
</script>
