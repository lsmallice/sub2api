import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount, config as testConfig, type VueWrapper } from '@vue/test-utils'
import { reactive } from 'vue'
import AccountOperationsHealthView from '../account-operations/AccountHealthPanel.vue'
import ProcurementPurchasePanel from '../account-operations/ProcurementPurchasePanel.vue'
import ProcurementOrdersPanel from '../account-operations/ProcurementOrdersPanel.vue'
import AccountSuppliersPanel from '../upstream/AccountSuppliersPanel.vue'
import AccountProcurementView from '../AccountProcurementView.vue'
import * as operations from '@/api/admin/accountOperations'
import * as suppliers from '@/api/admin/accountSuppliers'
import * as procurement from '@/api/admin/accountProcurement'

const shared = vi.hoisted(() => ({ auth: {} as { isAdmin: boolean; isAdminObserver: boolean; user: { id: number } }, run: vi.fn() }))
vi.mock('vue-i18n', () => ({ useI18n: () => ({ t: (key: string) => key, locale: { value: 'zh' } }) }))
vi.mock('vue-router', () => ({ useRoute: () => ({ query: {} }), useRouter: () => ({ replace: vi.fn() }), RouterLink: { template: '<a><slot /></a>' } }))
vi.mock('@/stores/auth', () => ({ useAuthStore: () => shared.auth }))
vi.mock('@/components/layout/AppLayout.vue', () => ({ default: { template: '<main><slot /></main>' } }))
vi.mock('@/components/admin/page/AdminPageHeader.vue', () => ({ default: { props: ['title'], template: '<header>{{ title }}<slot name="actions" /></header>' } }))
vi.mock('@/components/common/BaseDialog.vue', () => ({ default: { props: ['show'], template: '<section v-if="show" data-dialog><slot /></section>' } }))
vi.mock('@/components/common/GroupSelector.vue', () => ({ default: { template: '<div />' } }))
vi.mock('@/components/common/ProxySelector.vue', () => ({ default: { template: '<div />' } }))
vi.mock('@/components/common/Select.vue', () => ({ default: { template: '<div />' } }))
vi.mock('@/components/auth/TotpStepUpDialog.vue', () => ({ default: { template: '<div />' } }))
vi.mock('@/composables/useStepUp', () => ({ useStepUp: () => ({ run: shared.run, onCancel: vi.fn() }), isStepUpCancelled: () => false }))
vi.mock('@/api/admin/groups', () => ({ getAll: vi.fn().mockResolvedValue([]) }))
vi.mock('@/api/admin/proxies', () => ({ getAll: vi.fn().mockResolvedValue([]) }))
vi.mock('@/api/admin/accounts', () => ({ list: vi.fn().mockResolvedValue({ items: [] }) }))
vi.mock('@/api/admin/accountOperations', () => ({ getConfig: vi.fn(), saveConfig: vi.fn(), getSnapshot: vi.fn(), getEvents: vi.fn(), recoverAccount: vi.fn() }))
vi.mock('@/api/admin/credentialGuard', () => ({ credentialGuardAPI: { list: vi.fn().mockResolvedValue({ items: [] }) } }))
vi.mock('@/api/admin/accountSuppliers', () => ({ listSuppliers: vi.fn(), createSupplier: vi.fn(), updateSupplier: vi.fn(), getCatalog: vi.fn() }))
vi.mock('@/api/admin/accountProcurement', () => ({ getConfig: vi.fn(), saveConfig: vi.fn(), getRules: vi.fn(), getForecasts: vi.fn(), getOrders: vi.fn(), getBudgets: vi.fn(), purchase: vi.fn(), unblockOrder: vi.fn(), saveRule: vi.fn() }))

