import type { AccountOpsSettings, AccountOpsThresholdAccount, AccountOpsEvent } from '../src/api/admin/accountOps'
import type { OpsAutomationConfig } from '../src/api/admin/opsAutomation'
import { channelOperationsPreviewRead } from './channel-operations-fixtures'
import type { RegionalStatus } from '../src/api/admin/serverless'
import { accountOperationsBetaPreviewRead } from './account-operations-beta-fixtures'

// Read-only, synthetic fixtures for the existing localhost-only preview. No upstream calls or writes.
export function operationsPreviewRead(path: string, query: URLSearchParams, timestamp: string): unknown {
  const beta = accountOperationsBetaPreviewRead(path, query, new Date().toISOString())
  if (beta !== undefined) return beta
  if (path === '/api/v1/admin/system/deployments') return {
    configured: true, revision: 1, observed_at: timestamp, green_percent: 25, candidate: 'green', can_rollback: true, can_finalize: false, drift: false,
    slots: {
      blue: { name: 'demo-blue', version: '2.4.11', healthy: true, running: true, port: 18102, connections: 37, background: true, requests: 12480, errors: 2 },
      green: { name: 'demo-green', version: '2.4.12', healthy: true, running: true, port: 18103, connections: 12, background: false, requests: 4160, errors: 0 },
    },
    job: { id: 'demo-release', action: 'rollout', status: 'paused', stage: 'observing', message: '灰度已暂停，保留当前流量比例', actor_id: 42, started_at: timestamp, updated_at: timestamp },
    history: [{ id: 'demo-prepare', action: 'prepare', status: 'succeeded', stage: 'complete', message: '候选实例健康检查通过', actor_id: 42, started_at: timestamp, updated_at: timestamp }],
  }
  if (path === '/api/v1/admin/system/deployments/releases') return { releases: [{ tag: 'v2.4.12', published_at: timestamp, url: 'https://github.com/lsmallice/sub2api/releases/tag/v2.4.12' }] }
  const config: AccountOpsSettings = {
    config: { enabled: false, recipient: '', balance_low: true, weekly_quota: true, cooldown_minutes: 60, webhooks: [], groups: [], balance_thresholds: [], quota_thresholds: [] },
    smtp_configured: false, dropped_signals: 0, storage_failures: 0, encryption_key_configured: false,
    admin_defaults: { email_available: false, email_masked: '', email_unavailable_reason: 'email_unavailable', bark_available: false, bark_configured: false, bark_enabled: false, bark_unavailable_reason: 'bark_unconfigured' },
  }
  const accounts: AccountOpsThresholdAccount[] = [
    { account_id: 901, account_name: '本地演示 · 美元资产', platform: 'openai', type: 'apikey', balance: 128.64, unit: 'USD', balance_status: 'ok', received_at: timestamp, usage_windows: [] },
    { account_id: 902, account_name: '本地演示 · 人民币资产', platform: 'openai', type: 'apikey', balance: 360, unit: 'CNY', balance_status: 'ok', received_at: timestamp, usage_windows: [] },
    { account_id: 903, account_name: '本地演示 · 待巡检账号', platform: 'anthropic', type: 'oauth', balance: null, unit: 'USD', balance_status: 'failed', received_at: timestamp, usage_windows: [{ window: '7d', label: '7d', used_percent: 92, status: 'ok', observed_at: timestamp }] },
  ]
  if (path === '/api/v1/admin/account-ops/config') return config
  if (path === '/api/v1/admin/account-ops/threshold-accounts') return { items: accounts }
  if (path === '/api/v1/admin/account-ops/groups') return { groups: [] }
  if (path === '/api/v1/admin/account-ops/alerts') return { items: [] as AccountOpsEvent[], has_more: false }
  if (path === '/api/v1/admin/credential-guard') return { items: [] }
  if (path === '/api/v1/admin/ops-automation') {
    const automation: OpsAutomationConfig = {
      revision: 'local-demo', updated_at: timestamp,
      oauth: ['openai', 'anthropic', 'gemini'].map(platform => ({ enabled: false, platform, concurrency: 3, priority: 50, load_factor: 1, group_ids: [] })),
      ramp: { enabled: false, group_ids: [], successes_per_step: 20, step: 1, maximum: 100, cooldown_seconds: 60 },
      ranking: { enabled: false, group_ids: [], mode: 'balanced', window_minutes: 60, minimum_samples: 10, quality_weight: 30, latency_weight: 45, cost_weight: 25 },
      oauth_fallback: { enabled: false, group_ids: [], minimum_quality: 1, minimum_quota_percent: 10, maximum_load_percent: 90 },
      admission: { enabled: false, platforms: ['openai'], model: '' },
    }
    return automation
  }
  if (path === '/api/v1/admin/ops-automation/reasoning') return []
  const channelData = channelOperationsPreviewRead(path, query, timestamp)
  if (channelData !== undefined) return channelData
  if (path === '/api/v1/admin/request-captures/config') return { enabled: false, id1_diagnostic_enabled: false, diagnostic_user_ids: [], quota_mib: 128, retention_days: 1, instance_id: 'local-demo', storage_ready: true }
  if (path === '/api/v1/admin/request-captures') return { items: [], has_more: false, stats: { instance_id: 'local-demo', used_bytes: 0, buffer_bytes: 0, peak_buffer_bytes: 0, active_requests: 0, admission_skipped: 0, storage_error: false } }
  if (path === '/api/v1/admin/serverless') {
    const status: RegionalStatus = {
      config: { enabled: false, established: false, revision: 'local-demo', pods: [], regions: [] },
      pods: [], stats: {}, runtime: { node_id: 'local-demo', gateway_node: false, secret_configured: false, redis_configured: false, private_network_configured: false },
    }
    return status
  }
}
