export interface PublicPriceItem {
  key: string
  label: string
  reference_note?: string
  unit: '百万 tokens' | '次' | '张'
  price_cny: number | null
  reference_usd: number | null
  reference_cny?: number | null
  discount: number | null
}
export interface PublicPriceRow {
  id: string
  model: string
  plan: string
  plan_name?: string
  multiplier?: number | null
  condition: string
  items: PublicPriceItem[]
}
export interface PublicPricingSnapshot {
  published_at: string | null
  rows: PublicPriceRow[]
}
