import { apiClient } from '../client'
import type { Proxy } from '@/types'

export interface Ipv6Policy {
  auto_assign: boolean
  openai_template: 'inherit' | 'direct' | 'ipv6'
  revision: number
}
export interface Ipv6Status {
  configured: boolean
  available: boolean
  prefix: string
  issued: string
  ready: number
  pending: number
  error?: string
  policy: Ipv6Policy
}
export async function getIpv6Status() {
  return (await apiClient.get<Ipv6Status>('/admin/proxies/ipv6/status')).data
}
export async function saveIpv6Policy(policy: Ipv6Policy) {
  return (await apiClient.put<Ipv6Policy>('/admin/proxies/ipv6/settings', policy)).data
}
export async function allocateIpv6(operation: string) {
  return (await apiClient.post<Proxy>('/admin/proxies/ipv6/allocate', { operation }, { timeout: 20000 })).data
}
