<template>
  <AppShell>
    <div class="page">
      <div class="page-heading">
        <div>
          <h1>运营模型价格</h1>
          <p>站点基价 × 分组/时段/高峰倍率 × 充值折算，实时换算全部模型的人民币价格，并与默认参考价对比价格占比；同模型不同分组分行，同分组多渠道/档位用场景切换</p>
        </div>
        <div class="heading-actions">
          <button class="button secondary" type="button" :disabled="loading" @click="load"><RefreshCw :class="{ spin: loading }" :size="17"/>刷新</button>
        </div>
      </div>

      <div v-if="error" class="alert error-alert"><CircleAlert :size="17"/>{{ error }}</div>
      <div v-if="storageError" class="alert warning-alert"><CircleAlert :size="17"/>本地保存失败：{{ storageError }}。页面内计算不受影响，但刷新页面后可能丢失充值参数。</div>

      <section class="agent-auth-panel pricing-panel">
        <div class="section-subheading"><h2>充值折算参数</h2><span>{{ rateSummary }}</span></div>
        <div class="conversion-grid">
          <label class="field compact-field"><span>充值人民币（元）</span><input v-model="recharge" type="number" min="0.000001" step="any" inputmode="decimal" placeholder="0.2" /></label>
          <label class="field compact-field"><span>到账美元额度（$）</span><input v-model="credit" type="number" min="0.000001" step="any" inputmode="decimal" placeholder="1" /></label>
          <label class="field compact-field"><span>美元兑人民币汇率（示例值可修改，非实时）</span><input v-model="rate" type="number" min="0.000001" step="any" inputmode="decimal" placeholder="7.2" /></label>
        </div>
        <div v-if="!conversionValid" class="alert warning-alert conversion-alert"><CircleAlert :size="17"/>充值折算参数无效：三个数值都必须是大于 0 的数字，修正后所有价格自动重算。</div>
        <p class="hint">实际人民币 = 站点基价 USD × 生效倍率 × 充值人民币 ÷ 到账美元额度；价格占比 = 实际人民币 ÷（默认参考 USD × 汇率）× 100%。默认汇率 7.2 只是可修改的示例值，不代表实时汇率。参数仅保存在当前管理员的浏览器 localStorage。</p>
      </section>

      <section class="agent-auth-panel pricing-panel">
        <div class="section-subheading"><h2>对外公开价目表</h2><a href="/pricing" target="_blank" rel="noopener noreferrer">打开公开页 ↗</a></div>
        <p class="hint">先在模型名前勾选允许公开的模型，并选择各行报价场景；只发布当前筛选中已勾选的报价（会替换上一版）。按当前充值参数发布人民币售价。公开页无需登录，包含模型、套餐名称、生效倍率、售价和默认参考价；不会发送渠道名、基价、充值参数或采集日志。采集提示请先在后台核对。</p>
        <div class="heading-actions"><label class="check-label"><input type="checkbox" :checked="tableRows.length > 0 && publishSelection.length === tableRows.length" @change="toggleAllVisible"/>全选当前 {{ tableRows.length }} 条</label><button class="button" :disabled="publishing || !conversionValid || !publishSelection.length || !data?.rows.length || data?.incomplete" @click="publishPrices">{{ publishing ? '处理中…' : '发布 / 更新公开价格' }}</button><button class="button secondary" :disabled="publishing || !conversionValid" @click="updatePublishedPrices">更新已发布价格</button><button class="button secondary" :disabled="publishing" @click="openPublishedManager">编辑已发布模型</button><button class="button secondary" :disabled="publishing" @click="unpublishPrices">撤下公开价格</button></div>
        <p class="hint">已选择 {{ publishSelection.length }} 条；未选择时发布按钮会禁用。</p>
        <p v-if="publishMessage" role="status" class="hint">{{ publishMessage }}</p>
        <section v-if="publishedManagerOpen" class="published-manager">
          <div class="section-subheading"><h3>编辑已发布模型</h3><button class="button secondary" :disabled="publishing" @click="publishedManagerOpen = false">关闭</button></div>
          <p class="hint">移除仅影响对应套餐的公开展示。添加使用下方后台表格勾选的报价和当前换算参数，已有模型和价格保持不变。</p>
          <div class="heading-actions"><input v-model="publishedSearch" aria-label="搜索已发布模型" placeholder="搜索已发布模型 / 套餐"/><button class="button secondary" :disabled="publishing" @click="openPublishedManager">刷新列表</button><button class="button" :disabled="publishing || !removeSelection.length" @click="removePublishedModels">移除选中 {{ removeSelection.length }} 个模型</button><button class="button" :disabled="publishing || !conversionValid || !publishSelection.length || !publishedSnapshot" @click="addPublishedModels">添加下方勾选报价</button></div>
          <div v-if="unresolvedQuotes.length" class="published-list"><p>旧报价会在更新时自动恢复；若原条件已变化，可在这里选择同模型的当前报价。绑定会更新这一条价格并永久保存来源。</p><div v-for="quote in unresolvedQuotes" :key="quote.id"><strong>{{quote.model}} · {{quote.plan_name || quote.plan}}</strong><small>原条件：{{quote.condition}}</small><select v-model="sourceBindings[quote.id]" :aria-label="quote.model + ' 报价来源'"><option value="">选择当前分组 / 渠道 / 档位</option><option v-for="row in data?.rows.filter(row=>row.model===quote.model) ?? []" :key="row.id" :value="row.id">{{row.group_name}} · {{row.channel_name}} · {{row.tier}} · ×{{row.effective_multiplier}}</option></select><button class="button secondary" :disabled="publishing || !sourceBindings[quote.id]" @click="bindPublishedSource(quote.id)">绑定来源并更新此报价</button></div></div>
          <div class="published-list"><p v-if="!publishedEntries.length" class="hint">没有匹配的已发布模型。</p><label v-for="entry in publishedEntries" :key="entry.key" class="check-label"><input v-model="removeSelection" type="checkbox" :value="entry.key" :disabled="publishing"/>{{ entry.model }} · {{ entry.plan }}（{{ entry.ids.length }} 条报价）</label></div>
        </section>
      </section>
      <template v-if="data">
        <section class="panel-grid pricing-stats">
          <div class="stat-card"><span>模型 × 分组</span><strong>{{ stats.pairs }}</strong><em>唯一表格行（模型 + 分组），当前筛选下</em></div>
          <div class="stat-card"><span>覆盖模型</span><strong>{{ stats.models }}</strong><em>当前筛选下去重模型数</em></div>
          <div class="stat-card"><span>默认价待补充</span><strong>{{ stats.missing }}</strong><em>缺失按待补充展示，不计为 0，默认价缺失不以渠道价补齐</em></div>
          <div class="stat-card"><span>低于默认参考</span><strong>{{ stats.below }}</strong><em>高于默认价 {{ stats.above }} 项（按当前报价场景）</em></div>
        </section>

        <form class="filter-bar pricing-filter" @submit.prevent>
          <label class="search-field"><Search :size="17"/><input v-model="modelQuery" placeholder="搜索模型 / 计费模型 / 平台" /></label>
          <select v-model="groupFilter" aria-label="分组"><option value="">全部分组</option><option v-for="g in groupOptions" :key="g.value" :value="g.value">{{ g.label }}</option></select>
          <select v-model="channelFilter" aria-label="渠道"><option value="">全部渠道</option><option v-for="c in channelOptions" :key="c" :value="c">{{ c }}</option></select>
          <label class="check-label pricing-check"><input v-model="missingOnly" type="checkbox" />仅看默认价待补充</label>
          <button class="icon-button bordered" type="button" title="清空筛选" @click="clearFilters"><FilterX :size="17"/></button>
        </form>

        <details v-if="data.warnings.length" class="notes-box warnings-box">
          <summary>后端采集提示（{{ data.warnings.length }} 条）</summary>
          <ul><li v-for="warning in data.warnings" :key="warning">{{ warning }}</li></ul>
        </details>

        <p class="hint">输入、补全与缓存价格单位：人民币 / 百万 tokens。图片按列内单位计价；每项价格下方为占默认参考价的百分比。</p>
        <div class="table-wrap pricing-wrap">
          <table class="data-table pricing-table">
            <thead><tr>
              <th>模型</th>
              <th>分组 / 渠道（倍率）</th>
              <th class="num" title="输入价，百万 tokens，实际人民币 = 站点基价 × 生效倍率 × 充值折算；括号为相对默认参考的折扣">输入价格</th>
              <th class="num" title="补全/输出价，百万 tokens">补全价格</th>
              <th class="num" title="缓存读取价，百万 tokens">缓存读取价格</th>
              <th class="num" title="缓存创建/写入价，百万 tokens">缓存创建价格</th>
              <th class="num" title="图片输入 / 图片输出（USD 每百万图片 tokens）与按次请求价（USD/次），未配置计为 —">图片价格</th>
              <th class="num" title="项目默认价格（USD），未应用渠道或分组价格覆盖，只读">默认参考价格</th>
            </tr></thead>
            <tbody>
              <tr v-if="loading && tableRows.length === 0"><td colspan="8" class="empty-cell"><LoaderCircle class="spin" :size="20"/>正在加载</td></tr>
              <tr v-else-if="data.rows.length === 0"><td colspan="8" class="empty-cell">后端未返回任何定价行</td></tr>
              <tr v-else-if="tableRows.length === 0"><td colspan="8" class="empty-cell">没有符合条件的模型 / 分组</td></tr>
              <tr v-for="entry in tableRows" :key="entry.key">
                <td>
                  <div class="model-cell">
                    <label class="check-label"><input v-model="publishSelection" type="checkbox" :value="entry.key" :aria-label="'公开 ' + entry.displayModel + ' / ' + entry.groupName"/><strong :title="entry.displayModel">{{ entry.displayModel }}</strong></label>
                    <span class="model-sub">
                      <span class="platform-label">{{ entry.platform }}</span>
                      <span v-if="entry.billingModel !== entry.displayModel" :title="'映射计费模型：' + entry.billingModel">→ {{ entry.billingModel }}</span>
                      <span>{{ modeLabel(entry.billingMode) }}</span>
                    </span>
                  </div>
                </td>
                <td>
                  <div class="group-cell">
                    <strong :title="entry.groupName">{{ entry.groupName }}</strong>
                    <select :value="entry.sceneIndex" @change="selectedScenes[entry.key] = Number(($event.target as HTMLSelectElement).value)" class="scene-select" :class="{ 'single-scene': entry.scenes.length === 1 }" :title="sceneSelectTitle(entry)" aria-label="报价场景">
                      <option v-for="(scene, i) in entry.scenes" :key="scene.row.id" :value="i">{{ sceneLabel(scene) }}</option>
                    </select>
                    <small>分组 ×{{ fmtMult(entry.selected.row.group_multiplier) }} · 时段 ×{{ fmtMult(entry.selected.row.time_multiplier) }} · 高峰 ×{{ fmtMult(entry.selected.row.peak_multiplier) }}</small>
                    <small>{{ entry.selected.row.source === 'channel.model_pricing' ? '渠道定价' : entry.selected.row.source === 'group.model_pricing' ? '分组定价优先' : '站点默认 / ' + entry.selected.row.source }}</small>
                  </div>
                </td>
                <td class="num"><PriceQuote :line="entry.selected.input" missing-text="待补充" /></td>
                <td class="num"><PriceQuote :line="entry.selected.output" missing-text="待补充" /></td>
                <td class="num"><PriceQuote :line="entry.selected.cacheRead" missing-text="待补充" /></td>
                <td class="num"><PriceQuote :line="entry.selected.cacheWrite" missing-text="待补充" /></td>
                <td class="num">
                  <div class="price-cell">
                    <ImageLine v-for="part in entry.selected.imageParts" :key="part.label" :part="part" />
                    <span v-if="entry.selected.imageParts.length === 0" class="rate">—</span>
                  </div>
                </td>
                <td class="num">
                  <div class="official-cell">
                    <div v-for="item in entry.selected.row.items" :key="item.key" class="reference-item">
                      <span>{{ item.label }}：{{ item.official_usd === null ? '待补充' : '$' + fmtNum(item.official_usd) }}</span>
                      <small>{{ item.unit }}</small>
                    </div>
                    <small>项目默认价 · 未应用渠道 / 分组修改</small>
                  </div>
                </td>
              </tr>
            </tbody>
          </table>
        </div>

        <details v-if="uniqueNotes.length" class="notes-box">
          <summary>定价口径与来源备注（{{ uniqueNotes.length }} 条，适用于上方各行）</summary>
          <ul><li v-for="note in uniqueNotes" :key="note">{{ note }}</li></ul>
        </details>

        <p class="hint">数据采集时间 {{ formatTime(data.fetched_at) }} · 参考来源：{{ data.official_source }}。参考价只读，未使用渠道/分组修改或之前手动填写的值。</p>
      </template>

      <div v-if="loading && !data" class="loading-block"><LoaderCircle class="spin" :size="20"/><span>正在读取运营定价…</span></div>
    </div>
  </AppShell>
