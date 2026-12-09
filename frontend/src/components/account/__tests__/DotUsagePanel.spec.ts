import { describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { createI18n } from 'vue-i18n'
import AccountUsageCell from '../AccountUsageCell.vue'
import DotUsagePanel from '../DotUsagePanel.vue'
import UsageProgressBar from '../UsageProgressBar.vue'
import type { Account, AccountUsageInfo, DotUsageInfo, UsageProgress } from '@/types'
import admin from '@/i18n/locales/en/admin/accounts'

const { getUsage } = vi.hoisted(() => ({ getUsage: vi.fn() }))
vi.mock('@/api/admin', () => ({ adminAPI: { accounts: { getUsage } } }))

const dotMessages = Object.fromEntries(Object.entries(admin.accounts.dot).map(([key, value]) => [key, () => value]))
const i18n = createI18n({ legacy: false, locale: 'en', messages: { en: { admin: { accounts: { dot: dotMessages } }, common: { loading: () => 'Loading', error: () => 'Error' } } } })
const global = { plugins: [i18n] }
const progress = (utilization: number): UsageProgress => ({ utilization, resets_at: null, remaining_seconds: 0 })
const snapshot: DotUsageInfo = { source: 'dot', quota_scope: 'unknown', fetched_at: '2026-03-01T12:00:00Z', limits: [] }

describe('Dot usage', () => {
  it('distinguishes missing data, an empty response, and an error', async () => {
    const wrapper = mount(DotUsagePanel, { global })
    expect(wrapper.text()).toContain('No usage windows reported')
    expect(wrapper.findComponent(UsageProgressBar).exists()).toBe(false)
    expect(wrapper.find('time').exists()).toBe(false)
    await wrapper.setProps({ usage: snapshot })
    expect(wrapper.text()).toContain('Quota sharing is unknown')
    expect(wrapper.get('time').attributes('datetime')).toBe(snapshot.fetched_at)
    await wrapper.setProps({ usage: { ...snapshot, error: 'upstream unavailable' } })
    expect(wrapper.text()).toContain('upstream unavailable')
    expect(wrapper.text()).not.toContain('No usage windows reported')
    expect(wrapper.text()).not.toContain('0%')
    wrapper.unmount()
  })

  it('renders actual limits, both percentage endpoints and shared quota without assuming durations', () => {
    const wrapper = mount(DotUsagePanel, { global, props: { usage: { ...snapshot, quota_scope: 'shared', limits: [
      { id: 'dot-limit', name: 'Cloud tasks', primary: progress(0), secondary: progress(100) },
      { id: 'empty-limit', name: '' }
    ] } } })
    expect(wrapper.text()).toContain('Quota is shared with the account')
    expect(wrapper.text()).toContain('Cloud tasks')
    expect(wrapper.text()).toContain('dot-limit')
    const bars = wrapper.findAllComponents(UsageProgressBar)
    expect(bars.map(bar => bar.props('utilization'))).toEqual([0, 100])
    expect(bars[0].text()).toContain('0%')
    expect(bars[1].text()).toContain('100%')
    expect(wrapper.text()).toContain('empty-limit')
    expect(wrapper.text()).toContain('No windows reported for this limit')
    wrapper.unmount()
  })

  it('uses the existing forced usage request without mounting the Codex query/reset controls', async () => {
    vi.stubGlobal('matchMedia', () => ({ matches: true, addEventListener() {}, removeEventListener() {} }))
    const account = { id: 901, platform: 'openai', type: 'oauth', extra: { openai_dot_enabled: true } } as Account
    const batchedUsage: AccountUsageInfo = { updated_at: null, five_hour: progress(91), seven_day: null, seven_day_sonnet: null, dot: snapshot }
    getUsage.mockReset().mockResolvedValue({ ...batchedUsage, dot: { ...snapshot, quota_scope: 'shared' } })
    const wrapper = mount(AccountUsageCell, {
      global: { ...global, stubs: { OpenAIQuotaResetCell: true } },
      props: { account, requestBatchedUsage: vi.fn(), batchedUsage }
    })
    try {
      expect(wrapper.findComponent({ name: 'OpenAIQuotaResetCell' }).exists()).toBe(false)
      expect(wrapper.text()).not.toContain('91%')
      await wrapper.get('button[aria-label="Refresh Dot usage"]').trigger('click')
      await flushPromises()
      expect(getUsage).toHaveBeenCalledTimes(1)
      expect(getUsage).toHaveBeenCalledWith(account.id, 'active', true)
      expect(wrapper.text()).toContain('Quota is shared with the account')
    } finally {
      wrapper.unmount()
      vi.unstubAllGlobals()
    }
  })
})
