import type { FastifyInstance } from 'fastify'
import { z } from 'zod'
import { convertPrice, validConversion, type OperatingPricingResponse, type RechargeConversion } from '../shared/operating-pricing.js'
import type { PublicPricingSnapshot, PublicPriceItem } from '../shared/public-pricing.js'
import { currentSession, requireAdmin } from './auth.js'
import { createHash, randomUUID } from 'node:crypto'
import { db, audit } from './database.js'
import { getOperatingPricing } from './operating-pricing.js'

const labels: Record<string, string> = { input: '输入', output: '补全', cache_read: '缓存读取', cache_write: '缓存创建', image_input: '图片输入', image_output: '图片输出', per_request: '按次', image_generation: '生图 1K' }
const conversionSchema = z.object({ recharge_cny: z.number().finite().positive().max(1e9), credit_usd: z.number().finite().positive().max(1e9), usd_cny: z.number().finite().positive().max(1e6) }).strict()
const publicationSchema = conversionSchema.extend({ row_ids: z.array(z.string().min(1).max(500)).min(1).max(10000) }).strict()

// Only an explicit public projection may be persisted or returned. Never serialize operating rows.
export function publicProjection(pricing: OperatingPricingResponse, conversion: RechargeConversion): PublicPricingSnapshot {
  if (!validConversion(conversion)) throw new Error('无效的充值换算参数')
  const plans = new Map<number, string>()
  const seen = new Set<string>()
  const rows: PublicPricingSnapshot['rows'] = []
  for (const row of pricing.rows) {
    if (!plans.has(row.group_id)) plans.set(row.group_id, '方案 ' + (plans.size + 1))
    const condition = row.public_condition ?? '报价条件待核实'
    const items: PublicPriceItem[] = row.items.filter(item => Object.hasOwn(labels, item.key)).map(item => {
      const value = convertPrice(item.site_usd, item.official_usd, row.effective_multiplier, conversion)
      return { ...(item.reference_note ? {reference_note: item.reference_note === '项目默认图片参考价' ? item.reference_note : '项目内置回退参考；非厂商实时价格'} : {}), key: item.key, label: item.key === 'image_generation' ? '生图 ' + (item.label.match(/\b(1K|2K|4K)\b/)?.[0] ?? '1K') : labels[item.key]!, unit: item.unit === '张' ? '张' : item.unit === '次' ? '次' : '百万 tokens', price_cny: value.actual_cny, reference_cny: value.official_cny, reference_usd: typeof item.official_usd === 'number' && Number.isFinite(item.official_usd) && item.official_usd >= 0 ? item.official_usd : null, discount: value.discount }
    })
    const publicRow = { model: row.model, plan: plans.get(row.group_id)!, plan_name: row.group_name, multiplier: Number.isFinite(row.effective_multiplier) && row.effective_multiplier >= 0 ? row.effective_multiplier : null, condition, items }
    const fingerprint = JSON.stringify(publicRow)
    if (seen.has(fingerprint)) continue
    seen.add(fingerprint)
    rows.push({ id: 'quote-' + (rows.length + 1), ...publicRow })
  }
  return { published_at: new Date().toISOString(), rows }
}