</template>

<script setup lang="ts">
import { isImageGenerationModel } from '@shared/image-model'
import { computed, defineComponent, h, onMounted, ref, watch } from 'vue'
import { CircleAlert, FilterX, LoaderCircle, RefreshCw, Search } from 'lucide-vue-next'
import AppShell from '@/components/AppShell.vue'
import { api } from '@/api'
import { useAuthStore } from '@/stores/auth'
import { convertPrice, validConversion } from '@shared/operating-pricing'
import type { OperatingPriceItem, OperatingPriceRow, OperatingPricingResponse, RechargeConversion } from '@shared/operating-pricing'

const auth = useAuthStore()
const data = ref<OperatingPricingResponse | null>(null)
const loading = ref(false)
const error = ref('')
const storageError = ref('')
const publishing = ref(false)
const publishSelection = ref<string[]>([])
const publishMessage = ref('')
function toggleAllVisible(event: Event) { publishSelection.value = (event.target as HTMLInputElement).checked ? tableRows.value.map(row => row.key) : [] }
async function publishPrices() {
  if (!conversionValid.value) return
  publishing.value = true; publishMessage.value = ''
  try { const result = await api.publishPricing({ ...conversion.value, row_ids: tableRows.value.filter(row => publishSelection.value.includes(row.key)).map(row => row.selected.row.id) }); publishMessage.value = result.ok ? '已发布脱敏价目表，分享本网站 /pricing 即可。' : (result.message ?? '发布失败') }
  catch (cause) { publishMessage.value = cause instanceof Error ? cause.message : '发布失败' }
  finally { publishing.value = false }
}
const publishedManagerOpen = ref(false)
const publishedSnapshot = ref<import('../../shared/public-pricing.js').PublicPricingSnapshot & {revision:string;unresolved_ids?:string[]} | null>(null)
const publishedSearch = ref('')
const removeSelection = ref<string[]>([])
const allPublishedEntries = computed(() => {
  const entries = new Map<string,{key:string;model:string;plan:string;ids:string[]}>()
  for(const row of publishedSnapshot.value?.rows ?? []) {
    const key=JSON.stringify([row.plan,row.model.toLowerCase()]); const entry=entries.get(key)
    if(entry) entry.ids.push(row.id)
    else entries.set(key,{key,model:row.model,plan:row.plan_name || row.plan,ids:[row.id]})
  }
  return [...entries.values()]
})
const publishedEntries = computed(() => allPublishedEntries.value.filter(entry=>(entry.model+' '+entry.plan).toLowerCase().includes(publishedSearch.value.trim().toLowerCase())))
const sourceBindings=ref<Record<string,string>>({})
const unresolvedQuotes=computed(()=>publishedSnapshot.value?.rows.filter(row=>publishedSnapshot.value?.unresolved_ids?.includes(row.id)) ?? [])
async function bindPublishedSource(id:string) {
  if(!publishedSnapshot.value || !sourceBindings.value[id]) return
  publishing.value=true
  try {await api.bindPublishedPricing({revision:publishedSnapshot.value.revision,quote_id:id,source_id:sourceBindings.value[id]!});publishedSnapshot.value=await api.publishedPricing();publishMessage.value='来源已保存，此报价已按所选来源更新，后续可正常更新。'}
  catch(cause){publishMessage.value=cause instanceof Error ? cause.message : '绑定失败'}
  finally{publishing.value=false}
}
async function openPublishedManager() {
  publishing.value=true;publishMessage.value='';publishedManagerOpen.value=true;removeSelection.value=[];publishedSnapshot.value=null
  try {publishedSnapshot.value=await api.publishedPricing()}
  catch(cause) {publishMessage.value=cause instanceof Error ? cause.message : '读取公开列表失败'}
  finally {publishing.value=false}
}
async function removePublishedModels() {
  if(!publishedSnapshot.value || !removeSelection.value.length) return
  const row_ids=allPublishedEntries.value.filter(entry=>removeSelection.value.includes(entry.key)).flatMap(entry=>entry.ids)
  publishing.value=true;publishMessage.value=''
  try {
    const result=await api.removePublishedPricing({revision:publishedSnapshot.value.revision,row_ids})
    removeSelection.value=[];publishMessage.value='已移除 '+result.count+' 条公开报价，其余价格未改变。'
    publishedSnapshot.value=await api.publishedPricing()
  } catch(cause) {publishMessage.value=cause instanceof Error ? cause.message : '移除失败'}
  finally {publishing.value=false}
}
async function addPublishedModels() {
  if(!publishedSnapshot.value || !conversionValid.value) return
  const row_ids=tableRows.value.filter(entry=>publishSelection.value.includes(entry.key)).map(entry=>entry.selected.row.id)
  if(!row_ids.length) {publishMessage.value='请在下方后台表格勾选要添加的模型。';return}
  publishing.value=true;publishMessage.value=''
  try {
    const result=await api.addPublishedPricing({...conversion.value,revision:publishedSnapshot.value.revision,row_ids})
    publishedSnapshot.value=await api.publishedPricing();removeSelection.value=[]
    publishMessage.value='已添加 '+result.count+' 条报价；已发布模型自动跳过，其余价格未改变。'
  } catch(cause) {publishMessage.value=cause instanceof Error ? cause.message : '添加失败'}
  finally {publishing.value=false}
}
async function updatePublishedPrices() {
  if (!conversionValid.value) return
  publishing.value = true; publishMessage.value = ''
  try { const result = await api.updatePublishedPricing(conversion.value); publishMessage.value = result.message ?? (result.ok ? '全部已发布价格已更新，无需撤下或重新勾选。' : '更新失败') }
  catch (cause) { publishMessage.value = cause instanceof Error ? cause.message : '更新失败' }
  finally { publishing.value = false }
}
async function unpublishPrices() {
  publishing.value = true; publishMessage.value = ''
  try { await api.unpublishPricing(); publishMessage.value = '公开价格已撤下。' }
  catch (cause) { publishMessage.value = cause instanceof Error ? cause.message : '撤下失败' }
  finally { publishing.value = false }
}

