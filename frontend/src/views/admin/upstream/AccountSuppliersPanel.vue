<template>
  <section class="min-w-0 space-y-4" :aria-label="text('账号供应商', 'Account suppliers')">
    <div class="flex flex-wrap items-start justify-between gap-3">
      <div class="min-w-0"><h3 class="text-base font-semibold">{{ text('账号供应商', 'Account suppliers') }}</h3><p class="mt-1 text-sm text-muted">{{ text('采购和订单在自动化补号中管理。', 'Purchases and orders are managed in automated refill.') }}</p></div>
      <div class="flex flex-wrap gap-2"><UButton to="/protocols/account-supplier-v1.md" target="_blank" icon="i-lucide-file-code" color="neutral" variant="outline" :label="text('接口规范', 'API specification')" /><UTooltip :text="text('刷新', 'Refresh')"><UButton icon="i-lucide-refresh-cw" color="neutral" variant="outline" :disabled="busy || !allowed" :aria-label="text('刷新', 'Refresh')" @click="load" /></UTooltip><UButton icon="i-lucide-plus" :disabled="busy || !allowed" :label="text('添加供应商', 'Add supplier')" @click="edit()" /></div>
    </div>
    <UAlert v-if="!allowed" role="alert" color="warning" :title="text('需要主管理员权限', 'Primary administrator access required')" />
    <UAlert v-if="error" role="alert" color="error" variant="subtle" :title="error" />
    <UAlert v-if="notice" role="status" color="success" variant="subtle" :title="notice" />
    <UInput v-model="search" icon="i-lucide-search" class="w-full sm:w-72" :aria-label="text('搜索供应商', 'Search suppliers')" :placeholder="text('搜索名称或地址', 'Search name or address')" @update:model-value="page = 1" />
    <div class="divide-y divide-default border-y border-default">
      <article v-for="supplier in visible" :key="supplier.id" class="grid min-w-0 gap-3 py-4 sm:grid-cols-[1fr_auto]">
        <div class="min-w-0 space-y-2">
          <div class="flex flex-wrap items-center gap-2"><h4 class="font-medium">{{ supplier.name }}</h4><UBadge color="neutral" variant="subtle">{{ standard(supplier) ? text('统一协议 v1', 'Standard v1') : text('旧连接 · 仅原订单', 'Legacy · existing orders only') }}</UBadge><UBadge :color="supplier.enabled ? 'success' : 'neutral'" variant="subtle">{{ supplier.enabled ? text('已启用', 'Enabled') : text('未启用', 'Disabled') }}</UBadge></div>
          <p class="break-all text-xs text-muted">{{ supplier.base_url }}</p>
          <div class="flex flex-wrap gap-x-5 gap-y-1 text-sm"><span>{{ supplier.has_key ? text('密钥已加密保存', 'Encrypted key stored') : text('未设置密钥', 'No key configured') }}</span><span>{{ supplier.has_proxy ? text('已配置代理', 'Proxy configured') : text('直连', 'Direct connection') }}</span><span>{{ text('预算上限', 'Budget limit') }} {{ supplier.budget_limit }} {{ text('积分', 'points') }}</span></div>
        </div>
        <div v-if="standard(supplier)" class="flex flex-wrap items-start gap-2"><UButton icon="i-lucide-list" color="neutral" variant="outline" :disabled="busy" :label="text('套餐与报价', 'Catalog & quotes')" @click="showCatalog(supplier)" /><UTooltip :text="text('编辑供应商', 'Edit supplier')"><UButton icon="i-lucide-pencil" color="neutral" variant="ghost" :disabled="busy" :aria-label="text('编辑供应商', 'Edit supplier')" @click="edit(supplier)" /></UTooltip></div>
        <div v-else class="flex flex-wrap items-start gap-2"><p class="max-w-sm text-sm text-muted">{{ text('原订单继续查询。新采购请添加符合统一协议的供应商或外部转换服务地址。', 'Existing orders keep polling. Add a standard supplier endpoint or external adapter for new purchases.') }}</p><UButton v-if="supplier.enabled" icon="i-lucide-power" color="neutral" variant="outline" :disabled="busy" :label="text('停用旧连接', 'Disable legacy connection')" @click="disableLegacy(supplier)" /></div>
      </article>
      <p v-if="!loading && !visible.length" class="py-6 text-sm text-muted">{{ text('暂无匹配的供应商', 'No matching suppliers') }}</p>
    </div>
    <USkeleton v-if="loading" class="h-24 w-full" />
    <UPagination v-if="filtered.length > pageSize" v-model:page="page" :total="filtered.length" :items-per-page="pageSize" :sibling-count="0" />
    <BaseDialog :show="!!draft" :title="editingId ? text('编辑账号供应商', 'Edit account supplier') : text('添加账号供应商', 'Add account supplier')" :close-button-disabled="busy" @close="closeEdit">
      <form v-if="draft" class="min-w-0 space-y-4" @submit.prevent="save">
        <UAlert v-if="error" role="alert" color="error" variant="subtle" :title="error" />
        <UFormField :label="text('名称', 'Name')"><UInput v-model.trim="draft.name" required maxlength="120" class="w-full" :disabled="busy" /></UFormField>
        <div class="flex flex-wrap items-center justify-between gap-2 text-sm"><span class="text-muted">{{ text('接入协议', 'Protocol') }}</span><span>{{ text('账号供应商统一协议 v1', 'Account Supplier Protocol v1') }}</span></div>
        <UFormField :label="text('接口地址', 'API base URL')" :description="text('填写供应商实现的统一协议地址；不兼容时填写外部转换服务地址。', 'The supplier implements the standard API here. Use an external adapter URL for incompatible services.')"><UInput v-model.trim="draft.base_url" type="url" placeholder="https://supplier.example.com/api/v1" required class="w-full" :disabled="busy" /></UFormField>
        <UFormField :label="text('Bearer 密钥', 'Bearer key')" :help="editingId ? text('留空保留现有密钥；保存后不回显。', 'Leave empty to retain the stored key. It is never displayed again.') : text('只写入并加密保存。', 'Write-only, encrypted at rest.')"><UInput v-model="draft.api_key" type="password" autocomplete="new-password" :required="!editingId" class="w-full" :disabled="busy" /></UFormField>
        <UFormField :label="text('代理地址', 'Proxy URL')" :help="text('留空保留当前代理。含凭据的代理地址不会回显。', 'Leave empty to retain the current proxy. Proxy credentials are never returned.')"><UInput v-model="draft.proxy_url" type="password" autocomplete="new-password" class="w-full" :disabled="busy || draft.clear_proxy" /></UFormField>
        <UCheckbox v-if="editingId" v-model="draft.clear_proxy" :disabled="busy" :label="text('清除代理并使用直连', 'Clear proxy and connect directly')" />
        <div class="grid gap-4 sm:grid-cols-2">
          <UFormField :label="text('渠道并发上限', 'Channel concurrency')"><UInput v-model.number="draft.max_concurrency" type="number" min="1" max="4" required class="w-full" :disabled="busy" /></UFormField>
          <UFormField :label="text('共享钱包预算上限（积分）', 'Shared wallet budget limit (points)')"><UInput v-model="draft.budget_limit" type="text" inputmode="decimal" pattern="[0-9]+(\.[0-9]+)?" required class="w-full" :disabled="busy" /></UFormField>
        </div>
        <p class="text-sm text-muted">{{ text('本 beta 按同源地址（协议 + 主机 + 端口）聚合钱包预算。同源的不同密钥或客户共享预算上限、预占和已消费金额，不能作为独立客户钱包管理。修改此上限会影响同源渠道。', 'This beta aggregates wallet budgets by origin (scheme + host + port). Different keys or customers on the same origin share the limit, reservations and spending; independent customer wallets are not supported. Changing this limit affects all channels on that origin.') }}</p>
        <USwitch v-model="draft.enabled" :disabled="busy" :label="text('启用此供应商', 'Enable this supplier')" />
        <div class="flex flex-wrap justify-end gap-2 border-t border-default pt-4"><UButton color="neutral" variant="outline" :disabled="busy" :label="text('取消', 'Cancel')" @click="closeEdit" /><UButton type="submit" icon="i-lucide-save" :loading="busy" :disabled="busy" :label="text('保存供应商', 'Save supplier')" /></div>
      </form>
    </BaseDialog>
    <BaseDialog :show="!!catalogSupplier" :title="text('供应商套餐与报价', 'Supplier catalog & quotes')" width="wide" @close="catalogSupplier = null">
      <div v-if="catalogSupplier" class="min-w-0 space-y-4">
        <div class="flex flex-wrap items-center justify-between gap-2"><span class="font-medium">{{ catalogSupplier.name }}</span><UButton icon="i-lucide-refresh-cw" color="neutral" variant="outline" :loading="catalogLoading" :label="text('刷新报价', 'Refresh quotes')" @click="showCatalog(catalogSupplier)" /></div>
        <UAlert v-if="catalogError" color="error" variant="subtle" :title="catalogError" />
        <template v-if="catalog">
          <dl class="grid gap-3 text-sm sm:grid-cols-3"><div><dt class="text-muted">{{ text('钱包可用', 'Wallet available') }}</dt><dd>{{ catalog.available }} {{ text('积分', 'points') }}</dd></div><div><dt class="text-muted">{{ text('供应商预占', 'Supplier reserved') }}</dt><dd>{{ catalog.reserved }} {{ text('积分', 'points') }}</dd></div><div><dt class="text-muted">{{ text('报价时间', 'Fetched at') }}</dt><dd>{{ time(catalog.fetched_at) }}</dd></div></dl>
          <div class="divide-y divide-default border-y border-default"><article v-for="quote in catalog.items" :key="quote.plan" class="space-y-2 py-4"><div class="flex flex-wrap items-center justify-between gap-2"><span class="font-medium">{{ quote.plan }}</span><span>{{ quote.price }} {{ text('积分', 'points') }}</span></div><p class="text-xs text-muted">{{ quote.service }} · {{ text('报价版本', 'Quote version') }} {{ quote.price_version }} · {{ quote.enabled ? text('可采购', 'Available') : text('不可采购', 'Unavailable') }}</p><p class="whitespace-pre-wrap break-words text-sm">{{ quote.terms || text('供应商未提供条款', 'No terms provided') }}</p></article></div>
          <UButton :to="{ path: '/admin/account-procurement', query: { tab: 'purchase', channel: catalogSupplier.id } }" icon="i-lucide-shopping-cart" color="neutral" variant="outline" :label="text('前往手动采购', 'Open manual purchase')" />
        </template>
      </div>
    </BaseDialog>
    <TotpStepUpDialog :controller="stepUp" />
  </section>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import BaseDialog from '@/components/common/BaseDialog.vue'
