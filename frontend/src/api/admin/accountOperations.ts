import { apiClient } from '../client'
import { SILENT_STEP_UP } from '../silentStepUp'

export interface AccountHealthRule {
  id: string
  mode: 'consecutive' | 'window'
  threshold: number
  window_seconds: number
  cooldown_seconds: number
  group_ids: number[]
  error_classes: string[]
  error_codes?: string[]
  http_statuses?: number[]
}

export interface RequestFallbackTarget {
  group_id: number
  account_id: number
  models: string[]
  protocols: string[]
}

export interface AccountOperationsConfig {
  revision: number
  observation_enabled: boolean
  health_enabled: boolean
  freshness_seconds: number
  rules: AccountHealthRule[]
  request_fallback: { enabled: boolean; targets: RequestFallbackTarget[] }
}

export interface AccountHealthSnapshot {
  account_id: number
  platform: string
  group_ids: number[]
  health: string
  concurrency: number
  lease_until: string | null
  lease_known: boolean
  last_success_at: string | null
  last_failure_at: string | null
  pause_until: string | null
  pause_owner: string
  pause_token?: string
}

export interface AccountFallbackDemand {
  group_id: number
  account_id: number
  state: string
  reason: string
  updated_at: string
}

export interface AccountOperationsSnapshot {
  revision: number
  known: boolean
  degraded: boolean
  observed_at: string
  fresh_until: string
  accounts: AccountHealthSnapshot[]
  fallback: AccountFallbackDemand[]
}

export interface AccountOperationsEvent {
  id: number
  account_id?: number
  group_id?: number
  kind: string
  reason: string
  created_at: string
}

export interface AdmissionOverrides {
  platform?: string
  group_ids?: number[]
  concurrency?: number
  priority?: number
  load_factor?: number
  proxy_id?: number
  ws_mode?: string
}

const base = '/admin/account-operations'
export const getConfig = async () => (await apiClient.get<AccountOperationsConfig>(`${base}/config`, SILENT_STEP_UP)).data
export const saveConfig = async (input: AccountOperationsConfig) => (await apiClient.put<AccountOperationsConfig>(`${base}/config`, input)).data
export const getSnapshot = async () => (await apiClient.get<AccountOperationsSnapshot>(`${base}/snapshot`, SILENT_STEP_UP)).data
export const getEvents = async (before?: number, limit = 20) => {
  const { data } = await apiClient.get<AccountOperationsEvent[]>(`${base}/events`, { ...SILENT_STEP_UP, params: { before_id: before, limit } })
  return { items: data ?? [], has_more: (data?.length ?? 0) === limit }
}
export const getTransport = async () => (await apiClient.get<{ enabled: boolean; closed?: boolean }>(`${base}/transport`, SILENT_STEP_UP)).data
export const recoverAccount = async (id: number, pauseToken: string) => (await apiClient.post(`${base}/accounts/${id}/recover`, { pause_token: pauseToken, confirm: true })).data
