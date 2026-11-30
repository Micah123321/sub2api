<template>
  <AppShell>
    <div class="page">
      <div class="page-heading"><div><h1>代理看板</h1><p>{{ dashboard ? (dashboard.agent.username || dashboard.agent.email) : '下级用户数据' }}</p></div><button class="button secondary" type="button" :disabled="loading" @click="load"><RefreshCw :class="{ spin: loading }" :size="17"/>刷新</button></div>
      <div v-if="error" class="alert error-alert"><CircleAlert :size="17"/>{{ error }}</div>
      <div v-if="dashboard" class="job-overview agent-overview">
        <div><span>下级用户</span><strong>{{ dashboard.users.length }}</strong></div>
        <div><span>剩余金额</span><strong>{{ money(dashboard.total_balance) }}</strong></div>
        <div><span>今日使用</span><strong>{{ money(dashboard.total_today_actual_cost) }}</strong></div>
        <div><span>累计使用</span><strong>{{ money(dashboard.total_actual_cost) }}</strong></div>
      </div>
      <div class="table-wrap agent-dashboard-table">
        <table class="data-table agent-user-table">
          <thead><tr><th>用户</th><th>状态</th><th>剩余金额</th><th>今日使用</th><th>累计使用</th><th>操作</th></tr></thead>
          <tbody>
            <tr v-if="loading && !dashboard"><td colspan="6" class="empty-cell"><LoaderCircle class="spin" :size="20"/>正在加载</td></tr>
            <tr v-else-if="dashboard && dashboard.users.length === 0"><td colspan="6" class="empty-cell">没有绑定用户</td></tr>
            <tr v-for="user in dashboard?.users ?? []" :key="user.id" :class="{ selected: selectedUser?.id === user.id }">
              <td><div class="primary-cell"><strong>{{ user.username || user.email }}</strong><span>#{{ user.id }} {{ user.email }}</span></div></td>
              <td><StatusBadge :status="user.status === 'active' ? 'active' : 'inactive'"/></td>
              <td>{{ money(user.balance) }}</td>
              <td>{{ money(userUsage(user.id)?.today_actual_cost) }}</td>
              <td>{{ money(userUsage(user.id)?.total_actual_cost) }}</td>
              <td><button class="button secondary" type="button" @click="selectUser(user)"><ReceiptText :size="16"/>明细</button></td>
            </tr>
          </tbody>
        </table>
      </div>

      <section v-if="selectedUser" class="detail-section">
        <div class="section-heading"><div><h2>{{ selectedUser.username || selectedUser.email }}</h2><p>余额日志和使用模型</p></div><button class="button secondary" type="button" :disabled="detailLoading" @click="loadDetails"><RefreshCw :class="{ spin: detailLoading }" :size="17"/>刷新明细</button></div>
        <div v-if="detailError" class="alert error-alert"><CircleAlert :size="17"/>{{ detailError }}</div>
        <div class="detail-grid">
          <section>
            <div class="section-subheading"><h3>充值日志</h3><span>累计充值 {{ money(balanceHistory?.total_recharged) }}</span></div>
            <div class="table-wrap detail-table-wrap">
              <table class="data-table mini-data-table">
                <thead><tr><th>类型</th><th>金额</th><th>状态</th><th>时间</th></tr></thead>
                <tbody>
                  <tr v-if="detailLoading && !balanceHistory"><td colspan="4" class="empty-cell"><LoaderCircle class="spin" :size="20"/>正在加载</td></tr>
                  <tr v-else-if="!balanceHistory || balanceHistory.items.length === 0"><td colspan="4" class="empty-cell">没有充值日志</td></tr>
                  <tr v-for="item in balanceHistory?.items ?? []" :key="item.id"><td>{{ item.type }}</td><td>{{ money(item.value) }}</td><td>{{ item.status }}</td><td>{{ time(item.used_at || item.created_at) }}</td></tr>
                </tbody>
              </table>
            </div>
          </section>
          <section>
            <div class="section-subheading"><h3>使用模型</h3><span>{{ models?.models.length ?? 0 }} 个模型</span></div>
            <div class="table-wrap detail-table-wrap">
              <table class="data-table mini-data-table">
                <thead><tr><th>模型</th><th>请求</th><th>Tokens</th><th>消耗</th></tr></thead>
                <tbody>
                  <tr v-if="detailLoading && !models"><td colspan="4" class="empty-cell"><LoaderCircle class="spin" :size="20"/>正在加载</td></tr>
                  <tr v-else-if="!models || models.models.length === 0"><td colspan="4" class="empty-cell">没有模型使用记录</td></tr>
                  <tr v-for="model in models?.models ?? []" :key="model.model"><td><span class="platform-label">{{ model.model }}</span></td><td>{{ model.requests }}</td><td>{{ model.total_tokens }}</td><td>{{ money(model.actual_cost) }}</td></tr>
                </tbody>
              </table>
            </div>
          </section>
        </div>
      </section>
    </div>
  </AppShell>
</template>
<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { CircleAlert, LoaderCircle, ReceiptText, RefreshCw } from 'lucide-vue-next'
import type { AgentDashboard, AgentManagedUser, BalanceHistoryResponse, ModelStatsResponse } from '@shared/types'
import { api } from '@/api'
import AppShell from '@/components/AppShell.vue'
import StatusBadge from '@/components/StatusBadge.vue'

const dashboard = ref<AgentDashboard | null>(null)
const selectedUser = ref<AgentManagedUser | null>(null)
const balanceHistory = ref<BalanceHistoryResponse | null>(null)
const models = ref<ModelStatsResponse | null>(null)
const loading = ref(false); const detailLoading = ref(false); const error = ref(''); const detailError = ref('')
const money = (value: number | undefined) => Number(value ?? 0).toFixed(2)
const time = (value: string | null | undefined) => value ? new Date(value).toLocaleString() : '-'
const userUsage = (userId: number) => dashboard.value?.usage[String(userId)]
async function load() { loading.value = true; error.value = ''; try { dashboard.value = await api.agentDashboard(); if (selectedUser.value && !dashboard.value.users.some(user => user.id === selectedUser.value?.id)) selectedUser.value = null } catch (cause) { error.value = cause instanceof Error ? cause.message : '加载代理看板失败' } finally { loading.value = false } }
async function selectUser(user: AgentManagedUser) { selectedUser.value = user; balanceHistory.value = null; models.value = null; await loadDetails() }
async function loadDetails() { if (!selectedUser.value) return; detailLoading.value = true; detailError.value = ''; try { const [history, stats] = await Promise.all([api.agentBalanceHistory(selectedUser.value.id, { page: 1, page_size: 20 }), api.agentModels(selectedUser.value.id, { model_source: 'requested' })]); balanceHistory.value = history; models.value = stats } catch (cause) { detailError.value = cause instanceof Error ? cause.message : '加载明细失败' } finally { detailLoading.value = false } }
onMounted(load)
</script>
