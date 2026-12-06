import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { createMemoryHistory, createRouter, type Router } from 'vue-router'
import DepositView from '../DepositView.vue'
import { keyRotationGateState, resetKeyRotationGate } from '@/composables/useKeyRotationGate'

const mocks = vi.hoisted(() => ({
  getStatus: vi.fn(), acknowledgeRisk: vi.fn(), confirm: vi.fn(),
  getDepositInfo: vi.fn(), getDepositHistory: vi.fn(), getDepositNetworkStatus: vi.fn(),
}))

vi.mock('@/api/keyRotationGate', async () => {
  const codes = await vi.importActual<typeof import('@/api/keyRotationGateCodes')>('@/api/keyRotationGateCodes')
  return {
    ...codes,
    isKeyRotationRequiredError: codes.isKeyRotationRequiredPayload,
    keyRotationGateAPI: { getStatus: mocks.getStatus, acknowledgeRisk: mocks.acknowledgeRisk },
  }
})
vi.mock('@/api/crypto', () => ({
  getDepositInfo: mocks.getDepositInfo,
  getDepositHistory: mocks.getDepositHistory,
  getDepositNetworkStatus: mocks.getDepositNetworkStatus,
}))
vi.mock('@/composables/useConfirmation', () => ({ confirm: mocks.confirm }))
vi.mock('@/composables/useClipboard', () => ({ useClipboard: () => ({ copyToClipboard: vi.fn() }) }))
vi.mock('@/stores/auth', () => ({ useAuthStore: () => ({ refreshUser: vi.fn().mockResolvedValue(undefined) }) }))
vi.mock('@/stores/app', () => ({ useAppStore: () => ({ showSuccess: vi.fn(), contactInfo: '' }) }))
vi.mock('qrcode', () => ({ default: { toCanvas: vi.fn().mockResolvedValue(undefined) } }))
vi.mock('vue-i18n', async (original) => ({
  ...(await original<typeof import('vue-i18n')>()),
  useI18n: () => ({ t: (key: string) => key }),
}))
vi.mock('@/components/layout/AppLayout.vue', () => ({ default: { template: '<main><slot /></main>' } }))

const blocked = {
  enabled: true, required: true, cutoff: '2026-11-21T00:00:00+08:00',
  active_key_count: 42, compliant_key_count: 4, pending_key_count: 38,
  reason: 'rotation_required', remediation_path: '/keys', risk_ack_enabled: true, risk_ack_hours: 24,
}
const allowed = {
  ...blocked, required: false, reason: 'risk_acknowledged', risk_ack_expires_at: '2099-01-01T00:00:00Z',
}
const gateError = { status: 403, reason: 'KEY_ROTATION_REQUIRED' }
const address = '0x' + '12'.repeat(20)
const depositInfo = {
  enabled: true, chains: [{ chain: 'bsc', address, tokens: ['USDT'] }],
  rate: 6.7, min_amount: 1, max_amount: 0,
}
let router: Router

function render() {
  return mount(DepositView, {
    global: {
      plugins: [router],
      stubs: { Icon: true, UIcon: true },
    },
  })
}

enableAutoUnmount(afterEach)

beforeEach(async () => {
  vi.resetAllMocks()
  resetKeyRotationGate()
  mocks.getStatus.mockResolvedValue(blocked)
  mocks.confirm.mockResolvedValue(true)
  mocks.acknowledgeRisk.mockResolvedValue({ expires_at: allowed.risk_ack_expires_at, hours: 24 })
  mocks.getDepositInfo.mockRejectedValueOnce(gateError).mockResolvedValue(depositInfo)
  mocks.getDepositHistory.mockResolvedValue([])
  mocks.getDepositNetworkStatus.mockResolvedValue([])
  router = createRouter({
    history: createMemoryHistory(),
    routes: ['/deposit', '/keys'].map(path => ({ path, component: { template: '<div />' } })),
  })
  await router.push('/deposit')
  await router.isReady()
})

describe('deposit risk acknowledgement flow', () => {
  it('loads the address, QR code and history after confirming a previously denied deposit', async () => {
    const wrapper = render()
    await flushPromises()
    expect(wrapper.find('.deposit-view__address-block').exists()).toBe(false)
    expect(mocks.getDepositHistory).not.toHaveBeenCalled()

    mocks.getStatus.mockResolvedValue(allowed)
    await wrapper.get('[data-testid="key-rotation-gate-risk-ack-action"]').trigger('click')
    await flushPromises()

    expect(mocks.confirm).toHaveBeenCalledOnce()
    expect(mocks.acknowledgeRisk).toHaveBeenCalledOnce()
    expect(wrapper.find('[data-testid="key-rotation-gate-notice"]').exists()).toBe(false)
    expect(wrapper.get('.deposit-view__address').text()).toBe(address)
    expect(wrapper.find('canvas').exists()).toBe(true)
    expect(wrapper.find('[data-testid="key-rotation-risk-ack-banner"]').exists()).toBe(true)
    expect(mocks.getDepositInfo).toHaveBeenCalledTimes(2)
    expect(mocks.getDepositHistory).toHaveBeenCalledOnce()
  })

  it('keeps the restriction when confirmation is cancelled', async () => {
    mocks.confirm.mockResolvedValue(false)
    const wrapper = render()
    await flushPromises()
    await wrapper.get('[data-testid="key-rotation-gate-risk-ack-action"]').trigger('click')
    await flushPromises()

    expect(mocks.acknowledgeRisk).not.toHaveBeenCalled()
    expect(mocks.getDepositInfo).toHaveBeenCalledOnce()
    expect(wrapper.find('[data-testid="key-rotation-gate-notice"]').exists()).toBe(true)
  })

  it('does not apply a late deposit denial after leaving the page and resetting the session', async () => {
    let rejectInfo!: (error: unknown) => void
    mocks.getDepositInfo.mockReset().mockImplementation(() => new Promise((_resolve, reject) => { rejectInfo = reject }))
    const wrapper = render()
    await flushPromises()
    wrapper.unmount()
    resetKeyRotationGate()

    rejectInfo(gateError)
    await flushPromises()
    expect(keyRotationGateState().required).toBe(false)
  })

  it('blocks again if the reloaded deposit is still rejected by the backend', async () => {
    const wrapper = render()
    await flushPromises()
    mocks.getStatus.mockResolvedValue(allowed)
    mocks.getDepositInfo.mockRejectedValueOnce(gateError)

    await wrapper.get('[data-testid="key-rotation-gate-risk-ack-action"]').trigger('click')
    await flushPromises()
    expect(wrapper.find('[data-testid="key-rotation-gate-notice"]').exists()).toBe(true)
    expect(wrapper.find('.deposit-view__address-block').exists()).toBe(false)
    expect(mocks.getDepositHistory).not.toHaveBeenCalled()
  })

  it.each(['ack-failed', 'status-failed', 'still-blocked'])('keeps the restriction and reports %s', async (failure) => {
    const wrapper = render()
    await flushPromises()
    if (failure === 'ack-failed') mocks.acknowledgeRisk.mockRejectedValue(new Error('unavailable'))
    if (failure === 'status-failed') mocks.getStatus.mockRejectedValue(new Error('unavailable'))
    await wrapper.get('[data-testid="key-rotation-gate-risk-ack-action"]').trigger('click')
    await flushPromises()

    expect(wrapper.find('[data-testid="key-rotation-gate-notice"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="key-rotation-gate-risk-ack-error"]').exists()).toBe(true)
    expect(mocks.getDepositInfo).toHaveBeenCalledOnce()
    expect(mocks.getDepositHistory).not.toHaveBeenCalled()
  })
})