const healthConfig = (): operations.AccountOperationsConfig => ({ revision: 4, observation_enabled: false, health_enabled: false, freshness_seconds: 300, rules: [], request_fallback: { enabled: false, targets: [] } })
const healthRule = (): operations.AccountHealthRule => ({ id: 'rule-1', mode: 'consecutive', threshold: 3, window_seconds: 300, cooldown_seconds: 300, group_ids: [1], error_classes: [] })
const supplier = (): suppliers.AccountSupplier => ({ id: 7, revision: 2, name: '测试供应商', enabled: true, base_url: 'https://supplier.example.test', protocol: { preset: 'standard', version: 'supplier-v1', catalog_path: '/catalog', submit_path: '/refills', status_path: '/refills/{id}', delivery_path: '/refills/{id}/delivery' }, max_concurrency: 1, wallet_key: 'test-wallet', budget_limit: '100', has_key: true, has_proxy: true })
const catalog = (): suppliers.SupplierCatalog => ({ available: '80', reserved: '20', fetched_at: new Date().toISOString(), items: [{ service: 'refill', plan: 'monthly', price: '12.50', price_version: 5, digest: 'c'.repeat(64), terms: '测试条款：真实租期以交付为准', enabled: true }] })
const order = (): procurement.ProcurementOrder => ({ id: 'test-order', request_id: 'test-request', manual: true, channel_id: 7, channel_name: '测试供应商', template_version: 'supplier-v1', wallet_key: 'test-wallet', plan: 'monthly', price: '12.50', quote_version: 5, terms: '测试条款', idempotency_key: 'stable', submission_body: '{}', admission_snapshot: { platform: 'openai' }, supplier_order_id: 'supplier-order', supplier_status: 'review', entitlement_status: 'pending', billing_status: 'held', download_status: 'downloaded', admission_status: 'manual_review', delivery_version: 2, applied_version: 0, lease_expires_at: null, result_ready: true, budget_state: 'reserved', demand_blocking: true, unblocked_at: null, submission_started_at: null, attempts: 1, error_code: '', next_poll_at: new Date().toISOString(), poll_stopped: false, created_at: new Date().toISOString(), updated_at: new Date().toISOString() })
function button(w: VueWrapper, label: string) { const found = w.findAll('button').find(b => b.text() === label); if (!found) throw new Error(`Button not found: ${label}`); return found }

beforeEach(() => {
  testConfig.global.stubs.UTooltip = { template: '<span><slot /></span>' }
  testConfig.global.stubs.Tooltip = { template: '<span><slot /></span>' }
  vi.clearAllMocks(); sessionStorage.clear()
  shared.auth = reactive({ isAdmin: true, isAdminObserver: false, user: { id: 1 } })
  shared.run.mockImplementation((fn: () => Promise<unknown>) => fn())
  vi.mocked(operations.getConfig).mockResolvedValue(healthConfig())
  vi.mocked(operations.saveConfig).mockImplementation(async value => ({ ...value, revision: value.revision + 1 }))
  vi.mocked(operations.getSnapshot).mockResolvedValue({ revision: 4, known: true, degraded: false, observed_at: new Date().toISOString(), fresh_until: new Date(Date.now() + 60000).toISOString(), accounts: [], fallback: [] })
  vi.mocked(operations.getEvents).mockResolvedValue({ items: [], has_more: false })
  vi.mocked(suppliers.listSuppliers).mockResolvedValue({ items: [supplier()] })
  vi.mocked(suppliers.getCatalog).mockResolvedValue(catalog())
  vi.mocked(suppliers.updateSupplier).mockResolvedValue(supplier())
  vi.mocked(procurement.getConfig).mockResolvedValue({ revision: 2, purchasing_enabled: false, automation_enabled: false })
  vi.mocked(procurement.saveConfig).mockImplementation(async input => ({ ...input, revision: input.revision + 1 }))
  vi.mocked(procurement.getRules).mockResolvedValue({ items: [] })
  vi.mocked(procurement.getForecasts).mockResolvedValue({ items: [] })
  vi.mocked(procurement.getBudgets).mockResolvedValue({ items: [] })
  vi.mocked(procurement.getOrders).mockResolvedValue({ items: [order()], next_before: '' })
  vi.mocked(procurement.purchase).mockResolvedValue(order())
  vi.mocked(procurement.unblockOrder).mockResolvedValue({})
})
afterEach(() => { vi.useRealTimers() })

