import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import { defineComponent } from 'vue'
import BatchImageGuideView from '../BatchImageGuideView.vue'
import type { BatchImagePanelJob, BatchImagePanelJobsResponse } from '@/api/batchImage'

const mocks = vi.hoisted(() => ({
  keys: vi.fn(), listUser: vi.fn(), listGateway: vi.fn(), models: vi.fn(), getJob: vi.fn(), items: vi.fn(),
  download: vi.fn(), cancel: vi.fn(), remove: vi.fn(), submit: vi.fn(), content: vi.fn(),
  showError: vi.fn(), showSuccess: vi.fn(), apiGet: vi.fn(),
}))

vi.mock('@/api', () => ({ keysAPI: { list: mocks.keys } }))
vi.mock('@/api/client', () => ({
  apiClient: { get: mocks.apiGet },
  buildGatewayUrl: (path: string) => path,
}))
vi.mock('@/api/batchImage', () => ({
  listUserBatchImageJobs: mocks.listUser,
  listBatchImageJobs: mocks.listGateway,
  listBatchImageModels: mocks.models,
  getBatchImageJob: mocks.getJob,
  listBatchImageItems: mocks.items,
  downloadBatchImageZip: mocks.download,
  cancelBatchImageJob: mocks.cancel,
  deleteBatchImageJobRecord: mocks.remove,
  submitBatchImageJob: mocks.submit,
  getBatchImageItemContent: mocks.content,
  saveBlob: vi.fn(),
}))
vi.mock('@/stores/app', () => ({
  useAppStore: () => ({ showError: mocks.showError, showSuccess: mocks.showSuccess, fetchPublicSettings: vi.fn() }),
}))
vi.mock('@/composables/useClipboard', () => ({ useClipboard: () => ({ copyToClipboard: vi.fn() }) }))
vi.mock('@/composables/usePersistedPageSize', () => ({ getPersistedPageSize: () => 20, setPersistedPageSize: vi.fn() }))
vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  const { ref } = await import('vue')
  return { ...actual, useI18n: () => ({ t: (key: string) => key, locale: ref('en') }) }
})

const DataTableStub = defineComponent({
  props: ['data'],
  template: '<section><article v-for="row in data" :key="row.id" :data-batch-id="row.id"><slot name="cell-id" :row="row" /><slot name="cell-api_key_name" :row="row" :value="row.api_key_name" /><slot name="cell-actions" :row="row" /></article></section>',
})
const SelectStub = defineComponent({
  props: ['modelValue', 'options'],
  emits: ['update:modelValue', 'change'],
  template: "<select :value=\"modelValue\" @change=\"$emit('update:modelValue', $event.target.value); $emit('change', $event.target.value)\"><option v-for=\"option in options\" :key=\"option.value\" :value=\"option.value\">{{ option.label }}</option></select>",
})
const wrappers: VueWrapper[] = []
function render() {
  const wrapper = mount(BatchImageGuideView, {
    global: {
      stubs: {
        AppLayout: { template: '<div><slot /></div>' },
        TablePageLayout: { template: '<div><slot name="filters" /><slot name="table" /><slot name="pagination" /></div>' },
        DataTable: DataTableStub,
        BaseDialog: { name: 'BaseDialog', props: ['show'], template: '<div v-if="show"><slot /><slot name="footer" /></div>' },
        Select: SelectStub,
        SearchInput: { props: ['modelValue'], emits: ['update:modelValue', 'search'], template: "<input data-filter-task :value=\"modelValue\" @input=\"$emit('update:modelValue', $event.target.value)\" @change=\"$emit('search')\" />" },
        Icon: true,
        'i18n-t': { template: '<span><slot name="page" /><slot name="count" /></span>' },
      },
    },
  })
  wrappers.push(wrapper)
  return wrapper
}

function job(id: string, apiKeyID: number | null, extra: Partial<BatchImagePanelJob> = {}): BatchImagePanelJob {
  return {
    id, api_key_id: apiKeyID, object: 'image.batch', task_name: id, status: 'completed', model: 'image-model', provider: 'gemini_api',
    item_count: 1, success_count: 1, fail_count: 0, estimated_cost: 0, hold_amount: 0, actual_cost: 0,
    created_at: 1700000000, submitted_at: null, settled_at: null, ...extra,
  }
}
function page(items: BatchImagePanelJob[], current = 1, hasMore = false): BatchImagePanelJobsResponse {
  return { items, page: current, page_size: 20, has_more: hasMore }
}
function deferred<T>() {
  let resolve!: (value: T) => void
  let reject!: (reason: unknown) => void
  const promise = new Promise<T>((resolvePromise, rejectPromise) => { resolve = resolvePromise; reject = rejectPromise })
  return { promise, resolve, reject }
}
async function clickButton(wrapper: VueWrapper, label: string) {
  const button = wrapper.findAll('button').find(candidate => candidate.text() === label)
  expect(button).toBeDefined()
  await button!.trigger('click')
}