const DEFAULT_CONVERSION = { recharge_cny: '0.2', credit_usd: '1', usd_cny: '7.2' }
const recharge = ref(DEFAULT_CONVERSION.recharge_cny)
const credit = ref(DEFAULT_CONVERSION.credit_usd)
const rate = ref(DEFAULT_CONVERSION.usd_cny)

const selectedScenes = ref<Record<string, number>>({})
const modelQuery = ref('')
const groupFilter = ref('')
const channelFilter = ref('')
const missingOnly = ref(false)
const storageKey = () => 'sub2api:operating-pricing:' + (auth.user?.id ?? 'anonymous')

function loadPersisted() {
  try {
    const raw = window.localStorage.getItem(storageKey())
    if (!raw) return
    const parsed = JSON.parse(raw) as { conversion?: Partial<typeof DEFAULT_CONVERSION>; officials?: Record<string, unknown> }
    if (parsed.conversion) {
      for (const key of ['recharge_cny', 'credit_usd', 'usd_cny'] as const) {
        const value = parsed.conversion[key]
        if ((typeof value === 'string' || typeof value === 'number') && Number.isFinite(Number(value)) && Number(value) > 0) {
          if (key === 'recharge_cny') recharge.value = String(value)
          else if (key === 'credit_usd') credit.value = String(value)
          else rate.value = String(value)
        }
      }
    }
  } catch {
    storageError.value = '读取本地保存的参数失败，已使用默认值'
  }
}
loadPersisted()

