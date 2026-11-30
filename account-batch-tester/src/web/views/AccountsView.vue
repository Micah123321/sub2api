<template>
  <AppShell>
    <div class="page">
      <div class="page-heading">
        <div><h1>账号测试</h1><p>{{ result.total }} 个账号</p></div>
        <button class="button secondary" type="button" :disabled="loading" @click="load"><RefreshCw :class="{ spin: loading }" :size="17"/>刷新</button>
      </div>

      <form class="filter-bar account-filter" @submit.prevent="applyFilters">
        <label class="search-field"><Search :size="17"/><input v-model="filters.search" placeholder="搜索账号名称" /></label>
        <select v-model="filters.platform" aria-label="平台" @change="applyFilters"><option value="">全部平台</option><option v-for="item in platforms" :key="item" :value="item">{{ item }}</option></select>
        <select v-model="filters.type" aria-label="账号类型" @change="applyFilters"><option value="">全部类型</option><option value="oauth">OAuth</option><option value="setup-token">Setup Token</option><option value="apikey">API Key</option><option value="service_account">Service Account</option></select>
        <select v-model="filters.status" aria-label="状态" @change="applyFilters"><option value="">全部状态</option><option value="active">正常</option><option value="rate_limited">限流中</option><option value="inactive">停用</option><option value="error">异常</option></select>
        <select v-model="filters.proxy" aria-label="代理" @change="applyFilters"><option value="">全部代理</option><option value="none">无代理</option></select>
        <select v-model="filters.codex_plan" aria-label="Codex 订阅" @change="applyFilters"><option value="">全部订阅</option><option v-for="item in codexPlans" :key="item.value" :value="item.value">{{ item.label }}</option></select>
        <button class="icon-button bordered" type="button" title="清空筛选" @click="clearFilters"><FilterX :size="17"/></button>
      </form>

      <div class="selection-strip account-selection-strip">
        <div class="selection-summary trial-selection-summary"><span v-if="selectAllFiltered">已选择当前筛选 {{ result.total }} 个账号</span><span v-else>已选择 {{ selected.size }} 个账号</span><span v-if="selectedCount > 0" class="trial-selection-tip">选择 Free 账号扫描；其他账号自动跳过</span></div>
        <div class="selection-actions">
          <button class="button secondary" type="button" :disabled="selectAllFiltered || result.items.length === 0" @click="selectCurrentPage"><CheckSquare :size="17"/>当前页全选</button>
          <button class="button secondary" type="button" :disabled="result.total === 0" @click="selectAllFilteredResults"><ListChecks :size="17"/>全选所有</button>
          <button class="button secondary" type="button" :disabled="selectedCount === 0" @click="clearSelection"><X :size="17"/>清空选择</button>
          <button class="button secondary" type="button" :disabled="selectedCount === 0 || proxyBinding" @click="bindRandomProxies"><LoaderCircle v-if="proxyBinding" class="spin" :size="17"/><Shuffle v-else :size="17"/>随机代理</button>
          <button class="button secondary" type="button" :disabled="selectedCount === 0" @click="openBulkEditor"><Pencil :size="17"/>批量编辑</button>
          <button class="button secondary" type="button" :disabled="selectedCount === 0 || exportingTokens" @click="openTokenExport"><LoaderCircle v-if="exportingTokens" class="spin" :size="17"/><FileDown v-else :size="17"/>导出Token</button>
          <label>扫描并发<input v-model.number="trialConcurrency" class="number-input" type="number" min="1" :max="trialMaxConcurrency" step="1" aria-label="试用扫描并发数" :disabled="trialScanBusy" @change="normalizeTrialConcurrency"/></label>
          <button class="button secondary" type="button" :disabled="selectedCount === 0 || trialScanBusy" @click="startTrialScan('plus')"><LoaderCircle v-if="trialScanBusy" class="spin" :size="17"/><Search v-else :size="17"/>扫描0元试用</button>
          <button class="button secondary" type="button" :disabled="selectedCount === 0 || trialScanBusy" @click="startTrialScan('team')"><LoaderCircle v-if="trialScanBusy" class="spin" :size="17"/><Search v-else :size="17"/>扫描 Team 试用</button>
          <label>测试并发<input v-model.number="concurrency" class="number-input" type="number" min="1" max="10" @change="normalizeConcurrency"/></label>
          <input v-model.number="concurrency" class="range-input" type="range" min="1" max="10" aria-label="测试并发数" @change="normalizeConcurrency"/>
          <button class="button primary" type="button" :disabled="selectedCount === 0" @click="confirmOpen = true"><Play :size="17"/>开始测试</button>
        </div>
      </div>

      <FreeTrialScanPanel ref="trialScanPanel" @busy="trialScanBusy = $event" @finished="load"/>

      <div v-if="notice" class="alert success-alert"><CircleAlert :size="17"/>{{ notice }}</div>
      <div v-if="error" class="alert error-alert"><CircleAlert :size="17"/>{{ error }}</div>
      <div class="table-wrap">
        <table class="data-table account-table">
          <thead><tr><th class="check-cell"><input type="checkbox" :checked="pageSelected" :disabled="selectAllFiltered || result.items.length === 0" aria-label="选择当前页" @change="togglePage"/></th><th>账号</th><th>平台</th><th>类型</th><th>订阅</th><th>状态</th><th>代理</th><th>可调度</th><th>分组</th></tr></thead>
          <tbody>
            <tr v-if="loading && result.items.length === 0"><td colspan="9" class="empty-cell"><LoaderCircle class="spin" :size="20"/>正在加载</td></tr>
            <tr v-else-if="result.items.length === 0"><td colspan="9" class="empty-cell">没有符合条件的账号</td></tr>
            <tr v-for="account in result.items" :key="account.id" :class="{ selected: selected.has(account.id) || selectAllFiltered }">
              <td class="check-cell"><input type="checkbox" :checked="selected.has(account.id) || selectAllFiltered" :disabled="selectAllFiltered" :aria-label="'选择 ' + account.name" @change="toggleAccount(account)"/></td>
              <td><div class="primary-cell"><strong>{{ account.name }}</strong><span>#{{ account.id }}</span></div></td>
              <td><span class="platform-label">{{ account.platform }}</span></td><td>{{ account.type }}</td><td>{{ planLabel(account) }}</td><td><StatusBadge :status="account.status"/></td><td><span :class="account.proxy_id ? 'text-success' : 'text-muted'">{{ account.proxy_id ? '#' + account.proxy_id : '未绑定' }}</span></td><td><span :class="account.schedulable ? 'text-success' : 'text-muted'">{{ account.schedulable ? '是' : '否' }}</span></td><td><span class="truncate-cell">{{ account.groups?.map(group => group.name).join(', ') || account.group_ids?.join(', ') || '-' }}</span></td>
            </tr>
          </tbody>
        </table>
      </div>
      <div class="pagination account-pagination"><label>每页<select v-model.number="result.page_size" @change="changePageSize"><option :value="20">20</option><option :value="50">50</option><option :value="100">100</option><option :value="200">200</option><option :value="300">300</option><option :value="500">500</option></select></label><button class="icon-button bordered" type="button" title="上一页" :disabled="result.page <= 1 || loading" @click="goPage(result.page - 1)"><ChevronLeft :size="18"/></button><span>第 {{ result.page }} / {{ Math.max(result.pages, 1) }} 页</span><button class="icon-button bordered" type="button" title="下一页" :disabled="result.page >= result.pages || loading" @click="goPage(result.page + 1)"><ChevronRight :size="18"/></button><form class="page-jump" @submit.prevent="jumpToPage"><label>跳至<input v-model="pageInput" type="number" min="1" :max="Math.max(result.pages, 1)" step="1" required aria-label="跳转页码" :disabled="loading" />页</label><button class="button secondary" type="submit" :disabled="loading">跳转</button></form></div>
    </div>

    <div v-if="tokenExportOpen" class="modal-backdrop" @click.self="closeTokenExport"><section class="modal" role="dialog" aria-modal="true" aria-label="导出 Token"><div class="modal-header"><h2>导出 Token</h2><button class="icon-button" type="button" title="关闭导出" @click="closeTokenExport"><X :size="18"/></button></div><div class="modal-body"><p v-if="exportingTokens">正在准备所选账号的 Token…</p><template v-else><p>{{ tokenCount }} 个 Token，每行一个<span v-if="tokenMissing">，{{ tokenMissing }} 个账号无 Token 已跳过</span>。</p><p v-if="copyError" class="alert error-alert">{{ copyError }}</p><label v-if="copyError" class="field"><span>也可选中后手动复制</span><textarea class="token-copy-text" :value="tokenText" readonly aria-label="待复制的 Token" @focus="($event.target as HTMLTextAreaElement).select()"></textarea></label></template></div><div class="modal-footer"><button class="button secondary" type="button" :disabled="exportingTokens || !tokenCount" @click="downloadTokens"><FileDown :size="17"/>下载文件</button><button class="button primary" type="button" :disabled="exportingTokens || !tokenCount || copyingTokens" @click="copyTokens">{{ copyingTokens ? '正在复制…' : '复制到剪贴板' }}</button></div></section></div>
    <div v-if="confirmOpen" class="modal-backdrop" @click.self="confirmOpen = false"><section class="modal" role="dialog" aria-modal="true"><div class="modal-header"><h2>确认批量测试</h2><button class="icon-button" type="button" title="关闭" @click="confirmOpen = false"><X :size="18"/></button></div><div class="modal-body"><div class="confirm-metric"><strong>{{ selectedCount }}</strong><span>账号</span><strong>{{ concurrency }}</strong><span>并发</span></div><p class="warning-copy"><TriangleAlert :size="18"/>测试将调用原系统账号测试接口，可能更新账号健康状态并消耗少量上游额度。</p></div><div class="modal-footer"><button class="button secondary" type="button" @click="confirmOpen = false">取消</button><button class="button primary" type="button" :disabled="creating" @click="startJob"><LoaderCircle v-if="creating" class="spin" :size="17"/><Play v-else :size="17"/>{{ creating ? '正在创建' : '确认执行' }}</button></div></section></div>

    <div v-if="bulkOpen" class="modal-backdrop bulk-editor-backdrop" @click.self="closeBulkEditor">
      <form ref="bulkDialog" class="modal bulk-editor" role="dialog" aria-modal="true" aria-labelledby="bulk-editor-title" aria-describedby="bulk-editor-description" novalidate @submit.prevent="submitBulkUpdate" @keydown="handleBulkKeydown">
        <div class="modal-header"><div><h2 id="bulk-editor-title">批量编辑账号</h2><p id="bulk-editor-description">勾选要应用的字段，其余设置保留各账号原值。</p></div><button class="icon-button" type="button" title="关闭批量编辑" :disabled="bulkSubmitting" @click="closeBulkEditor"><X :size="18"/></button></div>
        <div class="bulk-editor-summary"><span><strong>{{ selectedCount }}</strong> {{ selectAllFiltered ? '个筛选账号' : '个已选账号' }}</span><span><strong>{{ enabledBulkFields }}</strong> 个待更新字段</span><button class="inline-link" type="button" :disabled="bulkSubmitting" @click="resetBulkEditor">重置编辑</button></div>
        <nav class="bulk-editor-tabs" aria-label="编辑设置分类"><button v-for="tab in bulkTabs" :key="tab.key" type="button" :class="{ active: bulkTab === tab.key }" :aria-current="bulkTab === tab.key ? 'page' : undefined" @click="bulkTab = tab.key">{{ tab.label }}</button></nav>
        <div class="modal-body bulk-edit-body">
          <section v-if="bulkTab === 'codex' || bulkTab === 'basic'" class="bulk-edit-section" :aria-label="bulkTab === 'codex' ? 'Codex 与 OpenAI 设置' : '基础与调度设置'">
            <div class="bulk-section-heading"><h3>{{ bulkTab === 'codex' ? 'Codex 与 OpenAI' : '基础与调度' }}</h3><p>{{ bulkTab === 'codex' ? '指纹收敛与客户端限制仅适用于 OpenAI OAuth；Compact 和自动透传也支持 OpenAI API Key。' : '输入框回填所选账号的共同值；存在不同值时显示提示，勾选后统一覆盖。' }}</p></div>
            <div v-if="bulkTab === 'codex' && !bulkFieldDefinitions.some(field => field.group === 'codex' && fieldAvailable(field))" class="alert warning-alert" role="status">请只选择 OpenAI OAuth 账号；全选筛选结果时，请同时筛选平台和账号类型后再编辑 Codex 设置。</div>
            <div class="bulk-field-grid">
              <div v-for="field in bulkFieldDefinitions.filter(field => field.group === bulkTab)" :key="field.key" class="bulk-field-card" :class="{ enabled: bulkFields[field.key], unavailable: !fieldAvailable(field), featured: field.key === 'codex_fingerprint_mode' }">
                <div class="bulk-field-header"><label class="check-label" :for="'bulk-enable-' + field.key"><input :id="'bulk-enable-' + field.key" v-model="bulkFields[field.key]" type="checkbox" :disabled="bulkSubmitting || !fieldAvailable(field)" :aria-controls="'bulk-value-' + field.key"/><span>{{ field.label }}</span></label><span class="bulk-default">默认：{{ field.defaultLabel }}</span></div>
                <label class="sr-only" :for="'bulk-value-' + field.key">{{ field.label }}目标值</label>
                <select v-if="field.options" :id="'bulk-value-' + field.key" v-model="bulkForm[field.key]" :disabled="bulkSubmitting || !bulkFields[field.key] || !fieldAvailable(field)" :aria-describedby="'bulk-hint-' + field.key"><option v-if="field.key === 'plan_type' && !field.options.some(option => option.value === bulkForm.plan_type)" :value="bulkForm.plan_type">{{ bulkForm.plan_type }}（当前档位）</option><option v-for="option in field.options" :key="String(option.value)" :value="option.value">{{ option.label }}</option></select>
                <input v-else :id="'bulk-value-' + field.key" v-model="bulkForm[field.key]" :type="field.step ? 'number' : 'text'" :min="field.min" :max="field.key === 'load_factor' ? 10000 : undefined" :step="field.step" :disabled="bulkSubmitting || !bulkFields[field.key] || !fieldAvailable(field)" :placeholder="field.key === 'name' ? '输入统一名称' : field.key === 'group_ids' ? '例如 1, 2, 3；留空清空' : undefined" :aria-describedby="'bulk-hint-' + field.key"/>
                <p class="bulk-current">当前：{{ bulkCurrent[field.key] }}</p><p :id="'bulk-hint-' + field.key" class="bulk-field-hint">{{ field.hint }}<span v-if="!fieldAvailable(field)">{{ fieldUnavailableReason(field) }}</span></p>
              </div>
            </div>
          </section>
          <section v-if="bulkTab === 'models'" class="bulk-edit-section" aria-label="模型限制设置">
            <div class="bulk-section-heading"><h3>模型限制</h3><p>默认保留原设置。勾选后会替换模型白名单或映射；空列表表示清除限制。</p></div>
            <label class="check-label bulk-json-toggle"><input v-model="bulkFields.model_mapping" type="checkbox" :disabled="bulkSubmitting"/><span>更新模型白名单 / 映射</span></label>
            <p v-if="bulkFields.openai_passthrough && bulkForm.openai_passthrough" class="alert warning-alert">本次已开启自动透传，模型白名单和映射不生效。</p>
            <div class="model-restriction-panel" :class="{ disabled: !bulkFields.model_mapping }">
              <div class="segmented-control"><button type="button" :class="{ active: bulkForm.model_mode === 'whitelist' }" :disabled="bulkSubmitting || !bulkFields.model_mapping" @click="bulkForm.model_mode = 'whitelist'"><CheckSquare :size="16"/>白名单</button><button type="button" :class="{ active: bulkForm.model_mode === 'mapping' }" :disabled="bulkSubmitting || !bulkFields.model_mapping" @click="bulkForm.model_mode = 'mapping'"><ArrowRightLeft :size="16"/>映射</button></div>
              <div v-if="bulkForm.model_mode === 'whitelist'" class="model-mode-body"><label class="sr-only" for="bulk-allowed-models">允许的模型</label><textarea id="bulk-allowed-models" v-model="bulkForm.allowed_models" :disabled="bulkSubmitting || !bulkFields.model_mapping" rows="7" placeholder="每行一个完整模型名称"></textarea><span class="model-count">{{ parsedAllowedModels.length }} 个模型 · 白名单使用完整模型名称，通配符请使用映射模式</span></div>
              <div v-else class="model-mode-body">
                <div v-for="(mapping, index) in bulkForm.model_mappings" :key="index" class="model-map-row"><input v-model="mapping.from" :disabled="bulkSubmitting || !bulkFields.model_mapping" placeholder="请求模型，支持末尾 *" :aria-label="'请求模型 ' + (index + 1)"/><ArrowRight :size="16"/><input v-model="mapping.to" :disabled="bulkSubmitting || !bulkFields.model_mapping" placeholder="实际模型" :aria-label="'实际模型 ' + (index + 1)"/><button class="icon-button bordered" type="button" title="删除映射" :disabled="bulkSubmitting || !bulkFields.model_mapping" @click="removeModelMapping(index)"><Trash2 :size="16"/></button></div>
                <div class="model-action-row"><button class="button secondary" type="button" :disabled="bulkSubmitting || !bulkFields.model_mapping" @click="addModelMapping()"><Plus :size="16"/>添加映射</button></div>
                <div class="preset-row"><button v-for="preset in modelPresetMappings" :key="preset.label" class="chip-button" type="button" :disabled="bulkSubmitting || !bulkFields.model_mapping" @click="addModelPreset(preset)">+ {{ preset.label }}</button></div>
              </div>
            </div>
          </section>
          <section v-if="bulkTab === 'advanced'" class="bulk-edit-section" aria-label="高级批量设置">
            <div class="bulk-section-heading"><h3>高级设置</h3><p>JSON 按顶层键合并，嵌套对象会整体替换；空对象保留原值。已勾选的可视化选项优先于同名 JSON 字段。</p></div>
            <label class="check-label" for="bulk-enable-credentials"><input id="bulk-enable-credentials" v-model="bulkFields.credentials" type="checkbox" :disabled="bulkSubmitting"/><span>更新 Credentials JSON</span></label><label class="sr-only" for="bulk-credentials-json">Credentials JSON</label><textarea id="bulk-credentials-json" v-model="bulkForm.credentials" :disabled="bulkSubmitting || !bulkFields.credentials" rows="5" placeholder='{}'></textarea>
            <label class="check-label" for="bulk-enable-extra"><input id="bulk-enable-extra" v-model="bulkFields.extra" type="checkbox" :disabled="bulkSubmitting"/><span>更新 Extra JSON</span></label><label class="sr-only" for="bulk-extra-json">Extra JSON</label><textarea id="bulk-extra-json" v-model="bulkForm.extra" :disabled="bulkSubmitting || !bulkFields.extra" rows="5" placeholder='{}'></textarea>
            <label class="check-label"><input v-model="bulkForm.confirm_mixed_channel_risk" type="checkbox" :disabled="bulkSubmitting"/><span>确认混合渠道风险</span></label><p class="bulk-field-hint">仅在跨渠道分组更新需要确认时勾选；此项不会单独触发更新。</p>
          </section>
        </div>
        <div class="bulk-editor-footer"><p v-if="bulkError" class="alert error-alert" role="alert">{{ bulkError }}</p><div><span class="bulk-footer-note">将应用 {{ enabledBulkFields }} 个字段至 {{ selectedCount }} 个账号</span><button class="button secondary" type="button" :disabled="bulkSubmitting" @click="closeBulkEditor">取消</button><button class="button primary" type="submit" :disabled="bulkSubmitting || selectedCount === 0 || enabledBulkFields === 0"><LoaderCircle v-if="bulkSubmitting" class="spin" :size="17"/><Save v-else :size="17"/>{{ bulkSubmitting ? '正在更新' : '确认更新' }}</button></div></div>
      </form>
    </div>
  </AppShell>
