import { apiClient } from '../client'
import { SILENT_STEP_UP } from '../silentStepUp'

export interface NativeSmartWsStatus {
  available: boolean
  enabled: boolean
  state?: 'disabled' | 'invalid_groups' | 'blocked_by_gateway' | 'initialization_failed' | 'waiting_for_request' | 'running' | 'closed'
  configured_enabled?: boolean
  group_ids?: number[]
  gateway_ready?: boolean
  force_http?: boolean
  pool_initialized?: boolean
  closed?: boolean
  connections?: number
  connecting?: number
  active?: number
  idle?: number
  waiting?: number
  capacity_limit?: number
  account_capacity?: number
  identity_capacity?: number
  wait_limit_ms?: number
  cold_wait_limit_ms?: number
  dispatched?: number
  reused?: number
  dispatch_uncertain?: number
  wait_timeout?: number
  request_limit_bytes?: number
}

export const getNativeSmartWsStatus = async () =>
  (await apiClient.get<NativeSmartWsStatus>('/admin/gateway/native-smartws', SILENT_STEP_UP)).data