function persist() {
  try {
    window.localStorage.setItem(storageKey(), JSON.stringify({
      conversion: { recharge_cny: recharge.value, credit_usd: credit.value, usd_cny: rate.value }
    }))
    storageError.value = ''
  } catch (cause) {
    storageError.value = cause instanceof Error ? cause.message : '未知错误（可能已禁用存储或容量已满）'
  }
}
watch([recharge, credit, rate], persist, { deep: true })

const conversion = computed<RechargeConversion>(() => ({ recharge_cny: Number(recharge.value), credit_usd: Number(credit.value), usd_cny: Number(rate.value) }))
const conversionValid = computed(() => validConversion(conversion.value))

const rateSummary = computed(() => {
  if (!conversionValid.value) return '参数无效'
  const perUsd = conversion.value.recharge_cny / conversion.value.credit_usd
  return '1 站点美元 ≈ ¥' + fmtNum(perUsd) + '（¥' + fmtNum(conversion.value.recharge_cny) + ' ÷ $' + fmtNum(conversion.value.credit_usd) + '）'
})

const groupOptions = computed(() => {
  const map = new Map<string, string>()
  for (const group of data.value?.groups ?? []) map.set(group.id + ':' + group.name, group.name + (group.status !== 'active' ? '（' + group.status + '）' : '') + (group.model_count === 0 ? ' · 暂无报价' : ''))
  for (const row of data.value?.rows ?? []) map.set(row.group_id + ':' + row.group_name, row.group_name)
  return [...map.entries()].map(([value, label]) => ({ value, label })).sort((a, b) => a.label.localeCompare(b.label, 'zh-Hans-CN'))
})
const channelOptions = computed(() => [...new Set((data.value?.rows ?? []).map(row => row.channel_name))].sort((a, b) => a.localeCompare(b, 'zh-Hans-CN')))

