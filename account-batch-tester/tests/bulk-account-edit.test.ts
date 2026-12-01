import { describe, expect, it } from 'vitest'
import type { Account } from '../src/shared/types.js'
import { bulkFieldDefinitions, buildBulkFieldUpdates, createBulkFieldValues, initializeBulkFields, parseBulkJson, supportsBulkField } from '../src/web/bulk-account-edit.js'

const account = (overrides: Partial<Account> = {}): Account => ({ id: 1, name: 'Test account', platform: 'openai', type: 'oauth', status: 'active', schedulable: true, ...overrides })
const oauth = [account()]
const fingerprint = bulkFieldDefinitions.find(field => field.key === 'codex_fingerprint_mode')!

describe('bulk account editor', () => {
  it('never submits unchecked defaults or copies account credentials', () => {
    const initial = initializeBulkFields([account({ credentials: { access_token: 'PRIVATE_FIXTURE', plan_type: 'plus' }, extra: { codex_fingerprint_seed: 'PRIVATE_SEED' } })])
    expect(JSON.stringify(initial)).not.toContain('PRIVATE_')
    expect(initial.values.plan_type).toBe('plus')
    expect(buildBulkFieldUpdates(initial.values, {}, oauth)).toEqual({})
  })
  it('fills shared values and labels mixed fields without choosing an account', () => {
    const initial = initializeBulkFields([account({ concurrency: 12, priority: 3, extra: { codex_fingerprint_mode: 'session' } }), account({ id: 2, concurrency: 12, priority: 8, extra: { codex_fingerprint_mode: 'session' } })])
    expect(initial.values.concurrency).toBe(12)
    expect(initial.values.codex_fingerprint_mode).toBe('session')
    expect(initial.current.priority).toBe('多个不同值')
    expect(initial.values.priority).toBe(1)
  })
  it('marks all-filter selection values unknown rather than using the current page', () => {
    expect(initializeBulkFields(null).current.concurrency).toContain('保留各账号原值')
    expect(supportsBulkField(fingerprint, null, { platform: 'openai' })).toBe(false)
    expect(supportsBulkField(fingerprint, null, { platform: 'openai', type: 'oauth' })).toBe(true)
    expect(supportsBulkField(fingerprint, [account(), account({ type: 'apikey' })])).toBe(false)
  })
  it.each(['off', 'device', 'session', 'full'])('explicitly persists fingerprint mode %s through a merge update', mode => {
    const values = { ...createBulkFieldValues(), codex_fingerprint_mode: mode }
    const updates = buildBulkFieldUpdates(values, { codex_fingerprint_mode: true }, oauth)
    expect(updates).toEqual({ extra: { codex_fingerprint_mode: mode } })
    expect({ codex_fingerprint_mode: 'full', unrelated: 123, ...updates.extra }).toMatchObject({ codex_fingerprint_mode: mode, unrelated: 123 })
  })
  it('keeps unrelated JSON patches and prioritizes selected controls', () => {
    const values = { ...createBulkFieldValues(), plan_type: 'free', codex_fingerprint_mode: 'device' }
    expect(buildBulkFieldUpdates(values, { plan_type: true, codex_fingerprint_mode: true }, oauth, {}, { keep: 7, codex_fingerprint_mode: 'full' }, { keep: 'value', plan_type: 'plus' })).toEqual({ credentials: { keep: 'value', plan_type: 'free' }, extra: { keep: 7, codex_fingerprint_mode: 'device' } })
  })
  it('clears subscription overrides explicitly and preserves existing custom plans', () => {
    expect(buildBulkFieldUpdates(createBulkFieldValues(), { plan_type: true }, oauth)).toEqual({ credentials: { plan_type: '' } })
    const accounts = [account({ credentials: { plan_type: 'team' } })]
    const initial = initializeBulkFields(accounts)
    expect(initial.values.plan_type).toBe('team')
    expect(buildBulkFieldUpdates(initial.values, { plan_type: true }, accounts).credentials).toEqual({ plan_type: 'team' })
  })
  it('validates app-server dependency and explicitly disables stored toggles', () => {
    expect(() => buildBulkFieldUpdates(createBulkFieldValues(), { codex_cli_only_allow_app_server: true }, oauth)).toThrow('同时勾选')
    const values = { ...createBulkFieldValues(), codex_cli_only: true, codex_cli_only_allow_app_server: false }
    expect(buildBulkFieldUpdates(values, { codex_cli_only: true, codex_cli_only_allow_app_server: true }, oauth).extra).toEqual({ codex_cli_only: true, codex_cli_only_allow_app_server: false })
    expect(buildBulkFieldUpdates(createBulkFieldValues(), { openai_passthrough: true }, oauth).extra).toEqual({ openai_passthrough: false, openai_oauth_passthrough: false })
  })
  it('blocks inapplicable typed controls and inherited shadow credentials', () => {
    expect(() => buildBulkFieldUpdates(createBulkFieldValues(), { codex_fingerprint_mode: true }, [account({ platform: 'anthropic' })])).toThrow('不适用于')
    const shadow = [account({ parent_account_id: 5 })]
    expect(() => buildBulkFieldUpdates(createBulkFieldValues(), { plan_type: true }, shadow)).toThrow('不适用于')
    expect(() => buildBulkFieldUpdates(createBulkFieldValues(), { proxy_id: true }, shadow)).toThrow('影子账号')
    expect(() => buildBulkFieldUpdates(createBulkFieldValues(), {}, shadow, {}, {}, { model_mapping: {} })).toThrow('影子账号')
  })
  it('distinguishes unchecked values, explicit zero and empty group clearing', () => {
    const values = { ...createBulkFieldValues(), rate_multiplier: 0, load_factor: 0, proxy_id: 0 }
    expect(buildBulkFieldUpdates(values, { rate_multiplier: true, load_factor: true, proxy_id: true, group_ids: true }, oauth)).toEqual({ rate_multiplier: 0, load_factor: 0, proxy_id: 0, group_ids: [] })
  })
  it.each([['concurrency', 0], ['concurrency', 1.5], ['load_factor', 10001], ['rate_multiplier', -1], ['proxy_id', NaN], ['priority', '']])('rejects invalid %s=%s', (key, value) => {
    expect(() => buildBulkFieldUpdates({ ...createBulkFieldValues(), [key]: value }, { [key]: true }, oauth)).toThrow()
  })
  it('rejects malformed groups instead of silently dropping IDs', () => {
    expect(() => buildBulkFieldUpdates({ ...createBulkFieldValues(), group_ids: '2, typo' }, { group_ids: true }, oauth)).toThrow('正整数')
    expect(buildBulkFieldUpdates({ ...createBulkFieldValues(), group_ids: '2，3, 2' }, { group_ids: true }, oauth).group_ids).toEqual([2, 3])
  })
  it('validates advanced JSON objects with useful errors', () => {
    expect(parseBulkJson('', 'Extra')).toEqual({})
    expect(() => parseBulkJson('{', 'Extra')).toThrow('格式错误')
    expect(() => parseBulkJson('[]', 'Extra')).toThrow('JSON 对象')
  })
})
