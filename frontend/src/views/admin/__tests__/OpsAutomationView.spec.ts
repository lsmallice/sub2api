import { beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import OpsAutomationView from '../OpsAutomationView.vue'
import GroupSelector from '@/components/common/GroupSelector.vue'
import type { AdminGroup } from '@/types'
import { clearViewCache, getViewCache, setViewCache } from '@/utils/viewCache'
import * as api from '@/api/admin/opsAutomation'
import * as groupsApi from '@/api/admin/groups'
import * as proxiesApi from '@/api/admin/proxies'
import { getIpv6Status } from '@/api/admin/nativeIpv6'
vi.mock('vue-i18n', () => ({ useI18n: () => ({ t: (key: string) => key }) }))
vi.mock('@/components/layout/AppLayout.vue', () => ({ default: { template: '<main><slot /></main>' } }))
vi.mock('@/components/common/GroupSelector.vue', () => ({ default: { props: ['modelValue', 'groups'], template: '<div />' } }))
vi.mock('@/api/admin/groups', () => ({ getAll: vi.fn().mockResolvedValue([]) }))
vi.mock('@/api/admin/proxies', () => ({ getAll: vi.fn() }))
vi.mock('@/api/admin', () => ({ adminAPI: { proxies: { getById: vi.fn(), testProxy: vi.fn() } } }))
vi.mock('@/api/admin/nativeIpv6', () => ({ getIpv6Status: vi.fn() }))
vi.mock('@/api/admin/opsAutomation', () => ({ getAutomation: vi.fn(), saveAutomation: vi.fn() }))
const config = (): api.OpsAutomationConfig => ({ revision: '', updated_at: '', oauth_fallback: { enabled: false, group_ids: [], minimum_quality: 1, minimum_quota_percent: 10, maximum_load_percent: 90 }, admission: { enabled: false, platforms: [], model: '' }, oauth: [{ enabled: false, platform: 'openai', concurrency: 3, priority: 50, load_factor: 1, group_ids: [] }], ramp: { enabled: false, group_ids: [], successes_per_step: 20, step: 1, maximum: 100, cooldown_seconds: 60 }, ranking: { enabled: false, group_ids: [], mode: 'balanced', window_minutes: 60, minimum_samples: 10, quality_weight: 30, latency_weight: 45, cost_weight: 25 } })
const group = (id: number, status: AdminGroup['status'] = 'active', platform: AdminGroup['platform'] = 'openai') =>
  ({ id, name: String(id), status, platform } as AdminGroup)
const cacheKey = 'admin:ops-automation:init'
beforeEach(() => {
  clearViewCache()
  vi.resetAllMocks()
  vi.mocked(proxiesApi.getAll).mockResolvedValue([])
  vi.mocked(getIpv6Status).mockResolvedValue({ policy: { auto_assign: true } } as Awaited<ReturnType<typeof getIpv6Status>>)
  vi.mocked(api.getAutomation).mockResolvedValue(config())
  vi.mocked(groupsApi.getAll).mockResolvedValue([])
})
describe('account automation', () => {
  it('keeps all policies disabled initially and requires an explicit save', async () => {
    const w = mount(OpsAutomationView); await flushPromises()
    expect(w.findAll('[role="switch"]')).toHaveLength(5)
    for (const box of w.findAll('[role="switch"]')) expect(box.attributes('aria-checked')).toBe('false')
    expect(api.saveAutomation).not.toHaveBeenCalled()
    expect(w.text()).toContain('opsAutomation.oauthHint'); expect(w.text()).toContain('opsAutomation.rankingHint')
    w.unmount()
  })
  it('keeps numeric edits local and submits the same automation payload on explicit save', async () => {
    const w = mount(OpsAutomationView); await flushPromises()
    await w.get('input[aria-label="opsAutomation.concurrency"]').setValue('6')
    expect(api.saveAutomation).not.toHaveBeenCalled()
    await w.find('form').trigger('submit'); await flushPromises()
    const expected = config(); expected.oauth[0].concurrency = 6
    expect(api.saveAutomation).toHaveBeenCalledWith(expected)
    w.unmount()
  })
  it('retains the loaded configuration after a failed refresh', async () => {
    const w = mount(OpsAutomationView); await flushPromises()
    vi.mocked(api.getAutomation).mockRejectedValueOnce(new Error('temporary'))
    await w.findAll('button').find(b => b.text() === 'opsAutomation.refresh')!.trigger('click'); await flushPromises()
    expect(w.text()).toContain('opsAutomation.oauth'); expect(w.find('form').exists()).toBe(true)
    w.unmount()
  })
  it('shows and saves only the four active selections from the original six', async () => {
    const initial = config()
    const ids = [24, 101, 104, 105, 110, 1000119]
    Object.assign(initial.oauth[0], { enabled: true, group_ids: ids })
    Object.assign(initial.oauth_fallback, { enabled: true, group_ids: [24, 101] })
    const groups = ids.map(id => group(id, id === 101 || id === 1000119 ? 'inactive' : 'active'))
    setViewCache(cacheKey, { config: initial, groups })
    vi.mocked(api.getAutomation).mockResolvedValue(initial)
    vi.mocked(groupsApi.getAll).mockResolvedValue(groups)
    const w = mount(OpsAutomationView)
    const active = [24, 104, 105, 110]
    expect(w.getComponent(GroupSelector).props('modelValue')).toEqual(active)
    await flushPromises()
    expect(w.getComponent(GroupSelector).props('modelValue')).toEqual(active)
    expect(w.getComponent(GroupSelector).props('groups')).toHaveLength(4)
    expect(api.saveAutomation).not.toHaveBeenCalled()
    await w.get('form').trigger('submit'); await flushPromises()
    const saved = vi.mocked(api.saveAutomation).mock.calls[0][0]
    expect(saved.oauth[0].group_ids).toEqual(active)
    expect(saved.oauth_fallback).toMatchObject({ enabled: true, group_ids: [24] })
    expect(getViewCache<{ config: api.OpsAutomationConfig }>(cacheKey)?.config).toEqual(saved)
    expect(initial.oauth[0].group_ids).toHaveLength(6)
    w.unmount()
  })
  it('keeps an ungrouped template enabled while deactivating rules that lost all targets', async () => {
    const initial = config()
    Object.assign(initial.oauth[0], { enabled: true, group_ids: [1, 2, 3], proxy_id: -1, ws_mode: 'ctx_pool' })
    for (const rule of [initial.ramp, initial.ranking, initial.oauth_fallback]) {
      Object.assign(rule, { enabled: true, group_ids: [1, 2] })
    }
    vi.mocked(api.getAutomation).mockResolvedValue(initial)
    vi.mocked(groupsApi.getAll).mockResolvedValue([group(1, 'inactive'), group(3, 'active', 'gemini')])
    const w = mount(OpsAutomationView); await flushPromises()
    expect(w.getComponent(GroupSelector).props('modelValue')).toEqual([])
    await w.get('form').trigger('submit'); await flushPromises()
    const saved = vi.mocked(api.saveAutomation).mock.calls[0][0]
    expect(saved.oauth[0]).toEqual({ ...initial.oauth[0], group_ids: [] })
    for (const rule of [saved.ramp, saved.ranking, saved.oauth_fallback]) {
      expect(rule).toMatchObject({ enabled: false, group_ids: [] })
    }
    w.unmount()
  })
  it('preserves selections and prevents saving when the group list fails to refresh', async () => {
    const initial = config()
    initial.oauth[0].group_ids = [24]
    vi.mocked(api.getAutomation).mockResolvedValue(initial)
    vi.mocked(groupsApi.getAll).mockResolvedValue([group(24)])
    const w = mount(OpsAutomationView); await flushPromises()
    vi.mocked(groupsApi.getAll).mockRejectedValueOnce(new Error('groups unavailable'))
    await w.findAll('button').find(b => b.text() === 'opsAutomation.refresh')!.trigger('click')
    await flushPromises()
    expect(w.getComponent(GroupSelector).props('modelValue')).toEqual([24])
    expect(w.get('button[type="submit"]').attributes('disabled')).toBeDefined()
    await w.get('form').trigger('submit')
    expect(api.saveAutomation).not.toHaveBeenCalled()
    w.unmount()
  })
})