</template>
<script setup lang="ts">
import { computed, nextTick, onMounted, reactive, ref } from 'vue'
import { useRouter } from 'vue-router'
import { ArrowRight, ArrowRightLeft, CheckSquare, ChevronLeft, ChevronRight, CircleAlert, FileDown, FilterX, ListChecks, LoaderCircle, Pencil, Play, Plus, RefreshCw, Save, Search, Shuffle, Trash2, TriangleAlert, X } from 'lucide-vue-next'
import type { Account, AccountFilters, BulkAccountUpdatePayload, PaginatedResponse } from '@shared/types'
import { DEFAULT_TRIAL_CONCURRENCY, MAX_TRIAL_CONCURRENCY, type TrialPlan } from '@shared/free-trial'
import { api } from '@/api'
import AppShell from '@/components/AppShell.vue'
import StatusBadge from '@/components/StatusBadge.vue'
import FreeTrialScanPanel from '@/components/FreeTrialScanPanel.vue'
import { bulkFieldDefinitions, buildBulkFieldUpdates, createBulkFieldValues, initializeBulkFields, parseBulkJson, supportsBulkField, type BulkFieldDefinition, type BulkFieldKey } from '@/bulk-account-edit'

type ModelRestrictionMode = 'whitelist' | 'mapping'
interface ModelMapping { from: string; to: string }
const router = useRouter(); const platforms = ['anthropic','openai','gemini','antigravity','grok','kimi','zhipu','deepseek','ollama']
const codexPlans = [{ value: 'free', label: 'Free' }, { value: 'plus', label: 'Plus' }, { value: 'pro', label: 'Pro' }, { value: 'team', label: 'Team' }, { value: 'enterprise', label: 'Enterprise' }, { value: 'edu', label: 'Edu' }, { value: 'business', label: 'Business' }]
const modelPresetMappings = [
  { label: 'GPT-6.1 Terra', from: 'gpt-6.1-terra', to: 'gpt-6.1-terra' },
  { label: 'GPT-5.6 Luna', from: 'gpt-5.6-luna', to: 'gpt-5.6-luna' }, { label: 'GPT-5.6 Sol', from: 'gpt-5.6-sol', to: 'gpt-5.6-sol' }, { label: 'GPT-5.6 Terra', from: 'gpt-5.6-terra', to: 'gpt-5.6-terra' },
  { label: 'GPT-5.4', from: 'gpt-5.4', to: 'gpt-5.4' }, { label: 'Codex Spark', from: 'gpt-5.3-codex-spark', to: 'gpt-5.3-codex-spark' }, { label: 'Claude Sonnet 4.6', from: 'claude-sonnet-4-6', to: 'claude-sonnet-4-6' },
  { label: 'Claude Opus 4.6', from: 'claude-opus-4-6', to: 'claude-opus-4-6' }, { label: 'Gemini 2.5 Pro', from: 'gemini-2.5-pro', to: 'gemini-2.5-pro' }, { label: 'Gemini 3.1 Pro', from: 'gemini-3.1-pro', to: 'gemini-3.1-pro' },
  { label: 'Grok 4.6', from: 'grok-4.6', to: 'grok-4.6' }, { label: 'Grok Latest', from: 'grok-latest', to: 'grok-4.5' }, { label: 'Claude* -> Sonnet', from: 'claude-*', to: 'claude-sonnet-4-6' }
]
const filters = reactive<AccountFilters>({ search: '', platform: '', type: '', status: '', proxy: '', codex_plan: '' })
const result = reactive<PaginatedResponse<Account>>({ items: [], total: 0, page: 1, page_size: 20, pages: 0 })
const selected = reactive(new Map<number, Account>()); const selectAllFiltered = ref(false); const concurrency = ref(5); const loading = ref(false); const creating = ref(false); const proxyBinding = ref(false); const bulkSubmitting = ref(false); const exportingTokens = ref(false); const confirmOpen = ref(false); const bulkOpen = ref(false); const error = ref(''); const notice = ref('')
const selectedCount = computed(() => selectAllFiltered.value ? result.total : selected.size)
const trialScanPanel = ref<InstanceType<typeof FreeTrialScanPanel> | null>(null)
const trialScanBusy = ref(true)
const trialConcurrency = ref(DEFAULT_TRIAL_CONCURRENCY)
const trialMaxConcurrency = ref(MAX_TRIAL_CONCURRENCY)
function normalizeTrialConcurrency() {
  const value = Number(trialConcurrency.value)
  trialConcurrency.value = Math.min(trialMaxConcurrency.value, Math.max(1, Number.isFinite(value) ? Math.trunc(value) : DEFAULT_TRIAL_CONCURRENCY))
}
async function loadTrialSettings() {
  try {
    const settings = await api.trialScanSettings()
    trialMaxConcurrency.value = Math.max(1, Math.min(MAX_TRIAL_CONCURRENCY, settings.max_concurrency))
    trialConcurrency.value = settings.default_concurrency
    normalizeTrialConcurrency()
  } catch { /* The server also validates the limit when a scan starts. */ }
}
function startTrialScan(plan: TrialPlan) {
  if (selectedCount.value === 0 || trialScanBusy.value) return
  normalizeTrialConcurrency()
  void trialScanPanel.value?.start(selectAllFiltered.value
    ? { plan, select_all: true, filters: cleanFilters(), concurrency: trialConcurrency.value }
    : { plan, select_all: false, account_ids: Array.from(selected.keys()), concurrency: trialConcurrency.value })
}
const pageSelected = computed(() => result.items.length > 0 && result.items.every(account => selected.has(account.id)))
const bulkFields = reactive<Record<BulkFieldKey | 'model_mapping' | 'credentials' | 'extra', boolean>>(Object.fromEntries([...bulkFieldDefinitions.map(field => field.key), 'model_mapping', 'credentials', 'extra'].map(key => [key, false])) as Record<BulkFieldKey | 'model_mapping' | 'credentials' | 'extra', boolean>)
const bulkForm = reactive({ ...createBulkFieldValues(), model_mode: 'whitelist' as ModelRestrictionMode, allowed_models: '', model_mappings: [{ from: '', to: '' }] as ModelMapping[], credentials: '{}', extra: '{}', confirm_mixed_channel_risk: false })
const enabledBulkFields = computed(() => Object.values(bulkFields).filter(Boolean).length)
function cleanFilters(): AccountFilters { return Object.fromEntries(Object.entries(filters).filter(([, value]) => value)) as AccountFilters }
function planValue(account: Account) { const keys = ['plan_type','chatgpt_plan_type','subscription_tier','subscription_type']; for (const source of [account.credentials, account.extra]) if (source) for (const key of keys) { const value = source[key]; if (typeof value === 'string' && value.trim()) return value.trim().toLowerCase() } return '' }
function planLabel(account: Account) { const plan = planValue(account); return plan ? plan.toUpperCase() : '-' }
async function load() { loading.value = true; error.value = ''; try { Object.assign(result, await api.accounts({ page: result.page, page_size: result.page_size, ...cleanFilters() })) } catch (cause) { error.value = cause instanceof Error ? cause.message : '加载账号失败' } finally { loading.value = false } }
function applyFilters() { result.page = 1; clearSelection(); void load() }
function clearFilters() { Object.assign(filters, { search: '', platform: '', type: '', status: '', proxy: '', codex_plan: '' }); applyFilters() }
const pageInput = ref('')
function goPage(page: number) {
  if (loading.value || !Number.isInteger(page) || page < 1 || page > Math.max(result.pages, 1)) return
  result.page = page; pageInput.value = ''; void load()
}
function jumpToPage() { goPage(Number(pageInput.value)) }
function changePageSize() { result.page = 1; clearSelection(); void load() }
function toggleAccount(account: Account) { if (selected.has(account.id)) selected.delete(account.id); else selected.set(account.id, account) }
function togglePage(event: Event) { const checked = (event.target as HTMLInputElement).checked; for (const account of result.items) checked ? selected.set(account.id, account) : selected.delete(account.id) }
function selectCurrentPage() { selectAllFiltered.value = false; for (const account of result.items) selected.set(account.id, account) }
function selectAllFilteredResults() { selected.clear(); selectAllFiltered.value = true }
function clearSelection() { selected.clear(); selectAllFiltered.value = false }
function normalizeConcurrency() { concurrency.value = Math.min(10, Math.max(1, Number(concurrency.value) || 1)) }
async function bindRandomProxies() { proxyBinding.value = true; error.value = ''; notice.value = ''; try { const update = await api.randomProxyBind({ select_all: selectAllFiltered.value, filters: cleanFilters(), accounts: selectAllFiltered.value ? undefined : Array.from(selected.values()) }); notice.value = update.target_count === 0 ? '没有需要绑定代理的账号' : '已绑定 ' + update.bound_count + ' 个账号，跳过 ' + update.skipped_count + ' 个，失败 ' + update.failed_count + ' 个'; if (update.failed_count > 0) error.value = '部分账号绑定失败：' + update.failures.map(item => '#' + item.account_id + ' ' + item.message).join('；'); clearSelection(); await load() } catch (cause) { error.value = cause instanceof Error ? cause.message : '随机绑定代理失败' } finally { proxyBinding.value = false } }

