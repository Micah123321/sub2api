<template>
  <AppShell>
    <div class="page">
      <div class="page-heading"><div><h1>业务代理</h1><p>管理业务代理身份，并查看每个用户当前归属关系</p></div><button class="button secondary" type="button" :disabled="loading" @click="load"><RefreshCw :class="{ spin: loading }" :size="17"/>刷新</button></div>

      <section class="agent-auth-panel">
        <div class="section-subheading"><h2>代理看板读取授权</h2><span>{{ portalAuth.configured ? '已保存' : '未配置' }}</span></div>
        <div class="auth-status-row">
          <div><strong>{{ portalAuth.configured ? (portalAuth.email || portalAuth.user?.email) : '尚未保存管理员授权' }}</strong><span>{{ portalAuth.configured ? '代理看板将使用这份加密授权读取原系统后台数据' : '保存后代理无需等待管理员保持登录' }}</span></div>
          <div class="auth-status-actions"><button class="button secondary" type="button" :disabled="!portalAuth.configured || authSaving || authTesting" @click="testPortalAuth"><LoaderCircle v-if="authTesting" class="spin" :size="16"/><ShieldCheck v-else :size="16"/>测试授权</button><button class="button secondary" type="button" :disabled="!portalAuth.configured || authSaving || authTesting" @click="clearPortalAuth"><Trash2 :size="16"/>清除授权</button></div>
        </div>
        <form v-if="!authChallenge" class="portal-auth-form" @submit.prevent="savePortalAuth">
          <label class="field compact-field"><span>管理员邮箱</span><input v-model.trim="authForm.email" type="email" autocomplete="email" required /></label>
          <label class="field compact-field"><span>管理员密码</span><input v-model="authForm.password" type="password" autocomplete="current-password" required /></label>
          <CaptchaGate v-if="authSettings" ref="authCaptcha" :settings="authSettings" />
          <button class="button primary" type="submit" :disabled="authSaving || !authSettings"><LoaderCircle v-if="authSaving" class="spin" :size="17"/><KeyRound v-else :size="17"/>{{ authSaving ? '正在保存' : '保存读取授权' }}</button>
        </form>
        <form v-else class="portal-auth-form two-factor-inline" @submit.prevent="savePortalAuth2FA">
          <label class="field compact-field"><span>6 位动态验证码</span><input v-model="authCode" class="totp-input small-totp" inputmode="numeric" autocomplete="one-time-code" maxlength="6" pattern="[0-9]{6}" required /></label>
          <button class="button primary" type="submit" :disabled="authSaving || authCode.length !== 6"><LoaderCircle v-if="authSaving" class="spin" :size="17"/><ShieldCheck v-else :size="17"/>完成保存</button>
          <button class="button secondary" type="button" @click="authChallenge = null; authCode = ''; authError = ''">返回</button>
        </form>
        <div v-if="authError" class="alert error-alert"><CircleAlert :size="17"/>{{ authError }}</div>
      </section>

      <section class="agent-auth-panel free-auto-active-panel">
        <div class="section-subheading"><h2>Free 自动活跃</h2><span>{{ freeAutoActive.enabled ? '已启用' : '已停用' }}</span></div>
        <div class="auto-active-grid">
          <div><span>模型</span><strong>{{ freeAutoActive.model }}</strong></div>
          <div><span>请求文本</span><strong>{{ Math.round(freeAutoActive.context_chars / 1000) / 1000 }}m</strong></div>
          <div><span>周期</span><strong>{{ intervalLabel(freeAutoActive.interval_ms) }}</strong></div>
          <div><span>冷却</span><strong>{{ intervalLabel(freeAutoActive.cooldown_ms) }}</strong></div>
          <div><span>运行状态</span><strong>{{ freeAutoActive.running ? '执行中' : '空闲' }}</strong></div>
          <div><span>上次扫描</span><strong>{{ freeAutoActive.scanned_count }}</strong></div>
          <div><span>待执行节点</span><strong>{{ freeAutoActive.matched_count }}</strong></div>
          <div><span>冷却跳过</span><strong>{{ freeAutoActive.cooldown_skipped_count }}</strong></div>
          <div><span>成功</span><strong class="text-success">{{ freeAutoActive.success_count }}</strong></div>
          <div><span>失败</span><strong :class="freeAutoActive.failed_count ? 'text-danger' : ''">{{ freeAutoActive.failed_count }}</strong></div>
        </div>
        <div class="auth-status-row compact-status-row">
          <div><strong>{{ freeAutoActive.last_error || freeAutoActive.skipped_reason || '筛选 Free 且 7d 用量 0% 的 OpenAI OAuth 节点' }}</strong><span>上次完成：{{ timeLabel(freeAutoActive.last_finished_at) }}；下次运行：{{ timeLabel(freeAutoActive.next_run_at) }}</span></div>
          <div class="auth-status-actions"><button class="button secondary" type="button" :disabled="autoActiveLoading || freeAutoActive.running" @click="loadAutoActiveStatus"><RefreshCw :class="{ spin: autoActiveLoading }" :size="16"/>刷新状态</button><button class="button secondary" type="button" :disabled="autoActiveLoading || freeAutoActive.running || !freeAutoActive.enabled" @click="runAutoActive"><RefreshCw :class="{ spin: freeAutoActive.running }" :size="16"/>立即执行一次</button></div>
        </div>
      </section>

      <section class="agent-auth-panel free-auto-active-panel">
        <div class="section-subheading"><h2>Plus 限流刷新检测</h2><span>{{ plusRefresh.enabled ? '已启用' : '已停用' }}</span></div>
        <div class="auto-active-grid">
          <div><span>模型</span><strong>{{ plusRefresh.model }}</strong></div>
          <div><span>周期</span><strong>{{ intervalLabel(plusRefresh.interval_ms) }}</strong></div>
          <div><span>运行状态</span><strong>{{ plusRefresh.running ? '执行中' : '空闲' }}</strong></div>
          <div><span>上次扫描</span><strong>{{ plusRefresh.scanned_count }}</strong></div>
          <div><span>待测试节点</span><strong>{{ plusRefresh.matched_count }}</strong></div>
          <div><span>恢复成功</span><strong class="text-success">{{ plusRefresh.success_count }}</strong></div>
          <div><span>测试失败</span><strong :class="plusRefresh.failed_count ? 'text-danger' : ''">{{ plusRefresh.failed_count }}</strong></div>
        </div>
        <div class="auth-status-row compact-status-row">
          <div><strong>{{ plusRefresh.last_error || plusRefresh.skipped_reason || '筛选 Plus、限流中且 7d 用量不等于 100% 的 OpenAI OAuth 节点' }}</strong><span>上次完成：{{ timeLabel(plusRefresh.last_finished_at) }}；下次运行：{{ timeLabel(plusRefresh.next_run_at) }}</span></div>
          <div class="auth-status-actions"><button class="button secondary" type="button" :disabled="plusRefreshLoading || plusRefresh.running" @click="loadPlusRefreshStatus"><RefreshCw :class="{ spin: plusRefreshLoading }" :size="16"/>刷新状态</button><button class="button secondary" type="button" :disabled="plusRefreshLoading || plusRefresh.running || !plusRefresh.enabled" @click="runPlusRefresh"><RefreshCw :class="{ spin: plusRefresh.running }" :size="16"/>立即执行一次</button></div>
        </div>
      </section>

      <form class="filter-bar agent-filter" @submit.prevent="applyFilters">
        <label class="search-field"><Search :size="17"/><input v-model="filters.search" placeholder="搜索用户邮箱或名称" /></label>
        <select v-model="filters.role" aria-label="角色" @change="applyFilters"><option value="">全部角色</option><option value="user">用户</option><option value="admin">管理员</option></select>
        <select v-model="filters.status" aria-label="状态" @change="applyFilters"><option value="">全部状态</option><option value="active">正常</option><option value="disabled">停用</option></select>
        <button class="icon-button bordered" type="button" title="清空筛选" @click="clearFilters"><FilterX :size="17"/></button>
      </form>
      <div v-if="notice" class="alert success-alert"><ShieldCheck :size="17"/>{{ notice }}</div>
      <div v-if="error" class="alert error-alert"><CircleAlert :size="17"/>{{ error }}</div>
      <div class="table-wrap">
        <table class="data-table agent-user-table">
          <thead><tr><th>用户</th><th>角色</th><th>状态</th><th>余额</th><th>代理身份</th><th>旗下用户</th><th>归属代理</th><th>操作</th></tr></thead>
          <tbody>
            <tr v-if="loading && result.items.length === 0"><td colspan="8" class="empty-cell"><LoaderCircle class="spin" :size="20"/>正在加载</td></tr>
            <tr v-else-if="result.items.length === 0"><td colspan="8" class="empty-cell">没有符合条件的用户</td></tr>
            <tr v-for="user in result.items" :key="user.id">
              <td><div class="primary-cell"><strong>{{ user.username || user.email }}</strong><span>#{{ user.id }} {{ user.email }}</span></div></td>
              <td>{{ user.role === 'admin' ? '管理员' : '用户' }}</td>
              <td><StatusBadge :status="user.status === 'active' ? 'active' : 'inactive'"/></td>
              <td>{{ money(user.balance) }}</td>
              <td><span :class="user.agent_enabled ? 'text-success' : 'text-muted'">{{ user.agent_enabled ? '业务代理' : '-' }}</span></td>
              <td>{{ user.binding_count }}</td>
              <td><span class="truncate-cell">{{ relationLabel(user) }}</span></td>
              <td><div class="row-actions"><button class="button secondary" type="button" @click="toggleAgent(user)">{{ user.agent_enabled ? '停用代理' : '设为代理' }}</button><button class="button secondary" type="button" :disabled="!user.agent_enabled" @click="openBindings(user)"><LinkIcon :size="16"/>绑定关系</button></div></td>
            </tr>
          </tbody>
        </table>
      </div>
      <div class="pagination"><button class="icon-button bordered" type="button" title="上一页" :disabled="result.page <= 1 || loading" @click="goPage(result.page - 1)"><ChevronLeft :size="18"/></button><span>第 {{ result.page }} / {{ Math.max(result.pages, 1) }} 页</span><button class="icon-button bordered" type="button" title="下一页" :disabled="result.page >= result.pages || loading" @click="goPage(result.page + 1)"><ChevronRight :size="18"/></button></div>
    </div>
  </AppShell>
