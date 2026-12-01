import { describe, expect, it } from 'vitest'
import type { PlusUsageAccountRow, PlusUsageSchedulingHint } from '../src/shared/types.js'
import { plusSchedulingDisplay } from '../src/shared/plus-scheduling-display.js'

const now = Date.parse('2026-11-14T19:20:00+08:00')
const day = 86_400_000
const row = (days: number, patch: Partial<PlusUsageAccountRow> = {}): PlusUsageAccountRow => ({
 account_id: 1, account_name: 'Plus fixture', status: 'active', schedulable: true,
 used_5h_percent: 0, used_7d_percent: 6, reset_5h_at: null,
 reset_7d_at: new Date(now + 4 * day).toISOString(), predicted_exhaustion_hours: null,
 predicted_exhaustion_at: null, burn_rate_per_hour: null,
 scheduling: { reason: 'expiry_priority', remaining_percent: 94, expires_at: new Date(now + days * day).toISOString(), expiry_source: 'subscription' }, ...patch
})

describe('Plus account scheduling urgency display', () => {
 it.each([0.001, 1, 3])('emphasizes an expiry within three days: %s', days => {
  expect(plusSchedulingDisplay(row(days), now, true)).toEqual({ label: '即将到期，优先使用', tone: 'warning' })
 })
 it.each([3 + 1 / day, 5, 7])('distinguishes the next seven days from urgent expiry: %s', days => {
  expect(plusSchedulingDisplay(row(days), now, true)).toEqual({ label: '临近到期', tone: 'accent' })
 })
 it.each([7 + 1 / day, 10, 30])('keeps later expiries neutral: %s', days => {
  expect(plusSchedulingDisplay(row(days), now, true)).toEqual({ label: '常规分配', tone: 'muted' })
 })
 it('preserves useful zero-use and near-reset hints for later subscriptions', () => {
  expect(plusSchedulingDisplay(row(20, { used_7d_percent: 0 }), now, true)).toEqual({ label: '7d 未使用，优先刷新', tone: 'accent' })
  expect(plusSchedulingDisplay(row(20, { reset_7d_at: new Date(now + day).toISOString() }), now, true)).toEqual({ label: '临近重置可优先', tone: 'accent' })
  expect(plusSchedulingDisplay(row(20, { reset_7d_at: new Date(now).toISOString() }), now, true).label).toBe('常规分配')
 })
 it('keeps expiry urgency ahead of secondary zero-use reminders', () => {
  expect(plusSchedulingDisplay(row(2, { used_7d_percent: 0 }), now, true).tone).toBe('warning')
 })
 it.each([false, null])('suppresses emphasis while the scheduler is disabled or unknown: %s', enabled => {
  for (const days of [1, 5, 20]) expect(plusSchedulingDisplay(row(days, { used_7d_percent: 0 }), now, enabled)).toEqual({ label: enabled === false ? '调度未开启' : '调度状态待确认', tone: 'muted' })
 })
 it.each(['waiting_data', 'window_exhausted', 'unavailable'] as const)('keeps ineligible state ahead of date emphasis: %s', reason => {
  const account = row(1); account.scheduling!.reason = reason
  expect(plusSchedulingDisplay(account, now, true).tone).toBe('muted')
  expect(plusSchedulingDisplay(account, now, true).label).not.toContain('优先')
 })
 it.each([undefined, 'bad', new Date(now).toISOString(), new Date(now - 1).toISOString()])('does not promote invalid or expired information: %s', expires_at => {
  const account = row(2); account.scheduling!.expires_at = expires_at
  expect(plusSchedulingDisplay(account, now, true)).toEqual({ label: '到期信息待刷新', tone: 'muted' })
 })
 it('uses identical reminder levels for verified and estimated expiry dates', () => {
  const account = row(5); account.scheduling!.expiry_source = 'name_estimate'
  expect(plusSchedulingDisplay(account, now, true)).toEqual(plusSchedulingDisplay(row(5), now, true))
 })
 it('preserves other server reasons without mutating account data', () => {
  for (const reason of ['zero_usage_priority','reset_priority','headroom_priority','balanced'] as PlusUsageSchedulingHint['reason'][]) {
   const account = row(20); account.scheduling!.reason=reason; const before = structuredClone(account)
   const display = plusSchedulingDisplay(account, now, true)
   expect(display.label.length).toBeGreaterThan(0); expect(account).toEqual(before)
  }
 })
 it('refreshes urgency after the clock crosses a reminder boundary', () => {
  const account = row(7.5)
  expect(plusSchedulingDisplay(account, now, true).label).toBe('常规分配')
  expect(plusSchedulingDisplay(account, now + day, true).label).toBe('临近到期')
  expect(plusSchedulingDisplay(account, now + 5 * day, true).tone).toBe('warning')
 })
})
