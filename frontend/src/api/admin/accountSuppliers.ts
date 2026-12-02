import { apiClient } from '../client'
import { SILENT_STEP_UP } from '../silentStepUp'

export interface SupplierProtocol {
  preset: string
  version: string
  catalog_path: string
  submit_path: string
  status_path: string
  delivery_path: string
  identity_path?: string
  keys_path?: string
  catalog_fields?: Record<string, string>
  quote_fields?: Record<string, string>
  job_fields?: Record<string, string>
  delivery_fields?: Record<string, string>
}

export interface AccountSupplier {
  id: number
  revision: number
  name: string
  enabled: boolean
  base_url: string
  protocol: SupplierProtocol
  max_concurrency: number
  wallet_key: string
  budget_limit: string
  has_key: boolean
  has_proxy: boolean
}

export interface AccountSupplierInput {
  revision: number
  name: string
  enabled: boolean
  base_url: string
  preset: string
  protocol?: SupplierProtocol
  api_key?: string
  proxy_url?: string
  clear_proxy: boolean
  max_concurrency: number
  budget_limit: string
}

export interface SupplierQuote {
  service: string
  plan: string
  price: string
  price_version: number
  digest: string
  enabled: boolean
  terms: string
  reason?: string
}

export interface SupplierCatalog {
  available: string
  reserved: string
  items: SupplierQuote[]
  fetched_at: string
}

const base = '/admin/account-suppliers'
export const listSuppliers = async () => (await apiClient.get<{ items: AccountSupplier[] }>(base, SILENT_STEP_UP)).data
export const createSupplier = async (input: AccountSupplierInput) => (await apiClient.post<AccountSupplier>(base, input)).data
export const updateSupplier = async (id: number, input: AccountSupplierInput) => (await apiClient.put<AccountSupplier>(`${base}/${id}`, input)).data
export const getCatalog = async (id: number) => (await apiClient.get<SupplierCatalog>(`${base}/${id}/catalog`, SILENT_STEP_UP)).data
