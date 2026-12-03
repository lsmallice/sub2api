<template>
  <form class="min-w-0 space-y-5" @submit.prevent="submit">
    <UAlert v-if="!enabled" role="status" color="neutral" variant="subtle" :title="text('新采购已关闭', 'New purchases are disabled')" :description="text('已提交的订单继续查询和交付。', 'Submitted orders continue polling and delivery.')" />
    <UAlert v-if="error" role="alert" color="error" variant="subtle" :title="error" />
    <UAlert v-if="notice" role="status" color="success" variant="subtle" :title="notice" />
    <UAlert v-if="pending" role="status" color="warning" variant="subtle" :title="text('此采购已发起，结果待确认', 'This purchase has been attempted; its result is pending')" :description="text('重试会使用同一请求编号和采购内容。请先核对订单，不要另买一份。', 'Retry reuses the same request ID and purchase details. Check orders before creating another purchase.')" />
    <fieldset :disabled="busy || !!pending" class="min-w-0 space-y-4">
      <div class="grid min-w-0 gap-4 sm:grid-cols-2">
        <UFormField :label="text('指定供应商', 'Selected supplier')"><USelect v-model="channelId" :items="supplierOptions" :disabled="!!pending" class="w-full" @update:model-value="resetQuote" /></UFormField>
        <div class="flex items-end"><UButton icon="i-lucide-refresh-cw" color="neutral" variant="outline" :loading="quoteLoading" :disabled="!channelId || !!pending" :label="text('获取当前报价', 'Fetch current quote')" @click="fetchQuotes" /></div>
      </div>
      <UFormField v-if="catalog" :label="text('套餐', 'Plan')"><USelect v-model="plan" :items="planOptions" class="w-full" @update:model-value="confirmed = false" /></UFormField>
      <div v-if="quote" class="space-y-3 border-y border-default py-4">
        <dl class="grid min-w-0 gap-3 text-sm sm:grid-cols-3">
          <div><dt class="text-muted">{{ text('本次价格', 'Purchase price') }}</dt><dd class="text-lg font-semibold">{{ quote.price }} {{ text('积分', 'points') }}</dd></div>
          <div><dt class="text-muted">{{ text('报价版本', 'Quote version') }}</dt><dd>{{ quote.price_version }}</dd></div>
          <div><dt class="text-muted">{{ text('报价时间', 'Quoted at') }}</dt><dd>{{ time(catalog?.fetched_at) }}</dd></div>
        </dl>
        <p class="whitespace-pre-wrap break-words text-sm">{{ quote.terms || text('供应商未提供条款', 'No supplier terms provided') }}</p>
        <p class="text-sm text-muted">{{ text('手动采购只使用所选渠道，不触发采购备用渠道。实际租期以验证后的交付为准；缺失租期会进入人工核对。', 'Manual purchase uses only this supplier. The verified delivery defines the real lease; missing leases require manual review.') }}</p>
      </div>
      <AdmissionFields v-model="admission" :groups="groups" :proxies="proxies" :disabled="busy || !!pending" />
    </fieldset>
    <div v-if="pending" class="space-y-2 border-y border-default py-4 text-sm">
      <p class="break-all">{{ text('请求编号', 'Request ID') }}: {{ pending.input.request_id }}</p>
      <p>{{ pending.supplierName }} · {{ pending.input.plan }} · {{ pending.input.max_unit_price }} {{ text('积分', 'points') }}</p>
      <p class="whitespace-pre-wrap break-words">{{ pending.terms }}</p>
    </div>
    <UCheckbox v-model="confirmed" :disabled="busy || !enabled || (!quote && !pending)" :label="text('我确认所选渠道、当前报价和条款，并同意此次采购可能扣费。', 'I confirm this supplier, current quote and terms, and authorize this paid purchase.')" />
    <div class="flex flex-wrap items-center gap-3">
      <UButton type="submit" icon="i-lucide-shopping-cart" :loading="busy" :disabled="!canSubmit" :label="pending ? text('使用同一编号重试', 'Retry the same purchase') : text('确认采购 1 个账号', 'Confirm purchase of 1 account')" />
      <UButton v-if="pending" color="neutral" variant="outline" :label="text('查看订单', 'View orders')" @click="emit('orders')" />
    </div>
    <TotpStepUpDialog :controller="stepUp" />
  </form>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { isAxiosError } from 'axios'
import { useAuthStore } from '@/stores/auth'
import { useStepUp, isStepUpCancelled } from '@/composables/useStepUp'
import TotpStepUpDialog from '@/components/auth/TotpStepUpDialog.vue'
import AdmissionFields from './AdmissionFields.vue'
import type { AdminGroup, Proxy } from '@/types'
import type { AdmissionOverrides } from '@/api/admin/accountOperations'
import * as suppliersApi from '@/api/admin/accountSuppliers'
import * as api from '@/api/admin/accountProcurement'
import { extractApiErrorMessage } from '@/utils/apiError'
import { useAccountOperationsUi } from './useAccountOperationsUi'

