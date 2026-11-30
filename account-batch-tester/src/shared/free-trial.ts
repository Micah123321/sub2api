import type { AccountFilters } from './types.js'

export type TrialPlan = 'plus' | 'team'
export const TRIAL_PLAN_LABELS: Record<TrialPlan, string> = { plus: 'Plus', team: 'Team' }

export type TrialItemStatus = 'pending' | 'scanning' | 'eligible' | 'ineligible' | 'error' | 'skipped' | 'cancelled'
export interface TrialScanItem { account_id: number; account_name: string; status: TrialItemStatus; message: string; checked_at: string | null; campaign_id: string | null; offer_title: string | null }
export const DEFAULT_TRIAL_CONCURRENCY = 10
export const MAX_TRIAL_CONCURRENCY = 50
export interface TrialScanSettings { default_concurrency: number; max_concurrency: number }
export interface TrialScan { id: string; plan?: TrialPlan; status: 'running' | 'completed' | 'cancelled' | 'interrupted'; created_at: string; finished_at: string | null; concurrency?: number; total: number; processed: number; eligible: number; ineligible: number; errors: number; skipped: number; items: TrialScanItem[] }
export interface TrialSelection { plan?: TrialPlan; account_ids?: number[]; select_all: boolean; filters?: AccountFilters; concurrency?: number }
export interface TrialTokenExport { tokens: string[]; missing: string[]; total: number }