</template>
<script setup lang="ts">
import { onMounted, reactive, ref } from 'vue'
import { useRouter } from 'vue-router'
import { ChevronLeft, ChevronRight, CircleAlert, FilterX, KeyRound, Link as LinkIcon, LoaderCircle, RefreshCw, Search, ShieldCheck, Trash2 } from 'lucide-vue-next'
import type { AgentManagedUser, AgentPortalAdminAuthStatus, FreeAutoActiveStatus, LoginChallenge, PaginatedResponse, PlusRateLimitRefreshStatus, PublicLoginSettings } from '@shared/types'
import { api, ApiError } from '@/api'
import AppShell from '@/components/AppShell.vue'
import CaptchaGate from '@/components/CaptchaGate.vue'
import StatusBadge from '@/components/StatusBadge.vue'

const router = useRouter()
const result = reactive<PaginatedResponse<AgentManagedUser>>({ items: [], total: 0, page: 1, page_size: 20, pages: 0 })
const filters = reactive({ search: '', role: '', status: '' })
const portalAuth = ref<AgentPortalAdminAuthStatus>({ configured: false })
const freeAutoActive = ref<FreeAutoActiveStatus>({ enabled: true, running: false, interval_ms: 12 * 60 * 60 * 1000, cooldown_ms: 48 * 60 * 60 * 1000, model: 'gpt-5.6-terra', context_chars: 50000, last_started_at: null, last_finished_at: null, next_run_at: null, scanned_count: 0, matched_count: 0, cooldown_skipped_count: 0, success_count: 0, failed_count: 0, skipped_reason: null, last_error: null, failures: [] })
const plusRefresh = ref<PlusRateLimitRefreshStatus>({ enabled: true, running: false, interval_ms: 2 * 60 * 60 * 1000, model: 'gpt-6-astra', last_started_at: null, last_finished_at: null, next_run_at: null, scanned_count: 0, matched_count: 0, success_count: 0, failed_count: 0, skipped_reason: null, last_error: null, failures: [] })
const autoActiveLoading = ref(false)
const plusRefreshLoading = ref(false)
const authForm = reactive({ email: '', password: '' })
const authSettings = ref<PublicLoginSettings | null>(null); const authCaptcha = ref<InstanceType<typeof CaptchaGate> | null>(null); const authChallenge = ref<LoginChallenge | null>(null); const authCode = ref(''); const authSaving = ref(false); const authTesting = ref(false); const authError = ref('')
const loading = ref(false); const error = ref(''); const notice = ref('')
const money = (value: number | undefined) => Number(value ?? 0).toFixed(2)
const timeLabel = (value: string | null) => value ? new Date(value).toLocaleString() : '-'
const intervalLabel = (value: number) => value >= 3600000 ? Math.round(value / 3600000) + ' 小时' : Math.round(value / 60000) + ' 分钟'
const relationLabel = (user: AgentManagedUser) => user.bound_agent_id ? (user.bound_agent_email || '代理') + ' #' + user.bound_agent_id : '-'
const messageOf = (cause: unknown) => cause instanceof ApiError || cause instanceof Error ? cause.message : '请求失败'
const isChallenge = (value: AgentPortalAdminAuthStatus | LoginChallenge): value is LoginChallenge => 'requires_2fa' in value
function cleanFilters() { return Object.fromEntries(Object.entries(filters).filter(([, value]) => value)) as { search?: string; role?: string; status?: string } }
async function loadPortalAuth() { try { portalAuth.value = await api.agentPortalAuth(); if (portalAuth.value.email && !authForm.email) authForm.email = portalAuth.value.email } catch (cause) { authError.value = messageOf(cause) } }
async function loadCaptchaSettings() { try { authSettings.value = await api.loginConfig() } catch (cause) { authError.value = messageOf(cause) } }
async function loadAutoActiveStatus() { autoActiveLoading.value = true; try { freeAutoActive.value = await api.freeAutoActive() } catch (cause) { error.value = messageOf(cause) } finally { autoActiveLoading.value = false } }
async function runAutoActive() { autoActiveLoading.value = true; notice.value = ''; error.value = ''; try { freeAutoActive.value = await api.runFreeAutoActive(); notice.value = 'Free 自动活跃已开始执行' } catch (cause) { error.value = messageOf(cause) } finally { autoActiveLoading.value = false } }
async function loadPlusRefreshStatus() { plusRefreshLoading.value = true; try { plusRefresh.value = await api.plusRateLimitRefresh() } catch (cause) { error.value = messageOf(cause) } finally { plusRefreshLoading.value = false } }
async function runPlusRefresh() { plusRefreshLoading.value = true; notice.value = ''; error.value = ''; try { plusRefresh.value = await api.runPlusRateLimitRefresh(); notice.value = 'Plus 限流刷新检测已开始执行' } catch (cause) { error.value = messageOf(cause) } finally { plusRefreshLoading.value = false } }
async function savePortalAuth() { authError.value = ''; notice.value = ''; const proof = authCaptcha.value?.getProof() ?? {}; if (authCaptcha.value?.enabled && !authCaptcha.value?.verified) { authError.value = '请先完成安全验证'; return } authSaving.value = true; try { const saved = await api.saveAgentPortalAuth({ ...authForm, ...proof }); if (isChallenge(saved)) { authChallenge.value = saved; authCode.value = ''; return } portalAuth.value = saved; authForm.password = ''; authCaptcha.value?.reset(); notice.value = '代理看板读取授权已保存' } catch (cause) { authError.value = messageOf(cause); authCaptcha.value?.reset() } finally { authSaving.value = false } }
async function savePortalAuth2FA() { if (!authChallenge.value) return; authError.value = ''; authSaving.value = true; try { portalAuth.value = await api.saveAgentPortalAuth2FA(authChallenge.value.challenge_id, authCode.value); authChallenge.value = null; authCode.value = ''; authForm.password = ''; notice.value = '代理看板读取授权已保存' } catch (cause) { authError.value = messageOf(cause); authCode.value = '' } finally { authSaving.value = false } }
async function testPortalAuth() { authError.value = ''; notice.value = ''; authTesting.value = true; try { portalAuth.value = await api.testAgentPortalAuth(); notice.value = '代理看板读取授权测试通过' } catch (cause) { authError.value = messageOf(cause) } finally { authTesting.value = false } }
async function clearPortalAuth() { authError.value = ''; notice.value = ''; authSaving.value = true; try { await api.clearAgentPortalAuth(); portalAuth.value = { configured: false }; notice.value = '已清除代理看板读取授权' } catch (cause) { authError.value = messageOf(cause) } finally { authSaving.value = false } }
async function load() { loading.value = true; error.value = ''; try { Object.assign(result, await api.agentUsers({ page: result.page, page_size: result.page_size, ...cleanFilters() })) } catch (cause) { error.value = messageOf(cause) } finally { loading.value = false } }
function applyFilters() { result.page = 1; void load() }
function clearFilters() { Object.assign(filters, { search: '', role: '', status: '' }); applyFilters() }
function goPage(page: number) { result.page = page; void load() }
async function toggleAgent(user: AgentManagedUser) { error.value = ''; notice.value = ''; try { const enabled = !user.agent_enabled; await api.setBusinessAgent(user.id, enabled); notice.value = enabled ? '已启用业务代理' : '已停用业务代理'; await load() } catch (cause) { error.value = messageOf(cause) } }
async function openBindings(user: AgentManagedUser) { await router.push('/agents/' + user.id) }
onMounted(() => { void load(); void loadPortalAuth(); void loadCaptchaSettings(); void loadAutoActiveStatus(); void loadPlusRefreshStatus() })
</script>