// ---------- 表格行聚合：group_id + lowercase(model) 唯一 ----------

interface QuoteLine { siteUsd: number | null; cny: string; rate: string; rateBad: boolean }
interface OfficialLine { label: string; text: string; valueText: string; overridden: boolean }
interface ImagePart { label: string; unit: string; line: QuoteLine }

interface SceneView {
  row: OperatingPriceRow
  input: QuoteLine
  output: QuoteLine
  cacheRead: QuoteLine
  cacheWrite: QuoteLine
  imageParts: ImagePart[]
  officials: OfficialLine[]
  hasOverride: boolean
  found: boolean
}

interface TableRow {
  key: string
  displayModel: string
  platform: string
  billingModel: string
  billingMode: string
  groupId: number
  groupName: string
  scenes: SceneView[]
  sceneIndex: number
  selected: SceneView
}

function quote(siteUsd: number | null, official: number | null, multiplier: number): QuoteLine {
  const calc = convertPrice(siteUsd, official, multiplier, conversion.value)
  const cny = calc.actual_cny !== null ? '¥' + fmtNum(calc.actual_cny) : siteUsd === null ? '待补充' : !conversionValid.value ? '—' : '—'
  return { siteUsd, cny, rate: fmtDiscount(calc.discount), rateBad: calc.discount !== null && calc.discount > 10 }
}

