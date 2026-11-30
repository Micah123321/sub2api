import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'

import type { AdminUser } from '@/types'
import UsersView from '../UsersView.vue'
import UserPlatformQuotaCell from '@/components/user/UserPlatformQuotaCell.vue'
import { getBatchPlatformQuotas as requestBatchPlatformQuotas } from '@/api/admin/users'
import type { BatchPlatformQuotasResponse } from '@/api/admin/users'

const {
  listUsers,
  getBatchPlatformQuotas,
  getPlatformQuotas,
  apiPost,
  toggleStatus,
  deleteUser,
  showError,
  showSuccess,
  getAllGroups,
  getBatchUsersUsage,
  listEnabledDefinitions,
  getBatchUserAttributes
} = vi.hoisted(() => ({
  listUsers: vi.fn(),
  getBatchPlatformQuotas: vi.fn(),
  getPlatformQuotas: vi.fn(),
  apiPost: vi.fn(),
  toggleStatus: vi.fn(),
  deleteUser: vi.fn(),
  showError: vi.fn(),
  showSuccess: vi.fn(),
  getAllGroups: vi.fn(),
  getBatchUsersUsage: vi.fn(),
  listEnabledDefinitions: vi.fn(),
  getBatchUserAttributes: vi.fn()
}))

vi.mock('@/api/client', () => ({ apiClient: { post: apiPost } }))

vi.mock('@/api/admin', () => ({
  adminAPI: {
    users: {
      list: listUsers,
      getBatchPlatformQuotas,
      getPlatformQuotas,
      toggleStatus,
      delete: deleteUser
    },
    groups: {
      getAll: getAllGroups
    },
    dashboard: {
      getBatchUsersUsage
    },
    userAttributes: {
      listEnabledDefinitions,
      getBatchUserAttributes
    }
  }
}))

vi.mock('@/stores/app', () => ({
  useAppStore: () => ({
    showError,
    showSuccess
  })
}))

vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  return {
    ...actual,
    useI18n: () => ({
      t: (key: string, params?: { count?: number }) =>
        params?.count === undefined ? key : `${key}:${params.count}`
    })
  }
})

const createAdminUser = (overrides: Partial<AdminUser> = {}): AdminUser => ({
  id: 42,
  username: 'scoped-user',
  email: 'scoped@example.com',
  role: 'user',
  balance: 0,
  concurrency: 1,
  status: 'active',
  allowed_groups: [],
  balance_notify_enabled: false,
  balance_notify_threshold: null,
  balance_notify_extra_emails: [],
  created_at: '2026-04-17T00:00:00Z',
  updated_at: '2026-04-17T00:00:00Z',
  notes: '',
  last_active_at: '2026-04-16T02:00:00Z',
  last_used_at: '2026-04-17T02:00:00Z',
  current_concurrency: 0,
  ...overrides
})

const DataTableStub = {
  props: ['columns', 'data', 'selectedKeys'],
  emits: ['sort', 'update:selectedKeys'],
  template: `
    <div>
      <div data-test="columns">{{ columns.map(col => col.key).join(',') }}</div>
      <div data-test="row-order">{{ data.map(row => row.email).join(',') }}</div>
      <div data-test="row-state">{{ data.map(row => [row.id, row.status, row.current_concurrency].join(':')).join(',') }}</div>
      <div data-test="selected-keys">{{ (selectedKeys || []).join(',') }}</div>
      <button data-test="sort-last-used" @click="$emit('sort', 'last_used_at', 'desc')">sort</button>
      <button
        v-for="row in data"
        :key="'select-' + row.id"
        :data-test="'select-' + row.id"
        @click="$emit('update:selectedKeys', Array.from(new Set([...(selectedKeys || []), row.id])))"
      >
        select
      </button>
      <template v-for="col in columns" :key="col.key">
        <slot :name="'header-' + col.key" :column="col" />
      </template>
      <div v-for="row in data" :key="row.id">
        <slot name="cell-last_used_at" :value="row.last_used_at" :row="row" />
        <slot v-if="columns.some(col => col.key === 'balance_platform_quota')" name="cell-balance_platform_quota" :row="row" />
        <div :data-test="'actions-' + row.id"><slot name="cell-actions" :row="row" /></div>
      </div>
    </div>
  `
}

