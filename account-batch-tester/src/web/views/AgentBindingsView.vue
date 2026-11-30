<template>
  <AppShell>
    <div class="page">
      <div class="page-heading"><div class="heading-with-back"><button class="icon-button bordered" type="button" title="返回" @click="router.push('/agents')"><ArrowLeft :size="18"/></button><div><h1>绑定关系</h1><p>{{ agent ? agentLabel(agent) : '业务代理绑定管理' }}</p></div></div><button class="button secondary" type="button" :disabled="loading" @click="loadAll"><RefreshCw :class="{ spin: loading }" :size="17"/>刷新</button></div>
      <div v-if="notice" class="alert success-alert"><ShieldCheck :size="17"/>{{ notice }}</div>
      <div v-if="error" class="alert error-alert"><CircleAlert :size="17"/>{{ error }}</div>
      <div v-if="agent?.bound_agent_id" class="alert warning-alert"><CircleAlert :size="17"/><span>该代理已经归属于 {{ relationLabel(agent) }}，不能再继续绑定下级用户。</span></div>
      <section class="detail-section">
        <div class="section-heading"><div><h2>当前下级用户</h2><p>{{ bindings.users.length }} 个用户绑定到 {{ agent ? agentLabel(agent) : '-' }}</p></div></div>
        <div class="table-wrap detail-table-wrap">
          <table class="data-table bound-user-table">
            <thead><tr><th>下级用户</th><th>代理身份</th><th>旗下用户</th><th>余额</th><th>操作</th></tr></thead>
            <tbody>
              <tr v-if="bindingLoading"><td colspan="5" class="empty-cell"><LoaderCircle class="spin" :size="20"/>正在加载</td></tr>
              <tr v-else-if="bindings.users.length === 0"><td colspan="5" class="empty-cell">没有绑定用户</td></tr>
              <tr v-for="user in bindings.users" :key="user.id"><td><div class="primary-cell"><strong>{{ user.username || user.email }}</strong><span>#{{ user.id }} {{ user.email }}</span></div></td><td>{{ user.agent_enabled ? '业务代理' : '-' }}</td><td>{{ user.binding_count }}</td><td>{{ money(user.balance) }}</td><td><button class="button danger" type="button" @click="unbindUser(user.id)"><Unlink :size="16"/>解绑</button></td></tr>
            </tbody>
          </table>
        </div>
      </section>

      <section class="detail-section">
        <div class="section-heading"><div><h2>绑定谁是谁的代理</h2><p>搜索用户并绑定为当前代理的直属下级</p></div></div>
        <form class="filter-bar agent-filter" @submit.prevent="searchUsers">
          <label class="search-field"><Search :size="17"/><input v-model="filters.search" placeholder="搜索用户邮箱或名称" /></label>
          <select v-model="filters.role" aria-label="角色" @change="searchUsers"><option value="">全部角色</option><option value="user">用户</option><option value="admin">管理员</option></select>
          <select v-model="filters.status" aria-label="状态" @change="searchUsers"><option value="">全部状态</option><option value="active">正常</option><option value="disabled">停用</option></select>
          <button class="icon-button bordered" type="submit" title="搜索"><Search :size="17"/></button>
        </form>
        <div class="table-wrap">
          <table class="data-table agent-user-table">
            <thead><tr><th>用户</th><th>代理身份</th><th>旗下用户</th><th>当前归属</th><th>操作</th></tr></thead>
            <tbody>
              <tr v-if="searchLoading && searchResult.items.length === 0"><td colspan="5" class="empty-cell"><LoaderCircle class="spin" :size="20"/>正在加载</td></tr>
              <tr v-else-if="searchResult.items.length === 0"><td colspan="5" class="empty-cell">没有符合条件的用户</td></tr>
              <tr v-for="user in searchResult.items" :key="user.id">
                <td><div class="primary-cell"><strong>{{ user.username || user.email }}</strong><span>#{{ user.id }} {{ user.email }}</span></div></td>
                <td>{{ user.agent_enabled ? '业务代理' : '-' }}</td>
                <td>{{ user.binding_count }}</td>
                <td><span class="truncate-cell">{{ relationLabel(user) }}</span></td>
                <td><button class="button primary" type="button" :disabled="bindDisabled(user)" @click="bindUser(user)"><LinkIcon :size="16"/>{{ bindLabel(user) }}</button></td>
              </tr>
            </tbody>
          </table>
        </div>
        <div class="pagination"><button class="icon-button bordered" type="button" title="上一页" :disabled="searchResult.page <= 1 || searchLoading" @click="goSearchPage(searchResult.page - 1)"><ChevronLeft :size="18"/></button><span>第 {{ searchResult.page }} / {{ Math.max(searchResult.pages, 1) }} 页</span><button class="icon-button bordered" type="button" title="下一页" :disabled="searchResult.page >= searchResult.pages || searchLoading" @click="goSearchPage(searchResult.page + 1)"><ChevronRight :size="18"/></button></div>
      </section>
    </div>
  </AppShell>