describe('account health UI', () => {
  it('keeps health and request fallback off and reloads saved configuration', async () => {
    const w = mount(AccountOperationsHealthView); await flushPromises()
    expect(w.findAll('[role="switch"]')).toHaveLength(2)
    for (const toggle of w.findAll('[role="switch"]')) expect(toggle.attributes('aria-checked')).toBe('false')
    expect(operations.saveConfig).not.toHaveBeenCalled()
    await w.get('input[type="number"]').setValue('600')
    vi.mocked(operations.getConfig).mockResolvedValue({ ...healthConfig(), freshness_seconds: 600, revision: 5 })
    await w.get('form').trigger('submit'); await flushPromises()
    expect(operations.saveConfig).toHaveBeenCalledWith({ ...healthConfig(), freshness_seconds: 600 })
    expect((w.get('input[type="number"]').element as HTMLInputElement).value).toBe('600')
    expect(operations.getConfig).toHaveBeenCalledTimes(1)
    w.unmount()
  })
  it('retains health drafts but never includes them when saving takeover settings', async () => {
    const w = mount(AccountOperationsHealthView); await flushPromises()
    await w.get('input[type="number"]').setValue('630')
    expect(w.text()).not.toContain('SmartWS')
    await w.setProps({ section: 'fallback' }); await flushPromises()
    expect(w.findAll('[role="switch"]')).toHaveLength(1)
    expect(w.get('[role="switch"]').attributes('aria-checked')).toBe('false')
    await w.setProps({ section: 'events' }); await flushPromises()
    expect(w.text()).toContain('暂无运营事件')
    expect(w.find('form').exists()).toBe(false)
    await w.setProps({ section: 'rules' }); await flushPromises()
    expect((w.get('input[type="number"]').element as HTMLInputElement).value).toBe('630')
    expect(operations.getConfig).toHaveBeenCalledTimes(1)
    expect(operations.saveConfig).not.toHaveBeenCalled()
    await w.setProps({ section: 'fallback' }); await w.get('form').trigger('submit'); await flushPromises()
    expect(operations.saveConfig).toHaveBeenCalledWith(healthConfig())
    await w.setProps({ section: 'rules' }); await flushPromises()
    expect((w.get('input[type="number"]').element as HTMLInputElement).value).toBe('630')
    expect(w.text()).toContain('不会到点自动恢复')
    w.unmount()
  })
  it('never renders stale health as zero or enables recovery from unknown evidence', async () => {
    vi.mocked(operations.getSnapshot).mockResolvedValue({ revision: 4, known: false, degraded: true, observed_at: new Date().toISOString(), fresh_until: new Date(0).toISOString(), accounts: [{ account_id: 9, platform: 'openai', group_ids: [1], health: 'paused', concurrency: 3, lease_known: false, lease_until: null, last_success_at: null, last_failure_at: null, pause_until: null, pause_owner: 'operations', pause_token: 'owned' }], fallback: [] })
    const w = mount(AccountOperationsHealthView); await flushPromises()
    expect(w.text()).toContain('健康状态未知或快照已过期')
    expect(w.text()).toContain('未知，需核对')
    expect(button(w, '核验并恢复').attributes('disabled')).toBeDefined()
    expect(operations.recoverAccount).not.toHaveBeenCalled(); w.unmount()
  })
  it('denies observer views before fetching sensitive domain data', async () => {
    shared.auth.isAdminObserver = true
    const health = mount(AccountOperationsHealthView), suppliersView = mount(AccountSuppliersPanel), refill = mount(AccountProcurementView)
    await flushPromises()
    expect(health.text()).toContain('需要主管理员权限')
    expect(operations.getConfig).not.toHaveBeenCalled(); expect(suppliers.listSuppliers).not.toHaveBeenCalled(); expect(procurement.getConfig).not.toHaveBeenCalled()
    health.unmount(); suppliersView.unmount(); refill.unmount()
  })
  it('refreshes only snapshots and allows a verified owned pause despite another unknown account', async () => {
    vi.useFakeTimers(); vi.setSystemTime(new Date('2026-12-03T00:00:00Z'))
    Object.defineProperty(document, 'visibilityState', { configurable: true, value: 'visible' })
    const account: operations.AccountHealthSnapshot = { account_id: 9, platform: 'openai', group_ids: [1], health: 'paused', concurrency: 3, lease_known: false, lease_until: null, last_success_at: new Date(Date.now() - 1000).toISOString(), last_failure_at: null, pause_until: new Date(Date.now() - 10000).toISOString(), pause_owner: 'account_operations', pause_token: 'owned' }
    vi.mocked(operations.getSnapshot).mockImplementation(async () => ({ revision: 4, known: false, degraded: false, observed_at: new Date().toISOString(), fresh_until: new Date(Date.now() + 5000).toISOString(), accounts: [account, { ...account, account_id: 10, health: 'unknown', pause_token: undefined, pause_owner: '', last_success_at: null }], fallback: [] }))
    const w = mount(AccountOperationsHealthView); await flushPromises()
    expect(button(w, '核验并恢复').attributes('disabled')).toBeUndefined()
    await w.get('input[type="number"]').setValue('600')
    await vi.advanceTimersByTimeAsync(8000); await flushPromises()
    expect(operations.getSnapshot).toHaveBeenCalledTimes(3)
    expect(operations.getConfig).toHaveBeenCalledTimes(1)
    expect((w.get('input[type="number"]').element as HTMLInputElement).value).toBe('600')
    expect(button(w, '核验并恢复').attributes('disabled')).toBeUndefined()
    w.unmount()
  })
  it('requires an explicit nonempty rule group list', async () => {
    const w = mount(AccountOperationsHealthView); await flushPromises()
    await button(w, '添加规则').trigger('click'); await w.get('form').trigger('submit')
    expect(w.text()).toContain('每条健康规则至少选择一个分组')
    expect(operations.saveConfig).not.toHaveBeenCalled(); w.unmount()
  })
  it('preserves raw matcher drafts and saves and reloads optional exact conditions without error classes', async () => {
    vi.mocked(operations.getConfig).mockResolvedValue({ ...healthConfig(), rules: [{ ...healthRule(), error_classes: null as unknown as string[], error_codes: ['Initial_Error'], http_statuses: [401] }] })
    vi.mocked(operations.saveConfig).mockImplementation(async value => {
      const saved = { ...value, revision: value.revision + 1 }
      vi.mocked(operations.getConfig).mockResolvedValue(saved)
      return saved
    })
    const w = mount(AccountOperationsHealthView); await flushPromises()
    const codes = w.get('input[aria-label="自定义错误码（逗号分隔）"]')
    const statuses = w.get('input[aria-label="HTTP 状态码（逗号分隔）"]')
    expect((codes.element as HTMLInputElement).value).toBe('Initial_Error')
    await codes.setValue('Token_Expired, ')
    expect((codes.element as HTMLInputElement).value).toBe('Token_Expired, ')
    await codes.setValue('Token_Expired, rate.limit-v2')
    await statuses.setValue('400, 429, 599')
    await w.get('form').trigger('submit'); await flushPromises()
    expect(operations.saveConfig).toHaveBeenCalledWith({ ...healthConfig(), rules: [{ ...healthRule(), error_codes: ['Token_Expired', 'rate.limit-v2'], http_statuses: [400, 429, 599] }] })
    expect((w.get('input[aria-label="自定义错误码（逗号分隔）"]').element as HTMLInputElement).value).toBe('Token_Expired, rate.limit-v2')
    expect((w.get('input[aria-label="HTTP 状态码（逗号分隔）"]').element as HTMLInputElement).value).toBe('400, 429, 599')
    expect(w.text()).toContain('同请求只计一次')
    expect(w.text()).toContain('取消、本站容量和明确的内容或上下文错误始终排除')
    w.unmount()
  })
  it.each([
    { codes: 'Token_Expired', statuses: '', expectedCodes: ['Token_Expired'], expectedStatuses: undefined },
    { codes: '', statuses: '401', expectedCodes: undefined, expectedStatuses: [401] },
  ])('allows a classless rule with codes=$codes and statuses=$statuses', async ({ codes, statuses, expectedCodes, expectedStatuses }) => {
    vi.mocked(operations.getConfig).mockResolvedValue({ ...healthConfig(), rules: [healthRule()] })
    const w = mount(AccountOperationsHealthView); await flushPromises()
    await w.get('input[aria-label="自定义错误码（逗号分隔）"]').setValue(codes)
    await w.get('input[aria-label="HTTP 状态码（逗号分隔）"]').setValue(statuses)
    await w.get('form').trigger('submit'); await flushPromises()
    expect(operations.saveConfig).toHaveBeenCalledWith({ ...healthConfig(), rules: [{ ...healthRule(), error_codes: expectedCodes, http_statuses: expectedStatuses }] })
    w.unmount()
  })
  it.each([
    { label: 'empty conditions', codes: '', statuses: '', error: '至少选择一种错误类型、错误码或状态码' },
    { label: 'regex or message text', codes: 'token.*', statuses: '', error: '错误码最多 32 项' },
    { label: 'non-ASCII code', codes: '账号过期', statuses: '', error: '错误码最多 32 项' },
    { label: 'long code', codes: 'x'.repeat(81), statuses: '', error: '错误码最多 32 项' },
    { label: 'too many codes', codes: Array.from({ length: 33 }, (_, i) => `error_${i}`).join(','), statuses: '', error: '错误码最多 32 项' },
    { label: 'cancellation status', codes: '', statuses: '499', error: '状态码最多 32 项' },
    { label: 'low status', codes: '', statuses: '399', error: '状态码最多 32 项' },
    { label: 'high status', codes: '', statuses: '600', error: '状态码最多 32 项' },
    { label: 'malformed status', codes: '', statuses: '500error', error: '状态码最多 32 项' },
    { label: 'decimal status', codes: '', statuses: '401.5', error: '状态码最多 32 项' },
    { label: 'too many statuses', codes: '', statuses: Array.from({ length: 33 }, (_, i) => i + 500).join(','), error: '状态码最多 32 项' },
  ])('rejects $label before saving health rules', async ({ codes, statuses, error }) => {
    vi.mocked(operations.getConfig).mockResolvedValue({ ...healthConfig(), rules: [healthRule()] })
    const w = mount(AccountOperationsHealthView); await flushPromises()
    await w.get('input[aria-label="自定义错误码（逗号分隔）"]').setValue(codes)
    await w.get('input[aria-label="HTTP 状态码（逗号分隔）"]').setValue(statuses)
    await w.get('form').trigger('submit'); await flushPromises()
    expect(operations.saveConfig).not.toHaveBeenCalled()
    expect(w.text()).toContain(error)
    w.unmount()
  })
})