const parsedAllowedModels = computed(() => parseModelList(bulkForm.allowed_models))
function parseModelList(value: string): string[] { return Array.from(new Set(value.split(/[\n,]+/).map(item => item.trim()).filter(Boolean))) }
function isValidWildcardPattern(pattern: string): boolean { const star = pattern.indexOf('*'); return star === -1 || (star === pattern.length - 1 && pattern.lastIndexOf('*') === star) }
function addModelMapping(from = '', to = '') { const empty = bulkForm.model_mappings.find(row => !row.from && !row.to); if (empty && (from || to)) { empty.from = from; empty.to = to; return } bulkForm.model_mappings.push({ from, to }) }
function removeModelMapping(index: number) { bulkForm.model_mappings.splice(index, 1); if (bulkForm.model_mappings.length === 0) bulkForm.model_mappings.push({ from: '', to: '' }) }
function addModelPreset(preset: { from: string; to: string }) { if (bulkForm.model_mappings.some(row => row.from.trim() === preset.from)) return; addModelMapping(preset.from, preset.to) }
function buildModelMapping(): Record<string, string> {
  const mapping: Record<string, string> = {}
  if (bulkForm.model_mode === 'whitelist') {
    for (const model of parsedAllowedModels.value) {
      if (model.includes('*')) throw new Error('白名单请填写完整模型名；通配符请使用映射模式')
      mapping[model] = model
    }
    return mapping
  }
  for (const row of bulkForm.model_mappings) {
    const from = row.from.trim(); const to = row.to.trim()
    if (!from && !to) continue
    if (!from || !to) throw new Error('模型映射需要同时填写请求模型和实际模型')
    if (!isValidWildcardPattern(from)) throw new Error('请求模型通配符只能放在末尾')
    if (to.includes('*')) throw new Error('实际模型不能包含通配符')
    mapping[from] = to
  }
  return mapping
}
const bulkTabs = [{ key: 'codex', label: 'Codex / OpenAI' }, { key: 'basic', label: '基础与调度' }, { key: 'models', label: '模型限制' }, { key: 'advanced', label: '高级设置' }] as const
const bulkTab = ref<(typeof bulkTabs)[number]['key']>('codex')
const bulkError = ref('')
const bulkCurrent = reactive<Partial<Record<BulkFieldKey, string>>>({})
const bulkDialog = ref<HTMLFormElement | null>(null)
let bulkReturnFocus: HTMLElement | null = null
function bulkAccounts() { return selectAllFiltered.value ? null : Array.from(selected.values()) }
function fieldAvailable(field: BulkFieldDefinition) {
  return supportsBulkField(field, bulkAccounts(), cleanFilters()) && (field.key !== 'codex_cli_only_allow_app_server' || (bulkFields.codex_cli_only && bulkForm.codex_cli_only))
}
function fieldUnavailableReason(field: BulkFieldDefinition) {
  if (field.key === 'codex_cli_only_allow_app_server') return ' 请先在本次编辑中勾选并开启官方客户端限制。'
  if (selectAllFiltered.value && field.key === 'plan_type') return ' 全选时无法确认影子账号，请使用逐页选择。'
  return ' 当前选择不满足此项的平台 / 类型要求。'
}
function resetBulkEditor() {
  const initial = initializeBulkFields(bulkAccounts())
  Object.assign(bulkForm, initial.values, { model_mode: 'whitelist', allowed_models: '', model_mappings: [{ from: '', to: '' }], credentials: '{}', extra: '{}', confirm_mixed_channel_risk: false })
  Object.assign(bulkCurrent, initial.current)
  for (const key of Object.keys(bulkFields) as Array<keyof typeof bulkFields>) bulkFields[key] = false
  const accounts = bulkAccounts()
  const mappings = accounts?.map(account => account.credentials?.model_mapping ?? {})
  if (mappings?.length && mappings.every(mapping => JSON.stringify(mapping) === JSON.stringify(mappings[0]))) {
    const mapping = mappings[0]
    if (mapping && typeof mapping === 'object' && !Array.isArray(mapping) && Object.values(mapping).every(value => typeof value === 'string')) {
      const entries = Object.entries(mapping) as Array<[string, string]>
      if (entries.every(([from, to]) => from === to && !from.includes('*'))) bulkForm.allowed_models = entries.map(([model]) => model).join('\n')
      else { bulkForm.model_mode = 'mapping'; bulkForm.model_mappings = entries.map(([from, to]) => ({ from, to })) }
    }
  }
  bulkError.value = ''
}
async function openBulkEditor() {
  if (!selectedCount.value) return
  bulkReturnFocus = document.activeElement as HTMLElement | null
  resetBulkEditor()
  bulkTab.value = 'codex'
  bulkOpen.value = true
  await nextTick()
  bulkDialog.value?.querySelector<HTMLButtonElement>('button')?.focus()
}
function closeBulkEditor() {
  if (bulkSubmitting.value) return
  bulkOpen.value = false
  bulkReturnFocus?.focus()
}
function handleBulkKeydown(event: KeyboardEvent) {
  if (event.key === 'Escape') { event.preventDefault(); closeBulkEditor(); return }
  if (event.key !== 'Tab') return
  const elements = Array.from(bulkDialog.value?.querySelectorAll<HTMLElement>('button:not(:disabled), input:not(:disabled), select:not(:disabled), textarea:not(:disabled), [tabindex="0"]') ?? []).filter(element => element.getClientRects().length)
  const first = elements[0], last = elements[elements.length - 1]
  if (event.shiftKey && document.activeElement === first) { event.preventDefault(); last?.focus() }
  else if (!event.shiftKey && document.activeElement === last) { event.preventDefault(); first?.focus() }
}
function bulkUpdates(): BulkAccountUpdatePayload {
  const extra = bulkFields.extra ? parseBulkJson(bulkForm.extra, 'Extra JSON') : {}
  const credentials = bulkFields.credentials ? parseBulkJson(bulkForm.credentials, 'Credentials JSON') : {}
  if (bulkFields.model_mapping) {
    if (bulkFields.openai_passthrough && bulkForm.openai_passthrough) throw new Error('已开启自动透传，请取消勾选模型限制或关闭自动透传')
    credentials.model_mapping = buildModelMapping()
  }
  const updates = buildBulkFieldUpdates(bulkForm, bulkFields, bulkAccounts(), cleanFilters(), extra, credentials)
  if (!Object.keys(updates).length) throw new Error('请填写需要应用的更新内容；空 JSON 对象会保留原设置')
  if (bulkForm.confirm_mixed_channel_risk) updates.confirm_mixed_channel_risk = true
  return updates
}
async function submitBulkUpdate() {
  if (bulkSubmitting.value || !selectedCount.value || !enabledBulkFields.value) return
  bulkError.value = ''; error.value = ''; notice.value = ''
  try {
    const updates = bulkUpdates()
    bulkSubmitting.value = true
    const update = await api.bulkUpdateAccounts({ select_all: selectAllFiltered.value, filters: cleanFilters(), account_ids: selectAllFiltered.value ? undefined : Array.from(selected.keys()), updates })
    notice.value = '批量更新完成：成功 ' + update.success + ' 个，失败 ' + update.failed + ' 个'
    const failedMessage = update.failed > 0 ? update.results.filter(item => !item.success).slice(0, 10).map(item => '#' + item.account_id + ' ' + (item.error || '更新失败')).join('；') : ''
    bulkSubmitting.value = false
    closeBulkEditor(); clearSelection(); await load()
    if (failedMessage) error.value = failedMessage
  } catch (cause) { bulkError.value = cause instanceof Error ? cause.message : '批量更新失败' }
  finally { bulkSubmitting.value = false }
}
const tokenExportOpen = ref(false)
const tokenText = ref('')
const tokenCount = ref(0)
const tokenMissing = ref(0)
const copyError = ref('')
const copyingTokens = ref(false)
let exportRequest = 0
function closeTokenExport() {
  exportRequest++; tokenExportOpen.value = false; tokenText.value = ''; tokenCount.value = 0
  tokenMissing.value = 0; copyError.value = ''; exportingTokens.value = false
}
async function openTokenExport() {
  if (selectedCount.value === 0 || exportingTokens.value) return
  closeTokenExport()
  const request = ++exportRequest
  tokenExportOpen.value = true; exportingTokens.value = true; error.value = ''; notice.value = ''
  try {
    const data = await api.exportAccessTokens({ select_all: selectAllFiltered.value, filters: cleanFilters(), accounts: selectAllFiltered.value ? undefined : Array.from(selected.values()) })
    if (request !== exportRequest) return
    if (!data.tokens.length) { closeTokenExport(); error.value = '所选账号都没有可导出的 access_token（仅 OpenAI OAuth 账号持有）'; return }
    tokenText.value = data.tokens.join('\n') + '\n'; tokenCount.value = data.tokens.length; tokenMissing.value = data.missing.length
  } catch (cause) {
    if (request !== exportRequest) return
    closeTokenExport(); error.value = cause instanceof Error ? cause.message : '导出 access_token 失败'
  } finally { if (request === exportRequest) exportingTokens.value = false }
}
function exportNotice(action: string) {
  return action + ' ' + tokenCount.value + ' 个 access_token' + (tokenMissing.value ? '，' + tokenMissing.value + ' 个账号无 Token 已跳过' : '')
}
function downloadTokens() {
  const url = URL.createObjectURL(new Blob([tokenText.value], { type: 'text/plain;charset=utf-8' }))
  const anchor = document.createElement('a'); anchor.href = url
  anchor.download = 'access-tokens-' + new Date().toISOString().slice(0, 10) + '.txt'
  anchor.click(); setTimeout(() => URL.revokeObjectURL(url), 1000)
  notice.value = exportNotice('已导出'); closeTokenExport()
}
async function copyTokens() {
  copyingTokens.value = true; copyError.value = ''
  const request = exportRequest
  try {
    // Prepare data before this click so browsers retain the required user activation.
    if (!navigator.clipboard?.writeText) throw new Error('Clipboard unavailable')
    await navigator.clipboard.writeText(tokenText.value)
    if (request !== exportRequest) return
    notice.value = exportNotice('已复制'); closeTokenExport()
  } catch {
    if (request === exportRequest) copyError.value = '浏览器未允许写入剪贴板，请手动复制下方内容，或选择下载文件。'
  } finally { copyingTokens.value = false }
}

