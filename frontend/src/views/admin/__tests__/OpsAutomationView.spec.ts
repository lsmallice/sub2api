import { beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount as mountComponent } from '@vue/test-utils'
import { createMemoryHistory, createRouter } from 'vue-router'
import OpsAutomationView from '../account-operations/AutomationSettingsPanel.vue'
import * as api from '@/api/admin/opsAutomation'
import * as groupsApi from '@/api/admin/groups'
import * as accountsApi from '@/api/admin/accounts'
import * as proxiesApi from '@/api/admin/proxies'
import { getIpv6Status } from '@/api/admin/nativeIpv6'
const mount = (component: typeof OpsAutomationView, props: Record<string, unknown> = {}) => mountComponent(component, { props, global: { plugins: [createRouter({ history: createMemoryHistory(), routes: [{ path: '/:pathMatch(.*)*', component: { template: '<div />' } }] })], stubs: { UTooltip: { template: '<span><slot /></span>' }, Tooltip: { template: '<span><slot /></span>' } } } })
vi.mock('vue-i18n', () => ({ useI18n: () => ({ t: (key: string) => key }) }))
vi.mock('@/components/layout/AppLayout.vue', () => ({ default: { template: '<main><slot /></main>' } }))
vi.mock('@/components/common/BaseDialog.vue', () => ({ default: { props: ['show'], template: '<div v-if="show"><slot /></div>' } }))
vi.mock('@/components/common/GroupSelector.vue', () => ({ default: { props: ['modelValue', 'groups'], template: '<div />' } }))
vi.mock('@/components/common/Select.vue', () => ({ default: { props: ['modelValue', 'options'], template: '<div />' } }))
vi.mock('@/api/admin/groups', () => ({ getAll: vi.fn().mockResolvedValue([]) }))
vi.mock('@/api/admin/proxies', () => ({ getAll: vi.fn().mockResolvedValue([]) }))
vi.mock('@/api/admin', () => ({ adminAPI: { proxies: { getById: vi.fn(), testProxy: vi.fn() } } }))
vi.mock('@/api/admin/nativeIpv6', () => ({ getIpv6Status: vi.fn().mockResolvedValue({ policy: { auto_assign: true } }) }))
vi.mock('@/api/admin/accounts', () => ({ list: vi.fn().mockResolvedValue({ items: [], total: 0 }) }))
vi.mock('@/api/admin/opsAutomation', () => ({ getAutomation: vi.fn(), saveAutomation: vi.fn(), getReasoningPlans: vi.fn(), saveReasoningPlan: vi.fn(), runReasoningPlan: vi.fn(), getReasoningOwnership: vi.fn(), updateReasoningOwnership: vi.fn() }))
const config = (): api.OpsAutomationConfig => ({ revision: '', updated_at: '', oauth_fallback: { enabled: false, group_ids: [], minimum_quality: 1, minimum_quota_percent: 10, maximum_load_percent: 90 }, admission: { enabled: false, platforms: [], model: '' }, oauth: [{ enabled: false, platform: 'openai', concurrency: 3, priority: 50, load_factor: 1, group_ids: [] }], ramp: { enabled: false, group_ids: [], successes_per_step: 20, step: 1, maximum: 100, cooldown_seconds: 60 }, ranking: { enabled: false, group_ids: [], mode: 'balanced', window_minutes: 60, minimum_samples: 10, quality_weight: 30, latency_weight: 45, cost_weight: 25 } })
beforeEach(() => { vi.resetAllMocks(); vi.mocked(proxiesApi.getAll).mockResolvedValue([]); vi.mocked(getIpv6Status).mockResolvedValue({ policy: { auto_assign: true } } as Awaited<ReturnType<typeof getIpv6Status>>); vi.mocked(api.getAutomation).mockResolvedValue(config()); vi.mocked(api.saveAutomation).mockImplementation(async input => structuredClone(input)); vi.mocked(api.getReasoningPlans).mockResolvedValue([]); vi.mocked(groupsApi.getAll).mockResolvedValue([]); vi.mocked(accountsApi.list).mockResolvedValue({ items: [], total: 0, page: 1, page_size: 30, pages: 0 }) })
describe('account automation', () => {
  it('keeps all policies disabled initially and requires an explicit save', async () => {
    const w = mount(OpsAutomationView); await flushPromises()
    expect(w.findAll('[role="switch"]')).toHaveLength(1)
    for (const box of w.findAll('[role="switch"]')) expect(box.attributes('aria-checked')).toBe('false')
    expect(api.saveAutomation).not.toHaveBeenCalled()
    expect(w.text()).toContain('opsAutomation.oauthHint'); expect(w.text()).not.toContain('opsAutomation.admissionHint')
    await w.setProps({ section: 'scheduling' })
    expect(w.findAll('[role="switch"]')).toHaveLength(3)
    for (const box of w.findAll('[role="switch"]')) expect(box.attributes('aria-checked')).toBe('false')
    expect(w.text()).toContain('opsAutomation.rankingHint')
    await w.setProps({ section: 'admission' })
    expect(w.findAll('[role="switch"]')).toHaveLength(1)
    expect(w.get('[role="switch"]').attributes('aria-checked')).toBe('false')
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
    await w.get('button[aria-label="opsAutomation.refresh"]').trigger('click'); await flushPromises()
    expect(w.text()).toContain('opsAutomation.oauth'); expect(w.find('form').exists()).toBe(true)
    w.unmount()
  })
  it('offers all three explicit judge methods while a new plan stays disabled', async () => {
    const w = mount(OpsAutomationView); await flushPromises()
    await w.setProps({ section: 'quality' }); await flushPromises()
    await w.findAll('button').find(b => b.text() === 'opsAutomation.newPlan')!.trigger('click')
    const judge = w.findAllComponents({ name: 'Select' }).find(s => s.props('items')?.some((item: { value: string }) => item.value === 'jev'))!
    expect(judge.props('items').map((item: { value: string }) => item.value)).toEqual(['local', 'llm', 'jev'])
    expect(api.saveReasoningPlan).not.toHaveBeenCalled(); w.unmount()
  })
  it('submits every edited section when saving from one tab', async () => {
    const w = mount(OpsAutomationView); await flushPromises()
    await w.get('input[aria-label="opsAutomation.concurrency"]').setValue('7')
    await w.setProps({ section: 'admission' })
    await w.get('[role="switch"]').trigger('click')
    await w.get('form').trigger('submit'); await flushPromises()
    // The edit made on the defaults tab is persisted too: a section-scoped save
    // used to leave it on screen while reporting success.
    const expected = config(); expected.oauth[0].concurrency = 7; expected.admission.enabled = true
    expect(api.saveAutomation).toHaveBeenLastCalledWith(expected)
    await w.setProps({ section: 'defaults' })
    expect((w.get('input[aria-label="opsAutomation.concurrency"]').element as HTMLInputElement).value).toBe('7')
    await w.get('form').trigger('submit'); await flushPromises()
    expect(api.saveAutomation).toHaveBeenLastCalledWith(expected)
    expect(api.getAutomation).toHaveBeenCalledTimes(1)
    w.unmount()
  })
  it('does not fetch group, proxy or account lists for the admission section', async () => {
    const w = mount(OpsAutomationView, { section: 'admission' }); await flushPromises()
    expect(api.getAutomation).toHaveBeenCalledTimes(1)
    expect(groupsApi.getAll).not.toHaveBeenCalled()
    expect(proxiesApi.getAll).not.toHaveBeenCalled()
    expect(accountsApi.list).not.toHaveBeenCalled()
    w.unmount()
  })
  it('loads groups and proxies for defaults without the account search', async () => {
    const w = mount(OpsAutomationView); await flushPromises()
    expect(groupsApi.getAll).toHaveBeenCalledTimes(1)
    expect(proxiesApi.getAll).toHaveBeenCalledTimes(1)
    expect(accountsApi.list).not.toHaveBeenCalled()
    w.unmount()
  })
  it('loads groups and the account search for the reasoning table only', async () => {
    const w = mount(OpsAutomationView, { section: 'quality' }); await flushPromises()
    expect(groupsApi.getAll).toHaveBeenCalledTimes(1)
    expect(accountsApi.list).toHaveBeenCalledTimes(1)
    expect(proxiesApi.getAll).not.toHaveBeenCalled()
    w.unmount()
  })
})
