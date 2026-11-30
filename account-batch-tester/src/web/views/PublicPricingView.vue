<template>
  <main class="public-pricing">
    <header><div><p class="eyebrow">MODEL PRICING</p><h1>ccb codex 模型价格表</h1><p>查看模型的输入、补全与缓存价格，选择适合你的方案。</p></div><div class="public-heading-actions"><RouterLink class="button secondary" to="/transparency">服务透明看板</RouterLink><ThemeSelect /><button class="button secondary" :disabled="loading" @click="load">{{ loading ? '加载中…' : '刷新价格' }}</button></div></header>
    <div v-if="error" class="alert error-alert">{{ error }}</div>
    <div v-else-if="loading && !snapshot" class="empty">正在加载价目表…</div>
    <div v-else-if="!snapshot?.published_at" class="empty">价目表尚未发布，请稍后再来。</div>
    <template v-else>
      <nav class="categories" aria-label="模型分类"><button v-for="item in categories" :key="item" type="button" :aria-pressed="category === item" :class="{ active: category === item }" @click="category = item; plan = ''">{{ item }}</button></nav>
      <section class="filters"><label>搜索模型<input v-model="search" placeholder="输入模型名称" /></label><label>方案<select v-model="plan"><option value="">全部方案</option><option v-for="name in plans" :key="name" :value="name">{{ snapshot?.rows.find(row => row.plan === name)?.plan_name || name }}</option></select></label><span>{{ entries.length }} 个模型 / 方案</span></section>
      <section v-if="entries.some(entry => deepSeekFamily(entry.model))" class="deepseek-reference">
        <label>DeepSeek 官方参考时段<select v-model="referencePeriod"><option value="current">当前时段（{{ deepSeekPeriod(clock) === 'peak' ? '峰时' : '谷时' }}）</option><option value="peak">峰时参考价</option><option value="offpeak">谷时参考价</option></select></label>
        <p>北京时间周一至周五 09:00–12:00、14:00–18:00 为峰时，其余为谷时（半价）。仅切换官方原价和对比百分比，中转站价格按套餐报价。带前缀别名按同名模型参考，不代表该渠道采用官方峰谷计费。</p><a :href="DEEPSEEK_REFERENCE_SOURCE" target="_blank" rel="noopener noreferrer">官方定价来源 · 核验于 2026-09-13</a>
      </section>
      <p class="units">人民币 / 百万 tokens；生图默认 1K，优先采用配置的按张价格，缺省采用项目内置回退价估算。价格下方为占官方价的百分比。</p>
      <div class="prices"><table><thead><tr><th>模型</th><th>套餐 / 倍率</th><th v-for="column in columns" :key="column.key">{{ column.label }}</th><th v-if="showImageColumn">生图价格（默认 1K / 张）</th><th>官方价格</th></tr></thead>
      <tbody><tr v-if="!entries.length"><td :colspan="showImageColumn ? 8 : 7" class="empty">没有匹配的模型</td></tr><tr v-for="entry in entries" :key="entry.key">
        <td><strong>{{ entry.model }}</strong></td><td><strong>{{ entry.current.plan_name || entry.plan }}</strong><small v-if="entry.current.multiplier != null">生效倍率 ×{{ format(entry.current.multiplier) }}</small><select v-if="entry.quotes.length > 1" :value="selection[entry.key] ?? 0" aria-label="报价条件" @change="selection[entry.key] = Number(($event.target as HTMLSelectElement).value)"><option v-for="(quote, i) in entry.quotes" :key="quote.id" :value="i">报价 {{ i+1 }} · {{ quote.condition }}</option></select><small v-else>站点报价：{{ entry.current.condition }}</small><small v-if="deepSeekFamily(entry.model)">官方参考：{{ (referencePeriod === 'current' ? deepSeekPeriod(clock) : referencePeriod) === 'peak' ? '峰时' : '谷时' }}</small></td>
        <td v-for="column in columns" :key="column.key" class="quote-cell">
          <small class="original">原价：<s>{{ referencePrice(find(entry.current, column.key)) }}</s></small>
          <small>当前中转站价格：</small><strong class="sale">{{ price(find(entry.current, column.key)?.price_cny) }}</strong>
          <small class="ratio">{{ discount(find(entry.current, column.key)?.discount) }}</small>
        </td>
        <td v-if="showImageColumn"><template v-if="isImageRow(entry.current)"><div v-for="item in entry.current.items.filter(x => x.key === 'image_generation')" :key="item.key" class="quote-cell"><small>原价：<s>{{ referencePrice(item) }}</s></small><small>当前中转站价格：</small><strong class="sale">{{ price(item.price_cny) }} / 张</strong><small>{{ item.label }}</small><small v-if="item.reference_note">{{ item.reference_note }}</small><small class="ratio">{{ item.reference_note ? '为项目图片参考价的 ' + ((item.discount ?? 0) * 10).toFixed(2) + '%' : discount(item.discount) }}</small></div><small v-if="!entry.current.items.some(x => x.key === 'image_generation')">1K 单张价待补充</small></template><span v-else>—</span></td>
        <td><div v-for="item in entry.current.items.filter(x => isImageRow(entry.current) || !x.key.startsWith('image_'))" :key="item.key" class="reference">{{ item.label }}：{{ item.reference_usd === null ? '暂无参考' : '$' + format(item.reference_usd) }} / {{ item.unit }}</div></td>
      </tr></tbody></table></div>
      <footer>价格更新时间：{{ new Date(snapshot.published_at).toLocaleString('zh-CN') }}。具体适用条件以所选报价及实际订单为准。</footer>
    </template>
  </main>
