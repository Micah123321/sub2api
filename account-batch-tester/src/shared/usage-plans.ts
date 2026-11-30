export type UsagePlan = 'plus' | 'team' | 'business'
export const USAGE_PLANS: UsagePlan[] = ['plus', 'team', 'business']
export const USAGE_PLAN_LABELS: Record<UsagePlan, string> = { plus: 'Plus', team: 'Team', business: 'Business' }
export function usagePlanLabel(plan?: UsagePlan): string { return USAGE_PLAN_LABELS[plan ?? 'plus'] }
