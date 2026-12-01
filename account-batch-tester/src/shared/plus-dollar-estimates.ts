import type { UsagePlan } from './usage-plans.js'

export const DEFAULT_PLUS_5H_TOTAL_USD = 15
export const DEFAULT_PLUS_7D_TOTAL_USD = 70
// Planning weights and conservative estimate caps, not limits on actual usage costs.
export const DEFAULT_TEAM_5H_TOTAL_USD = 70
export const DEFAULT_TEAM_7D_TOTAL_USD = 350

export function usageCapacityWeight(plan?: UsagePlan, window: '5h' | '7d' = '7d'): number {
  if (plan !== 'team' && plan !== 'business') return 1
  return window === '5h' ? DEFAULT_TEAM_5H_TOTAL_USD / DEFAULT_PLUS_5H_TOTAL_USD : DEFAULT_TEAM_7D_TOTAL_USD / DEFAULT_PLUS_7D_TOTAL_USD
}