beforeEach(() => {
  vi.resetAllMocks()
  mocks.keys.mockResolvedValue({ items: [
    { id: 11, name: 'Key A', key: 'fixture-a', status: 'active', group: { platform: 'gemini', allow_batch_image_generation: true } },
    { id: 12, name: 'Key B', key: 'fixture-b', status: 'active', group: { platform: 'gemini', allow_batch_image_generation: true } },
  ] })
  mocks.models.mockResolvedValue({ data: [] })
  mocks.items.mockResolvedValue({ data: [] })
  mocks.listUser.mockResolvedValue(page([]))
})
afterEach(() => {
  wrappers.splice(0).forEach(wrapper => wrapper.unmount())
  vi.useRealTimers()
})

describe('BatchImageGuideView user-wide pagination', () => {
  it('keeps a slow detail request instead of replacing it each polling interval', async () => {
    vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval'] })
    const running = job('slow-poll', 11, { status: 'running' })
    const pending = deferred<BatchImagePanelJob>()
    mocks.listUser.mockResolvedValue(page([running]))
    mocks.getJob.mockResolvedValueOnce(running).mockReturnValueOnce(pending.promise)
    const wrapper = render()
    await flushPromises()
    await clickButton(wrapper, 'common.view')
    await flushPromises()
    await vi.advanceTimersByTimeAsync(8000)
    expect(mocks.getJob).toHaveBeenCalledTimes(2)
    await vi.advanceTimersByTimeAsync(16000)
    expect(mocks.getJob).toHaveBeenCalledTimes(2)
    pending.resolve(job('slow-poll', 11))
    await flushPromises()
    await vi.advanceTimersByTimeAsync(8000)
    expect(mocks.getJob).toHaveBeenCalledTimes(2)
  })

  it('resumes polling after reopening a running job', async () => {
    vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval'] })
    const running = job('reopened', 11, { status: 'running' })
    mocks.listUser.mockResolvedValue(page([running]))
    mocks.getJob.mockResolvedValue(running)
    const wrapper = render()
    await flushPromises()
    await clickButton(wrapper, 'common.view')
    await flushPromises()
    const dialog = wrapper.findAllComponents({ name: 'BaseDialog' }).find(item => item.props('show'))
    expect(dialog).toBeDefined()
    dialog!.vm.$emit('close')
    await flushPromises()
    await vi.advanceTimersByTimeAsync(8000)
    expect(mocks.getJob).toHaveBeenCalledTimes(1)
    await clickButton(wrapper, 'common.view')
    await flushPromises()
    expect(mocks.getJob).toHaveBeenCalledTimes(2)
    await vi.advanceTimersByTimeAsync(8000)
    expect(mocks.getJob).toHaveBeenCalledTimes(3)
  })

  it('requests one global page for two keys and visits all thirty tied jobs', async () => {
    const jobs = Array.from({ length: 30 }, (_, index) => job('batch-' + String(30 - index), index % 2 ? 12 : 11))
    mocks.listUser.mockResolvedValueOnce(page(jobs.slice(0, 20), 1, true)).mockResolvedValueOnce(page(jobs.slice(20), 2))
    const wrapper = render()
    await flushPromises()
    expect(mocks.listUser).toHaveBeenCalledTimes(1)
    expect(mocks.listGateway).not.toHaveBeenCalled()
    expect(wrapper.findAll('[data-batch-id]')).toHaveLength(20)
    expect(mocks.listUser.mock.calls[0][0]).toEqual({ page: 1, pageSize: 20 })
    await clickButton(wrapper, 'pagination.next')
    await flushPromises()
    expect(mocks.listUser.mock.calls[1][0]).toEqual({ page: 2, pageSize: 20 })
    expect(wrapper.findAll('[data-batch-id]').map(row => row.attributes('data-batch-id'))).toEqual(jobs.slice(20).map(row => row.id))
    const next = wrapper.findAll('button').find(button => button.text() === 'pagination.next')!
    expect(next.attributes('disabled')).toBeDefined()
  })

  it('displays history without active keys and preserves children whose parent is on another page', async () => {
    mocks.keys.mockResolvedValue({ items: [] })
    mocks.listUser.mockResolvedValue(page([job('historic', 500), job('orphan-child', null, { parent_batch_id: 'other-page' })]))
    const wrapper = render()
    await flushPromises()
    expect(wrapper.findAll('[data-batch-id]')).toHaveLength(2)
    expect(wrapper.text()).toContain('original API key is unavailable')
    for (const row of wrapper.findAll('[data-batch-id]')) {
      expect(row.findAll('button').every(button => button.attributes('disabled') !== undefined)).toBe(true)
    }
    expect(mocks.getJob).not.toHaveBeenCalled()
    expect(mocks.download).not.toHaveBeenCalled()
  })

  it('keeps missing historical keys disabled even with a current active key', async () => {
    mocks.listUser.mockResolvedValue(page([job('historic', 999)]))
    const wrapper = render()
    await flushPromises()
    const row = wrapper.find('[data-batch-id="historic"]')
    expect(row.text()).toContain('API Key #999')
    expect(row.findAll('button').every(button => button.attributes('disabled') !== undefined)).toBe(true)
    expect(mocks.getJob).not.toHaveBeenCalled()
    expect(mocks.items).not.toHaveBeenCalled()
    expect(mocks.download).not.toHaveBeenCalled()
    expect(mocks.cancel).not.toHaveBeenCalled()
  })

  it('uses the row original key for details while the create form has another key', async () => {
    const original = job('key-b-history', 12)
    mocks.listUser.mockResolvedValue(page([original]))
    mocks.getJob.mockResolvedValue(original)
    const wrapper = render()
    await flushPromises()
    const row = wrapper.find('[data-batch-id="key-b-history"]')
    const view = row.findAll('button').find(button => button.text() === 'common.view')!
    await view.trigger('click')
    await flushPromises()
    expect(mocks.getJob).toHaveBeenCalledWith('fixture-b', 'key-b-history')
    expect(mocks.items).toHaveBeenCalledWith('fixture-b', 'key-b-history')
    expect(mocks.getJob.mock.calls.some(call => call[0] === 'fixture-a')).toBe(false)
  })

  it('sends key and existing filters to the user endpoint', async () => {
    const wrapper = render()
    await flushPromises()
    await wrapper.findAll('select')[0].setValue('12')
    await flushPromises()
    await wrapper.findAll('select')[1].setValue('completed')
    await flushPromises()
    await wrapper.findAll('select')[2].setValue('false')
    await flushPromises()
    await wrapper.find('input[data-filter-task]').setValue('cover')
    await flushPromises()
    expect(mocks.listUser.mock.lastCall?.[0]).toEqual({ page: 1, pageSize: 20, apiKeyId: 12, status: 'completed', downloaded: 'false', taskName: 'cover' })
    expect(mocks.listGateway).not.toHaveBeenCalled()
  })

  it('aborts an old page and ignores its late success without overwriting rows or pagination', async () => {
    const oldPage = deferred<BatchImagePanelJobsResponse>()
    mocks.listUser.mockResolvedValueOnce(page([job('initial', 11)], 1, true)).mockReturnValueOnce(oldPage.promise).mockResolvedValueOnce(page([job('new-filter', 12)]))
    const wrapper = render()
    await flushPromises()
    await clickButton(wrapper, 'pagination.next')
    const oldSignal = mocks.listUser.mock.calls[1][1] as AbortSignal
    await wrapper.findAll('select')[0].setValue('12')
    await flushPromises()
    expect(oldSignal.aborted).toBe(true)
    expect(wrapper.text()).toContain('new-filter')
    oldPage.resolve(page([job('obsolete-page', 11)], 2, true))
    await flushPromises()
    expect(wrapper.text()).toContain('new-filter')
    expect(wrapper.text()).not.toContain('obsolete-page')
    expect(wrapper.findAll('button').find(button => button.text() === 'pagination.next')!.attributes('disabled')).toBeDefined()
    expect(mocks.showError).not.toHaveBeenCalled()
  })

  it('ignores errors from superseded pages and aborts a pending request on unmount', async () => {
    const oldPage = deferred<BatchImagePanelJobsResponse>()
    const latest = deferred<BatchImagePanelJobsResponse>()
    mocks.listUser.mockResolvedValueOnce(page([job('initial', 11)], 1, true)).mockReturnValueOnce(oldPage.promise).mockReturnValueOnce(latest.promise)
    const wrapper = render()
    await flushPromises()
    await clickButton(wrapper, 'pagination.next')
    await wrapper.findAll('select')[0].setValue('12')
    oldPage.reject(new Error('obsolete failure'))
    await flushPromises()
    expect(mocks.showError).not.toHaveBeenCalled()
    const signal = mocks.listUser.mock.lastCall?.[1] as AbortSignal
    wrappers.splice(wrappers.indexOf(wrapper), 1)
    wrapper.unmount()
    expect(signal.aborted).toBe(true)
    latest.resolve(page([job('after-unmount', 12)]))
    await flushPromises()
    expect(mocks.showError).not.toHaveBeenCalled()
  })
})

it('uses the JWT API client with all filters and propagates request cancellation', async () => {
  const actual = await vi.importActual<typeof import('@/api/batchImage')>('@/api/batchImage')
  const expected = page([job('api-history', null)], 3)
  mocks.apiGet.mockResolvedValue({ data: expected })
  const controller = new AbortController()
  const result = await actual.listUserBatchImageJobs({ page: 3, pageSize: 20, apiKeyId: 12, taskName: 'cover', status: 'completed', downloaded: 'false', from: '1700000000', to: '1700100000' }, controller.signal)
  expect(result).toEqual(expected)
  expect(mocks.apiGet).toHaveBeenCalledWith('/user/batch-image-jobs', {
    params: { page: 3, page_size: 20, api_key_id: 12, task_name: 'cover', status: 'completed', downloaded: 'false', from: '1700000000', to: '1700100000' },
    signal: controller.signal,
  })
})