interface ItemPick { item: OperatingPriceItem | null; official: number | null; overridden: boolean }
function pick(row: OperatingPriceRow, key: string): ItemPick {
  const item = row.items.find(candidate => candidate.key === key) ?? null
  if (!item) return { item: null, official: null, overridden: false }
  return { item, official: item.official_usd, overridden: false }
}

const IMAGE_PART_DEFS = [
  { key: 'image_input', label: '输入', unit: 'USD/百万图片tokens' },
  { key: 'image_output', label: '输出', unit: 'USD/百万图片tokens' },
  { key: 'per_request', label: '按次', unit: 'USD/次' },
  { key: 'image_generation', label: '生图 1K', unit: 'USD/张' }
] as const

function buildScene(row: OperatingPriceRow): SceneView {
  const input = pick(row, 'input')
  const output = pick(row, 'output')
  const cacheRead = pick(row, 'cache_read')
  const cacheWrite = pick(row, 'cache_write')
  const imageParts: ImagePart[] = []
  const officialLines: OfficialLine[] = []
  let hasOverride = false
  let found = false
  const seenOfficial = new Set<string>()
  const pushOfficial = (label: string, official: number | null, overridden: boolean, unit: string) => {
    if (official === null) return
    found = true
    if (overridden) hasOverride = true
    const dedupeKey = label + '=' + official
    if (seenOfficial.has(dedupeKey)) return
    seenOfficial.add(dedupeKey)
    officialLines.push({ label: label + ' ', text: '$' + fmtNum(official), valueText: ' ' + unit + (overridden ? '（手动）' : ''), overridden })
  }
  for (const current of [input, output, cacheRead, cacheWrite]) {
    if (current.item) pushOfficial(current.item.label, current.official, current.overridden, current.item.unit)
  }
  for (const def of IMAGE_PART_DEFS) {
    if (def.key.startsWith('image_') && row.billing_mode !== 'image' && !isImageGenerationModel(row.model) && !isImageGenerationModel(row.billing_model)) continue
    const current = pick(row, def.key)
    if (!current.item) continue
    imageParts.push({ label: def.label + ' ' + current.item.unit, unit: def.unit, line: quote(current.item.site_usd, current.official, row.effective_multiplier) })
    pushOfficial(def.key === 'per_request' ? (row.billing_mode === 'image' ? '图片' : '按次') : current.item.label, current.official, current.overridden, current.item.unit)
  }
  if (row.billing_mode === 'image' && !imageParts.some(part => part.label.startsWith('按次'))) {
    const perRequest = row.items.find(item => item.key === 'per_request')
    if (perRequest) pushOfficial(row.billing_mode === 'image' ? '图片' : '按次', perRequest.official_usd, false, perRequest.unit)
  }
  return {
    row,
    input: quote(input.item?.site_usd ?? null, input.official, row.effective_multiplier),
    output: quote(output.item?.site_usd ?? null, output.official, row.effective_multiplier),
    cacheRead: quote(cacheRead.item?.site_usd ?? null, cacheRead.official, row.effective_multiplier),
    cacheWrite: quote(cacheWrite.item?.site_usd ?? null, cacheWrite.official, row.effective_multiplier),
    imageParts,
    officials: officialLines,
    hasOverride,
    found
  }
}

const tableRows = computed<TableRow[]>(() => {
  const response = data.value
  if (!response) return []
  const query = modelQuery.value.trim().toLowerCase()
  const grouped = new Map<string, TableRow>()
  for (const row of response.rows) {
    if (groupFilter.value && row.group_id + ':' + row.group_name !== groupFilter.value) continue
    if (channelFilter.value && row.channel_name !== channelFilter.value) continue
    if (query && !(row.model + ' ' + row.billing_model + ' ' + row.platform).toLowerCase().includes(query)) continue
    const scene = buildScene(row)
    if (missingOnly.value && row.items.every(item => pick(row, item.key).official !== null)) continue
    const key = row.group_id + ':' + row.model.toLowerCase()
    const existing = grouped.get(key)
    if (existing) existing.scenes.push(scene)
    else grouped.set(key, {
      key,
      displayModel: row.model,
      platform: row.platform,
      billingModel: row.billing_model,
      billingMode: row.billing_mode,
      groupId: row.group_id,
      groupName: row.group_name,
      scenes: [scene],
      sceneIndex: 0,
      selected: scene
    })
  }
  for (const entry of grouped.values()) {
    entry.sceneIndex = selectedScenes.value[entry.key] ?? Math.max(0, entry.scenes.findIndex(scene => scene.row.items.some(item=>item.key==='image_generation') && scene.row.tier.startsWith('1K ·')))
    entry.selected = entry.scenes[entry.sceneIndex] ?? entry.scenes[0]!
    entry.platform = entry.selected.row.platform
    entry.billingModel = entry.selected.row.billing_model
    entry.billingMode = entry.selected.row.billing_mode
  }
  const amount = (entry: TableRow) => { const row=entry.selected.row; const key=row.items.some(i=>i.key==='image_generation') ? 'image_generation' : 'input'; return convertPrice(row.items.find(i=>i.key===key)?.site_usd ?? null,null,row.effective_multiplier,conversion.value).actual_cny ?? -1 }
  return [...grouped.values()].sort((a,b)=>a.groupId-b.groupId || amount(b)-amount(a) || a.displayModel.localeCompare(b.displayModel))
})