describe('procurement UI confirmation and uncertain outcomes', () => {
  it('creates standard suppliers without vendor presets, implicit URLs or field mappings', async () => {
    const w = mount(AccountSuppliersPanel); await flushPromises()
    await button(w, '添加供应商').trigger('click')
    expect(w.text()).toContain('账号供应商统一协议 v1')
    expect(w.text()).not.toContain('协议预设')
    expect(w.text()).not.toContain('协议路径与字段映射')
    expect((w.get('input[type="url"]').element as HTMLInputElement).value).toBe('')
    expect(suppliers.createSupplier).not.toHaveBeenCalled()
    w.unmount()
  })
  it('discloses the shared-origin budget limitation across different customer keys', async () => {
    const w = mount(AccountProcurementView); await flushPromises()
    await button(w, '预算').trigger('click')
    expect(w.text()).toContain('协议 + 主机 + 端口')
    expect(w.text()).toContain('不同密钥或客户共享预算上限、预占和已消费金额')
    expect(w.text()).toContain('不能作为独立客户钱包管理')
    w.unmount()
  })
  it('requires explicit purchase authorization before turning on the saved switches', async () => {
    const w = mount(AccountProcurementView); await flushPromises()
    await w.findAll('[role="switch"]')[0].trigger('click')
    expect(button(w, '保存采购开关').attributes('disabled')).toBeDefined()
    await w.get('form').trigger('submit'); expect(procurement.saveConfig).not.toHaveBeenCalled()
    await w.get('[role="checkbox"]').trigger('click'); await w.get('form').trigger('submit'); await flushPromises()
    expect(procurement.saveConfig).toHaveBeenCalledWith({ revision: 2, purchasing_enabled: true, automation_enabled: false })
    expect(shared.run).toHaveBeenCalled(); w.unmount()
  })
  it('cannot purchase while the server purchase gate is disabled', async () => {
    const w = mount(ProcurementPurchasePanel, { props: { enabled: false, suppliers: [supplier()], groups: [], proxies: [], initialChannel: 7 } })
    await button(w, '获取当前报价').trigger('click'); await flushPromises()
    expect(button(w, '确认采购 1 个账号').attributes('disabled')).toBeDefined()
    expect(w.text()).toContain('需要的新 IPv6 地址在实际交付时分配')
    await w.get('form').trigger('submit'); expect(procurement.purchase).not.toHaveBeenCalled(); w.unmount()
  })
  it('confirms current quote and preserves the exact purchase intent after a lost response and remount', async () => {
    const props = { enabled: true, suppliers: [supplier()], groups: [], proxies: [], initialChannel: 7 }
    const w = mount(ProcurementPurchasePanel, { props })
    await button(w, '获取当前报价').trigger('click'); await flushPromises()
    expect(w.text()).toContain('测试条款：真实租期以交付为准')
    await w.get('form').trigger('submit'); expect(procurement.purchase).not.toHaveBeenCalled()
    await w.findAll('[role="checkbox"]').at(-1)!.trigger('click')
    vi.mocked(procurement.purchase).mockRejectedValueOnce(new Error('response lost'))
    await w.get('form').trigger('submit'); await flushPromises()
    const sent = vi.mocked(procurement.purchase).mock.calls[0][0]
    expect(sent).toMatchObject({ channel_id: 7, quote_version: 5, quote_digest: 'c'.repeat(64), max_unit_price: '12.50', confirm: true })
    expect(sent.request_id).toMatch(/^[\da-f-]{36}$/)
    w.unmount()
    const again = mount(ProcurementPurchasePanel, { props }); await flushPromises()
    expect(again.text()).toContain(sent.request_id)
    await again.findAll('[role="checkbox"]').at(-1)!.trigger('click')
    await again.get('form').trigger('submit'); await flushPromises()
    expect(procurement.purchase).toHaveBeenNthCalledWith(2, sent)
    expect(sessionStorage.getItem('account-procurement-pending:1')).toBeNull(); again.unmount()
  })
  it('requires unblock confirmation while keeping independent states and unknown real lease visible', async () => {
    const w = mount(ProcurementOrdersPanel, { props: { suppliers: [supplier()] } }); await flushPromises()
    for (const label of ['供应商任务', '权益', '计费', '下载', '入库', '未知，待核对']) expect(w.text()).toContain(label)
    await button(w, '解除需求阻塞').trigger('click')
    expect(w.text()).toContain('原订单不会取消')
    expect(button(w, '确认解除阻塞').attributes('disabled')).toBeDefined()
    expect(procurement.unblockOrder).not.toHaveBeenCalled()
    await w.get('[role="checkbox"]').trigger('click'); await button(w, '确认解除阻塞').trigger('click'); await flushPromises()
    expect(procurement.unblockOrder).toHaveBeenCalledWith('test-order'); expect(shared.run).toHaveBeenCalled(); w.unmount()
  })
  it('requires fresh review after an explicit quote rejection and keeps tied order cursors', async () => {
    const purchase = mount(ProcurementPurchasePanel, { props: { enabled: true, suppliers: [supplier()], groups: [], proxies: [], initialChannel: 7 } })
    await button(purchase, '获取当前报价').trigger('click'); await flushPromises()
    await purchase.findAll('[role="checkbox"]').at(-1)!.trigger('click')
    vi.mocked(procurement.purchase).mockRejectedValueOnce({ status: 409, reason: 'PROCUREMENT_CONFLICT', message: '报价已更新' })
    await purchase.get('form').trigger('submit'); await flushPromises()
    expect(sessionStorage.getItem('account-procurement-pending:1')).toBeNull()
    expect(button(purchase, '确认采购 1 个账号').attributes('disabled')).toBeDefined(); purchase.unmount()
    const before = '2026-12-03T00:00:00.123456Z'
    vi.mocked(procurement.getOrders).mockResolvedValueOnce({ items: [order()], next_before: before, next_before_id: 'last-order' })
    const orders = mount(ProcurementOrdersPanel, { props: { suppliers: [supplier()] } }); await flushPromises()
    await button(orders, '下一页').trigger('click'); await flushPromises()
    expect(procurement.getOrders).toHaveBeenLastCalledWith({ before, before_id: 'last-order', channel_id: undefined }); orders.unmount()
  })
  it('shows pending admission separately from a linked account and normalized billing', async () => {
    vi.mocked(procurement.getOrders).mockResolvedValue({ items: [{ ...order(), account_id: 123, admission_status: 'pending_admission', billing_state: 'unknown', billing_status: 'consumed' }], next_before: '' })
    const w = mount(ProcurementOrdersPanel, { props: { suppliers: [supplier()] } }); await flushPromises()
    expect(w.text()).toContain('等待准入验证'); expect(w.text()).toContain('关联账号 #123'); expect(w.text()).toContain('计费归一状态: 未知')
    expect(w.text()).not.toContain('已入库'); w.unmount()
  })
  it('keeps a delivery awaiting egress blocked before an account exists and shows binding separately', async () => {
    vi.mocked(procurement.getOrders).mockResolvedValue({ items: [{ ...order(), account_id: 0, admission_status: 'pending_admission', admission_binding_state: 'bound', admission_bound_at: '2026-12-03T00:00:00Z', error_code: 'admission_egress_pending' }], next_before: '' })
    const w = mount(ProcurementOrdersPanel, { props: { suppliers: [supplier()] } }); await flushPromises()
    expect(w.text()).toContain('等待准入验证'); expect(w.text()).toContain('等待分配交付出口')
    expect(w.text()).not.toContain('关联账号'); expect(w.text()).not.toContain('前往账号准入验证'); expect(w.text()).not.toContain('已入库')
    expect(button(w, '解除需求阻塞').exists()).toBe(true)
    await button(w, '订单详情').trigger('click')
    expect(w.text()).toContain('入库设置绑定'); expect(w.text()).toContain('已绑定订单')
    w.unmount()
  })
})

describe('supplier credentials', () => {
  it('edits metadata without reading back or overwriting the stored secrets', async () => {
    const w = mount(AccountSuppliersPanel); await flushPromises()
    await w.get('button[aria-label="编辑供应商"]').trigger('click'); await flushPromises()
    expect(w.get('input[type="number"]').attributes('max')).toBe('4')
    expect(w.text()).toContain('协议 + 主机 + 端口')
    expect(w.text()).toContain('不能作为独立客户钱包管理')
    for (const input of w.findAll('input[type="password"]')) expect((input.element as HTMLInputElement).value).toBe('')
    await w.get('form').trigger('submit'); await flushPromises()
    const [, input] = vi.mocked(suppliers.updateSupplier).mock.calls[0]
    expect(input.api_key).toBeUndefined(); expect(input.proxy_url).toBeUndefined(); expect(input.enabled).toBe(true)
    expect(shared.run).toHaveBeenCalled(); w.unmount()
  })
})
