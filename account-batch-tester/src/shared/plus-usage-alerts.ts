export const PLUS_USAGE_ALERT_THRESHOLD = 95
export const PLUS_USAGE_ALERT_COOLDOWN_MS = 60 * 60 * 1000

export interface PlusUsageTestEmailResult {
  sent_at: string
  recipient_email: string
  message: string
}

export interface PlusUsageAlert {
  window: '5h' | '7d'
  used_percent: number
  account_count: number
  used_units: number
  capacity_units: number
}

export interface PlusUsageAlertStatus {
  enabled: boolean
  running: boolean
  interval_ms: number
  threshold_percent: number
  reminder_cooldown_ms: number
  recipient_email: string | null
  last_checked_at: string | null
  last_sent_at: string | null
  last_test_sent_at: string | null
  test_email_cooldown_seconds: number
  next_run_at: string | null
  scanned_count: number
  matched_windows: number
  sent_windows: number
  last_error: string | null
}