export function recoverPublishedRows(snapshot: PublicPricingSnapshot, pricing: OperatingPricingResponse): OperatingPricingResponse['rows'] {
  const plans = new Map<string, typeof snapshot.rows>()
  for (const row of snapshot.rows) plans.set(row.plan, [...(plans.get(row.plan) ?? []), row])
  const recovered: OperatingPricingResponse['rows'] = []
  const usedGroups = new Set<number>()
  for (const quotes of plans.values()) {
    const candidates = quotes.map(quote => pricing.rows.filter(row => row.model === quote.model && row.public_condition === quote.condition))
    const groupIds = [...new Set(candidates[0]?.map(row => row.group_id) ?? [])].filter(id => candidates.every(rows => rows.some(row => row.group_id === id)))
    if (groupIds.length !== 1 || usedGroups.has(groupIds[0]!)) throw new Error('无法唯一恢复方案来源：' + quotes.map(row => row.model).slice(0, 3).join('、'))
    usedGroups.add(groupIds[0]!)
    for (let i=0;i<quotes.length;i++) {
      const matches = candidates[i]!.filter(row => row.group_id === groupIds[0])
      if (matches.length !== 1) throw new Error('报价来源不唯一：' + quotes[i]!.model + '。请在后台选择正确渠道后发布。')
      recovered.push(matches[0]!)
    }
  }
  if (!recovered.length) throw new Error('当前没有已发布价格，请先发布。')
  return recovered
}
interface LiveConfig {
  revision: string
  conversion: RechargeConversion
  rows: OperatingPricingResponse['rows']
  last_error: string | null
  retained?: PublicPricingSnapshot['rows']
  identities?: Record<string, {id:string;plan:string}>
}
export function completePublishedPlanNames(snapshot: PublicPricingSnapshot, config: Pick<LiveConfig,'rows'|'identities'> | null): PublicPricingSnapshot {
  if(!config?.identities) return snapshot
  const groups=new Map<string,Map<number,string>>()
  for(const row of config.rows) {
    const identity=config.identities[row.id]
    if(!identity) continue
    const members=groups.get(identity.plan) ?? new Map<number,string>()
    members.set(row.group_id,row.group_name);groups.set(identity.plan,members)
  }
  for(const [plan,members] of groups) {
    if(members.size!==1) continue
    const name=[...members.values()][0]!
    if(!name.trim() || snapshot.rows.some(row=>row.plan===plan && row.plan_name && row.plan_name!==name)) continue
    for(const row of snapshot.rows) if(row.plan===plan && !row.plan_name) row.plan_name=name
  }
  return snapshot
}
export function recoverRetainedQuotes(config: LiveConfig, pricing: OperatingPricingResponse): {config:LiveConfig; recovered:number; reasons:string[]} {
  if(!config.retained?.length) return {config,recovered:0,reasons:[]}
  const next:LiveConfig={...config,rows:[...config.rows],identities:{...config.identities},retained:[]}
  const planGroups=new Map<string,Set<number>>()
  for(const row of config.rows) {
    const plan=config.identities?.[row.id]?.plan
    if(plan) {const ids=planGroups.get(plan) ?? new Set<number>();ids.add(row.group_id);planGroups.set(plan,ids)}
  }
  let recovered=0;const reasons:string[]=[]
  for(const quote of config.retained ?? []) {
    const known=planGroups.get(quote.plan)
    const groupIds=known?.size===1 ? [...known] : quote.plan_name ? [...new Set(pricing.rows.filter(row=>row.group_name===quote.plan_name).map(row=>row.group_id))] : []
    const candidates=pricing.rows.filter(row=>row.model===quote.model && (groupIds.length===1 ? row.group_id===groupIds[0] : !known?.size))
    const exact=candidates.filter(row=>row.public_condition===quote.condition)
    // A unique source is required; equal prices alone do not identify a channel.
    if(exact.length===1 && !next.identities![exact[0]!.id]) {
      const row=exact[0]!;next.rows.push(row);next.identities![row.id]={id:quote.id,plan:quote.plan};recovered++
    } else {
      next.retained!.push(quote)
      reasons.push(quote.model+'（'+(!candidates.length?'当前分组没有该模型报价':!exact.length?'原报价条件已变化':exact.length>1?'同分组存在多个渠道报价':'对应来源已被另一报价占用')+'）')
    }
  }
  return {config:next,recovered,reasons}
}
function readLive(): LiveConfig | null {
  const row = db.prepare('SELECT payload FROM public_pricing_live WHERE id=1').get() as {payload:string} | undefined
  return row ? JSON.parse(row.payload) as LiveConfig : null
}
function writeLive(config: LiveConfig) {
  db.prepare('INSERT INTO public_pricing_live (id,payload) VALUES (1,?) ON CONFLICT(id) DO UPDATE SET payload=excluded.payload').run(JSON.stringify(config))
}
function storeLiveSnapshot(config: LiveConfig) {
  const snapshot = publicProjection({fetched_at:'',warnings:[],official_source:'',rows:config.rows},config.conversion)
  if (config.identities) {
    snapshot.rows = config.rows.flatMap(row => {
      const quote = publicProjection({fetched_at:'',warnings:[],official_source:'',rows:[row]},config.conversion).rows[0]!
      const identity = config.identities![row.id]
      return identity ? [{...quote,...identity}] : []
    })
    snapshot.rows.push(...(config.retained ?? []))
  }
  db.exec('BEGIN IMMEDIATE')
  try {
    writeLive(config)
    db.prepare('INSERT INTO public_pricing_snapshot (id,payload) VALUES (1,?) ON CONFLICT(id) DO UPDATE SET payload=excluded.payload').run(JSON.stringify(snapshot))
    db.exec('COMMIT')
  } catch (error) { db.exec('ROLLBACK'); throw error }
}
export async function registerPublicPricingRoutes(app: FastifyInstance) {
  db.exec('CREATE TABLE IF NOT EXISTS public_pricing_snapshot (id INTEGER PRIMARY KEY CHECK(id=1), payload TEXT NOT NULL)')
  db.exec('CREATE TABLE IF NOT EXISTS public_pricing_live (id INTEGER PRIMARY KEY CHECK(id=1), payload TEXT NOT NULL)')
  const snapshotRevision = (payload: string) => createHash('sha256').update(payload).digest('hex')
  app.get('/api/operating-pricing/published', {preHandler:requireAdmin}, async (_request, reply) => {
    reply.header('Cache-Control','no-store')
    const stored=db.prepare('SELECT payload FROM public_pricing_snapshot WHERE id=1').get() as {payload:string} | undefined
    return stored ? {...completePublishedPlanNames(JSON.parse(stored.payload),readLive()),unresolved_ids:(readLive()?.retained ?? []).map(row=>row.id),revision:snapshotRevision(stored.payload)} : {rows:[],published_at:null,revision:''}
  })
  app.post('/api/operating-pricing/bind-published', {preHandler:requireAdmin}, async (request,reply) => {
    const input=z.object({revision:z.string(),quote_id:z.string(),source_id:z.string()}).strict().parse(request.body)
    const stored=db.prepare('SELECT payload FROM public_pricing_snapshot WHERE id=1').get() as {payload:string}|undefined
    const config=readLive()
    if(!stored || !config?.identities || snapshotRevision(stored.payload)!==input.revision) return reply.code(409).send({error:{message:'发布状态变化，请刷新列表。'}})
    const quote=config.retained?.find(row=>row.id===input.quote_id)
    if(!quote) return reply.code(409).send({error:{message:'该报价无需绑定或已被移除。'}})
    const pricing=await getOperatingPricing(currentSession(request)!.idHash)
    const source=pricing.rows.find(row=>row.id===input.source_id && row.model===quote.model)
    if(!source || pricing.incomplete || config.identities[source.id]) return reply.code(409).send({error:{message:'所选来源不存在或已被绑定，请刷新后台报价。'}})
    const groups=new Set(config.rows.filter(row=>config.identities![row.id]?.plan===quote.plan).map(row=>row.group_id))
    if(groups.size && (groups.size!==1 || !groups.has(source.group_id))) return reply.code(400).send({error:{message:'来源必须属于该套餐已确认的分组。'}})
    const current=db.prepare('SELECT payload FROM public_pricing_snapshot WHERE id=1').get() as {payload:string}|undefined
    if(current?.payload!==stored.payload || readLive()?.revision!==config.revision) return reply.code(409).send({error:{message:'发布状态变化，请刷新后重试。'}})
    config.rows.push(source);config.identities[source.id]={id:quote.id,plan:quote.plan};config.retained=config.retained!.filter(row=>row.id!==quote.id);config.revision=randomUUID()
    const snapshot=JSON.parse(stored.payload) as PublicPricingSnapshot
    const fresh=publicProjection({...pricing,rows:[source]},config.conversion).rows[0]!
    snapshot.rows=snapshot.rows.map(row=>row.id===quote.id ? {...fresh,id:quote.id,plan:quote.plan} : row)
    db.exec('BEGIN IMMEDIATE')
    try {writeLive(config);db.prepare('UPDATE public_pricing_snapshot SET payload=? WHERE id=1').run(JSON.stringify(snapshot));db.exec('COMMIT')}catch(error){db.exec('ROLLBACK');throw error}
    audit(currentSession(request)!.user.id,'pricing.bind-published')
    return {ok:true}
  })
  app.post('/api/operating-pricing/add-published', {preHandler:requireAdmin}, async (request,reply) => {
    const input=publicationSchema.extend({revision:z.string()}).parse(request.body)
    const stored=db.prepare('SELECT payload FROM public_pricing_snapshot WHERE id=1').get() as {payload:string} | undefined
    if((stored ? snapshotRevision(stored.payload) : '')!==input.revision) return reply.code(409).send({error:{message:'公开列表已变化，请刷新后重试。'}})
    const config=readLive()
    const pricing=await getOperatingPricing(currentSession(request)!.idHash)
    const selected=new Set(input.row_ids)
    const added=pricing.rows.filter(row=>selected.has(row.id))
    if(pricing.incomplete || added.length!==selected.size) return reply.code(409).send({error:{message:'所选报价已变化或采集失败，请刷新后台价格。'}})
    const current=db.prepare('SELECT payload FROM public_pricing_snapshot WHERE id=1').get() as {payload:string} | undefined
    if(current?.payload!==stored?.payload || readLive()?.revision!==config?.revision) return reply.code(409).send({error:{message:'公开列表已变化，请刷新后重试。'}})
    const snapshot:PublicPricingSnapshot=stored ? JSON.parse(stored.payload) : {published_at:null,rows:[]}
    const conversion={recharge_cny:input.recharge_cny,credit_usd:input.credit_usd,usd_cny:input.usd_cny}
    // Retain every existing public quote byte-for-byte. Save source identities for additions.
    const existingRows=config?.rows ?? []
    const identities:NonNullable<LiveConfig['identities']>={...(config?.identities ?? {})}
    if(config && !config.identities) {
      const groups=new Map<number,string>()
      for(const row of existingRows) {
        if(!groups.has(row.group_id)) groups.set(row.group_id,'方案 '+(groups.size+1))
        const quote=publicProjection({fetched_at:'',warnings:[],official_source:'',rows:[row]},config.conversion).rows[0]!
        const match=snapshot.rows.find(item=>item.model===quote.model && item.plan===groups.get(row.group_id) && item.condition===quote.condition && JSON.stringify(item.items)===JSON.stringify(quote.items))
        if(!match) return reply.code(409).send({error:{message:'已有报价来源不一致，请先更新价格。'}})
        identities[row.id]={id:match.id,plan:match.plan}
      }
    }
    const groupPlans=new Map(existingRows.map(row=>[row.group_id,identities[row.id]!.plan]))
    const usedPlans=new Set(snapshot.rows.map(row=>row.plan))
    let next=1; let count=0
    for(const row of added) {
      let plan=groupPlans.get(row.group_id)
      if(!plan) {
        while(usedPlans.has('方案 '+next)) next++
        plan='方案 '+next++; usedPlans.add(plan);groupPlans.set(row.group_id,plan)
      }
      if(identities[row.id] || snapshot.rows.some(quote=>quote.model===row.model && (quote.plan===plan || quote.plan_name===row.group_name))) continue
      const quote=publicProjection({...pricing,rows:[row]},conversion).rows[0]!
      const identity={id:'quote-'+randomUUID(),plan}
      snapshot.rows.push({...quote,...identity})
      identities[row.id]=identity; existingRows.push(row);count++
    }
    if(!count) return {ok:true,count:0}
    const sourceIds=new Set(Object.values(identities).map(value=>value.id))
    const updated:LiveConfig={revision:randomUUID(),conversion:config?.conversion ?? conversion,rows:existingRows,identities,retained:snapshot.rows.filter(row=>!sourceIds.has(row.id)),last_error:null}
    snapshot.published_at ??=new Date().toISOString()
    db.exec('BEGIN IMMEDIATE')
    try {writeLive(updated);db.prepare('INSERT INTO public_pricing_snapshot(id,payload) VALUES(1,?) ON CONFLICT(id) DO UPDATE SET payload=excluded.payload').run(JSON.stringify(snapshot));db.exec('COMMIT')}
    catch(error){db.exec('ROLLBACK');throw error}
    audit(currentSession(request)!.user.id,'pricing.add-published')
    return {ok:true,count}
  })
  app.post('/api/operating-pricing/remove-published', {preHandler:requireAdmin}, async (request,reply) => {
    const input=z.object({revision:z.string().min(1),row_ids:z.array(z.string().min(1)).min(1).max(10000)}).strict().parse(request.body)
    const stored=db.prepare('SELECT payload FROM public_pricing_snapshot WHERE id=1').get() as {payload:string} | undefined
    if(!stored || snapshotRevision(stored.payload)!==input.revision) return reply.code(409).send({error:{message:'公开列表已变化，请刷新列表后重新选择。'}})
    const snapshot=JSON.parse(stored.payload) as PublicPricingSnapshot
    const selected=new Set(input.row_ids)
    if([...selected].some(id=>!snapshot.rows.some(row=>row.id===id))) return reply.code(409).send({error:{message:'所选报价已不存在，请刷新列表。'}})
    const config=readLive()
    if(config && !config.identities) {
      // Preserve public identities when removal changes group or row numbering.
      const groupPlans=new Map<number,string>()
      config.identities={}
      for(const row of config.rows) {
        if(!groupPlans.has(row.group_id)) groupPlans.set(row.group_id,'方案 '+(groupPlans.size+1))
        const quote=publicProjection({fetched_at:'',warnings:[],official_source:'',rows:[row]},config.conversion).rows[0]!
        const match=snapshot.rows.find(candidate=>candidate.plan===groupPlans.get(row.group_id) && candidate.model===quote.model && candidate.condition===quote.condition && JSON.stringify(candidate.items)===JSON.stringify(quote.items))
        if(!match) return reply.code(409).send({error:{message:'报价来源与公开列表不一致，未移除任何模型。请先更新已发布价格。'}})
        config.identities[row.id]={id:match.id,plan:match.plan}
      }
    }
    snapshot.rows=snapshot.rows.filter(row=>!selected.has(row.id))
    if(config) {
      config.rows=config.rows.filter(row=>!selected.has(config.identities?.[row.id]?.id ?? ''))
      config.retained=config.retained?.filter(row=>!selected.has(row.id))
      config.identities=Object.fromEntries(Object.entries(config.identities ?? {}).filter(([,identity])=>!selected.has(identity.id)))
      config.revision=randomUUID()
    }
    // Update snapshot and saved sources together so later updates cannot restore removed models.
    db.exec('BEGIN IMMEDIATE')
    try {
      if(!snapshot.rows.length) {
        db.prepare('DELETE FROM public_pricing_snapshot WHERE id=1').run()
        db.prepare('DELETE FROM public_pricing_live WHERE id=1').run()
      } else {
        if(config) writeLive(config)
        db.prepare('UPDATE public_pricing_snapshot SET payload=? WHERE id=1').run(JSON.stringify(snapshot))
      }
      db.exec('COMMIT')
    } catch(error) {db.exec('ROLLBACK');throw error}
    audit(currentSession(request)!.user.id,'pricing.remove-published')
    return {ok:true,count:selected.size}
  })
  app.post('/api/operating-pricing/update-published', {preHandler:requireAdmin}, async request => {
    const conversion=conversionSchema.parse(request.body)
    const config=readLive()
    const legacy = !config ? db.prepare('SELECT payload FROM public_pricing_snapshot WHERE id=1').get() as {payload:string} | undefined : undefined
    if (!config && !legacy) return {ok:false,message:'当前没有已发布价格，请先发布。'}
    const session=currentSession(request)!
    const pricing=await getOperatingPricing(session.idHash)
    if (pricing.incomplete) return {ok:false,message:'价格采集失败，保留已发布价格。'}
    if (!config) {
      let recovered: OperatingPricingResponse['rows']
      try { recovered=recoverPublishedRows(JSON.parse(legacy!.payload) as PublicPricingSnapshot,pricing) }
      catch {
        const old = JSON.parse(legacy!.payload) as PublicPricingSnapshot
        const recoveredRows: LiveConfig['rows'] = []
        const retained: typeof old.rows = []
        const identities: NonNullable<LiveConfig['identities']> = {}
        const reasons: string[] = []
        for (const quote of old.rows) {
          const byName = pricing.rows.filter(row => row.model === quote.model)
          const candidates = byName.filter(row => row.public_condition === quote.condition)
          if (candidates.length === 1 && !identities[candidates[0]!.id]) {
            const row=candidates[0]!
            recoveredRows.push(row); identities[row.id]={id:quote.id,plan:quote.plan}
          } else {
            retained.push(quote)
            reasons.push(quote.model + '（' + (!byName.length ? '当前配置未找到模型' : !candidates.length ? '原报价条件已变化' : '存在多个可能来源') + '）')
          }
        }
        const current=db.prepare('SELECT payload FROM public_pricing_snapshot WHERE id=1').get() as {payload:string} | undefined
        if (readLive() || current?.payload !== legacy!.payload) return {ok:false,message:'发布状态已变化，请重试。'}
        if (!recoveredRows.length) return {ok:false,message:'没有可唯一确认的报价，保留原价：' + reasons.join('、')}
        storeLiveSnapshot({revision:randomUUID(),conversion,rows:recoveredRows,retained,identities,last_error:null})
        audit(session.user.id,'pricing.migrate-update-published')
        return {ok:true,message:'已更新 ' + recoveredRows.length + ' 条；保留旧价 ' + retained.length + ' 条：' + reasons.join('、')}
      }
      const current=db.prepare('SELECT payload FROM public_pricing_snapshot WHERE id=1').get() as {payload:string} | undefined
      if(readLive() || current?.payload !== legacy!.payload) return {ok:false,message:'发布状态已变化，请重试。'}
      storeLiveSnapshot({revision:randomUUID(),conversion,rows:recovered,last_error:null})
      audit(session.user.id,'pricing.migrate-update-published')
      return {ok:true}
    }
    const rows=config.rows.map(previous => pricing.rows.find(row => row.id === previous.id && row.model === previous.model && row.billing_model === previous.billing_model && row.public_condition === previous.public_condition))
    if (rows.some(row => !row)) return {ok:false,message:'部分已发布报价不存在或适用条件已变化，保留原价格；请重新选择报价发布。'}
    if (readLive()?.revision !== config.revision) return {ok:false,message:'发布状态已变化，请重试。'}
    const recovery=recoverRetainedQuotes({...config,rows:rows as LiveConfig['rows']},pricing)
    storeLiveSnapshot({...recovery.config,revision:randomUUID(),conversion,last_error:null})
    audit(session.user.id,'pricing.update-published')
    return {ok:true,message:'已更新 '+recovery.config.rows.length+' 条'+(recovery.recovered ? '，已恢复 '+recovery.recovered+' 条旧报价来源' : '')+(recovery.reasons.length ? '；以下报价需在“编辑已发布模型”绑定来源：'+recovery.reasons.join('、') : '，全部已发布报价均可正常更新。')}
  })
  app.get('/api/public/pricing', async (_request, reply) => {
    reply.header('Cache-Control', 'no-store')
    try {
      const stored = db.prepare('SELECT payload FROM public_pricing_snapshot WHERE id=1').get() as { payload: string } | undefined
      const snapshot: PublicPricingSnapshot = stored ? JSON.parse(stored.payload) : {published_at:null,rows:[]}
      // Enrich already-published snapshots from saved sources without recalculating prices.
      const config=readLive()
      if(config) {
        const projected=publicProjection({fetched_at:'',warnings:[],official_source:'',rows:config.rows},config.conversion)
        for(const quote of snapshot.rows) {
          const source=config.identities
            ? config.rows.find(row=>config.identities?.[row.id]?.id===quote.id && row.model===quote.model)
            : undefined
          const match=source ? {plan_name:source.group_name,multiplier:source.effective_multiplier} : !config.identities ? projected.rows.find(row=>row.id===quote.id && row.model===quote.model && row.plan===quote.plan) : undefined
          if(match) {quote.plan_name=match.plan_name;quote.multiplier=match.multiplier}
        }
      }
      return completePublishedPlanNames(snapshot, config)
    } catch {
      return reply.code(503).send({ error: { code: 'PRICING_UNAVAILABLE', message: '价格表暂不可用' } })
    }
  })
  app.post('/api/operating-pricing/publish', { preHandler: requireAdmin }, async request => {
    const { row_ids, ...conversion } = publicationSchema.parse(request.body)
    const session = currentSession(request)!
    const pricing = await getOperatingPricing(session.idHash)
    // A failed or empty refresh must not replace the last usable public snapshot.
    if (!pricing.rows.length || pricing.incomplete) return { ok: false, message: '价格采集不完整或为空，未更新公开价目表。请先检查后台采集提示。' }
    const selected = new Set(row_ids)
    const selectedRows = pricing.rows.filter(row => selected.has(row.id))
    if (selectedRows.length !== selected.size) return { ok: false, message: '所选模型或报价发生变化，请刷新后台页面重新选择。' }
    const snapshot = publicProjection({ ...pricing, rows: selectedRows }, conversion)
    storeLiveSnapshot({revision:randomUUID(),conversion,rows:selectedRows,last_error:null})
    audit(session.user.id, 'pricing.publish')
    return { ok: true, published_at: snapshot.published_at, count: snapshot.rows.length }
  })
  app.delete('/api/operating-pricing/publish', { preHandler: requireAdmin }, async request => {
    db.prepare('DELETE FROM public_pricing_live WHERE id=1').run()
    db.prepare('DELETE FROM public_pricing_snapshot WHERE id=1').run()
    audit(currentSession(request)!.user.id, 'pricing.unpublish')
    return { ok: true }
  })
}