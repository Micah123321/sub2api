import type { PlusUsageAccountRow } from '../shared/types.js'
import { usageCapacityWeight } from '../shared/plus-dollar-estimates.js'

type UsageRow = Pick<PlusUsageAccountRow, 'used_5h_percent' | 'used_7d_percent' | 'plan_type'>

export function aggregatePlusUsage(rows: UsageRow[], weighted = false) {
  const with7d = rows.filter(row => row.used_7d_percent !== null)
  const with5h = rows.filter(row => row.used_5h_percent !== null && (row.used_7d_percent === null || row.used_7d_percent < 100))
  const summarize = (window: '5h' | '7d', samples: UsageRow[]) => {
    const weight = (row: UsageRow) => weighted ? usageCapacityWeight(row.plan_type, window) : 1
    const used = samples.reduce((sum, row) => sum + (window === '5h' ? row.used_5h_percent! : row.used_7d_percent!) * weight(row), 0)
    const capacity = samples.reduce((sum, row) => sum + 100 * weight(row), 0)
    return { window, account_count: samples.length, used_units: used, capacity_units: capacity,
      used_percent: capacity > 0 ? used / capacity * 100 : null }
  }
  return { fiveHour: summarize('5h', with5h), sevenDay: summarize('7d', with7d) }
}
