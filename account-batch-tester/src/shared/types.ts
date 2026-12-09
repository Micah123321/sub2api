import type { UsagePlan } from './usage-plans.js'

export interface UsageCostLog { id: number; account_id: number; created_at: string; total_cost: number }
export interface PlusFiveHourDollarRow {
  estimate_source: 'logs' | 'default'
  used_percent_assumed: boolean
  used_percent: number | null
  cycle_start_at: string | null
  reset_at: string | null
  used_usd: number | null
  estimated_total_usd: number | null
  window_remaining_usd: number | null
  estimated_remaining_usd: number | null
  limited_by_7d: boolean
  weekly_remaining_unknown: boolean
  reason: string | null
}
export interface PlusFiveHourDollarUsage {
  defaulted_accounts: number
  assumed_unused_accounts: number
  covered_accounts: number
  estimable_accounts: number
  remaining_known_accounts: number
  unknown_accounts: number
  incomplete_accounts: number
  limited_by_7d_accounts: number
  weekly_remaining_unknown_accounts: number
  used_usd: number | null
  estimated_total_usd: number | null
  estimated_remaining_usd: number | null
}
export interface PlusDollarRow {
  plan_type?: UsagePlan
  estimate_source: 'logs' | 'default'
  used_percent_assumed: boolean
  account_id: number
  account_name: string
  five_hour: PlusFiveHourDollarRow
  used_7d_percent: number | null
  cycle_start_at: string | null
  reset_at: string | null
  used_usd: number | null
  estimated_total_usd: number | null
  estimated_remaining_usd: number | null
  reason: string | null
}
export interface PlusDollarUsage {
  remaining_known_accounts?: number
  defaulted_accounts: number
  assumed_unused_accounts: number
  five_hour: PlusFiveHourDollarUsage
  generated_at: string
  accounts: PlusDollarRow[]
  account_count: number
  covered_accounts: number
  estimable_accounts: number
  unknown_accounts: number
  incomplete_accounts: number
  used_usd: number | null
  estimated_total_usd: number | null
  estimated_remaining_usd: number | null
}

export interface UpstreamUser {
  id: number
  username: string
  email: string
  role: 'admin' | 'user'
  status: string
}

export interface Account {
  id: number
  name: string
  platform: string
  type: string
  status: 'active' | 'inactive' | 'error' | 'rate_limited'
  schedulable: boolean
  parent_account_id?: number | null
  proxy_id?: number | null
  concurrency?: number
  priority?: number
  rate_multiplier?: number
  load_factor?: number | null
  credentials?: Record<string, unknown>
  extra?: Record<string, unknown>
  error_message?: string | null
  groups?: Array<{ id: number; name: string }>
  group_ids?: number[]
}

export interface ProxyInfo {
  id: number
  name: string
  status: string
  protocol?: string
  account_count?: number
}

export interface RandomProxyBindResult {
  total: number
  target_count: number
  bound_count: number
  skipped_count: number
  failed_count: number
  failures: Array<{ account_id: number; account_name: string; message: string }>
}

export interface BulkAccountUpdatePayload {
  account_ids?: number[]
  filters?: AccountFilters
  name?: string
  proxy_id?: number | null
  concurrency?: number
  priority?: number
  rate_multiplier?: number
  load_factor?: number | null
  status?: 'active' | 'inactive' | 'error'
  schedulable?: boolean
  group_ids?: number[]
  credentials?: Record<string, unknown>
  extra?: Record<string, unknown>
  upstream_billing_probe_enabled?: boolean
  confirm_mixed_channel_risk?: boolean
}
export interface BulkAccountUpdateResult {
  success: number
  failed: number
  success_ids?: number[]
  failed_ids?: number[]
  long_context_inherited_count?: number
  results: Array<{ account_id: number; success: boolean; error?: string }>
}

export interface PaginatedResponse<T> {
  items: T[]
  total: number
  page: number
  page_size: number
  pages: number
}

export interface AccountFilters {
  platform?: string
  type?: string
  status?: string
  group?: string
  proxy?: string
  codex_plan?: string
  search?: string
}

export interface ManagedUser extends UpstreamUser {
  balance: number
  frozen_balance?: number
  concurrency?: number
  rpm_limit?: number
  created_at?: string
  updated_at?: string
  last_active_at?: string | null
  current_concurrency?: number
}