async function startJob() { normalizeConcurrency(); creating.value = true; error.value = ''; try { const job = await api.createJob({ select_all: selectAllFiltered.value, filters: cleanFilters(), accounts: selectAllFiltered.value ? undefined : Array.from(selected.values()), concurrency: concurrency.value }); await router.push('/jobs/' + job.id) } catch (cause) { error.value = cause instanceof Error ? cause.message : '创建任务失败'; confirmOpen.value = false } finally { creating.value = false } }
onMounted(() => { void load(); void loadTrialSettings() })
</script>

<style scoped>
.trial-selection-summary { flex-direction: column; align-items: flex-start; justify-content: center; gap: 3px; }
.trial-selection-tip { font-size: 11px; }
.bulk-editor { width: min(960px, 100%); max-height: min(900px, calc(100dvh - 40px)); display: flex; flex-direction: column; }
.bulk-editor .sr-only { position: absolute; width: 1px; height: 1px; padding: 0; margin: -1px; overflow: hidden; clip: rect(0, 0, 0, 0); white-space: nowrap; border: 0; }
.bulk-editor .modal-header { flex-shrink: 0; padding: 18px 22px; gap: 16px; }
.bulk-editor .modal-header p { color: var(--muted); font-size: 12px; margin: 7px 0 0; line-height: 1.5; }
.bulk-editor-summary { display: flex; align-items: center; gap: 22px; padding: 12px 22px; background: var(--surface-subtle); color: var(--muted); font-size: 12px; flex-shrink: 0; }
.bulk-editor-summary strong { color: var(--text); font-size: 19px; margin-right: 4px; }
.bulk-editor-summary button { margin-left: auto; border: 0; background: none; color: var(--accent); cursor: pointer; font: inherit; }
.bulk-editor-tabs { display: flex; padding: 0 22px; border-bottom: 1px solid var(--border); gap: 22px; flex-shrink: 0; }
.bulk-editor-tabs button { min-height: 46px; padding: 0 2px; color: var(--muted); border: 0; border-bottom: 2px solid transparent; background: none; cursor: pointer; white-space: nowrap; font-size: 13px; }
.bulk-editor-tabs button.active { color: var(--accent); border-bottom-color: var(--accent); font-weight: 600; }
.bulk-editor .bulk-edit-body { display: block; min-height: 0; overflow-y: auto; padding: 20px 22px; overscroll-behavior: contain; }
.bulk-edit-section { display: grid; gap: 15px; }
.bulk-section-heading h3 { margin: 0 0 6px; font-size: 14px; }
.bulk-section-heading p { color: var(--muted); line-height: 1.6; font-size: 12px; margin: 0; }
.bulk-field-grid { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 12px; }
.bulk-field-card { padding: 15px; border: 1px solid var(--border); border-radius: 12px; min-width: 0; background: var(--surface); transition: border-color .15s; }
.bulk-field-card.enabled { border-color: var(--accent); background: var(--accent-soft); }
.bulk-field-card.featured { grid-column: 1 / -1; }
.bulk-field-header { display: flex; flex-wrap: wrap; align-items: center; justify-content: space-between; gap: 8px; margin-bottom: 12px; }
.bulk-field-header .check-label { gap: 8px; justify-content: flex-start; font-weight: 600; }
.bulk-default { font-size: 11px; color: var(--muted); }
.bulk-editor input[type="checkbox"] { width: 16px; height: 16px; flex: 0 0 16px; margin: 0; }
.bulk-field-card > input, .bulk-field-card > select { width: 100%; min-width: 0; }
.bulk-editor input:disabled, .bulk-editor select:disabled, .bulk-editor textarea:disabled { color: var(--muted); background: var(--surface-subtle); cursor: not-allowed; opacity: 1; }
.bulk-current { font-size: 11px; color: var(--text-secondary); margin: 10px 0 0; overflow-wrap: anywhere; }
.bulk-field-hint { font-size: 11px; color: var(--muted); line-height: 1.65; margin: 5px 0 0; }
.bulk-field-hint span { display: block; color: var(--warning); }
.bulk-editor-footer { border-top: 1px solid var(--border); padding: 14px 22px; flex-shrink: 0; }
.bulk-editor-footer > div { display: flex; align-items: center; justify-content: flex-end; gap: 10px; }
.bulk-editor-footer > .alert { margin: 0 0 12px; max-height: 90px; overflow-y: auto; }
.bulk-footer-note { color: var(--muted); font-size: 12px; margin-right: auto; }
.bulk-editor .model-map-row input { width: 100%; min-width: 0; }
@media (max-width: 640px) {
  .bulk-editor-backdrop { padding: 8px; }
  .bulk-editor { max-height: calc(100dvh - 16px); }
  .bulk-editor .modal-header, .bulk-editor .bulk-edit-body, .bulk-editor-footer { padding: 14px; }
  .bulk-editor-summary { padding: 10px 14px; gap: 10px; flex-wrap: wrap; }
  .bulk-editor-tabs { padding: 0 14px; gap: 16px; overflow-x: auto; }
  .bulk-editor-tabs button { font-size: 12px; }
  .bulk-field-grid { grid-template-columns: minmax(0, 1fr); }
  .bulk-field-card { padding: 13px; }
  .bulk-footer-note { display: none; }
  .bulk-editor-footer .button { flex: 1; justify-content: center; }
  .bulk-editor .segmented-control { grid-template-columns: repeat(2, minmax(0, 1fr)); }
}
</style>
