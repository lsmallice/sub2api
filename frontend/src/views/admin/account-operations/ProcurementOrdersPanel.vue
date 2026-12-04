<template>
  <section class="min-w-0 space-y-4" :aria-label="text('采购订单', 'Purchase orders')">
    <div class="flex flex-wrap gap-3"><USelect v-model="channelId" :items="channelOptions" class="w-full sm:w-64" :aria-label="text('按供应商筛选', 'Filter supplier')" @update:model-value="reset" /><UButton icon="i-lucide-refresh-cw" color="neutral" variant="outline" :loading="loading" :label="text('刷新订单', 'Refresh orders')" @click="load(false)" /></div>
    <UAlert v-if="error" role="alert" color="error" variant="subtle" :title="error" />
    <UAlert v-if="notice" role="status" color="success" variant="subtle" :title="notice" />
    <div class="divide-y divide-default border-y border-default">
      <article v-for="order in rows" :key="order.id" class="min-w-0 space-y-3 py-4">
        <div class="flex flex-wrap items-start justify-between gap-3"><div class="min-w-0"><h3 class="break-words text-sm font-semibold">{{ order.channel_name }} · {{ order.plan }}</h3><p class="mt-1 break-all text-xs text-muted">{{ order.id }}</p></div><span class="text-sm tabular-nums">{{ order.price }} {{ text('积分', 'points') }}</span></div>
        <dl class="grid min-w-0 gap-3 text-sm sm:grid-cols-3 lg:grid-cols-5">
          <div v-for="field in stateFields" :key="field.key"><dt class="text-xs text-muted">{{ field.label }}</dt><dd class="mt-1 break-words">{{ status(String(order[field.key] ?? '')) }}</dd></div>
        </dl>
        <dl class="grid min-w-0 gap-3 text-sm sm:grid-cols-3">
          <div><dt class="text-xs text-muted">{{ text('真实租期截止', 'Real lease expiry') }}</dt><dd class="mt-1">{{ order.lease_expires_at ? time(order.lease_expires_at) : text('未知，待核对', 'Unknown, review required') }}</dd></div>
          <div><dt class="text-xs text-muted">{{ text('预算', 'Budget') }}</dt><dd class="mt-1">{{ status(order.budget_state) }}</dd></div>
          <div><dt class="text-xs text-muted">{{ text('下一次查询', 'Next poll') }}</dt><dd class="mt-1">{{ order.poll_stopped ? text('查询已结束', 'Polling finished') : time(order.next_poll_at) }}</dd></div>
        </dl>
        <UAlert v-if="order.unblocked_at" color="warning" variant="subtle" :title="text('已解除后续需求阻塞', 'Demand unblocked')" :description="text('原订单仍会查询并保留预占预算。原单和后续新单均可能交付和收费。', 'The original order keeps polling and retains its budget. Both this and later orders may deliver and charge.')" />
        <div class="flex flex-wrap items-center gap-3 text-xs text-muted"><span>{{ order.manual ? text('手动采购', 'Manual purchase') : text('规则补号', 'Rule refill') }}</span><span v-if="order.trigger">{{ text('原因', 'Trigger') }}: {{ triggerLabel(order.trigger) }}</span><span>{{ time(order.created_at) }}</span><span v-if="order.account_id">{{ text('关联账号', 'Linked account') }} #{{ order.account_id }}</span><span>{{ text('计费归一状态', 'Normalized billing') }}: {{ status(order.billing_state ?? 'unknown') }}</span><span v-if="order.error_code" class="break-all">{{ status(order.error_code) }}</span></div>
        <div class="flex flex-wrap gap-2"><UButton icon="i-lucide-file-text" color="neutral" variant="outline" :label="text('订单详情', 'Order details')" @click="detail = order" /><UButton v-if="order.admission_status === 'pending_admission' && order.account_id" to="/admin/ops-automation/health" icon="i-lucide-shield-check" color="neutral" variant="outline" :label="text('前往账号准入验证', 'Open admission verification')" /><UButton v-if="order.demand_blocking && !order.poll_stopped" icon="i-lucide-unlock" color="warning" variant="outline" :disabled="busy" :label="text('解除需求阻塞', 'Unblock demand')" @click="unblocking = order; confirmed = false; error = ''" /></div>
      </article>
      <p v-if="!loading && !rows.length" class="py-6 text-sm text-muted">{{ text('暂无采购订单', 'No purchase orders') }}</p>
    </div>
    <div class="flex flex-wrap gap-2"><UButton v-if="cursors.length > 1" color="neutral" variant="outline" :disabled="loading" :label="text('上一页', 'Previous')" @click="previous" /><UButton v-if="nextBefore" color="neutral" variant="outline" :disabled="loading" :label="text('下一页', 'Next')" @click="next" /></div>
    <BaseDialog :show="!!unblocking" :title="text('解除需求阻塞', 'Unblock demand')" :close-button-disabled="busy" @close="!busy && (unblocking = null)">
      <div v-if="unblocking" class="space-y-4">
        <p class="break-all text-sm">{{ unblocking.id }}</p>
        <UAlert color="warning" variant="subtle" :title="text('原订单不会取消', 'The original order is not cancelled')" :description="text('原单继续查询、下载和入库，预算预占保留。规则可创建新单，原单与新单都可能到货和收费。', 'Polling, download and admission continue, and the reserved budget stays held. A rule may create another order; both may deliver and charge.')" />
        <UAlert v-if="error" role="alert" color="error" variant="subtle" :title="error" />
        <UCheckbox v-model="confirmed" :disabled="busy" :label="text('我理解可能发生两笔收费，确认只解除需求阻塞。', 'I accept the possibility of two charges and confirm demand unblocking only.')" />
        <UButton icon="i-lucide-unlock" color="warning" :loading="busy" :disabled="busy || !confirmed" :label="text('确认解除阻塞', 'Confirm unblock')" @click="unblock" />
      </div>
    </BaseDialog>
    <BaseDialog :show="!!detail" :title="text('订单详情', 'Order details')" width="wide" @close="detail = null">
      <div v-if="detail" class="min-w-0 space-y-4 text-sm">
        <dl class="grid min-w-0 gap-4 sm:grid-cols-2"><div v-for="field in detailFields" :key="field.key" class="min-w-0"><dt class="text-xs text-muted">{{ field.label }}</dt><dd class="mt-1 break-all">{{ detail[field.key] || text('未提供', 'Not reported') }}</dd></div></dl>
        <dl v-if="detail.admission_binding_state" class="grid min-w-0 gap-4 sm:grid-cols-2"><div><dt class="text-xs text-muted">{{ text('入库设置绑定', 'Admission settings binding') }}</dt><dd class="mt-1">{{ detail.admission_binding_state === 'bound' ? text('已绑定订单', 'Bound to order') : text('等待绑定订单', 'Awaiting order binding') }}</dd></div><div><dt class="text-xs text-muted">{{ text('绑定时间', 'Bound at') }}</dt><dd class="mt-1">{{ time(detail.admission_bound_at) }}</dd></div></dl>
        <div class="border-t border-default pt-4"><h4 class="mb-2 font-medium">{{ text('下单时的条款', 'Terms at purchase') }}</h4><p class="whitespace-pre-wrap break-words">{{ detail.terms || text('供应商未提供条款', 'No supplier terms provided') }}</p></div>
        <div class="border-t border-default pt-4"><h4 class="mb-2 font-medium">{{ text('入库设置快照', 'Admission snapshot') }}</h4><pre class="max-h-64 overflow-auto whitespace-pre-wrap break-all text-xs">{{ JSON.stringify(detail.admission_snapshot, null, 2) }}</pre></div>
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
import * as api from '@/api/admin/accountProcurement'
import type { AccountSupplier } from '@/api/admin/accountSuppliers'
import { extractApiErrorMessage } from '@/utils/apiError'
import { useAccountOperationsUi } from './useAccountOperationsUi'