</template>
<script setup lang="ts">
import { computed, onMounted, reactive, ref } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { ArrowLeft, ChevronLeft, ChevronRight, CircleAlert, Link as LinkIcon, LoaderCircle, RefreshCw, Search, ShieldCheck, Unlink } from 'lucide-vue-next'
import type { AgentBindingView, AgentManagedUser, PaginatedResponse } from '@shared/types'
import { api } from '@/api'
import AppShell from '@/components/AppShell.vue'

const route = useRoute(); const router = useRouter()
const agentId = computed(() => Number(route.params.id))
const bindings = reactive<AgentBindingView>({ agent: null as unknown as AgentManagedUser, users: [] })
const searchResult = reactive<PaginatedResponse<AgentManagedUser>>({ items: [], total: 0, page: 1, page_size: 20, pages: 0 })
const filters = reactive({ search: '', role: '', status: '' })
const loading = ref(false); const bindingLoading = ref(false); const searchLoading = ref(false); const error = ref(''); const notice = ref('')
const agent = computed(() => bindings.agent)
const money = (value: number | undefined) => Number(value ?? 0).toFixed(2)
const agentLabel = (user: AgentManagedUser) => (user.username || user.email) + ' #' + user.id
const relationLabel = (user: AgentManagedUser) => user.bound_agent_id ? (user.bound_agent_email || '代理') + ' #' + user.bound_agent_id : '-'
function cleanFilters() { return Object.fromEntries(Object.entries(filters).filter(([, value]) => value)) as { search?: string; role?: string; status?: string } }
async function loadBindings() { bindingLoading.value = true; error.value = ''; try { Object.assign(bindings, await api.agentBindings(agentId.value)) } catch (cause) { error.value = cause instanceof Error ? cause.message : '加载绑定关系失败' } finally { bindingLoading.value = false } }
async function searchUsers() { searchResult.page = 1; await loadSearch() }
async function loadSearch() { searchLoading.value = true; error.value = ''; try { Object.assign(searchResult, await api.agentUsers({ page: searchResult.page, page_size: searchResult.page_size, ...cleanFilters() })) } catch (cause) { error.value = cause instanceof Error ? cause.message : '搜索用户失败' } finally { searchLoading.value = false } }
async function loadAll() { loading.value = true; try { await Promise.all([loadBindings(), loadSearch()]) } finally { loading.value = false } }
function goSearchPage(page: number) { searchResult.page = page; void loadSearch() }
function bindDisabled(user: AgentManagedUser) { return user.role === 'admin' || user.id === agentId.value || user.bound_agent_id === agentId.value || Boolean(agent.value?.bound_agent_id) || user.binding_count > 0 }
function bindLabel(user: AgentManagedUser) { if (user.role === 'admin') return '不能绑定管理员'; if (user.id === agentId.value) return '不能绑定自己'; if (user.bound_agent_id === agentId.value) return '已绑定'; if (agent.value?.bound_agent_id) return '代理已归属'; if (user.binding_count > 0) return '已有下级'; return user.bound_agent_id ? '改绑到该代理' : '绑定为下级' }
async function bindUser(user: AgentManagedUser) { notice.value = ''; error.value = ''; try { await api.bindAgentUser(agentId.value, user.id); notice.value = '已更新绑定关系'; await loadAll() } catch (cause) { error.value = cause instanceof Error ? cause.message : '绑定失败' } }
async function unbindUser(userId: number) { notice.value = ''; error.value = ''; try { await api.unbindAgentUser(agentId.value, userId); notice.value = '已解绑用户'; await loadAll() } catch (cause) { error.value = cause instanceof Error ? cause.message : '解绑失败' } }
onMounted(loadAll)
</script>