import TotpStepUpDialog from '@/components/auth/TotpStepUpDialog.vue'
import { useStepUp, isStepUpCancelled } from '@/composables/useStepUp'
import { useAuthStore } from '@/stores/auth'
import * as api from '@/api/admin/accountSuppliers'
import { extractApiErrorMessage } from '@/utils/apiError'
import { useAccountOperationsUi } from '../account-operations/useAccountOperationsUi'

const { text, time } = useAccountOperationsUi(), auth = useAuthStore(), stepUp = useStepUp()
const allowed = computed(() => auth.isAdmin && !auth.isAdminObserver)
const rows = ref<api.AccountSupplier[]>([]), draft = ref<api.AccountSupplierInput | null>(null), editingId = ref(0)
const search = ref(''), page = ref(1), pageSize = 20, loading = ref(false), busy = ref(false), error = ref(''), notice = ref('')
const catalogSupplier = ref<api.AccountSupplier | null>(null), catalog = ref<api.SupplierCatalog | null>(null), catalogError = ref(''), catalogLoading = ref(false)
const filtered = computed(() => rows.value.filter(r => `${r.name} ${r.base_url}`.toLowerCase().includes(search.value.toLowerCase())))
const visible = computed(() => filtered.value.slice((page.value - 1) * pageSize, page.value * pageSize))
const standard = (supplier: api.AccountSupplier) => supplier.protocol.version === 'supplier-v1'
let alive = true, sequence = 0, catalogSequence = 0
const message = (e: unknown) => extractApiErrorMessage(e, text('供应商操作失败', 'Supplier operation failed'))
function edit(row?: api.AccountSupplier) {
  if (!allowed.value) return
  error.value = ''; editingId.value = row?.id ?? 0
  draft.value = { revision: row?.revision ?? 0, name: row?.name ?? '', enabled: row?.enabled ?? false, base_url: row?.base_url ?? '', api_key: '', proxy_url: '', clear_proxy: false, max_concurrency: row?.max_concurrency ?? 1, budget_limit: row?.budget_limit ?? '0' }
}
function closeEdit() { if (!busy.value) { draft.value = null; editingId.value = 0 } }
async function load() {
  if (!allowed.value) return
  const current = ++sequence; loading.value = true; error.value = ''
  try { const result = await api.listSuppliers(); if (alive && current === sequence) rows.value = result.items ?? [] }
  catch (e) { if (alive && current === sequence) error.value = message(e) }
  finally { if (alive && current === sequence) loading.value = false }
}
async function save() {
  if (!allowed.value || busy.value || !draft.value) return
  busy.value = true; error.value = notice.value = ''
  try {
    const input = JSON.parse(JSON.stringify(draft.value)) as api.AccountSupplierInput
    if (!input.api_key) delete input.api_key
    if (!input.proxy_url) delete input.proxy_url
    await stepUp.run(() => editingId.value ? api.updateSupplier(editingId.value, input) : api.createSupplier(input))
    if (alive) { draft.value = null; notice.value = text('供应商已保存', 'Supplier saved'); await load() }
  } catch (e) { if (alive && !isStepUpCancelled(e)) error.value = message(e) }
  finally { if (alive) busy.value = false }
}
async function disableLegacy(row: api.AccountSupplier) {
  if (!allowed.value || busy.value) return
  busy.value = true; error.value = notice.value = ''
  try {
    // Legacy rows accept exactly one change: switching them off. Sending the
    // stored values back unchanged proves the request touches nothing else.
    await stepUp.run(() => api.updateSupplier(row.id, { revision: row.revision, name: row.name, enabled: false, base_url: row.base_url, clear_proxy: false, max_concurrency: row.max_concurrency, budget_limit: row.budget_limit }))
    if (alive) { notice.value = text('旧连接已停用', 'Legacy connection disabled'); await load() }
  } catch (e) { if (alive && !isStepUpCancelled(e)) error.value = message(e) }
  finally { if (alive) busy.value = false }
}
async function showCatalog(row: api.AccountSupplier) {
  if (!allowed.value) return
  const current = ++catalogSequence; catalogSupplier.value = row; catalog.value = null; catalogError.value = ''; catalogLoading.value = true
  try { const data = await api.getCatalog(row.id); if (alive && current === catalogSequence) catalog.value = data }
  catch (e) { if (alive && current === catalogSequence) catalogError.value = message(e) }
  finally { if (alive && current === catalogSequence) catalogLoading.value = false }
}
onMounted(load)
onBeforeUnmount(() => { alive = false; sequence++; catalogSequence++; stepUp.onCancel() })
</script>