export interface AgentManagedUser extends ManagedUser {
  agent_enabled: boolean
  bound_agent_id?: number | null
  bound_agent_email?: string | null
  binding_count: number
}

export interface AgentBindingView {
  agent: AgentManagedUser
  users: AgentManagedUser[]
}

export interface BalanceHistoryItem {
  id: number
  code: string
  type: string
  value: number
  status: string
  used_by: number | null
  used_at: string | null
  created_at: string
  notes?: string
  user?: { id: number; email: string } | null
}
export interface BalanceHistoryResponse extends PaginatedResponse<BalanceHistoryItem> { total_recharged: number }

export interface ModelStat {
  model: string
  requests: number
  input_tokens: number
  output_tokens: number
  cache_creation_tokens: number
  cache_read_tokens: number
  total_tokens: number
  cost: number
  actual_cost: number
  account_cost?: number
}
export interface ModelStatsResponse { models: ModelStat[]; start_date: string; end_date: string }

export interface AgentUserUsageStats {
  user_id: number
  today_actual_cost: number
  total_actual_cost: number
  by_platform?: Array<{ platform: string; today_actual_cost: number; total_actual_cost: number }>
}
export interface AgentPortalAdminAuthStatus {
  configured: boolean
  email?: string
  user?: UpstreamUser
  updated_at?: string
  token_expires_at?: number
}

export interface FreeAutoActiveStatus {
  enabled: boolean
  running: boolean
  interval_ms: number
  cooldown_ms: number
  model: string
  context_chars: number
  last_started_at: string | null
  last_finished_at: string | null
  next_run_at: string | null
  scanned_count: number
  matched_count: number
  cooldown_skipped_count: number
  success_count: number
  failed_count: number
  skipped_reason: string | null
  last_error: string | null
  failures: Array<{ account_id: number; account_name: string; message: string }>
}

export interface PlusModelUsage {
  generated_at: string
  start_date: string
  end_date: string
  timezone: string
  account_count: number
  totals: ModelStat
  models: Array<ModelStat & { request_share: number; token_share: number; cost_share: number }>
}

export interface PlusUsageSchedulingHint {
  reason: 'expiry_priority' | 'zero_usage_priority' | 'reset_priority' | 'headroom_priority' | 'balanced' | 'waiting_data' | 'window_exhausted' | 'unavailable'
  remaining_percent: number | null
  expires_at?: string
  expiry_source?: 'subscription' | 'name_estimate'
}

export interface PlusUsageRefreshResult {
  account_id: number
  ok: boolean
  usage_snapshot_persisted: boolean
  rate_limit_cleared: boolean
}

export interface DotUsageWindow {
  total_tokens?: number
  unclassified_requests?: number
  requests: number
  input_tokens: number
  output_tokens: number
  cost_usd: number
}
export interface AccountDotUsage { five_hour: DotUsageWindow; seven_day: DotUsageWindow; normal?: { five_hour: DotUsageWindow; seven_day: DotUsageWindow } }
export type DotMode = 'normal' | 'manual_dot' | 'auto_dot'
export type DotFallbackReason = '7d_exhausted' | '5h_pool_pressure'

export interface PlusUsageAccountRow {
  five_hour_limit?: 'present' | 'weekly_only' | 'absent' | 'unknown'
  mode?: DotMode
  reason?: DotFallbackReason | null
  dot_usage?: AccountDotUsage | null
  plan_type?: UsagePlan
  account_id: number
  account_name: string
  status: string
  schedulable: boolean
  used_5h_percent: number | null
  used_7d_percent: number | null
  reset_5h_at: string | null
  reset_7d_at: string | null
  predicted_exhaustion_hours: number | null
  predicted_exhaustion_at: string | null
  burn_rate_per_hour: number | null
  prediction_state?: 'missing_data' | 'warming_up' | 'no_consumption' | 'before_reset' | 'reset_first' | 'exhausted'
  scheduling?: PlusUsageSchedulingHint
}

export interface PlusUsageTrendPoint {
  taken_at: string
  avg_used_7d_percent: number
  account_count: number
}

