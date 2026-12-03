<template>
  <BaseDialog :show="!!draft" :title="text('补号规则', 'Refill rule')" width="wide" :close-button-disabled="busy" @close="!busy && emit('close')">
    <form v-if="draft" class="min-w-0 space-y-5" @submit.prevent="save">
      <UAlert v-if="error" role="alert" color="error" variant="subtle" :title="error" />
      <div class="grid min-w-0 gap-4 sm:grid-cols-2">
        <UFormField :label="text('规则名称', 'Rule name')"><UInput v-model.trim="draft.name" required maxlength="120" class="w-full" /></UFormField>
        <UFormField :label="text('预测分组', 'Forecast group')"><Select v-model="draft.group_id" :options="groupOptions" :searchable="true" /></UFormField>
        <UFormField :label="text('未来健康 OAuth 账号目标', 'Future healthy OAuth account target')"><UInput v-model.number="draft.reserve_target" type="number" min="1" max="1000" required class="w-full" /></UFormField>
        <UFormField :label="text('预测窗口（小时）', 'Forecast horizon (hours)')"><UInput v-model.number="draft.forecast_hours" type="number" min="1" max="720" required class="w-full" /></UFormField>
        <UFormField :label="text('最大在途订单数', 'Maximum in-flight orders')"><UInput v-model.number="draft.max_in_flight" type="number" min="1" max="100" required class="w-full" /></UFormField>
        <UFormField :label="text('自动解除需求阻塞（分钟，0 为关闭）', 'Unblock demand after minutes (0 disables)')"><UInput v-model.number="draft.unblock_after_minutes" type="number" min="0" max="43200" required class="w-full" /></UFormField>
      </div>
      <p class="text-sm text-muted">{{ text('未知健康或未知租期不计入未来储备，API 请求兜底不减少采购缺口。解除阻塞后，原单仍查询并保留预算，新旧订单均可能收费。', 'Unknown health or leases do not count as future reserve. API fallback does not reduce the deficit. Unblocking retains the original order and its budget; both orders may charge.') }}</p>
      <div class="grid min-w-0 gap-4 border-t border-default pt-4 sm:grid-cols-2">
        <UFormField :label="text('主采购渠道', 'Primary supplier')"><USelect v-model="draft.channel_id" :items="supplierOptions" class="w-full" @update:model-value="primaryQuotes = []; draft.plan = ''" /></UFormField>
        <UFormField :label="text('主渠道套餐', 'Primary plan')"><div class="flex min-w-0 gap-2"><USelect v-model="draft.plan" :items="planOptions(primaryQuotes, draft.plan)" class="min-w-0 flex-1" /><UTooltip :text="text('读取主渠道报价', 'Fetch primary catalog')"><UButton icon="i-lucide-refresh-cw" color="neutral" variant="outline" :aria-label="text('读取主渠道报价', 'Fetch primary catalog')" :loading="catalogBusy" :disabled="!draft.channel_id || catalogBusy" @click="loadCatalog(false)" /></UTooltip></div></UFormField>
        <UFormField :label="text('每个账号最高价格（积分）', 'Maximum unit price (points)')"><UInput v-model="draft.max_unit_price" type="text" inputmode="decimal" pattern="[0-9]+(\.[0-9]+)?" required class="w-full" /></UFormField>
      </div>
      <UAlert v-if="legacyChannel" role="alert" color="warning" variant="subtle" :title="text('该规则绑定的主渠道是旧连接，无法下单。请改选统一协议 v1 的供应商，或先停用该规则。', 'The primary channel is a legacy connection that cannot place orders. Choose a supplier-v1 endpoint or disable the rule.')" />
      <USwitch v-model="draft.procurement_failover" :label="text('启用采购故障转移', 'Enable procurement failover')" />
      <p class="text-sm text-muted">{{ text('仅在主渠道确定失败或缺货后，按规则使用备用供应商。与账号请求兜底独立。', 'Uses the backup supplier only after confirmed failure or unavailability. Independent of request fallback.') }}</p>
      <div v-if="draft.procurement_failover" class="grid min-w-0 gap-4 sm:grid-cols-2">
        <UFormField :label="text('备用采购渠道', 'Backup supplier')"><USelect v-model="draft.backup_channel_id" :items="supplierOptions.filter(s => s.value !== draft?.channel_id)" class="w-full" @update:model-value="backupQuotes = []; draft.backup_plan = ''" /></UFormField>
        <UFormField :label="text('备用套餐', 'Backup plan')"><div class="flex min-w-0 gap-2"><USelect v-model="draft.backup_plan" :items="planOptions(backupQuotes, draft.backup_plan)" class="min-w-0 flex-1" /><UTooltip :text="text('读取备用渠道报价', 'Fetch backup catalog')"><UButton icon="i-lucide-refresh-cw" color="neutral" variant="outline" :aria-label="text('读取备用渠道报价', 'Fetch backup catalog')" :loading="catalogBusy" :disabled="!draft.backup_channel_id || catalogBusy" @click="loadCatalog(true)" /></UTooltip></div></UFormField>
      </div>
      <UAlert v-if="legacyBackup" role="alert" color="warning" variant="subtle" :title="text('备用渠道是旧连接，无法下单。请改选统一协议 v1 的供应商。', 'The backup channel is a legacy connection that cannot place orders. Choose a supplier-v1 endpoint.')" />
      <AdmissionFields v-model="draft.admission_overrides" :groups="groups" :proxies="proxies" :disabled="busy" />
      <USwitch v-model="draft.enabled" :label="text('启用此补号规则', 'Enable this refill rule')" />
      <UCheckbox v-if="draft.enabled" v-model="confirmed" :label="text('确认自动采购授权：新采购和自动补号总开关开启后，本规则可在预算与限价内下单。', 'Authorize automated purchases within this rule\'s budget and price cap when both global switches are enabled.')" />
      <div class="flex flex-wrap justify-end gap-2 border-t border-default pt-4"><UButton color="neutral" variant="outline" :disabled="busy" :label="text('取消', 'Cancel')" @click="emit('close')" /><UButton type="submit" icon="i-lucide-save" :loading="busy" :disabled="busy || (draft.enabled && !confirmed)" :label="text('保存规则', 'Save rule')" /></div>
    </form>
    <TotpStepUpDialog :controller="stepUp" />
  </BaseDialog>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import BaseDialog from '@/components/common/BaseDialog.vue'
