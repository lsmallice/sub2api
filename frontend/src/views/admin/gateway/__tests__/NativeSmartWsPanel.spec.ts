import { afterEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { createMemoryHistory, createRouter } from 'vue-router'
import NativeSmartWsPanel from '../NativeSmartWsPanel.vue'
import { getNativeSmartWsStatus } from '@/api/admin/nativeSmartWs'

vi.mock('vue-i18n', () => ({ useI18n: () => ({ locale: { value: 'zh' } }) }))
vi.mock('@/api/admin/nativeSmartWs', () => ({ getNativeSmartWsStatus: vi.fn() }))
const render = (detailed = false) => mount(NativeSmartWsPanel, {
  props: { detailed },
  global: {
    plugins: [createRouter({ history: createMemoryHistory(), routes: [{ path: '/:pathMatch(.*)*', component: { template: '<div />' } }] })],
    stubs: { UTooltip: { template: '<span><slot /></span>' }, Tooltip: { template: '<span><slot /></span>' } },
  },
})
afterEach(() => { vi.useRealTimers(); vi.clearAllMocks() })

describe('native SmartWS diagnostics', () => {
  it('distinguishes configured but uninitialized from disabled without an editable toggle', async () => {
    vi.mocked(getNativeSmartWsStatus).mockResolvedValue({ available: true, enabled: false, state: 'waiting_for_request', configured_enabled: true, group_ids: [3], gateway_ready: true, pool_initialized: false })
    const w = render(true); await flushPromises()
    expect(w.text()).toContain('已配置，等待适用请求')
    expect(w.text()).toContain('尚未初始化')
    expect(w.text()).toContain('#3')
    expect(w.find('[role="switch"]').exists()).toBe(false)
    expect(w.findAll('dd').some(dd => dd.text() === '0')).toBe(false)
    expect(w.get('a[href="/admin/settings?tab=gateway#settings-native-smartws"]').exists()).toBe(true)
    w.unmount()
  })
  it('drops stale counters after a read failure and stops polling on unmount', async () => {
    vi.useFakeTimers()
    Object.defineProperty(document, 'visibilityState', { configurable: true, value: 'visible' })
    vi.mocked(getNativeSmartWsStatus).mockResolvedValueOnce({ available: true, enabled: true, state: 'running', pool_initialized: true, connections: 42, active: 12 })
    vi.mocked(getNativeSmartWsStatus).mockRejectedValueOnce(new Error('temporary'))
    const w = render(true); await flushPromises()
    expect(w.text()).toContain('运行中')
    expect(w.findAll('dd').some(dd => dd.text() === '42')).toBe(true)
    await vi.advanceTimersByTimeAsync(5000); await flushPromises()
    expect(w.text()).toContain('状态未知')
    expect(w.findAll('dd').some(dd => dd.text() === '42')).toBe(false)
    w.unmount()
    await vi.advanceTimersByTimeAsync(5000)
    expect(getNativeSmartWsStatus).toHaveBeenCalledTimes(2)
  })
})