const stats = computed(() => {
  const rows = tableRows.value
  const models = new Set(rows.map(row => row.platform + ':' + row.displayModel))
  return {
    pairs: rows.length,
    models: models.size,
    missing: rows.filter(row => !row.selected.found).length,
    below: rows.filter(row => row.selected.input.rate !== '—' && parseFloat(row.selected.input.rate) < 10).length,
    above: rows.filter(row => row.selected.input.rate !== '—' && Number(row.selected.input.rate) > 10).length
  }
})

const uniqueNotes = computed(() => [...new Set((data.value?.rows ?? []).flatMap(row => row.notes))])

function clearFilters() { modelQuery.value = ''; groupFilter.value = ''; channelFilter.value = ''; missingOnly.value = false }

function sceneSelectTitle(entry: TableRow): string {
  return entry.scenes.length === 1
    ? '仅一个报价场景：' + sceneLabel(entry.scenes[0]!)
    : '同模型同分组共 ' + entry.scenes.length + ' 个报价场景（渠道 / 平台 / 档位 / 时段 / 高峰组合），切换后各价格与折扣随之更新'
}
function sceneLabel(scene: SceneView): string {
  return scene.row.channel_name + ' · ' + scene.row.tier + ' · ×' + fmtMult(scene.row.effective_multiplier)
}

const trimZeros = (text: string) => text.replace(/(\.\d*?)0+$/, '$1').replace(/\.$/, '')
function fmtNum(value: number): string {
  const abs = Math.abs(value)
  if (abs === 0) return '0'
  if (abs >= 1000) return value.toFixed(0).replace(/\B(?=(\d{3})+(?!\d))/g, ',')
  if (abs >= 1) return trimZeros(value.toFixed(3))
  if (abs >= 0.001) return trimZeros(value.toFixed(5))
  return String(Number(value.toPrecision(3)))
}
const fmtDiscount = (value: number | null) => value === null ? '—' : (value * 10).toFixed(2) + '%'
const fmtMult = (value: number) => String(Number(value.toFixed(4)))
const modeLabel = (mode: string) => mode === 'token' ? '按 token' : mode === 'image' ? '图片' : mode
const formatTime = (value: string) => new Date(value).toLocaleString('zh-CN', { hour12: false })

async function load() {
  if (loading.value) return
  loading.value = true
  error.value = ''
  try { data.value = await api.operatingPricing() }
  catch (cause) {
    data.value = null
    error.value = cause instanceof Error ? cause.message : '读取运营定价失败'
  }
  finally { loading.value = false }
}

onMounted(() => { void load() })

// ---------- 单元格渲染（横向人民币 + 折扣 / 图片明细 / 默认参考） ----------

const PriceQuote = defineComponent({
  props: { line: { type: Object as () => QuoteLine, required: true }, missingText: { type: String, default: '—' } },
  setup(props) {
    return () => {
      const line = props.line
      if (line.siteUsd === null) return h('div', { class: 'price-cell' }, [h('span', { class: 'cny' }, props.missingText)])
      return h('div', { class: 'price-cell' }, [
        h('span', { class: 'cny' }, line.cny),
        h('small', { class: 'rate' }, '基价 $' + fmtNum(line.siteUsd)),
        h('span', { class: line.rateBad ? 'rate bad' : 'rate' }, line.rate)
      ])
    }
  }
})

const ImageLine = defineComponent({
  props: { part: { type: Object as () => ImagePart, required: true } },
  setup(props) {
    return () => h('div', { class: 'image-line' }, [
      h('span', { class: 'cny', title: props.part.label + '（' + props.part.unit + '）' }, props.part.line.cny),
      h('span', { class: props.part.line.rateBad ? 'rate bad' : 'rate', title: props.part.label }, props.part.label + ' ' + props.part.line.rate)
    ])
  }
})
</script>

