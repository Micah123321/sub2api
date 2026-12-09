import { flushPromises, shallowMount } from '@vue/test-utils'
import { defineComponent } from 'vue'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import type { Account } from '@/types'
import CreateAccountModal from '../CreateAccountModal.vue'
import EditAccountModal from '../EditAccountModal.vue'

const { update, importCodexSession, createOpenAICodexPAT } = vi.hoisted(() => ({
  update: vi.fn(), importCodexSession: vi.fn(), createOpenAICodexPAT: vi.fn()
}))
vi.mock('@/api/admin', () => ({ adminAPI: {
  accounts: { update, importCodexSession, createOpenAICodexPAT },
  settings: {
    getSettings: vi.fn().mockResolvedValue({}),
    getWebSearchEmulationConfig: vi.fn().mockResolvedValue({ enabled: false, providers: [] })
  },
  tlsFingerprintProfiles: { list: vi.fn().mockResolvedValue([]) }
} }))
vi.mock('@/stores/app', () => ({ useAppStore: () => ({ showError: vi.fn(), showSuccess: vi.fn(), showInfo: vi.fn() }) }))
vi.mock('@/stores/auth', () => ({ useAuthStore: () => ({ isSimpleMode: true }) }))
vi.mock('vue-i18n', async () => ({
  ...await vi.importActual<typeof import('vue-i18n')>('vue-i18n'),
  useI18n: () => ({ t: (key: string) => key })
}))

const flow = defineComponent({
  name: 'OAuthAuthorizationFlow', data: () => ({ inputMethod: 'manual' }),
  methods: { reset() {} }, emits: ['import-codex-session', 'import-codex-pat'], template: '<div />'
})
const global = { stubs: {
  BaseDialog: { props: ['show'], template: '<div v-if="show"><slot /><slot name="footer" /></div>' },
  Toggle: false, OAuthAuthorizationFlow: flow
} }
const props = { show: true, groups: [], proxies: [] }
const account = {
  id: 901, name: 'Dot fixture', platform: 'openai', type: 'oauth', status: 'active',
  concurrency: 1, priority: 1, rate_multiplier: 1, group_ids: [], proxy_id: null,
  expires_at: null, auto_pause_on_expired: false,
  credentials: { compact_model_mapping: { demo: 'demo-compact' } },
  extra: { custom: 'preserve', openai_oauth_responses_websockets_v2_mode: 'ctx_pool', openai_compact_mode: 'force_on' }
} as Account
const editToggle = '[data-testid="edit-openai-dot-toggle"]'
const createToggle = '[data-testid="create-openai-dot-toggle"]'

async function openImport(toggleClicks: number) {
  const wrapper = shallowMount(CreateAccountModal, { props, global })
  expect(wrapper.find(createToggle).exists()).toBe(false)
  const openai = wrapper.findAll('button').find(button => button.text() === 'OpenAI')
  expect(openai).toBeDefined()
  await openai!.trigger('click')
  expect(wrapper.get(createToggle).attributes('aria-checked')).toBe('false')
  for (let i = 0; i < toggleClicks; i++) await wrapper.get(createToggle).trigger('click')
  await wrapper.get('#create-account-form input[type="text"]').setValue('Dot fixture')
  await wrapper.get('#create-account-form').trigger('submit.prevent')
  return wrapper
}

describe('OpenAI OAuth Dot toggle', () => {
  beforeEach(() => {
    update.mockReset().mockResolvedValue(account)
    importCodexSession.mockReset().mockResolvedValue({ created: 1, updated: 0, skipped: 0, failed: 0, errors: [], warnings: [] })
    createOpenAICodexPAT.mockReset().mockResolvedValue(account)
  })

  it('saves on and off and reloads the selection without losing independent settings', async () => {
    const wrapper = shallowMount(EditAccountModal, { props: { ...props, account }, global })
    try {
      expect(wrapper.get(editToggle).attributes('aria-checked')).toBe('false')
      for (const enabled of [true, false]) {
        await wrapper.get(editToggle).trigger('click')
        expect(wrapper.text().includes('admin.accounts.dot.compatibility')).toBe(enabled)
        await wrapper.get('#edit-account-form').trigger('submit.prevent')
        await flushPromises()
        const payload = update.mock.lastCall?.[1]
        expect(payload?.extra).toMatchObject({ ...account.extra, openai_dot_enabled: enabled })
        expect(payload?.credentials?.compact_model_mapping).toEqual(account.credentials?.compact_model_mapping)
        await wrapper.setProps({ show: false })
        await wrapper.setProps({ show: true, account: { ...account, extra: payload.extra } })
        expect(wrapper.get(editToggle).attributes('aria-checked')).toBe(String(enabled))
      }
    } finally { wrapper.unmount() }
  })

  it.each([
    { type: 'apikey' }, { type: 'setup-token' }, { parent_account_id: 7 },
    { credentials: { auth_mode: 'personalAccessToken' } }, { credentials: { auth_mode: 'agentIdentity' } }
  ] as const)('hides the edit switch for an ineligible account: %j', override => {
    const wrapper = shallowMount(EditAccountModal, {
      props: { ...props, account: { ...account, ...override, extra: { openai_dot_enabled: true } } }, global
    })
    try { expect(wrapper.find(editToggle).exists()).toBe(false) } finally { wrapper.unmount() }
  })

  it.each([[0, undefined], [1, true], [2, false]] as const)('imports after %i toggle clicks', async (clicks, enabled) => {
    const wrapper = await openImport(clicks)
    try {
      wrapper.getComponent(flow).vm.$emit('import-codex-session', 'fixture-session')
      await flushPromises()
      expect(importCodexSession).toHaveBeenCalledTimes(1)
      const { extra } = importCodexSession.mock.calls[0][0]
      if (enabled === undefined) expect(extra).not.toHaveProperty('openai_dot_enabled')
      else expect(extra.openai_dot_enabled).toBe(enabled)
    } finally { wrapper.unmount() }
  })

  it.each(['codex_pat', 'agent_identity'])('omits Dot when step two selects %s', async mode => {
    const wrapper = await openImport(1)
    try {
      const child = wrapper.getComponent(flow)
      await child.setData({ inputMethod: mode })
      if (mode === 'codex_pat') child.vm.$emit('import-codex-pat', 'fixture-pat')
      else child.vm.$emit('import-codex-session', '{"auth_mode":"agentIdentity"}')
      await flushPromises()
      const save = mode === 'codex_pat' ? createOpenAICodexPAT : importCodexSession
      expect(save).toHaveBeenCalledTimes(1)
      expect(save.mock.calls[0][0].extra).not.toHaveProperty('openai_dot_enabled')
    } finally { wrapper.unmount() }
  })
})
