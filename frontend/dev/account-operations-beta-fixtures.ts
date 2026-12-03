import type { AccountOperationsConfig, AccountOperationsSnapshot } from '../src/api/admin/accountOperations'
import type { AccountSupplier, SupplierCatalog } from '../src/api/admin/accountSuppliers'
import type { ProcurementConfig, ProcurementOrder, ProcurementRule } from '../src/api/admin/accountProcurement'

// The console-preview server is localhost-only. These GET fixtures never call a
// supplier or accept mutations, and all strategies remain disabled.
export function accountOperationsBetaPreviewRead(path: string, query: URLSearchParams, now: string): unknown {
  const config: AccountOperationsConfig = { revision: 1, observation_enabled: false, health_enabled: false, freshness_seconds: 300, rules: [{ id: 'demo-consecutive', mode: 'consecutive', threshold: 3, window_seconds: 300, cooldown_seconds: 300, group_ids: [1], error_classes: ['account_auth', 'account_upstream'], error_codes: ['token_expired'], http_statuses: [401] }], request_fallback: { enabled: false, targets: [] } }
  if (path === '/api/v1/admin/account-operations/config') return config
  if (path === '/api/v1/admin/account-operations/transport') return { enabled: false, closed: false }
  if (path === '/api/v1/admin/account-operations/events') return query.get('before_id') ? [] : [{ id: 1, account_id: 902, kind: 'health_paused', reason: 'account_auth', created_at: now }]
  if (path === '/api/v1/admin/account-operations/snapshot') {
    const snapshot: AccountOperationsSnapshot = { revision: 1, known: false, degraded: false, observed_at: now, fresh_until: new Date(Date.parse(now) + 5000).toISOString(), accounts: [
      { account_id: 901, platform: 'openai', group_ids: [1], health: 'healthy', concurrency: 3, lease_until: new Date(Date.parse(now) + 86400000 * 7).toISOString(), lease_known: true, last_success_at: now, last_failure_at: null, pause_until: null, pause_owner: '' },
      { account_id: 902, platform: 'openai', group_ids: [1], health: 'paused', concurrency: 3, lease_until: null, lease_known: false, last_success_at: null, last_failure_at: now, pause_until: now, pause_owner: 'account_operations', pause_token: 'demo-owned-pause' },
      { account_id: 904, platform: 'openai', group_ids: [1], health: 'paused', concurrency: 3, lease_until: null, lease_known: false, last_success_at: now, last_failure_at: new Date(Date.parse(now) - 600000).toISOString(), pause_until: new Date(Date.parse(now) - 300000).toISOString(), pause_owner: 'account_operations', pause_token: 'demo-verified-pause' },
      { account_id: 905, platform: 'openai', group_ids: [1], health: 'unknown', concurrency: 3, lease_until: null, lease_known: false, last_success_at: null, last_failure_at: null, pause_until: null, pause_owner: '' },
    ], fallback: [{ group_id: 1, account_id: 903, state: 'unavailable', reason: 'fallback_account_ineligible', updated_at: now }] }
    return snapshot
  }
  const suppliers: AccountSupplier[] = ['A', 'B'].map((name, index) => ({ id: index + 1, revision: 1, name: `供应商 ${name} · 本地演示`, enabled: false, base_url: `https://supplier-${name.toLowerCase()}.example.test/api/v1`, protocol: { preset: 'standard', version: 'supplier-v1', catalog_path: '/catalog', submit_path: '/refills', status_path: '/refills/{id}', delivery_path: '/refills/{id}/delivery' }, max_concurrency: 1, wallet_key: `demo-wallet-${index}`, budget_limit: '100', has_key: true, has_proxy: false }))
  if (path === '/api/v1/admin/account-suppliers') return { items: suppliers }
  if (/^\/api\/v1\/admin\/account-suppliers\/\d+\/catalog$/.test(path)) {
    const catalog: SupplierCatalog = { available: '80', reserved: '20', fetched_at: now, items: [{ service: 'refill', plan: 'demo-monthly', price: '12.50', price_version: 1, digest: 'a'.repeat(64), enabled: true, terms: '仅本地合成报价；无真实采购。真实租期在交付验证后确认。' }] }
    return catalog
  }
  if (path === '/api/v1/admin/account-procurement/config') return { revision: 1, purchasing_enabled: false, automation_enabled: false } satisfies ProcurementConfig
  if (path === '/api/v1/admin/account-procurement/rules') {
    const rule: ProcurementRule = { id: 1, revision: 1, name: '本地演示 · 未来储备', enabled: false, group_id: 1, reserve_target: 3, forecast_hours: 24, max_in_flight: 1, unblock_after_minutes: 0, channel_id: 1, backup_channel_id: 2, procurement_failover: false, plan: 'demo-monthly', backup_plan: 'demo-monthly', max_unit_price: '15', admission_overrides: { platform: 'openai' } }
    return { items: [rule] }
  }
  if (path === '/api/v1/admin/account-procurement/forecasts') return { items: [{ rule_id: 1, known: false, reason: 'health_unknown', snapshot: 'local-demo', future_reserve: 0, in_flight: 1, deficit: 0 }] }
  if (path === '/api/v1/admin/account-procurement/budgets') return { items: [{ wallet_key: 'demo-wallet-0', limit: '100', reserved: '12.50', spent: '0', available: null, observed_at: null }] }
  if (path === '/api/v1/admin/account-procurement/orders') {
    const order: ProcurementOrder = { id: 'local-demo-order', request_id: 'local-demo-request', manual: false, channel_id: 1, channel_name: '统一协议 · 本地演示', template_version: 'supplier-v1', wallet_key: 'demo-wallet-0', plan: 'demo-monthly', price: '12.50', quote_version: 1, terms: '本地演示条款，不产生真实费用。', idempotency_key: 'demo-idempotency', submission_body: '{}', admission_snapshot: { platform: 'openai', group_ids: [1], concurrency: 3, priority: 50 }, supplier_order_id: 'demo-supplier-order', supplier_status: 'review', entitlement_status: 'pending', billing_status: 'held', download_status: 'downloaded', admission_status: 'manual_review', delivery_version: 2, applied_version: 0, lease_expires_at: null, result_ready: true, budget_state: 'reserved', demand_blocking: true, unblocked_at: null, submission_started_at: now, attempts: 1, error_code: '', next_poll_at: new Date(Date.parse(now) + 20000).toISOString(), poll_stopped: false, created_at: now, updated_at: now }
    return { items: query.get('before') ? [] : [order], next_before: '' }
  }
}
