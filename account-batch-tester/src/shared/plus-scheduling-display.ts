import type { PlusUsageAccountRow, PlusUsageSchedulingHint } from './types.js'

const DAY = 86_400_000
export type PlusSchedulingTone = 'muted' | 'accent' | 'warning'
export interface PlusSchedulingDisplay { label: string; tone: PlusSchedulingTone }

const labels: Record<PlusUsageSchedulingHint['reason'], string> = {
  expiry_priority: '常规分配', zero_usage_priority: '7d 未使用，优先刷新',
  reset_priority: '临近重置可优先', headroom_priority: '同周期余量优先', balanced: '常规分配',
  waiting_data: '等待有效数据', window_exhausted: '当前窗口已用尽', unavailable: '暂不参与'
}

// Urgency is a display hint; the gateway continues to rank by the actual expiry date.
export function plusSchedulingDisplay(row: PlusUsageAccountRow, now: number, enabled: boolean | null): PlusSchedulingDisplay {
  const reason = row.scheduling?.reason ?? 'waiting_data'
  let label = labels[reason]
  let tone: PlusSchedulingTone = ['zero_usage_priority', 'reset_priority', 'headroom_priority'].includes(reason) ? 'accent' : 'muted'
  if (reason === 'expiry_priority') {
    const expiry = row.scheduling?.expires_at ? Date.parse(row.scheduling.expires_at) : NaN
    const remaining = expiry - now
    if (!Number.isFinite(expiry) || remaining <= 0) {
      label = '到期信息待刷新'
    } else if (remaining <= 3 * DAY) {
      label = '即将到期，优先使用'
      tone = 'warning'
    } else if (remaining <= 7 * DAY) {
      label = '临近到期'
      tone = 'accent'
    } else if (row.used_7d_percent === 0) {
      label = labels.zero_usage_priority
      tone = 'accent'
    } else {
      const reset = row.reset_7d_at ? Date.parse(row.reset_7d_at) : NaN
      if (reset > now && reset <= now + DAY) {
        label = labels.reset_priority
        tone = 'accent'
      }
    }
  }
  if (enabled !== true && !['waiting_data', 'window_exhausted', 'unavailable'].includes(reason)) {
    return { label: enabled === false ? '调度未开启' : '调度状态待确认', tone: 'muted' }
  }
  return { label, tone }
}
