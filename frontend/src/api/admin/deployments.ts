import { apiClient } from '../client'

export type Slot = 'blue' | 'green'
export interface Instance {
  name: string
  version: string
  healthy: boolean
  running: boolean
  connections: number | null
  background: boolean
  port: number
  requests: number
  errors: number
}
export interface DeploymentJob {
  id: string
  action: string
  status: string
  stage: string
  message: string
  actor_id: number
  started_at: string
  updated_at: string
}
export interface DeploymentStatus {
  configured: boolean
  revision: number
  observed_at: string
  green_percent: number
  slots: Record<Slot, Instance>
  job: DeploymentJob | null
  history: DeploymentJob[]
  can_rollback: boolean
  can_finalize: boolean
  candidate: Slot | null
  drift: boolean
}
export interface Release { tag: string; published_at: string; url: string }
export interface DeploymentCommand {
  action: 'prepare' | 'traffic' | 'rollout' | 'pause' | 'resume' | 'rollback' | 'finalize'
  revision: number
  request_id: string
  tag?: string
  slot?: Slot
  percent?: number
  observe_seconds?: number
}
export const getDeploymentStatus = async () => (await apiClient.get<DeploymentStatus>('/admin/system/deployments')).data
export const getDeploymentReleases = async () => (await apiClient.get<{ releases: Release[] }>('/admin/system/deployments/releases')).data.releases
export const runDeploymentAction = async (command: DeploymentCommand) => (await apiClient.post<DeploymentJob>('/admin/system/deployments/actions', command, { headers: { 'Idempotency-Key': command.request_id } })).data
