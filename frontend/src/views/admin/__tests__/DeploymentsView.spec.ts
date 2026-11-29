import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount as vueMount } from '@vue/test-utils'
import DeploymentsView from '../DeploymentsView.vue'
import * as api from '@/api/admin/deployments'
vi.mock('vue-i18n', () => ({ useI18n: () => ({ t: (key: string) => key.replace('deployment.', ''), te: () => true }) }))
vi.mock('@/components/layout/AppLayout.vue', () => ({ default: { template: '<main><slot /></main>' } }))
vi.mock('@/components/common/BaseDialog.vue', () => ({ default: { props: ['show'], template: '<div v-if="show"><slot /></div>' } }))
vi.mock('@/api/admin/deployments', () => ({ getDeploymentStatus: vi.fn(), getDeploymentReleases: vi.fn(), runDeploymentAction: vi.fn() }))
const fixture = (): api.DeploymentStatus => ({ configured: true, revision: 7, observed_at: '2026-11-29T06:00:00Z', green_percent: 100,
  slots: { blue: { name: 'blue', version: '2.4.11', port: 18102, healthy: true, running: true, connections: 0, background: false, requests: 0, errors: 0 },
    green: { name: 'green', version: '2.4.11', port: 18103, healthy: true, running: true, connections: 25, background: true, requests: 400, errors: 0 } },
  job: null, history: [], candidate: null, can_finalize: false, can_rollback: false, drift: false })
beforeEach(() => { vi.useFakeTimers(); vi.resetAllMocks(); vi.mocked(api.getDeploymentStatus).mockResolvedValue(fixture()); vi.mocked(api.getDeploymentReleases).mockResolvedValue([{ tag: 'v2.4.12', published_at: '', url: '' }]) })
afterEach(() => { vi.useRealTimers() })
const mount = () => vueMount(DeploymentsView, { global: { stubs: { Tooltip: { template: '<span><slot /></span>' }, UTooltip: { template: '<span><slot /></span>' } } } })
const button = (wrapper: ReturnType<typeof mount>, text: string) => wrapper.findAll('button').find(b => b.text() === text)!
describe('deployment management', () => {
  it('only reads state on mount and requires confirmation before preparing', async () => {
    const w = mount(); await flushPromises()
    expect(api.runDeploymentAction).not.toHaveBeenCalled()
    await button(w, 'prepare').trigger('click')
    expect(api.runDeploymentAction).not.toHaveBeenCalled()
    await button(w, 'submit').trigger('click'); await flushPromises()
    expect(api.runDeploymentAction).toHaveBeenCalledWith(expect.objectContaining({ action: 'prepare', tag: 'v2.4.12', revision: 7 }))
    w.unmount()
  })
  it('retains status but disables mutations when polling fails', async () => {
    const w = mount(); await flushPromises()
    vi.mocked(api.getDeploymentStatus).mockRejectedValueOnce(new Error('unavailable'))
    await vi.advanceTimersByTimeAsync(5000); await flushPromises()
    expect(w.text()).toContain('2.4.11')
    expect(button(w, 'prepare').attributes('disabled')).toBeDefined()
    w.unmount()
  })
  it('retries an uncertain submission with the same id and payload', async () => {
    const w = mount(); await flushPromises()
    vi.mocked(api.runDeploymentAction).mockRejectedValueOnce({ status: 503, message: 'unavailable' })
    await button(w, 'prepare').trigger('click'); await button(w, 'submit').trigger('click'); await flushPromises()
    const original = vi.mocked(api.runDeploymentAction).mock.calls[0][0]
    await button(w, 'retry').trigger('click'); await flushPromises()
    expect(vi.mocked(api.runDeploymentAction).mock.calls[1][0]).toEqual(original)
    w.unmount()
  })
  it('disables actions on drift and cleans up polling on unmount', async () => {
    vi.mocked(api.getDeploymentStatus).mockResolvedValue({ ...fixture(), drift: true })
    const w = mount(); await flushPromises()
    expect(button(w, 'apply').attributes('disabled')).toBeDefined()
    w.unmount(); await vi.advanceTimersByTimeAsync(10000)
    expect(api.getDeploymentStatus).toHaveBeenCalledTimes(1)
  })
})
