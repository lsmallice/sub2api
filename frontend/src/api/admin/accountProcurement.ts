import { apiClient } from '../client'
import { SILENT_STEP_UP } from '../silentStepUp'
import type { AdmissionOverrides } from './accountOperations'

export interface ProcurementConfig { purchasing_enabled: boolean; automation_enabled: boolean; revision: number }
export interface ProcurementRule {
  id: number
  revision: number
  name: string
  enabled: boolean
  group_id: number
  reserve_target: number
  forecast_hours: number
  max_in_flight: number
  capacity_used_percent: number
  capacity_observed_seconds: number
  quota_remaining_percent: number
  lease_remaining_minutes: number
  max_healthy_accounts: number
  unblock_after_minutes: number
  channel_id: number
  backup_channel_id?: number
  procurement_failover: boolean
  plan: string
  backup_plan?: string
  max_unit_price: string
  admission_overrides: AdmissionOverrides
}
export interface ProcurementPurchase {
  request_id: string
  channel_id: number
  plan: string
  quote_version: number
  quote_digest: string
  max_unit_price: string
  admission_overrides: AdmissionOverrides
  confirm: boolean
}
export interface ProcurementForecast {
  rule_id: number
  known: boolean
  reason?: string
  snapshot: string
  future_reserve: number
  in_flight: number
  deficit: number
}
export interface ProcurementOrder {
  id: string
  request_id: string
  rule_id?: number
  rule_revision?: number
  replacement_for?: string
  manual: boolean
  trigger?: string
  channel_id: number
  channel_name: string
  template_version: string
  wallet_key: string
  plan: string
  price: string
  quote_version: number
  terms: string
  idempotency_key: string
  submission_body: string
  admission_snapshot: Record<string, unknown>
  admission_binding_state?: 'pending' | 'bound'
  admission_bound_at?: string | null
  supplier_order_id: string
  supplier_status: string
  entitlement_status: string
  billing_status: string
  billing_state?: string
  download_status: string
  admission_status: string
  delivery_version: number
  applied_version: number
  identity?: string
  lease_expires_at: string | null
  account_id?: number
  result_ready: boolean
  budget_state: string
  demand_blocking: boolean
  unblocked_at: string | null
  submission_started_at: string | null
  attempts: number
  error_code: string
  next_poll_at: string
  poll_stopped: boolean
  created_at: string
  updated_at: string
}
export interface ProcurementBudget {
  wallet_key: string
  limit: string
  reserved: string
  spent: string
  available: string | null
  observed_at: string | null
}

const base = '/admin/account-procurement'
export const getConfig = async () => (await apiClient.get<ProcurementConfig>(`${base}/config`, SILENT_STEP_UP)).data
export const saveConfig = async (input: ProcurementConfig) => (await apiClient.put<ProcurementConfig>(`${base}/config`, input)).data
export const getRules = async () => (await apiClient.get<{ items: ProcurementRule[] }>(`${base}/rules`, SILENT_STEP_UP)).data
export const getForecasts = async () => (await apiClient.get<{ items: ProcurementForecast[] }>(`${base}/forecasts`, SILENT_STEP_UP)).data
export const saveRule = async (input: ProcurementRule) => input.id
  ? (await apiClient.put<ProcurementRule>(`${base}/rules/${input.id}`, input)).data
  : (await apiClient.post<ProcurementRule>(`${base}/rules`, input)).data
export const getOrders = async (query: { before?: string; before_id?: string; limit?: number; channel_id?: number; rule_id?: number } = {}) => (await apiClient.get<{ items: ProcurementOrder[]; next_before: string; next_before_id?: string }>(`${base}/orders`, { ...SILENT_STEP_UP, params: { limit: 20, ...query } })).data
export const purchase = async (input: ProcurementPurchase) => (await apiClient.post<ProcurementOrder>(`${base}/orders`, input)).data
export const unblockOrder = async (id: string) => (await apiClient.post(`${base}/orders/${encodeURIComponent(id)}/unblock`, { confirm: true })).data
export const getBudgets = async () => (await apiClient.get<{ items: ProcurementBudget[] }>(`${base}/budgets`, SILENT_STEP_UP)).data