import Select from '@/components/common/Select.vue'
import TotpStepUpDialog from '@/components/auth/TotpStepUpDialog.vue'
import { useStepUp, isStepUpCancelled } from '@/composables/useStepUp'
import { useAuthStore } from '@/stores/auth'
import type { AdminGroup, Proxy } from '@/types'
import * as api from '@/api/admin/accountProcurement'
import * as suppliersApi from '@/api/admin/accountSuppliers'
import { extractApiErrorMessage } from '@/utils/apiError'
import AdmissionFields from './AdmissionFields.vue'
import { useAccountOperationsUi } from './useAccountOperationsUi'

const props = defineProps<{ rule: api.ProcurementRule | null; suppliers: suppliersApi.AccountSupplier[]; groups: AdminGroup[]; proxies: Proxy[] }>()
const emit = defineEmits<{ close: []; saved: [] }>()
const { text } = useAccountOperationsUi(), auth = useAuthStore(), stepUp = useStepUp()
const draft = ref<api.ProcurementRule | null>(null), confirmed = ref(false), busy = ref(false), error = ref(''), catalogBusy = ref(false)
const primaryQuotes = ref<suppliersApi.SupplierQuote[]>([]), backupQuotes = ref<suppliersApi.SupplierQuote[]>([])
let alive = true
watch(() => props.rule, value => { draft.value = value ? JSON.parse(JSON.stringify(value)) : null; confirmed.value = false; error.value = ''; primaryQuotes.value = []; backupQuotes.value = [] }, { immediate: true })
const supplierOptions = computed(() => {
  const options = props.suppliers.filter(s => s.protocol.version === 'supplier-v1').map(s => ({ value: s.id, label: s.name + (s.enabled ? '' : ` (${text('未启用', 'disabled')})`) }))
  // Keep a still-selected legacy channel visible instead of rendering an empty
  // select. It is labelled and blocked on save, but hiding it would make the
  // rule look unbound while it still points at that channel.
  const selected = [draft.value?.channel_id, draft.value?.backup_channel_id].filter(Boolean)
  for (const supplier of props.suppliers) {
    if (supplier.protocol.version !== 'supplier-v1' && selected.includes(supplier.id) && !options.some(o => o.value === supplier.id)) {
      options.unshift({ value: supplier.id, label: `${supplier.name} (${text('旧连接 · 不能下单', 'legacy · cannot order')})` })
    }
  }
  return options
})
const legacyChannel = computed(() => {
  const id = draft.value?.channel_id
  return !!id && props.suppliers.some(s => s.id === id && s.protocol.version !== 'supplier-v1')
})
const legacyBackup = computed(() => {
  const id = draft.value?.backup_channel_id
  return !!id && props.suppliers.some(s => s.id === id && s.protocol.version !== 'supplier-v1')
})
const groupOptions = computed(() => props.groups.filter(g => g.platform === 'openai').map(g => ({ value: g.id, label: `${g.name} (#${g.id})` })))
function planOptions(quotes: suppliersApi.SupplierQuote[], selected?: string) { const options = quotes.filter(q => q.enabled).map(q => ({ value: q.plan, label: `${q.plan} · ${q.price}` })); if (selected && !options.some(o => o.value === selected)) options.unshift({ value: selected, label: selected }); return options }
async function loadCatalog(backup: boolean) {
  if (!draft.value || catalogBusy.value) return
  const id = backup ? draft.value.backup_channel_id : draft.value.channel_id
  if (!id) return
  catalogBusy.value = true; error.value = ''
  try { const result = await suppliersApi.getCatalog(id); if (alive && draft.value && id === (backup ? draft.value.backup_channel_id : draft.value.channel_id)) { if (backup) backupQuotes.value = result.items; else primaryQuotes.value = result.items } }
  catch (e) { if (alive) error.value = extractApiErrorMessage(e, text('报价读取失败', 'Failed to fetch catalog')) }
  finally { if (alive) catalogBusy.value = false }
}
async function save() {
  if (!auth.isAdmin || auth.isAdminObserver || busy.value || !draft.value || (draft.value.enabled && !confirmed.value)) return
  busy.value = true; error.value = ''
  const input = JSON.parse(JSON.stringify(draft.value)) as api.ProcurementRule
  try { await stepUp.run(() => api.saveRule(input)); if (alive) emit('saved') }
  catch (e) { if (alive && !isStepUpCancelled(e)) error.value = extractApiErrorMessage(e, text('保存补号规则失败', 'Failed to save refill rule')) }
  finally { if (alive) busy.value = false }
}
onBeforeUnmount(() => { alive = false; stepUp.onCancel() })
</script>