</template>
<script setup lang="ts">
import ThemeSelect from '@/components/ThemeSelect.vue'
import { isImageGenerationModel } from '@shared/image-model'
import { deepSeekFamily, deepSeekPeriod, withDeepSeekReference, DEEPSEEK_REFERENCE_SOURCE, type DeepSeekPeriod } from '@shared/deepseek-reference'
import { computed, onMounted, onUnmounted, ref } from 'vue'
import type { PublicPricingSnapshot, PublicPriceRow, PublicPriceItem } from '@shared/public-pricing'
const previousTitle = document.title
onMounted(() => { document.title = 'ccb codex 模型价格表' })
onUnmounted(() => { document.title = previousTitle })
const snapshot = ref<PublicPricingSnapshot | null>(null)
const error = ref(''); const loading = ref(false); const search = ref(''); const plan = ref(''); const selection = ref<Record<string, number>>({})
const referencePeriod = ref<DeepSeekPeriod>('current')
const clock = ref(new Date())
let clockTimer: ReturnType<typeof setInterval> | undefined
onMounted(() => {clockTimer=setInterval(()=>{clock.value=new Date()},60_000)})
onUnmounted(()=>clearInterval(clockTimer))
const category = ref('OpenAI')
function modelCategory(model: string): string {
  const name = model.trim().toLowerCase().split('/').pop() ?? ''
  if (/^(gpt(?:-|$)|chatgpt|o[134](?:-|$)|codex|dall-e|sora|text-embedding|whisper|tts-)/.test(name)) return 'OpenAI'
  if (/^claude/.test(name)) return 'Claude'
  if (/^(gemini|gemma)/.test(name)) return 'Google'
  if (/^deepseek/.test(name)) return 'DeepSeek'
  if (/^(glm|chatglm)/.test(name)) return 'GLM'
  if (/^(kimi|moonshot)/.test(name)) return 'Kimi'
  if (/^grok/.test(name)) return 'Grok'
  if (/^(qwen|qwq)/.test(name)) return 'Qwen'
  if (/^mimo/.test(name)) return 'MiMo'
  if (/^(minimax|abab)/.test(name)) return 'MiniMax'
  if (/^doubao/.test(name)) return '豆包'
  return '其他'
}
const categories = computed(() => ['全部模型', 'OpenAI', ...new Set((snapshot.value?.rows ?? []).map(row => modelCategory(row.model)).filter(name => name !== 'OpenAI'))])
const columns = [{ key: 'input', label: '输入价格' }, { key: 'output', label: '补全价格' }, { key: 'cache_read', label: '缓存读取价格' }, { key: 'cache_write', label: '缓存创建价格' }]
const plans = computed(() => [...new Set(snapshot.value?.rows.map(row => row.plan) ?? [])])
const entries = computed(() => {
  const groups = new Map<string, { key: string; model: string; plan: string; quotes: PublicPriceRow[] }>()
  for (const storedRow of snapshot.value?.rows ?? []) {
    const row=withDeepSeekReference(storedRow,referencePeriod.value,clock.value)
    if (category.value !== '全部模型' && modelCategory(row.model) !== category.value) continue
    if (plan.value && row.plan !== plan.value || !row.model.toLowerCase().includes(search.value.trim().toLowerCase())) continue
    const key = JSON.stringify([row.plan, row.model.toLowerCase()]); const existing = groups.get(key)
    if (existing) existing.quotes.push(row); else groups.set(key, { key, model: row.model, plan: row.plan, quotes: [row] })
  }
  return [...groups.values()].map(entry => ({ ...entry, current: entry.quotes[selection.value[entry.key] ?? Math.max(0, entry.quotes.findIndex(quote => quote.items.some(item => item.key === 'image_generation' && item.label === '生图 1K')))] ?? entry.quotes[0]! })).sort((a,b) => plans.value.indexOf(a.plan) - plans.value.indexOf(b.plan) || sortPrice(b.current) - sortPrice(a.current) || a.model.localeCompare(b.model))
})
const isImageRow = (row: PublicPriceRow) => isImageGenerationModel(row.model) || row.items.some(item => item.key === 'image_generation')
const showImageColumn = computed(() => entries.value.some(entry => isImageRow(entry.current)))
function sortPrice(row: PublicPriceRow) { return row.items.find(item => item.key === (isImageRow(row) ? 'image_generation' : 'input'))?.price_cny ?? -1 }
const find = (row: PublicPriceRow, key: string) => row.items.find(item => item.key === key)
const format = (value: number) => new Intl.NumberFormat('zh-CN', { maximumFractionDigits: 6 }).format(value)
const price = (value: number | null | undefined) => value == null ? '暂无报价' : '¥' + format(value)
const discount = (value: number | null | undefined) => value == null ? '' : (value < 10 ? '仅为官方价的' : '为官方价的') + (value * 10).toFixed(2) + '%'
function referencePrice(item?: PublicPriceItem) {
  if (!item || item.reference_usd === null) return '暂无参考'
  if (item.reference_cny != null) return price(item.reference_cny)
  // Older snapshots contain the ratio but not the converted reference amount.
  if (item.discount != null && item.discount > 0 && item.price_cny != null) return price(item.price_cny * 10 / item.discount)
  return '$' + format(item.reference_usd)
}
async function load() {
  loading.value = true; error.value = ''
  try { const response = await fetch('/api/public/pricing', { credentials: 'omit', cache: 'no-store' }); if (!response.ok) throw new Error(); snapshot.value = await response.json() as PublicPricingSnapshot }
  catch { snapshot.value = null; error.value = '暂时无法加载价目表，请稍后重试。' }
  finally { loading.value = false }
}
onMounted(load)
</script>
<style scoped>
.deepseek-reference { padding:16px; margin-top:16px; border:1px solid var(--border); border-radius:8px; } .deepseek-reference label { max-width:320px; } .deepseek-reference p { font-size:12px; line-height:1.7; }
.quote-cell { min-width:150px; } .sale { display:block; font-size:18px; color:var(--accent); margin-top:6px; } .ratio { color:var(--accent)!important; white-space:nowrap; } .original { color:var(--muted); }
.categories { display:flex; flex-wrap:wrap; gap:8px; margin-bottom:16px; } .categories button { border:1px solid var(--border); border-radius:12px; padding:9px 18px; background:var(--surface); cursor:pointer; } .categories button.active { background:var(--accent); border-color:var(--accent); color:white; }
.public-pricing { max-width: 1480px; margin: auto; padding: 48px 24px; }
header { display:flex; justify-content:space-between; gap:24px; align-items:center; margin-bottom:30px; } h1 { font-size:32px; margin:8px 0; } header p, footer, .units { color:var(--muted); line-height:1.7; } .eyebrow { letter-spacing:2px; font-size:12px; color:var(--accent)!important; }
.filters { display:flex; align-items:end; gap:16px; background:var(--surface); padding:20px; border:1px solid var(--border); } label { display:grid; gap:8px; flex:1; font-size:13px; } .filters span { color:var(--muted); padding-bottom:10px; } input,select { width:100%; } .prices { overflow:auto; background:var(--surface); border:1px solid var(--border); } table { width:100%; min-width:1050px; border-collapse:collapse; } th,td { text-align:left; padding:18px 14px; border-bottom:1px solid var(--border); } th { background:var(--surface-subtle); white-space:nowrap; font-size:12px; } td { font-size:13px; } td small { display:block; color:var(--muted); margin-top:7px; font-size:11px; } td select { max-width:240px; display:block; margin-top:8px; } .reference { font-size:11px; margin:7px 0; white-space:nowrap; color:var(--muted); } .empty { padding:60px 20px; text-align:center; background:var(--surface); color:var(--muted); } footer { margin-top:24px; font-size:12px; }
@media(max-width:650px) { .public-pricing { padding:24px 12px; } header { align-items:start; } h1 { font-size:25px; } .filters { flex-wrap:wrap; } .filters label { min-width:130px; } .filters span { width:100%; } }
.filters { border-radius: 16px; }
.prices { border-radius: 16px; box-shadow: var(--shadow-card); }
.categories button { color: var(--muted); transition: background-color .2s, color .2s; }
.categories button:hover { background: var(--accent-soft); color: var(--accent-hover); }
.categories button.active { background: var(--accent-soft); border-color: var(--accent-border); color: var(--accent-hover); }
.public-heading-actions { display: flex; align-items: center; gap: 10px; flex-wrap: wrap; }
@media(max-width:650px) { header { flex-wrap: wrap; } }
</style>