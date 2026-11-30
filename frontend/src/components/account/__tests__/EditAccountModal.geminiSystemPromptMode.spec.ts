import { afterEach, describe, expect, it, vi } from 'vitest'
import { enableAutoUnmount, flushPromises, shallowMount } from '@vue/test-utils'
import type { Account } from '@/types'
import EditAccountModal from '../EditAccountModal.vue'

const { update } = vi.hoisted(() => ({ update: vi.fn().mockResolvedValue({}) }))
vi.mock('@/api/admin', () => ({
  adminAPI: {
    accounts: { update, checkMixedChannelRisk: vi.fn().mockResolvedValue({ has_risk: false }) },
    settings: {
      getWebSearchEmulationConfig: vi.fn().mockResolvedValue({}),
      getSettings: vi.fn().mockResolvedValue({})
    },
    tlsFingerprintProfiles: { list: vi.fn().mockResolvedValue([]) }
  }
}))
vi.mock('@/api/admin/accounts', () => ({ getAntigravityDefaultModelMapping: vi.fn() }))
vi.mock('@/stores/app', () => ({ useAppStore: () => ({ showError: vi.fn(), showSuccess: vi.fn() }) }))
vi.mock('@/stores/auth', () => ({ useAuthStore: () => ({ isSimpleMode: true }) }))
vi.mock('vue-i18n', async (original) => ({
  ...await original<typeof import('vue-i18n')>(),
  useI18n: () => ({ t: (key: string) => key })
}))

enableAutoUnmount(afterEach)
afterEach(() => update.mockClear())

const field = '[data-testid="gemini-system-prompt-mode"]'
function account(id: number, mode?: string, platform: Account['platform'] = 'antigravity') {
  return {
    id, name: 'Test account', platform, type: 'oauth', credentials: {},
    extra: { keep: 'unchanged', ...(mode ? { gemini_system_prompt_mode: mode } : {}) },
    priority: 1, concurrency: 1, status: 'active', group_ids: []
  } as Account
}

function open(value: Account) {
  return shallowMount(EditAccountModal, {
    props: { show: true, account: value, groups: [], proxies: [] },
    global: { stubs: {
      BaseDialog: { props: ['show'], template: '<div v-if="show"><slot /></div>' },
      Select: {
        props: ['modelValue', 'options'], emits: ['update:modelValue'],
        template: `<select :value="modelValue" @change="$emit('update:modelValue', $event.target.value)">
          <option v-for="option in options" :key="option.value" :value="option.value">{{ option.label }}</option>
        </select>`
      }
    } }
  })
}

describe('Antigravity Gemini system instruction mode', () => {
  it.each(['inherit', 'legacy', 'native_prefix', 'native_history'])('saves %s without dropping other extra fields', async (mode) => {
    const wrapper = open(account(1, 'legacy'))
    const select = wrapper.get<HTMLSelectElement>(field)
    expect(select.element.value).toBe('legacy')
    expect(Array.from(select.element.options, option => option.value)).toEqual(['inherit', 'legacy', 'native_prefix', 'native_history'])
    await select.setValue(mode)
    await wrapper.get('form').trigger('submit')
    await flushPromises()
    expect(update).toHaveBeenCalledWith(1, expect.objectContaining({
      extra: expect.objectContaining({ keep: 'unchanged', gemini_system_prompt_mode: mode })
    }))
  })

  it('reloads the saved setting on account switches and discards unsaved edits on reopen', async () => {
    const wrapper = open(account(1))
    const select = () => wrapper.get<HTMLSelectElement>(field)
    expect(select().element.value).toBe('inherit')
    await wrapper.setProps({ account: account(2, 'native_history') })
    expect(select().element.value).toBe('native_history')
    await select().setValue('native_prefix')
    await wrapper.setProps({ show: false })
    await wrapper.setProps({ show: true })
    expect(select().element.value).toBe('native_history')
    await wrapper.setProps({ account: account(3, 'unknown') })
    expect(select().element.value).toBe('inherit')
    await wrapper.setProps({ account: account(4, undefined, 'gemini') })
    expect(wrapper.find(field).exists()).toBe(false)
    await wrapper.get('form').trigger('submit')
    await flushPromises()
    expect(update).toHaveBeenCalledOnce()
    expect(update.mock.calls[0][1].extra ?? {}).not.toHaveProperty('gemini_system_prompt_mode')
  })
})
