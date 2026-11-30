import type { PublicPriceRow } from './public-pricing.js'
export type DeepSeekPeriod = 'current' | 'peak' | 'offpeak'
export const DEEPSEEK_REFERENCE_SOURCE = 'https://api-docs.deepseek.com/quick_start/pricing'
// Verified against the official pricing table on 2026-09-13. USD / million tokens.
export function deepSeekFamily(model: string): 'flash' | 'pro' | null {
  const name=model.toLowerCase().split('/').pop() ?? ''
  if(['deepseek-flash','deepseek-v4-flash','deepseek-v4-flash-vision-exp','deepseek-v4.1-flash'].includes(name)) return 'flash'
  if(['deepseek-v4-pro','deepseek-v4-pro-0813'].includes(name)) return 'pro'
  return null
}
export function deepSeekPeriod(now: Date): 'peak' | 'offpeak' {
  const day=now.getUTCDay(); const minutes=now.getUTCHours()*60+now.getUTCMinutes()
  return day>=1 && day<=5 && ((minutes>=60&&minutes<240)||(minutes>=360&&minutes<600)) ? 'peak' : 'offpeak'
}
export function withDeepSeekReference(row: PublicPriceRow, selected: DeepSeekPeriod, now: Date): PublicPriceRow {
  const family=deepSeekFamily(row.model)
  if(!family) return row
  const period=selected==='current' ? deepSeekPeriod(now) : selected
  const prices:Record<string,number>=family==='flash' ? {input:0.3,output:1.2,cache_read:0.006} : {input:1.32,output:3.96,cache_read:0.044}
  // Reuse the publication's conversion rate without exposing recharge settings.
  let rate: number | null=null
  for(const item of row.items) {
    if(item.reference_usd && item.reference_usd>0) {
      if(item.reference_cny!=null && item.reference_cny>0) rate=item.reference_cny/item.reference_usd
      else if(item.discount!=null && item.discount>0 && item.price_cny!=null && item.price_cny>0) rate=item.price_cny*10/item.discount/item.reference_usd
    }
    if(rate!==null && Number.isFinite(rate) && rate>0) break
    rate=null
  }
  return {...row,items:row.items.map(item=>{
    if(!['input','output','cache_read','cache_write'].includes(item.key)) return item
    const usd=prices[item.key]===undefined ? null : prices[item.key]!*(period==='peak'?1:0.5)
    const cny=usd!==null&&rate!==null ? usd*rate : null
    return {...item,reference_usd:usd,reference_cny:cny,discount:cny!==null&&cny>0&&item.price_cny!==null ? item.price_cny/cny*10 : null}
  })}
}
