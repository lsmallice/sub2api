import { flushPromises, mount } from '@vue/test-utils'
import { describe, expect, it, vi } from 'vitest'
import NewAPIRateSettings from '../NewAPIRateSettings.vue'
import UpstreamWalletSelect from '../UpstreamWalletSelect.vue'
import { validNewAPIRateBinding } from '../newAPIRate'
import { listChannels, listUpstreamAPIKeys } from '@/api/admin/upstreamChannel'
import type { NewAPIRateBinding } from '@/types'

vi.mock('vue-i18n', async original => ({
  ...await original<typeof import('vue-i18n')>(),
  useI18n: () => ({ locale: { value: 'zh' } })
}))

vi.mock('@/api/admin/upstreamChannel', () => ({
  listChannels: vi.fn(async () => ({ items: [
    { id: 1, name: 'A', site_url: 'https://example.com' },
    { id: 2, name: 'B', site_url: 'https://other.example.com' }
  ] })),
  listUpstreamAPIKeys: vi.fn(async () => ({ items: [
    { id: 99, name: 'test', group_name: 'vip', key_masked: 'sk-****' }
  ], pages: 1 }))
}))

describe('New API rate source', () => {
  it('offers only active Sub2API wallets on the same origin and path without reading keys', async () => {
    vi.mocked(listUpstreamAPIKeys).mockClear()
    vi.mocked(listChannels).mockResolvedValueOnce({ items: [
      { id: 1, name: 'A', site_kind: 'sub2api', status: 'active', site_url: 'https://example.com' },
      { id: 2, name: 'B', site_kind: 'sub2api', status: 'active', site_url: 'https://example.com/tenant' },
      { id: 3, name: 'C', site_kind: 'newapi', status: 'active', site_url: 'https://example.com' },
      { id: 4, name: 'D', site_kind: 'sub2api', status: 'disabled', site_url: 'https://example.com' },
    ], pages: 1 } as never)
    const wrapper = mount(UpstreamWalletSelect, {
      props: { baseUrl: 'https://example.com:443/v1', modelValue: 0 },
      global: { stubs: {
        Select: { name: 'WalletStub', props: ['items', 'modelValue'], emits: ['update:modelValue'], template: '<div />' },
        FormField: { template: '<div><slot /></div>' },
      } },
    })
    await flushPromises()
    const select = wrapper.findComponent({ name: 'WalletStub' })
    expect(select.props('items')).toEqual([{ label: '自动识别', value: 0 }, { label: 'A #1', value: 1 }])
    select.vm.$emit('update:modelValue', 1)
    expect(wrapper.emitted('update:modelValue')).toEqual([[1]])
    expect(listUpstreamAPIKeys).not.toHaveBeenCalled()
    wrapper.unmount()
  })

  it('lists only the matching channel, binds by token ID and resets the selection when changing source', async () => {
    const wrapper = mount(NewAPIRateSettings, {
      props: {
        baseUrl: 'https://www.example.com/v1',
        modelValue: { source: 'channel', notify_increase: true },
        'onUpdate:modelValue': (value: NewAPIRateBinding) => { void wrapper.setProps({ modelValue: value }) },
      },
      global: { stubs: {
        Select: { name: 'RateSelectStub', props: ['items', 'modelValue'], emits: ['update:modelValue'], template: '<div class="select">{{items}}</div>' },
        FormField: { template: '<div><slot /></div>' }, Switch: true, Input: true
      } }
    })
    await flushPromises()
    const selects = wrapper.findAllComponents({ name: 'RateSelectStub' })
    expect(selects).toHaveLength(3)
    expect(selects[1].props('items')).toEqual([{ value: 1, label: 'A #1' }])
    selects[1].vm.$emit('update:modelValue', 1)
    await flushPromises()
    expect(listUpstreamAPIKeys).toHaveBeenCalledWith(1, { page: 1, pageSize: 100 })
    expect(selects[2].props('items')).toEqual([{ value: 99, label: 'test #99 · vip' }])
    selects[2].vm.$emit('update:modelValue', 99)
    await flushPromises()
    expect(wrapper.props('modelValue')).toEqual({ source: 'channel', channel_id: 1, token_id: 99, notify_increase: true })
    selects[0].vm.$emit('update:modelValue', 'public')
    await flushPromises()
    expect(wrapper.props('modelValue')).toEqual({ source: 'public', notify_increase: true })
    expect(validNewAPIRateBinding(wrapper.props('modelValue'))).toBe(false)
    wrapper.unmount()
  })

  it('rejects a missing token or a dynamic/empty public group', () => {
    expect(validNewAPIRateBinding({ source: 'channel', channel_id: 5 })).toBe(false)
    expect(validNewAPIRateBinding({ source: 'public', group: ' auto ' })).toBe(false)
    expect(validNewAPIRateBinding({ source: 'public', group: '  ' })).toBe(false)
    expect(validNewAPIRateBinding({ source: 'public', group: 'Pro 分组' })).toBe(true)
  })
})