<style scoped>
.published-manager { margin-top:16px; border-top:1px solid var(--border); padding-top:16px; } .published-list { display:grid; gap:12px; max-height:360px; overflow:auto; margin-top:16px; } .published-manager .heading-actions { flex-wrap:wrap; }
.pricing-panel { margin-bottom: 18px; }
.conversion-grid { display: grid; grid-template-columns: repeat(auto-fit, minmax(220px, 1fr)); gap: 12px; }
.conversion-alert { margin-top: 12px; }
.pricing-stats { margin-top: 0; margin-bottom: 18px; }
.pricing-filter { grid-template-columns: minmax(240px, 1fr) 190px 190px auto 36px; }
.pricing-check { font-size: 12px; font-weight: 600; }

/* 覆盖全局 .data-table 固定布局：本表列宽按内容自适应，容器内横向滚动 */
.pricing-wrap { overflow-x: auto; max-width: 100%; }
.reference-item { display: flex; align-items: center; justify-content: flex-end; gap: 4px; }
.reference-item small { color: var(--muted); font-size: 10px; }
table.pricing-table { width: max-content; min-width: 100%; max-width: none; table-layout: auto; }
.pricing-table th, .pricing-table td { height: auto; padding: 8px 10px; white-space: nowrap; overflow: visible; text-overflow: clip; text-align: left; vertical-align: middle; }
.pricing-table thead th { position: sticky; top: 0; z-index: 2; height: 40px; background: var(--surface-subtle); box-shadow: inset 0 -1px 0 var(--border); }
.pricing-table tbody td { border-bottom: 1px solid var(--surface-hover); }
.pricing-table tbody tr:hover { background: var(--surface-subtle); }
.pricing-table .num { text-align: right; font-variant-numeric: tabular-nums; white-space: nowrap; }

.model-cell { display: grid; gap: 2px; }
.model-cell strong { color: var(--text); font-size: 13px; }
.model-sub { color: var(--muted); font-size: 11px; display: inline-flex; gap: 6px; align-items: center; }
.group-cell { display: grid; gap: 4px; min-width: 150px; }
.group-cell strong { color: var(--text); font-size: 12.5px; white-space: nowrap; }
.scene-select { width: 100%; min-width: 150px; max-width: 280px; min-height: 30px; padding: 0 6px; font-size: 12px; }
.scene-select.single-scene { color: var(--muted); }
.price-cell { display: inline-flex; flex-direction: column; gap: 1px; min-width: 96px; }
.price-cell .cny { color: var(--text); font-size: 12.5px; }
.price-cell .rate { color: var(--muted); font-size: 10.5px; }
.price-cell .rate.bad { color: var(--danger); }
.image-line { display: grid; gap: 1px; }
.image-line .cny { color: var(--text); font-size: 12.5px; }
.image-line .rate { color: var(--muted); font-size: 10.5px; }
.image-line .rate.bad { color: var(--danger); }
.official-cell { display: inline-flex; flex-direction: column; gap: 3px; min-width: 108px; align-items: flex-end; }
.official-main { display: inline-flex; align-items: center; gap: 4px; flex-wrap: wrap; justify-content: flex-end; }
.official-usd { font-size: 12.5px; font-variant-numeric: tabular-nums; }
.official-usd + .official-usd { padding-left: 8px; border-left: 1px solid var(--border); }
.manual-official { color: var(--info); }
.manual-flag { font-size: 10px; color: var(--info); cursor: help; font-style: normal; }
.edit-toggle { width: 26px; height: 26px; }
.not-applicable { color: var(--muted); }
.edit-input { width: 110px; min-height: 30px; padding: 0 7px; font-size: 12.5px; }
.edit-invalid { font-size: 10.5px; color: var(--danger); font-style: normal; }
.edit-hint { font-size: 10.5px; color: var(--muted); font-style: normal; }
.notes-box { margin-top: 14px; border: 1px solid var(--border); background: var(--surface-subtle); padding: 10px 12px; font-size: 12px; color: var(--muted); }
.notes-box summary { cursor: pointer; font-weight: 600; color: var(--text-secondary); }
.notes-box ul { margin: 8px 0 0; padding-left: 18px; display: grid; gap: 4px; line-height: 1.6; }
.warnings-box { margin-top: 18px; }
@media (max-width: 980px) {
  .pricing-filter { grid-template-columns: 1fr 1fr; }
  .pricing-filter .search-field { grid-column: 1 / -1; }
  .pricing-filter .icon-button { justify-self: end; }
  .pricing-check { grid-column: 1 / -1; }
  .price-cell, .official-cell { min-width: 0; }
}
@media (max-width: 620px) {
  .pricing-filter { grid-template-columns: 1fr; }
  .pricing-filter .icon-button { justify-self: start; }
}
.notes-box { border-radius: 12px; }
</style>