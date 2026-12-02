import { describe, it, expect } from 'vitest'
import type { Account } from '../src/shared/types.js'
import { currentCodexUsage, isUsagePanelAccount, codexPlan } from '../src/server/account-inspection.js'
const now = Date.parse('2026-12-03T00:00:00Z')
function fixture(plan = 'plus'): Account {
  return { id: 2977, name: 'fixture', platform: 'openai', type: 'oauth', status: 'active', schedulable: true,
    credentials: { plan_type: plan, codex_5h_used_percent: 50, codex_7d_used_percent: 100 },
    extra: { codex_5h_used_percent: null, codex_5h_reset_at: null, codex_5h_reset_after_seconds: null,
      codex_7d_used_percent: 0, codex_7d_reset_at: new Date(now + 604800000).toISOString(),
      codex_usage_updated_at: new Date(now).toISOString(), codex_primary_used_percent: 50,
      codex_primary_reset_after_seconds: 300, session_window_utilization: 0.5 } }
}
describe('quota refresh canonical observations', () => {
  it.each([0,100])('reads a weekly-only %s percent snapshot without stale five-hour fallback', used => {
    const item = fixture(); item.extra!.codex_7d_used_percent = used
    expect(currentCodexUsage(item,now)).toEqual({used5h:null,used7d:used,reset5hAt:null,reset7dAt:now+604800000})
  })
  it('removes a confirmed Free account with only a thirty-day window from the subscription panel', () => {
    const item = fixture('free'); item.extra!.codex_7d_used_percent=null; item.extra!.codex_7d_reset_at=null
    item.extra!.codex_secondary_used_percent=100; item.extra!.passive_usage_7d_utilization=1
    expect(codexPlan(item)).toBe('free'); expect(isUsagePanelAccount(item)).toBe(false)
    expect(currentCodexUsage(item,now)).toEqual({used5h:null,used7d:null,reset5hAt:null,reset7dAt:null})
  })
  it('accepts later gateway data and later credential plan changes over a stored older snapshot', () => {
    const item=fixture('team'); item.extra!.codex_quota_usage_snapshot={plan_type:'free',fetched_at:now/1000}
    item.extra!.codex_5h_used_percent=12; item.extra!.codex_5h_reset_at=new Date(now+3600000).toISOString()
    expect(codexPlan(item)).toBe('team'); expect(currentCodexUsage(item,now).used5h).toBe(12)
  })
  it('retains legacy fallback when canonical fields were never recorded', () => {
    const item=fixture(); item.extra={}
    expect(currentCodexUsage(item,now).used5h).toBe(50); expect(currentCodexUsage(item,now).used7d).toBe(100)
  })
})