export interface PlusUsagePanel {
  plan_counts?: Record<UsagePlan, number>
  trend_by_plan?: Partial<Record<UsagePlan, PlusUsageTrendPoint[]>>
  generated_at: string
  total_accounts: number
  accounts_with_7d_data: number
  status_counts: { active: number; rate_limited: number; other: number }
  capacity_units: number
  used_units: number
  free_units: number
  utilization_percent: number
  avg_used_7d_percent: number
  avg_used_5h_percent: number
  reset_stats: {
    buckets: { lt24h: number; from24to48h: number; after48h: number; unknown: number }
    next_7d_reset_at: string | null
    last_7d_reset_at: string | null
    avg_hours_until_7d_reset: number | null
  }
  prediction: {
    mode: 'missing_data' | 'cycle_safe' | 'cycle_exhaust' | 'partial_data' | 'no_consumption'
    burn_rate_percent_per_hour: number | null
    hours_until_exhausted: number | null
    exhausted_at: string | null
    reset_at: string | null
    hours_until_reset: number | null
    buffer_hours: number | null
    full_cycle_usage_percent: number | null
    elapsed_hours: number | null
    accounted_accounts: number
    excluded_accounts?: number
    estimated_capacity_units?: number
    estimated_free_units?: number
    window_hours: number
  }
  trend: PlusUsageTrendPoint[]
  accounts: PlusUsageAccountRow[]
}

export interface PlusRateLimitRefreshStatus {
  enabled: boolean
  running: boolean
  interval_ms: number
  model: string
  last_started_at: string | null
  last_finished_at: string | null
  next_run_at: string | null
  scanned_count: number
  matched_count: number
  success_count: number
  failed_count: number
  skipped_reason: string | null
  last_error: string | null
  failures: Array<{ account_id: number; account_name: string; message: string }>
}

export interface AgentDashboard {
  agent: UpstreamUser
  users: AgentManagedUser[]
  usage: Record<string, AgentUserUsageStats>
  total_balance: number
  total_today_actual_cost: number
  total_actual_cost: number
}

export type PluginRole = 'admin' | 'agent'

export type JobStatus = 'queued' | 'running' | 'auth_required' | 'completed' | 'partial_failed' | 'failed' | 'cancelling' | 'cancelled'
export type JobItemStatus = 'pending' | 'running' | 'success' | 'account_invalid' | 'rate_limit_active' | 'business_failed' | 'http_failed' | 'timeout' | 'interrupted' | 'cancelled'

export interface JobHistoryQuery { page: number; page_size: number }

export interface TestJob {
  id: string
  status: JobStatus
  concurrency: number
  total: number
  success_count: number
  failed_count: number
  cancelled_count: number
  cancel_requested: boolean
  filter_snapshot: AccountFilters | null
  created_at: string
  started_at: string | null
  finished_at: string | null
}

export interface TestJobItem {
  id: number
  job_id: string
  account_id: number
  account_name: string
  platform: string
  account_type: string
  status: JobItemStatus
  attempts: number
  success: boolean | null
  latency_ms: number | null
  message: string | null
  error_type: string | null
  started_at: string | null
  finished_at: string | null
}

export type JobItemFilter = 'all' | 'success' | 'account_invalid' | 'rate_limit_active' | 'other_failed' | 'pending' | 'cancelled' | 'done'
export interface JobCounts {
  success: number
  account_invalid: number
  rate_limit_active: number
  other_failed: number
  failed: number
  pending: number
  cancelled: number
  done: number
}
export interface JobDetailQuery { page?: number; page_size?: number; filter?: JobItemFilter }
export interface JobDetail extends TestJob {
  items: TestJobItem[]
  counts: JobCounts
  page?: number
  page_size?: number
  pages?: number
  filtered_total?: number
  filter?: JobItemFilter
}
export interface SessionInfo { authenticated: boolean; user?: UpstreamUser; plugin_role?: PluginRole; is_agent?: boolean }
export interface LoginChallenge { requires_2fa: true; challenge_id: string; user_email_masked?: string }
export interface PublicLoginSettings {
  turnstile_enabled: boolean
  turnstile_site_key: string
  tencent_captcha_enabled?: boolean
  tencent_captcha_app_id?: string
  tencent_captcha_region?: string
  aliyun_captcha_enabled?: boolean
  aliyun_captcha_scene_id?: string
  aliyun_captcha_prefix?: string
  aliyun_captcha_region?: string
}
