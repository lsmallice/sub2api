import { beforeEach, describe, expect, it, vi } from 'vitest'
import { apiClient } from '../client'
import * as operations from '../admin/accountOperations'
import * as suppliers from '../admin/accountSuppliers'
import * as procurement from '../admin/accountProcurement'

vi.mock('../client', () => ({ apiClient: { get: vi.fn(), post: vi.fn(), put: vi.fn() } }))
beforeEach(() => { vi.resetAllMocks(); vi.mocked(apiClient.get).mockResolvedValue({ data: [] }); vi.mocked(apiClient.post).mockResolvedValue({ data: {} }); vi.mocked(apiClient.put).mockResolvedValue({ data: {} }) })

describe('beta account domain API contracts', () => {
  it('uses the actual operations array response and before_id cursor, with silent metadata reads', async () => {
    const event = { id: 19, kind: 'health_paused', reason: 'account_auth', created_at: '2026-12-03T00:00:00Z' }
    vi.mocked(apiClient.get).mockResolvedValueOnce({ data: [event] })
    expect(await operations.getEvents(20, 1)).toEqual({ items: [event], has_more: true })
    expect(apiClient.get).toHaveBeenCalledWith('/admin/account-operations/events', { silentStepUp: true, params: { before_id: 20, limit: 1 } })
    await operations.recoverAccount(3, 'owner-token')
    expect(apiClient.post).toHaveBeenCalledWith('/admin/account-operations/accounts/3/recover', { pause_token: 'owner-token', confirm: true })
  })
  it('keeps supplier secrets write-only and catalog reads silent', async () => {
    await suppliers.getCatalog(4)
    expect(apiClient.get).toHaveBeenCalledWith('/admin/account-suppliers/4/catalog', { silentStepUp: true })
    const input: suppliers.AccountSupplierInput = { revision: 1, name: 'mock', enabled: false, base_url: 'https://supplier.example.test', preset: '558669', api_key: 'test-only', clear_proxy: false, max_concurrency: 1, budget_limit: '0' }
    await suppliers.updateSupplier(4, input)
    expect(apiClient.put).toHaveBeenCalledWith('/admin/account-suppliers/4', input)
  })
  it('round trips optional classless health matchers on the config endpoint', async () => {
    const config: operations.AccountOperationsConfig = { revision: 3, observation_enabled: false, health_enabled: false, freshness_seconds: 300, rules: [{ id: 'custom', mode: 'window', threshold: 3, window_seconds: 120, cooldown_seconds: 300, group_ids: [2], error_classes: [], error_codes: ['Token_Expired'], http_statuses: [401, 429] }], request_fallback: { enabled: false, targets: [] } }
    vi.mocked(apiClient.get).mockResolvedValueOnce({ data: config })
    expect(await operations.getConfig()).toEqual(config)
    vi.mocked(apiClient.put).mockResolvedValueOnce({ data: { ...config, revision: 4 } })
    expect(await operations.saveConfig(config)).toEqual({ ...config, revision: 4 })
    expect(apiClient.put).toHaveBeenCalledWith('/admin/account-operations/config', config)
  })
  it('sends confirmed quote digests and stable request IDs to orders and uses the order cursor verbatim', async () => {
    const input: procurement.ProcurementPurchase = { request_id: '1e4158f9-b720-41f8-a683-756193561f23', channel_id: 7, plan: 'monthly', quote_version: 3, quote_digest: 'a'.repeat(64), max_unit_price: '12.50', admission_overrides: { platform: 'openai' }, confirm: true }
    await procurement.purchase(input)
    expect(apiClient.post).toHaveBeenCalledWith('/admin/account-procurement/orders', input)
    await procurement.getOrders({ before: '2026-12-03T00:00:00.123456Z', channel_id: 7 })
    expect(apiClient.get).toHaveBeenCalledWith('/admin/account-procurement/orders', { silentStepUp: true, params: { before: '2026-12-03T00:00:00.123456Z', channel_id: 7, limit: 20 } })
    await procurement.unblockOrder('order-1')
    expect(apiClient.post).toHaveBeenCalledWith('/admin/account-procurement/orders/order-1/unblock', { confirm: true })
  })
})
