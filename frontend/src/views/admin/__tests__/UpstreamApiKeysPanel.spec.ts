import { beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { createMemoryHistory, createRouter } from 'vue-router'
import { createI18n } from 'vue-i18n'
import zhUpstreamChannels from '@/i18n/locales/zh/upstreamChannels'
import ApiKeysPanel from '../upstream/ApiKeysPanel.vue'
import * as api from '@/api/admin/upstreamChannel'

const { copy } = vi.hoisted(() => ({ copy: vi.fn() }))
const demoKey = 'demo-upstream-key-not-a-real-credential'
vi.mock('@/composables/useClipboard', () => ({ useClipboard: () => ({ copyToClipboard: copy }) }))
vi.mock('@/composables/useStepUp', () => ({
  useStepUp: () => ({ run: (action: () => unknown) => action() }),
  isStepUpBlocked: () => false, isStepUpCancelled: () => false, stepUpBlockReason: () => '',
}))
vi.mock('@/components/auth/TotpStepUpDialog.vue', () => ({ default: { template: '<div />' } }))
vi.mock('@/components/layout/PageToolbar.vue', () => ({ default: { template: '<div><slot name="left" /><slot name="right" /></div>' } }))
vi.mock('@/api/admin/upstreamChannel', () => ({
  listChannels: vi.fn(), listUpstreamAPIKeys: vi.fn(), listUpstreamAPIKeyGroups: vi.fn(),
  createUpstreamAPIKey: vi.fn(), updateUpstreamAPIKey: vi.fn(), deleteUpstreamAPIKey: vi.fn(), revealUpstreamAPIKey: vi.fn(),
}))
beforeEach(() => {
  vi.resetAllMocks()
  vi.mocked(api.listChannels).mockResolvedValue({ items: [{ id: 1, name: 'Demo A' }, { id: 2, name: 'Demo B' }] } as never)
  vi.mocked(api.listUpstreamAPIKeyGroups).mockResolvedValue({ items: [] })
  vi.mocked(api.listUpstreamAPIKeys).mockResolvedValue({ items: [{ id: 9, name: 'Demo key', status: 'active', quota: 0 }], total: 1, pages: 1, page: 1 } as never)
  vi.mocked(api.revealUpstreamAPIKey).mockResolvedValue({ key: demoKey })
})
function panel() {
  const router = createRouter({ history: createMemoryHistory(), routes: [{ path: '/', component: { template: '<div />' } }] })
  const i18n = createI18n({ legacy: false, locale: 'zh', messages: { zh: { upstreamChannels: zhUpstreamChannels } } })
  // Keep the real UAlert: its named-slot contract caused the original bug.
  return mount(ApiKeysPanel, { global: { plugins: [router, i18n] } })
}
const button = (w: ReturnType<typeof panel>, label: string) => w.findAll('button').find(b => b.text() === label || b.attributes('aria-label') === label)!

describe('upstream key reveal', () => {
  it('renders the returned key in the real alert, copies it only on click, and hides it', async () => {
    const w = panel(); await flushPromises()
    expect(w.text()).not.toContain(demoKey)
    await button(w, '显示').trigger('click'); await flushPromises()
    expect(w.get('code').text()).toBe(demoKey)
    expect(api.revealUpstreamAPIKey).toHaveBeenCalledWith(1, 9)
    expect(copy).not.toHaveBeenCalled()
    await button(w, '复制 Key').trigger('click')
    expect(copy).toHaveBeenCalledWith(demoKey, 'Key 已复制')
    await button(w, '收起').trigger('click')
    expect(w.find('code').exists()).toBe(false)
    w.unmount()
  })
  it('clears the key when changing upstream and discards a late reveal response', async () => {
    const w = panel(); await flushPromises()
    await button(w, '显示').trigger('click'); await flushPromises()
    w.findAllComponents({ name: 'Select' })[0].vm.$emit('update:modelValue', 2); await flushPromises()
    expect(w.find('code').exists()).toBe(false)
    let resolve!: (value: { key: string }) => void
    vi.mocked(api.revealUpstreamAPIKey).mockReturnValueOnce(new Promise(done => { resolve = done }))
    await button(w, '显示').trigger('click')
    w.findAllComponents({ name: 'Select' })[0].vm.$emit('update:modelValue', 1); await flushPromises()
    resolve({ key: demoKey }); await flushPromises()
    expect(w.find('code').exists()).toBe(false)
    w.unmount()
  })
})