const PaginationStub = {
  emits: ['update:page'],
  template: '<button data-test="next-page" @click="$emit(\'update:page\', 2)">next</button>'
}

const BulkEditUserModalStub = {
  props: ['show', 'selectedIds'],
  emits: ['close', 'success'],
  template: `
    <div v-if="show" data-test="bulk-modal">
      <span data-test="bulk-modal-ids">{{ selectedIds.join(',') }}</span>
      <button data-test="bulk-success" @click="$emit('success', selectedIds.length)">success</button>
    </div>
  `
}

const mountUsersView = (renderQuotaCell = false) => mount(UsersView, {
  global: {
    stubs: {
      AppLayout: { template: '<div><slot /></div>' },
      TablePageLayout: {
        template: '<div><slot name="filters" /><slot name="table" /><slot name="pagination" /></div>'
      },
      DataTable: DataTableStub,
      Pagination: PaginationStub,
      ConfirmDialog: {
        props: ['show', 'message'],
        emits: ['confirm', 'cancel'],
        template: `<div v-if="show" data-test="delete-dialog">
          <span>{{ message }}</span>
          <button data-test="confirm-delete" @click="$emit('confirm')">confirm</button>
          <button data-test="cancel-delete" @click="$emit('cancel')">cancel</button>
        </div>`
      },
      EmptyState: true,
      GroupBadge: true,
      Select: true,
      UserAttributesConfigModal: true,
      UserConcurrencyCell: true,
      UserCreateModal: true,
      UserEditModal: true,
      BulkEditUserModal: true,
      UserPlatformQuotaModal: true,
      UserPlatformQuotaCell: renderQuotaCell ? false : {
        props: ['quotas', 'error'],
        template: '<span data-test="quota-values">{{ JSON.stringify(quotas) }}</span>'
      },
      UserApiKeysModal: true,
      UserAllowedGroupsModal: true,
      UserBalanceModal: true,
      UserBalanceHistoryModal: true,
      GroupReplaceModal: true,
      Icon: true,
      Teleport: true
    }
  }
})

const showQuotaColumn = () => {
  localStorage.setItem('user-column-settings-version', '3')
  localStorage.setItem('user-hidden-columns', JSON.stringify([
    'notes', 'groups', 'subscriptions', 'usage', 'concurrency',
    'usage_anthropic', 'usage_openai', 'usage_gemini', 'usage_antigravity'
  ]))
}

const getToggleStatusButton = (wrapper: ReturnType<typeof mountUsersView>, id: number) => {
  const button = wrapper
    .get(`[data-test="actions-${id}"]`)
    .findAll('button')
    .find((candidate) => /admin\.users\.(disable|enable)$/.test(candidate.text()))
  if (!button) throw new Error(`toggle status button not found for user ${id}`)
  return button
}

