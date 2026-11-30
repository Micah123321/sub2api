export interface PublicTransparency {
  collected_at: string
  stale: boolean
  timezone: string
  date: string
  capacity: {
    remaining_7d_percent: number | null
    used_5h_percent: number | null
    coverage_7d_percent: number | null
    coverage_5h_percent: number | null
    resets: { within_24h_percent: number | null; within_48h_percent: number | null; later_percent: number | null; unknown_percent: number | null }
    trend: Array<{ taken_at: string; used_7d_percent: number }>
  } | null
  activity: {
    requests: number
    total_tokens: number
    cache_hit_percent: number | null
    models: Array<{ model: string; request_share: number }>
  } | null
}