const props = defineProps<{ enabled: boolean; suppliers: suppliersApi.AccountSupplier[]; groups: AdminGroup[]; proxies: Proxy[]; initialChannel?: number }>()
const emit = defineEmits<{ purchased: [order: api.ProcurementOrder]; orders: [] }>()
const { text, time } = useAccountOperationsUi(), auth = useAuthStore(), stepUp = useStepUp()
const allowed = computed(() => auth.isAdmin && !auth.isAdminObserver)
const channelId = ref(props.initialChannel ?? 0), plan = ref(''), catalog = ref<suppliersApi.SupplierCatalog | null>(null)
const admission = ref<AdmissionOverrides>({}), confirmed = ref(false), busy = ref(false), quoteLoading = ref(false), error = ref(''), notice = ref('')
interface PendingPurchase { input: api.ProcurementPurchase; supplierName: string; terms: string }
const storageKey = `account-procurement-pending:${auth.user?.id ?? 'unknown'}`
function readPending(): PendingPurchase | null {
  try { const parsed = JSON.parse(sessionStorage.getItem(storageKey) || 'null') as PendingPurchase | null; return parsed?.input?.request_id && parsed.input.quote_digest && parsed.input.channel_id ? parsed : null } catch { return null }
}
const pending = ref<PendingPurchase | null>(readPending())
const supplierOptions = computed(() => props.suppliers.filter(s => s.has_key && s.protocol.version === 'supplier-v1').map(s => ({ value: s.id, label: `${s.name}${s.enabled ? '' : ` · ${text('未启用', 'disabled')}`}` })))
const planOptions = computed(() => catalog.value?.items.filter(q => q.enabled && q.service === 'refill').map(q => ({ value: q.plan, label: `${q.plan} · ${q.price} ${text('积分', 'points')}` })) ?? [])
const quote = computed(() => catalog.value?.items.find(q => q.plan === plan.value && q.enabled && q.service === 'refill'))
const canSubmit = computed(() => allowed.value && props.enabled && confirmed.value && !busy.value && !quoteLoading.value && (!!pending.value || (!!quote.value?.digest && !!props.suppliers.find(s => s.id === channelId.value && s.enabled && s.has_key && s.protocol.version === 'supplier-v1'))))
let alive = true, sequence = 0
function resetQuote() { sequence++; catalog.value = null; plan.value = ''; confirmed.value = false; error.value = ''; quoteLoading.value = false }
watch(admission, () => { if (!pending.value) confirmed.value = false }, { deep: true })
async function fetchQuotes() {
  if (!allowed.value || !channelId.value || pending.value) return
  resetQuote(); const current = ++sequence; quoteLoading.value = true
  try { const value = await suppliersApi.getCatalog(channelId.value); if (alive && current === sequence) { catalog.value = value; plan.value = value.items.find(q => q.enabled && q.service === 'refill')?.plan ?? '' } }
  catch (e) { if (alive && current === sequence) error.value = extractApiErrorMessage(e, text('获取报价失败', 'Failed to fetch quotes')) }
  finally { if (alive && current === sequence) quoteLoading.value = false }
}
async function submit() {
  if (!canSubmit.value) return
  busy.value = true; error.value = notice.value = ''
  try {
    if (!pending.value && quote.value) {
      pending.value = { input: { request_id: crypto.randomUUID(), channel_id: channelId.value, plan: quote.value.plan, quote_version: quote.value.price_version, quote_digest: quote.value.digest, max_unit_price: quote.value.price, admission_overrides: JSON.parse(JSON.stringify(admission.value)), confirm: true }, supplierName: props.suppliers.find(s => s.id === channelId.value)?.name ?? `#${channelId.value}`, terms: quote.value.terms }
    }
    // Store before every attempt, including retries after a storage error.
    sessionStorage.setItem(storageKey, JSON.stringify(pending.value))
    const input = pending.value!.input
    const order = await stepUp.run(() => api.purchase(input))
    sessionStorage.removeItem(storageKey)
    if (alive) { pending.value = null; confirmed.value = false; notice.value = text('订单已创建，请在订单页查看交付状态', 'Order created. Track delivery on the orders tab.'); emit('purchased', order) }
  } catch (e) {
    if (alive && !isStepUpCancelled(e)) {
      const reason = isAxiosError(e) ? e.response?.data?.reason : (e as { reason?: string })?.reason
      // These explicit pre-purchase rejections cannot have submitted a paid order.
      if (['PROCUREMENT_CONFLICT', 'PROCUREMENT_DISABLED', 'PROCUREMENT_BUDGET', 'PROCUREMENT_INVALID'].includes(String(reason))) {
        sessionStorage.removeItem(storageKey); pending.value = null; resetQuote()
      }
      error.value = extractApiErrorMessage(e, text('采购结果待确认，请核对订单或使用同一编号重试', 'Purchase outcome is uncertain. Check orders or retry the same request.'))
    }
  }
  finally { if (alive) busy.value = false }
}
onBeforeUnmount(() => { alive = false; sequence++; stepUp.onCancel() })
</script>