describe('admin UsersView', () => {
  beforeEach(() => {
    vi.useRealTimers()
    localStorage.clear()

    listUsers.mockReset()
    getBatchPlatformQuotas.mockReset()
    getPlatformQuotas.mockReset()
    apiPost.mockReset()
    getBatchPlatformQuotas.mockResolvedValue({ platform_quotas_by_user_id: {} })
    toggleStatus.mockReset()
    deleteUser.mockReset()
    showError.mockReset()
    showSuccess.mockReset()
    getAllGroups.mockReset()
    getBatchUsersUsage.mockReset()
    listEnabledDefinitions.mockReset()
    getBatchUserAttributes.mockReset()

    listUsers.mockResolvedValue({
      items: [createAdminUser()],
      total: 1,
      page: 1,
      page_size: 20,
      pages: 1
    })
    getAllGroups.mockResolvedValue([])
    getBatchUsersUsage.mockResolvedValue({ stats: {} })
    listEnabledDefinitions.mockResolvedValue([])
    getBatchUserAttributes.mockResolvedValue({ values: {} })
  })

  afterEach(() => {
    vi.useRealTimers()
    vi.restoreAllMocks()
  })

  it('does not request platform quotas while the column is hidden', async () => {
    vi.useFakeTimers()
    const wrapper = mountUsersView()
    await flushPromises()
    await vi.advanceTimersByTimeAsync(50)
    await flushPromises()
    expect(getBatchPlatformQuotas).not.toHaveBeenCalled()
    expect(getPlatformQuotas).not.toHaveBeenCalled()
    expect(apiPost).not.toHaveBeenCalled()
    wrapper.unmount()
  })

  it('loads the visible page quotas with one HTTP request and its AbortSignal', async () => {
    vi.useFakeTimers()
    showQuotaColumn()
    listUsers.mockResolvedValue({
      items: [createAdminUser(), createAdminUser({ id: 43 })],
      total: 2, page: 1, page_size: 20, pages: 1
    })
    const response: BatchPlatformQuotasResponse = { platform_quotas_by_user_id: { 42: [], 43: [] } }
    apiPost.mockResolvedValue({ data: response })
    getBatchPlatformQuotas.mockImplementation(requestBatchPlatformQuotas)
    const wrapper = mountUsersView()
    await flushPromises()
    await vi.advanceTimersByTimeAsync(50)
    await flushPromises()
    const signal = listUsers.mock.calls[0][3].signal
    expect(signal).toBeInstanceOf(AbortSignal)
    expect(getBatchPlatformQuotas).toHaveBeenCalledTimes(1)
    expect(getBatchPlatformQuotas).toHaveBeenCalledWith([42, 43], { signal })
    expect(apiPost).toHaveBeenCalledTimes(1)
    expect(apiPost).toHaveBeenCalledWith(
      '/admin/users/platform-quotas/batch', { user_ids: [42, 43] }, { signal }
    )
    expect(getPlatformQuotas).not.toHaveBeenCalled()
    expect(wrapper.findAll('[data-test="quota-values"]').map(cell => cell.text())).toEqual(['[]', '[]'])
    wrapper.unmount()
    expect(signal.aborted).toBe(true)
  })

  it('distinguishes quota errors from loading and empty quotas, then retries on refresh', async () => {
    vi.useFakeTimers()
    showQuotaColumn()
    vi.spyOn(console, 'error').mockImplementation(() => {})
    getBatchPlatformQuotas.mockRejectedValueOnce(new Error('quota batch failed'))
    let resolveRetry!: (value: BatchPlatformQuotasResponse) => void
    getBatchPlatformQuotas.mockImplementationOnce(() => new Promise(resolve => { resolveRetry = resolve }))
    const wrapper = mountUsersView(true)
    await flushPromises()
    expect(wrapper.findComponent(UserPlatformQuotaCell).text()).toBe('…')
    await vi.advanceTimersByTimeAsync(50)
    await flushPromises()
    expect(wrapper.findComponent(UserPlatformQuotaCell).text()).toBe('admin.users.platformQuota.loadFailed')
    expect(wrapper.findComponent(UserPlatformQuotaCell).props('quotas')).toBeUndefined()

    await wrapper.get('[title="common.refresh"]').trigger('click')
    await flushPromises()
    expect(wrapper.findComponent(UserPlatformQuotaCell).text()).toBe('…')
    await vi.advanceTimersByTimeAsync(50)
    expect(getBatchPlatformQuotas).toHaveBeenCalledTimes(2)
    resolveRetry({ platform_quotas_by_user_id: { 42: [] } })
    await flushPromises()
    expect(wrapper.findComponent(UserPlatformQuotaCell).text()).toBe('admin.users.platformQuota.cellNotConfigured')
    wrapper.unmount()
  })

  it.each(['page', 'column'])('ignores a late quota failure after a newer %s refresh', async (refresh) => {
    vi.useFakeTimers()
    showQuotaColumn()
    const logError = vi.spyOn(console, 'error').mockImplementation(() => {})
    listUsers.mockImplementation(async (page: number) => ({
      items: [createAdminUser({ id: page === 1 ? 42 : 43 })],
      total: 2, page, page_size: 20, pages: 2
    }))
    let rejectOld!: (reason: Error) => void
    getBatchPlatformQuotas.mockImplementationOnce(() => new Promise((_resolve, reject) => { rejectOld = reject }))
    getBatchPlatformQuotas.mockResolvedValueOnce({ platform_quotas_by_user_id: { 42: [], 43: [] } })
    const wrapper = mountUsersView(true)
    await flushPromises()
    await vi.advanceTimersByTimeAsync(50)
    const oldSignal = getBatchPlatformQuotas.mock.calls[0][1].signal
    if (refresh === 'page') {
      await wrapper.get('[data-test="next-page"]').trigger('click')
      await flushPromises()
      await vi.advanceTimersByTimeAsync(50)
    } else {
      await wrapper.get('[title="admin.users.columnSettings"]').trigger('click')
      const usageToggle = wrapper.findAll('button').find(button => button.text() === 'admin.users.columns.usage')!
      await usageToggle.trigger('click')
    }
    await flushPromises()
    expect(getBatchPlatformQuotas).toHaveBeenCalledTimes(2)
    expect(oldSignal.aborted).toBe(refresh === 'page')
    rejectOld(new Error('stale quota batch failed'))
    await flushPromises()
    expect(wrapper.findComponent(UserPlatformQuotaCell).props('quotas')).toEqual([])
    expect(wrapper.findComponent(UserPlatformQuotaCell).text()).toBe('admin.users.platformQuota.cellNotConfigured')
    expect(logError).not.toHaveBeenCalled()
    wrapper.unmount()
  })

  it('does not start requests or install global listeners after leaving during initialization', async () => {
    vi.useFakeTimers()
    showQuotaColumn()
    let resolveDefinitions!: (value: []) => void
    listEnabledDefinitions.mockImplementationOnce(() => new Promise(resolve => { resolveDefinitions = resolve }))
    const wrapper = mountUsersView()
    wrapper.unmount()
    const documentListener = vi.spyOn(document, 'addEventListener')
    const windowListener = vi.spyOn(window, 'addEventListener')
    resolveDefinitions([])
    await flushPromises()
    await vi.advanceTimersByTimeAsync(50)
    expect(listUsers).not.toHaveBeenCalled()
    expect(getAllGroups).not.toHaveBeenCalled()
    expect(getBatchPlatformQuotas).not.toHaveBeenCalled()
    expect(documentListener.mock.calls.filter(([event]) => event === 'click')).toEqual([])
    expect(windowListener.mock.calls.filter(([event]) => event === 'scroll')).toEqual([])
  })

  it('aborts the page request and skips deferred quota loading when leaving quickly', async () => {
    vi.useFakeTimers()
    showQuotaColumn()
    const wrapper = mountUsersView()
    await flushPromises()
    const signal = listUsers.mock.calls[0][3].signal
    wrapper.unmount()
    expect(signal.aborted).toBe(true)
    await vi.advanceTimersByTimeAsync(50)
    expect(getBatchPlatformQuotas).not.toHaveBeenCalled()
  })

  it('ignores an in-flight quota failure after unmount even if transport ignores abort', async () => {
    vi.useFakeTimers()
    showQuotaColumn()
    const logError = vi.spyOn(console, 'error').mockImplementation(() => {})
    let rejectBatch!: (reason: Error) => void
    getBatchPlatformQuotas.mockImplementationOnce(() => new Promise((_resolve, reject) => { rejectBatch = reject }))
    const wrapper = mountUsersView()
    await flushPromises()
    await vi.advanceTimersByTimeAsync(50)
    const signal = getBatchPlatformQuotas.mock.calls[0][1].signal
    wrapper.unmount()
    expect(signal.aborted).toBe(true)
    rejectBatch(new Error('unmounted quota batch failed'))
    await flushPromises()
    expect(logError).not.toHaveBeenCalled()
    expect(getBatchPlatformQuotas).toHaveBeenCalledTimes(1)
  })

  it('loads quotas once when the hidden column is enabled', async () => {
    vi.useFakeTimers()
    const wrapper = mountUsersView()
    await flushPromises()
    await vi.advanceTimersByTimeAsync(50)
    expect(getBatchPlatformQuotas).not.toHaveBeenCalled()
    await wrapper.get('[title="admin.users.columnSettings"]').trigger('click')
    const toggle = wrapper.findAll('button').find(button => button.text() === 'admin.users.columns.balancePlatformQuota')!
    await toggle.trigger('click')
    await flushPromises()
    expect(getBatchPlatformQuotas).toHaveBeenCalledTimes(1)
    expect(getBatchPlatformQuotas).toHaveBeenCalledWith(
      [42], { signal: listUsers.mock.calls[0][3].signal }
    )
    wrapper.unmount()
  })

  it('ignores a late quota response from the previous page even if transport ignores abort', async () => {
    vi.useFakeTimers()
    showQuotaColumn()
    listUsers.mockImplementation(async (page: number) => ({
      items: [createAdminUser({ id: page === 1 ? 42 : 43 })],
      total: 2, page, page_size: 20, pages: 2
    }))
    let resolveOld!: (value: BatchPlatformQuotasResponse) => void
    getBatchPlatformQuotas.mockImplementationOnce(() => new Promise(resolve => { resolveOld = resolve }))
    getBatchPlatformQuotas.mockResolvedValueOnce({ platform_quotas_by_user_id: { 43: [] } })
    const wrapper = mountUsersView()
    await flushPromises()
    await vi.advanceTimersByTimeAsync(50)
    const oldSignal = getBatchPlatformQuotas.mock.calls[0][1].signal
    await wrapper.get('[data-test="next-page"]').trigger('click')
    await flushPromises()
    await vi.advanceTimersByTimeAsync(50)
    await flushPromises()
    expect(oldSignal.aborted).toBe(true)
    expect(getBatchPlatformQuotas).toHaveBeenCalledTimes(2)
    expect(wrapper.get('[data-test="quota-values"]').text()).toBe('[]')
    resolveOld({ platform_quotas_by_user_id: { 42: [] } })
    await flushPromises()
    expect(wrapper.get('[data-test="quota-values"]').text()).toBe('[]')
    wrapper.unmount()
  })

  it('ignores an older same-page batch after a newer column refresh', async () => {
    vi.useFakeTimers()
    showQuotaColumn()
    let resolveOld!: (value: BatchPlatformQuotasResponse) => void
    getBatchPlatformQuotas.mockImplementationOnce(() => new Promise(resolve => { resolveOld = resolve }))
    getBatchPlatformQuotas.mockResolvedValueOnce({ platform_quotas_by_user_id: { 42: [] } })
    const wrapper = mountUsersView()
    await flushPromises()
    await vi.advanceTimersByTimeAsync(50)
    await wrapper.get('[title="admin.users.columnSettings"]').trigger('click')
    const usageToggle = wrapper.findAll('button').find(button => button.text() === 'admin.users.columns.usage')!
    await usageToggle.trigger('click')
    await flushPromises()
    expect(getBatchPlatformQuotas).toHaveBeenCalledTimes(2)
    expect(getBatchPlatformQuotas.mock.calls[0][1].signal.aborted).toBe(false)
    expect(wrapper.get('[data-test="quota-values"]').text()).toBe('[]')
    resolveOld({ platform_quotas_by_user_id: {} })
    await flushPromises()
    expect(wrapper.get('[data-test="quota-values"]').text()).toBe('[]')
    wrapper.unmount()
  })

  it('cancels bulk deletion without deleting or clearing selected users', async () => {
    const wrapper = mountUsersView()
    await flushPromises()

    expect(wrapper.find('[data-test="bulk-delete-users"]').exists()).toBe(false)
    await wrapper.get('[data-test="select-42"]').trigger('click')
    await wrapper.get('[data-test="bulk-delete-users"]').trigger('click')
    expect(wrapper.get('[data-test="delete-dialog"]').text()).toContain('admin.users.bulkDelete.confirm:1')
    expect(deleteUser).not.toHaveBeenCalled()

    await wrapper.get('[data-test="cancel-delete"]').trigger('click')
    expect(wrapper.find('[data-test="delete-dialog"]').exists()).toBe(false)
    expect(deleteUser).not.toHaveBeenCalled()
    expect(wrapper.get('[data-test="selected-keys"]').text()).toBe('42')
    wrapper.unmount()
  })

  it.each([
    { failedIds: [], remaining: '', deleted: 2 },
    { failedIds: [43], remaining: '43', deleted: 1 },
    { failedIds: [42, 43], remaining: '42,43', deleted: 0 }
  ])('deletes across pages and retains failures: $remaining', async ({ failedIds, remaining, deleted }) => {
    listUsers.mockImplementation(async (page: number) => ({
      items: [createAdminUser({ id: page === 2 ? 43 : 42 })],
      total: 2, page, page_size: 20, pages: 2
    }))
    deleteUser.mockImplementation(async (id: number) => {
      if (failedIds.includes(id)) throw new Error('Cannot delete user')
    })
    const wrapper = mountUsersView()
    await flushPromises()
    await wrapper.get('[data-test="select-42"]').trigger('click')
    await wrapper.get('[data-test="next-page"]').trigger('click')
    await flushPromises()
    await wrapper.get('[data-test="select-43"]').trigger('click')
    await wrapper.get('[data-test="bulk-delete-users"]').trigger('click')
    expect(deleteUser).not.toHaveBeenCalled()

    await wrapper.get('[data-test="confirm-delete"]').trigger('click')
    await flushPromises()

    expect(deleteUser.mock.calls).toEqual([[42], [43]])
    expect(wrapper.get('[data-test="selected-keys"]').text()).toBe(remaining)
    expect(wrapper.find('[data-test="delete-dialog"]').exists()).toBe(false)
    if (deleted) {
      expect(showSuccess).toHaveBeenCalledWith(`admin.users.bulkDelete.success:${deleted}`)
      expect(listUsers.mock.lastCall?.[0]).toBe(1)
    } else {
      expect(showSuccess).not.toHaveBeenCalled()
    }
    if (failedIds.length) expect(showError).toHaveBeenCalledWith(`admin.users.bulkDelete.failed:${failedIds.length}`)
    else expect(showError).not.toHaveBeenCalled()
    wrapper.unmount()
  })

  it('deletes the confirmed selection while preserving users selected during deletion', async () => {
    listUsers.mockResolvedValue({
      items: [createAdminUser({ id: 42 }), createAdminUser({ id: 43 })],
      total: 2, page: 1, page_size: 20, pages: 1
    })
    let finishDelete!: () => void
    deleteUser.mockImplementation(() => new Promise<void>(resolve => { finishDelete = resolve }))
    const wrapper = mountUsersView()
    await flushPromises()
    await wrapper.get('[data-test="select-42"]').trigger('click')
    await wrapper.get('[data-test="bulk-delete-users"]').trigger('click')
    await wrapper.get('[data-test="confirm-delete"]').trigger('click')
    expect(wrapper.get('[data-test="bulk-delete-users"]').attributes('disabled')).toBeDefined()
    await wrapper.get('[data-test="select-43"]').trigger('click')
    finishDelete()
    await flushPromises()

    expect(deleteUser.mock.calls).toEqual([[42]])
    expect(wrapper.get('[data-test="selected-keys"]').text()).toBe('43')
    wrapper.unmount()
  })

  it('updates only the toggled row in place without reloading the list', async () => {
    listUsers.mockResolvedValue({
      items: [createAdminUser({ id: 42, current_concurrency: 3 }), createAdminUser({ id: 43 })],
      total: 2, page: 1, page_size: 20, pages: 1
    })
    toggleStatus.mockResolvedValue(
      createAdminUser({ id: 42, status: 'disabled', current_concurrency: undefined })
    )
    const wrapper = mountUsersView()
    await flushPromises()
    expect(wrapper.get('[data-test="row-state"]').text()).toBe('42:active:3,43:active:0')

    await getToggleStatusButton(wrapper, 42).trigger('click')
    await flushPromises()

    expect(toggleStatus.mock.calls).toEqual([[42, 'disabled']])
    expect(listUsers).toHaveBeenCalledTimes(1)
    expect(wrapper.get('[data-test="row-state"]').text()).toBe('42:disabled:3,43:active:0')
    expect(getToggleStatusButton(wrapper, 42).text()).toBe('admin.users.enable')
    expect(showSuccess).toHaveBeenCalledWith('admin.users.userDisabled')
    wrapper.unmount()
  })

  it('keeps the row untouched when toggling status fails', async () => {
    toggleStatus.mockRejectedValue(new Error('boom'))
    const errorSpy = vi.spyOn(console, 'error').mockImplementation(() => {})
    const wrapper = mountUsersView()
    await flushPromises()

    await getToggleStatusButton(wrapper, 42).trigger('click')
    await flushPromises()

    expect(listUsers).toHaveBeenCalledTimes(1)
    expect(wrapper.get('[data-test="row-state"]').text()).toBe('42:active:0')
    expect(showError).toHaveBeenCalledWith('admin.users.failedToToggle')
    expect(showSuccess).not.toHaveBeenCalled()
    errorSpy.mockRestore()
    wrapper.unmount()
  })

  it('reloads the list when a list request is in flight as the toggle resolves', async () => {
    let finishToggle!: (user: AdminUser) => void
    toggleStatus.mockImplementation(() => new Promise<AdminUser>(resolve => { finishToggle = resolve }))
    const wrapper = mountUsersView()
    await flushPromises()

    await getToggleStatusButton(wrapper, 42).trigger('click')
    listUsers.mockImplementationOnce(() => new Promise(() => {}))
    await wrapper.get('[data-test="sort-last-used"]').trigger('click')
    await flushPromises()
    expect(listUsers).toHaveBeenCalledTimes(2)

    listUsers.mockResolvedValue({
      items: [createAdminUser({ status: 'disabled' })],
      total: 1, page: 1, page_size: 20, pages: 1
    })
    finishToggle(createAdminUser({ status: 'disabled' }))
    await flushPromises()

    expect(listUsers).toHaveBeenCalledTimes(3)
    expect(wrapper.get('[data-test="row-state"]').text()).toBe('42:disabled:0')
    wrapper.unmount()
  })

  it('shows active, used, and created activity columns in order and requests last_used_at sort', async () => {
    const wrapper = mount(UsersView, {
      global: {
        stubs: {
          AppLayout: { template: '<div><slot /></div>' },
          TablePageLayout: {
            template: '<div><slot name="filters" /><slot name="table" /><slot name="pagination" /></div>'
          },
          DataTable: DataTableStub,
          Pagination: true,
          ConfirmDialog: true,
          EmptyState: true,
          GroupBadge: true,
          Select: true,
          UserAttributesConfigModal: true,
          UserConcurrencyCell: true,
          UserCreateModal: true,
          UserEditModal: true,
          BulkEditUserModal: BulkEditUserModalStub,
          UserPlatformQuotaModal: true,
          UserApiKeysModal: true,
          UserAllowedGroupsModal: true,
          UserBalanceModal: true,
          UserBalanceHistoryModal: true,
          GroupReplaceModal: true,
          Icon: true,
          Teleport: true
        }
      }
    })

    await flushPromises()

    const columns = wrapper.get('[data-test="columns"]').text()
    const visibleColumns = columns.split(',')
    expect(visibleColumns.slice(-4, -1)).toEqual(['last_active_at', 'last_used_at', 'created_at'])
    expect(visibleColumns).not.toContain('last_login_at')

    await wrapper.get('[data-test="sort-last-used"]').trigger('click')
    await flushPromises()

    expect(listUsers).toHaveBeenLastCalledWith(
      1,
      20,
      expect.objectContaining({
        sort_by: 'last_used_at',
        sort_order: 'desc'
      }),
      expect.any(Object)
    )
  })

  it('clears usage current-page sort when switching to last_used_at server sort', async () => {
    vi.useFakeTimers()
    localStorage.setItem('user-column-settings-version', '3')
    localStorage.setItem(
      'user-hidden-columns',
      JSON.stringify([
        'notes',
        'groups',
        'subscriptions',
        'concurrency',
        'usage_anthropic',
        'usage_openai',
        'usage_gemini',
        'usage_antigravity',
        'balance_platform_quota'
      ])
    )

    listUsers.mockResolvedValue({
      items: [
        createAdminUser({ id: 1, email: 'last-used-first@example.com' }),
        createAdminUser({ id: 2, email: 'usage-first@example.com' })
      ],
      total: 2,
      page: 1,
      page_size: 20,
      pages: 1
    })
    getBatchUsersUsage.mockResolvedValue({
      stats: {
        1: { user_id: 1, today_actual_cost: 1, total_actual_cost: 1, by_platform: [] },
        2: { user_id: 2, today_actual_cost: 9, total_actual_cost: 9, by_platform: [] }
      }
    })

    const wrapper = mount(UsersView, {
      global: {
        stubs: {
          AppLayout: { template: '<div><slot /></div>' },
          TablePageLayout: {
            template: '<div><slot name="filters" /><slot name="table" /><slot name="pagination" /></div>'
          },
          DataTable: DataTableStub,
          Pagination: true,
          ConfirmDialog: true,
          EmptyState: true,
          GroupBadge: true,
          Select: true,
          UserAttributesConfigModal: true,
          UserConcurrencyCell: true,
          UserCreateModal: true,
          UserEditModal: true,
          BulkEditUserModal: BulkEditUserModalStub,
          UserPlatformQuotaModal: true,
          UserApiKeysModal: true,
          UserAllowedGroupsModal: true,
          UserBalanceModal: true,
          UserBalanceHistoryModal: true,
          GroupReplaceModal: true,
          Icon: true,
          Teleport: true
        }
      }
    })

    await flushPromises()
    await vi.advanceTimersByTimeAsync(50)
    await flushPromises()

    expect(wrapper.get('[data-test="row-order"]').text()).toBe('last-used-first@example.com,usage-first@example.com')

    await wrapper.get('[data-test="usage-sort-trigger-usage"]').trigger('click')
    await flushPromises()
    await wrapper.get('[data-test="usage-sort-usage-today"]').trigger('click')
    await flushPromises()

    expect(wrapper.get('[data-test="row-order"]').text()).toBe('usage-first@example.com,last-used-first@example.com')
    expect(localStorage.getItem('admin-users-usage-sort')).toContain('"key":"usage"')

    await wrapper.get('[data-test="sort-last-used"]').trigger('click')
    await flushPromises()

    expect(localStorage.getItem('admin-users-usage-sort')).toBeNull()
    expect(wrapper.get('[data-test="row-order"]').text()).toBe('last-used-first@example.com,usage-first@example.com')
    expect(listUsers).toHaveBeenLastCalledWith(
      1,
      20,
      expect.objectContaining({
        sort_by: 'last_used_at',
        sort_order: 'desc'
      }),
      expect.any(Object)
    )
  })

  it('keeps selected user IDs across pages and clears them after a successful bulk update', async () => {
    let refreshed = false
    listUsers.mockImplementation(async (page: number) => {
      const user = page === 2
        ? createAdminUser({
            id: 43,
            email: refreshed ? 'refreshed-page-two@example.com' : 'page-two@example.com'
          })
        : createAdminUser({ id: 42, email: 'page-one@example.com' })
      return {
        items: [user],
        total: 2,
        page,
        page_size: 20,
        pages: 2
      }
    })

    const wrapper = mount(UsersView, {
      global: {
        stubs: {
          AppLayout: { template: '<div><slot /></div>' },
          TablePageLayout: {
            template: '<div><slot name="filters" /><slot name="table" /><slot name="pagination" /></div>'
          },
          DataTable: DataTableStub,
          Pagination: PaginationStub,
          ConfirmDialog: true,
          EmptyState: true,
          GroupBadge: true,
          Select: true,
          UserAttributesConfigModal: true,
          UserConcurrencyCell: true,
          UserCreateModal: true,
          UserEditModal: true,
          BulkEditUserModal: BulkEditUserModalStub,
          UserPlatformQuotaModal: true,
          UserApiKeysModal: true,
          UserAllowedGroupsModal: true,
          UserBalanceModal: true,
          UserBalanceHistoryModal: true,
          GroupReplaceModal: true,
          Icon: true,
          Teleport: true
        }
      }
    })

    await flushPromises()

    expect(wrapper.find('[data-test="bulk-edit-limits"]').exists()).toBe(false)
    await wrapper.get('[data-test="select-42"]').trigger('click')
    expect(wrapper.get('[data-test="selected-keys"]').text()).toBe('42')
    expect(wrapper.find('[data-test="bulk-edit-limits"]').exists()).toBe(true)

    await wrapper.get('[data-test="next-page"]').trigger('click')
    await flushPromises()
    expect(wrapper.get('[data-test="selected-keys"]').text()).toBe('42')

    await wrapper.get('[data-test="select-43"]').trigger('click')
    expect(wrapper.get('[data-test="selected-keys"]').text()).toBe('42,43')

    await wrapper.get('[data-test="bulk-edit-limits"]').trigger('click')
    expect(wrapper.get('[data-test="bulk-modal-ids"]').text()).toBe('42,43')

    const callsBeforeSuccess = listUsers.mock.calls.length
    refreshed = true
    await wrapper.get('[data-test="bulk-success"]').trigger('click')
    await flushPromises()

    expect(listUsers.mock.calls.length).toBeGreaterThan(callsBeforeSuccess)
    expect(wrapper.get('[data-test="row-order"]').text()).toBe('refreshed-page-two@example.com')
    expect(wrapper.find('[data-test="bulk-edit-limits"]').exists()).toBe(false)
    expect(wrapper.get('[data-test="selected-keys"]').text()).toBe('')
  })
})