const props = defineProps<{ suppliers: AccountSupplier[] }>()
const emit = defineEmits<{ changed: [] }>()
const { text, status, time } = useAccountOperationsUi(), auth = useAuthStore(), stepUp = useStepUp()
const rows = ref<api.ProcurementOrder[]>([]), channelId = ref(0), loading = ref(false), busy = ref(false), error = ref(''), notice = ref('')
type OrderCursor = { before?: string; before_id?: string }
const cursors = ref<OrderCursor[]>([{}]), nextBefore = ref(''), nextBeforeId = ref('')
const unblocking = ref<api.ProcurementOrder | null>(null), detail = ref<api.ProcurementOrder | null>(null), confirmed = ref(false)
const channelOptions = computed(() => [{ value: 0, label: text('全部供应商', 'All suppliers') }, ...props.suppliers.map(s => ({ value: s.id, label: s.name }))])
function triggerLabel(trigger: string) {
  switch (trigger) {
    case 'capacity': return text('并发持续高位', 'Sustained capacity pressure')
    case 'lease': return text('账号有效期即将结束', 'Lease ending soon')
    case 'quota': return text('额度即将耗尽', 'Quota running low')
    case 'target': return text('健康账号不足目标', 'Below healthy account target')
    default: return trigger
  }
}
const stateFields = computed<Array<{ key: keyof api.ProcurementOrder; label: string }>>(() => [
  { key: 'supplier_status', label: text('供应商任务', 'Supplier task') }, { key: 'entitlement_status', label: text('权益', 'Entitlement') }, { key: 'billing_status', label: text('计费', 'Billing') },
  { key: 'download_status', label: text('下载', 'Download') }, { key: 'admission_status', label: text('入库', 'Admission') },
])
const detailFields = computed<Array<{ key: keyof api.ProcurementOrder; label: string }>>(() => [
  { key: 'id', label: text('本地订单', 'Local order') }, { key: 'supplier_order_id', label: text('供应商订单', 'Supplier order') },
  { key: 'request_id', label: text('采购请求编号', 'Purchase request ID') }, { key: 'template_version', label: text('协议版本', 'Protocol version') },
  { key: 'quote_version', label: text('报价版本', 'Quote version') }, { key: 'delivery_version', label: text('交付版本', 'Delivery version') },
  { key: 'applied_version', label: text('已入库版本', 'Applied version') }, { key: 'replacement_for', label: text('关联原订单', 'Original order') },
])
let alive = true, sequence = 0, timer: ReturnType<typeof setInterval> | undefined
async function load(silent = false) {
  if (!auth.isAdmin || auth.isAdminObserver || busy.value || (silent && (loading.value || document.visibilityState === 'hidden'))) return
  const current = ++sequence; loading.value = true
  try { const result = await api.getOrders({ ...cursors.value.at(-1), channel_id: channelId.value || undefined }); if (alive && current === sequence) { rows.value = result.items ?? []; nextBefore.value = result.next_before ?? ''; nextBeforeId.value = result.next_before_id ?? ''; error.value = '' } }
  catch (e) { if (alive && current === sequence) error.value = extractApiErrorMessage(e, text('订单读取失败', 'Failed to load orders')) }
  finally { if (alive && current === sequence) loading.value = false }
}
function reset() { cursors.value = [{}]; void load() }
function next() { cursors.value.push({ before: nextBefore.value, before_id: nextBeforeId.value || undefined }); void load() }
function previous() { cursors.value.pop(); void load() }
async function unblock() {
  if (!auth.isAdmin || auth.isAdminObserver || busy.value || !confirmed.value || !unblocking.value) return
  busy.value = true; error.value = ''
  const id = unblocking.value.id
  try { await stepUp.run(() => api.unblockOrder(id)); if (alive) { unblocking.value = null; notice.value = text('需求阻塞已解除，原订单继续处理', 'Demand unblocked; the original order continues processing'); emit('changed') } }
  catch (e) { if (alive && !isStepUpCancelled(e)) error.value = extractApiErrorMessage(e, text('解除阻塞失败', 'Failed to unblock order')) }
  finally { if (alive) busy.value = false }
  if (!unblocking.value) await load()
}
onMounted(() => { void load(); timer = setInterval(() => { void load(true) }, 20000) })
onBeforeUnmount(() => { alive = false; sequence++; if (timer) clearInterval(timer); stepUp.onCancel() })
</script>
