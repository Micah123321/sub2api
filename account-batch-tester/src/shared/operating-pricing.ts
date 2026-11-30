// All displayed token prices are USD per million tokens; request prices are USD per request.
export interface OperatingPriceItem {
  key: string
  label: string
  reference_note?: string
  unit: '百万 tokens' | '次' | '张'
  site_usd: number | null
  official_usd: number | null
}
export interface OperatingPriceRow {
  id: string
  group_id: number
  group_name: string
  channel_name: string
  platform: string
  model: string
  billing_model: string
  billing_mode: string
  tier: string
  public_condition?: string
  group_multiplier: number
  time_multiplier: number
  peak_multiplier: number
  effective_multiplier: number
  source: string
  notes: string[]
  items: OperatingPriceItem[]
}
export interface OperatingPricingResponse {
  fetched_at: string
  incomplete?: boolean
  rows: OperatingPriceRow[]
  groups?: { id: number; name: string; status: string; platform: string; model_count: number }[]
  warnings: string[]
  official_source: string
}
export interface RechargeConversion { recharge_cny: number; credit_usd: number; usd_cny: number }
export function validConversion(value: RechargeConversion): boolean {
  return [value.recharge_cny, value.credit_usd, value.usd_cny].every(n => typeof n === 'number' && Number.isFinite(n) && n > 0)
}
export function convertPrice(site: number | null, official: number | null, multiplier: number, conversion: RechargeConversion) {
  if (!validConversion(conversion) || !Number.isFinite(multiplier) || multiplier < 0) return { actual_cny: null, official_cny: null, discount: null }
  const finite = (value: number | null) => value !== null && Number.isFinite(value) ? value : null
  const actual = finite(site !== null && Number.isFinite(site) && site >= 0 ? site * multiplier * (conversion.recharge_cny / conversion.credit_usd) : null)
  const reference = finite(official !== null && Number.isFinite(official) && official >= 0 ? official * conversion.usd_cny : null)
  return { actual_cny: actual, official_cny: reference, discount: finite(actual !== null && reference !== null && reference > 0 ? actual / reference * 10 : null) }
}
