<template>
  <AppShell><div class="page">
    <div class="page-heading">
      <div><h1>任务历史</h1><p v-if="result">共 {{ result.total }} 个任务</p></div>
      <button class="button secondary" type="button" :disabled="loading" @click="load()"><RefreshCw :class="{ spin: loading }" :size="17"/>刷新</button>
    </div>
    <div v-if="error" class="alert error-alert" role="alert"><CircleAlert :size="17"/>{{ error }}</div>
    <div v-if="current?.items.length || !error" class="table-wrap" :aria-busy="loading">
      <table class="data-table">
        <thead><tr><th>创建时间</th><th>状态</th><th>进度</th><th>成功</th><th>失败</th><th>并发</th><th></th></tr></thead>
        <tbody>
          <tr v-if="!current"><td colspan="7" class="empty-cell"><LoaderCircle class="spin" :size="20"/>正在加载</td></tr>
          <tr v-else-if="!current.items.length"><td colspan="7" class="empty-cell">暂无测试任务</td></tr>
          <tr v-for="job in current?.items" :key="job.id">
            <td><div class="primary-cell"><strong>{{ formatTime(job.created_at) }}</strong><span>{{ job.id.slice(0, 8) }}</span></div></td>
            <td><StatusBadge :status="job.status"/></td>
            <td><div class="progress-cell"><div class="mini-progress"><span :style="{ width: progress(job) + '%' }"></span></div><span>{{ done(job) }} / {{ job.total }}</span></div></td>
            <td class="text-success">{{ job.success_count }}</td><td :class="job.failed_count ? 'text-danger' : 'text-muted'">{{ job.failed_count }}</td><td>{{ job.concurrency }}</td>
            <td class="action-cell"><RouterLink class="icon-button bordered" :to="'/jobs/' + job.id" title="查看任务"><ArrowRight :size="17"/></RouterLink></td>
          </tr>
        </tbody>
      </table>
    </div>
    <nav v-if="result && result.total > 0" class="pagination" aria-label="任务历史分页">
      <button class="icon-button bordered" type="button" title="上一页" aria-label="上一页" :disabled="page <= 1" @click="goPage(page - 1)"><ChevronLeft :size="18"/></button>
      <span>第 {{ page }} / {{ result.pages }} 页</span>
      <button class="icon-button bordered" type="button" title="下一页" aria-label="下一页" :disabled="page >= result.pages" @click="goPage(page + 1)"><ChevronRight :size="18"/></button>
    </nav>
  </div></AppShell>
</template>
<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref, shallowRef } from 'vue'
import { RouterLink } from 'vue-router'
import { ArrowRight, ChevronLeft, ChevronRight, CircleAlert, LoaderCircle, RefreshCw } from 'lucide-vue-next'
import type { PaginatedResponse, TestJob } from '@shared/types'
import { api } from '@/api'
import AppShell from '@/components/AppShell.vue'
import StatusBadge from '@/components/StatusBadge.vue'

const page = ref(1)
const result = shallowRef<PaginatedResponse<TestJob> | null>(null)
const current = computed(() => result.value?.page === page.value ? result.value : null)
const loading = ref(false)
const error = ref('')
const timeFormatter = new Intl.DateTimeFormat('zh-CN', { dateStyle: 'short', timeStyle: 'medium' })
let timer: number | undefined
let active: AbortController | undefined

function done(job: TestJob) { return job.success_count + job.failed_count + job.cancelled_count }
function progress(job: TestJob) { return job.total ? Math.round(done(job) / job.total * 100) : 0 }
function formatTime(value: string) { return timeFormatter.format(new Date(value)) }

function stop() {
  window.clearTimeout(timer)
  active?.abort()
  active = undefined
  loading.value = false
}
async function load() {
  stop()
  if (document.hidden) return
  const request = new AbortController()
  active = request
  loading.value = true
  try {
    const data = await api.jobsPage({ page: page.value, page_size: 50 }, request.signal)
    if (request.signal.aborted) return
    result.value = data
    page.value = data.page
    error.value = ''
  } catch (cause) {
    if (!request.signal.aborted) error.value = cause instanceof Error ? cause.message : '加载失败'
  } finally {
    if (!request.signal.aborted) {
      active = undefined
      loading.value = false
      if (!document.hidden) timer = window.setTimeout(load, 5000)
    }
  }
}
function goPage(target: number) {
  page.value = target
  error.value = ''
  void load()
}
function onVisibilityChange() {
  if (document.hidden) stop()
  else void load()
}
onMounted(() => {
  document.addEventListener('visibilitychange', onVisibilityChange)
  void load()
})
onUnmounted(() => {
  document.removeEventListener('visibilitychange', onVisibilityChange)
  stop()
})
</script>
