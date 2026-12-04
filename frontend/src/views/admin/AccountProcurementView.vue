<template>
  <AppLayout>
    <div class="mx-auto min-w-0 max-w-6xl space-y-5">
      <AdminPageHeader :title="text('自动化补号', 'Automated account refill')" />
      <UAlert v-if="!allowed" role="alert" color="warning" :title="text('需要主管理员权限', 'Primary administrator access required')" />
      <template v-else>
        <UAlert v-if="error" role="alert" color="error" variant="subtle" :title="error" />
        <UAlert v-if="notice" role="status" color="success" variant="subtle" :title="notice" />
        <form v-if="config" class="space-y-4 border-b border-default pb-4" @submit.prevent="saveConfig">
          <div class="flex flex-wrap items-center justify-between gap-4"><div class="flex flex-wrap gap-x-7 gap-y-4"><USwitch v-model="config.purchasing_enabled" :disabled="busy || !configLoaded" :label="text('允许新采购', 'Allow new purchases')" @update:model-value="enableConfirmed = false" /><USwitch v-model="config.automation_enabled" :disabled="busy || !configLoaded" :label="text('启用自动补号', 'Enable automated refill')" @update:model-value="enableConfirmed = false" /></div><UButton type="submit" icon="i-lucide-save" :loading="busy" :disabled="busy || !configLoaded || (needsEnableConfirmation && !enableConfirmed)" :label="text('保存采购开关', 'Save purchase switches')" /></div>
          <p class="text-sm text-muted">{{ text('关闭新采购后，已提交订单仍继续查询和交付。账号健康与请求兜底独立运行。', 'Disabling new purchases keeps submitted orders polling and delivering. Account health and request fallback remain independent.') }}</p>
          <p v-if="configDirty" role="status" class="text-sm text-warning">{{ text('开关有未保存的修改', 'Purchase switches have unsaved changes') }}</p>
          <UCheckbox v-if="needsEnableConfirmation" v-model="enableConfirmed" :label="text('确认开启采购授权；已启用的补号规则可在预算内发起付费订单。', 'Authorize purchasing; enabled refill rules may submit paid orders within budget.')" />
        </form>
        <USkeleton v-else-if="loading" class="h-24 w-full" />
        <div class="flex min-w-0 items-center gap-2 border-b border-default pb-2">
          <nav class="flex min-w-0 flex-1 gap-1 overflow-x-auto" :aria-label="text('补号工作区', 'Refill workspace')">
            <UButton v-for="item in tabs" :key="item.value" class="shrink-0 whitespace-nowrap" color="neutral" :variant="tab === item.value ? 'soft' : 'ghost'" :aria-current="tab === item.value ? 'page' : undefined" :label="item.label" @click="setTab(item.value)" />
          </nav>
          <UTooltip :text="text('刷新', 'Refresh')">
            <UButton icon="i-lucide-refresh-cw" class="shrink-0" color="neutral" variant="outline" :disabled="busy || !allowed" :aria-label="text('刷新', 'Refresh')" @click="load" />
          </UTooltip>
        </div>
        <section v-if="tab === 'rules'" class="space-y-4" :aria-label="text('补号规则', 'Refill rules')">
          <div class="flex flex-wrap items-center justify-between gap-3"><h3 class="text-base font-semibold">{{ text('补号规则', 'Refill rules') }}</h3><UButton icon="i-lucide-plus" :disabled="!configLoaded" :label="text('添加规则', 'Add rule')" @click="newRule" /></div>
          <div class="divide-y divide-default border-y border-default">
            <article v-for="rule in visibleRules" :key="rule.id" class="grid min-w-0 gap-3 py-4 sm:grid-cols-[1fr_auto]">
              <div class="min-w-0 space-y-2">
                <div class="flex flex-wrap items-center gap-2"><h4 class="font-medium">{{ rule.name }}</h4><UBadge :color="rule.enabled ? 'success' : 'neutral'" variant="subtle">{{ rule.enabled ? text('已启用', 'Enabled') : text('未启用', 'Disabled') }}</UBadge></div>
                <p class="text-sm">{{ text('分组', 'Group') }} #{{ rule.group_id }} · {{ text('账号目标', 'Account target') }} {{ rule.reserve_target }} · {{ text('提前量', 'Lead') }} {{ rule.lease_remaining_minutes || 30 }} {{ text('分钟', 'min') }}</p>
                <p class="break-words text-sm text-muted">{{ supplierName(rule.channel_id) }} · {{ rule.plan }} · {{ text('限价', 'Price cap') }} {{ rule.max_unit_price }} {{ text('积分', 'points') }}</p>
                <p class="text-sm text-muted">{{ text('采购故障转移', 'Procurement failover') }}: {{ rule.procurement_failover ? supplierName(rule.backup_channel_id) : text('关闭', 'Off') }} · {{ text('最大在途', 'Max in flight') }} {{ rule.max_in_flight }}</p>
                <p v-if="forecastByRule.get(rule.id)?.known" class="text-sm">{{ text('未来储备', 'Future reserve') }} {{ forecastByRule.get(rule.id)?.future_reserve }} · {{ text('在途', 'In flight') }} {{ forecastByRule.get(rule.id)?.in_flight }} · {{ text('缺口', 'Deficit') }} {{ forecastByRule.get(rule.id)?.deficit }}</p>
                <p v-else class="text-sm text-warning">{{ text('预测未知，暂不按零储备采购', 'Forecast unknown; reserve is not assumed to be zero') }}</p>
              </div>
              <UTooltip :text="text('编辑规则', 'Edit rule')"><UButton icon="i-lucide-pencil" color="neutral" variant="outline" class="h-fit w-fit" :aria-label="text('编辑规则', 'Edit rule')" @click="editing = rule" /></UTooltip>
            </article>
            <p v-if="!rules.length && !loading" class="py-6 text-sm text-muted">{{ text('暂无补号规则', 'No refill rules') }}</p>
          </div>
          <UPagination v-if="rules.length > pageSize" v-model:page="rulePage" :total="rules.length" :items-per-page="pageSize" :sibling-count="0" />
        </section>
        <ProcurementPurchasePanel v-else-if="tab === 'purchase'" :enabled="configLoaded && !configDirty && savedConfig?.purchasing_enabled === true" :suppliers="suppliers" :groups="groups" :proxies="proxies" :initial-channel="initialChannel" @purchased="purchased" @orders="setTab('orders')" />
        <ProcurementOrdersPanel v-else-if="tab === 'orders'" :suppliers="suppliers" @changed="loadBudgets" />
        <section v-else class="space-y-4" :aria-label="text('共享钱包预算', 'Shared wallet budgets')">
          <div class="flex flex-wrap items-center justify-between gap-3"><h3 class="text-base font-semibold">{{ text('共享钱包预算', 'Shared wallet budgets') }}</h3><UButton to="/admin/upstream-monitor?tab=suppliers" icon="i-lucide-settings-2" color="neutral" variant="outline" :label="text('供应商与预算上限', 'Suppliers & budget limits')" /></div>
          <p class="text-sm text-muted">{{ text('同一钱包的规则共同占用预算。解除阻塞不会释放原订单预占。', 'Rules sharing a wallet share its budget. Unblocking does not release the original reservation.') }}</p>
          <p class="text-sm text-muted">{{ text('本 beta 按同源地址（协议 + 主机 + 端口）聚合钱包预算。同源的不同密钥或客户共享预算上限、预占和已消费金额，不能作为独立客户钱包管理。', 'This beta aggregates wallet budgets by origin (scheme + host + port). Different keys or customers on the same origin share the limit, reservations and spending; independent customer wallets are not supported.') }}</p>
          <div class="divide-y divide-default border-y border-default"><article v-for="budget in visibleBudgets" :key="budget.wallet_key" class="min-w-0 space-y-3 py-4"><h4 class="break-all text-sm font-medium">{{ walletName(budget.wallet_key) }}</h4><dl class="grid gap-4 text-sm sm:grid-cols-4"><div><dt class="text-muted">{{ text('预算上限', 'Limit') }}</dt><dd>{{ budget.limit }}</dd></div><div><dt class="text-muted">{{ text('已预占', 'Reserved') }}</dt><dd>{{ budget.reserved }}</dd></div><div><dt class="text-muted">{{ text('已消费', 'Spent') }}</dt><dd>{{ budget.spent }}</dd></div><div><dt class="text-muted">{{ text('供应商可用余额', 'Supplier balance') }}</dt><dd>{{ budget.available ?? text('未知', 'Unknown') }}</dd></div></dl><p class="text-xs text-muted">{{ text('单位：积分；余额采集于', 'Unit: points; balance observed at') }} {{ time(budget.observed_at) }}</p></article><p v-if="!budgets.length && !loading" class="py-6 text-sm text-muted">{{ text('暂无预算记录', 'No budget records') }}</p></div>
          <UPagination v-if="budgets.length > pageSize" v-model:page="budgetPage" :total="budgets.length" :items-per-page="pageSize" :sibling-count="0" />
        </section>
        <ProcurementRuleDialog :rule="editing" :suppliers="suppliers" :groups="groups" :proxies="proxies" @close="editing = null" @saved="ruleSaved" />
      </template>
      <TotpStepUpDialog :controller="stepUp" />
    </div>
  </AppLayout>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import AppLayout from '@/components/layout/AppLayout.vue'
import AdminPageHeader from '@/components/admin/page/AdminPageHeader.vue'
import TotpStepUpDialog from '@/components/auth/TotpStepUpDialog.vue'
import { useStepUp, isStepUpCancelled } from '@/composables/useStepUp'
import { useAuthStore } from '@/stores/auth'
import * as api from '@/api/admin/accountProcurement'
import * as suppliersApi from '@/api/admin/accountSuppliers'
import * as groupsApi from '@/api/admin/groups'
import * as proxiesApi from '@/api/admin/proxies'
import type { AdminGroup, Proxy } from '@/types'
import { extractApiErrorMessage } from '@/utils/apiError'
import ProcurementPurchasePanel from './account-operations/ProcurementPurchasePanel.vue'
import ProcurementOrdersPanel from './account-operations/ProcurementOrdersPanel.vue'
import ProcurementRuleDialog from './account-operations/ProcurementRuleDialog.vue'
import { useAccountOperationsUi } from './account-operations/useAccountOperationsUi'

const { text, time } = useAccountOperationsUi(), auth = useAuthStore(), route = useRoute(), router = useRouter(), stepUp = useStepUp()
const allowed = computed(() => auth.isAdmin && !auth.isAdminObserver)
type Tab = 'rules' | 'purchase' | 'orders' | 'budgets'
const parseTab = (value: unknown): Tab => ['rules', 'purchase', 'orders', 'budgets'].includes(String(value)) ? value as Tab : 'rules'
const tab = ref<Tab>(parseTab(route.query.tab)), initialChannel = Number(route.query.channel) || 0
watch(() => route.query.tab, value => { tab.value = parseTab(value) })
function setTab(value: Tab) { tab.value = value; void router.replace({ query: { ...route.query, tab: value } }) }
const tabs = computed<Array<{ value: Tab; label: string }>>(() => [{ value: 'rules', label: text('规则', 'Rules') }, { value: 'purchase', label: text('手动采购', 'Manual purchase') }, { value: 'orders', label: text('补号记录', 'Refill records') }, { value: 'budgets', label: text('预算', 'Budgets') }])
const config = ref<api.ProcurementConfig | null>(null), savedConfig = ref<api.ProcurementConfig | null>(null), configLoaded = ref(false)
const configDirty = computed(() => config.value?.purchasing_enabled !== savedConfig.value?.purchasing_enabled || config.value?.automation_enabled !== savedConfig.value?.automation_enabled)
const rules = ref<api.ProcurementRule[]>([]), suppliers = ref<suppliersApi.AccountSupplier[]>([]), budgets = ref<api.ProcurementBudget[]>([])
const forecasts = ref<api.ProcurementForecast[]>([])
const forecastByRule = computed(() => new Map(forecasts.value.map(f => [f.rule_id, f])))
const groups = ref<AdminGroup[]>([]), proxies = ref<Proxy[]>([]), editing = ref<api.ProcurementRule | null>(null)
const error = ref(''), notice = ref(''), busy = ref(false), loading = ref(false), enableConfirmed = ref(false), rulePage = ref(1), budgetPage = ref(1), pageSize = 20
const needsEnableConfirmation = computed(() => (!!config.value?.purchasing_enabled && !savedConfig.value?.purchasing_enabled) || (!!config.value?.automation_enabled && !savedConfig.value?.automation_enabled))
const visibleRules = computed(() => rules.value.slice((rulePage.value - 1) * pageSize, rulePage.value * pageSize))
const visibleBudgets = computed(() => budgets.value.slice((budgetPage.value - 1) * pageSize, budgetPage.value * pageSize))
const supplierName = (id?: number) => suppliers.value.find(s => s.id === id)?.name ?? `#${id ?? 0}`
const walletName = (key: string) => suppliers.value.filter(s => s.wallet_key === key).map(s => s.name).join(', ') || key
let alive = true, sequence = 0
const message = (e: unknown) => extractApiErrorMessage(e, text('补号数据读取或保存失败', 'Failed to load or save procurement data'))
async function load() {
  if (!allowed.value) return
  const current = ++sequence; loading.value = true; error.value = ''; configLoaded.value = false
  const results = await Promise.allSettled([api.getConfig(), api.getRules(), suppliersApi.listSuppliers(), api.getBudgets(), groupsApi.getAll(), proxiesApi.getAll(), api.getForecasts()])
  if (!alive || current !== sequence) return
  const [c, r, s, b, g, p] = results
  if (c.status === 'fulfilled') { config.value = { ...c.value }; savedConfig.value = { ...c.value }; configLoaded.value = true; enableConfirmed.value = false }
  if (r.status === 'fulfilled') rules.value = r.value.items ?? []
  if (s.status === 'fulfilled') suppliers.value = s.value.items ?? []; else suppliers.value = []
  if (b.status === 'fulfilled') budgets.value = b.value.items ?? []
  if (g.status === 'fulfilled') groups.value = g.value
  if (p.status === 'fulfilled') proxies.value = p.value
  const f = results[6]
  forecasts.value = f.status === 'fulfilled' ? f.value.items ?? [] : []
  error.value = results.filter(v => v.status === 'rejected').map(v => message(v.reason)).join(' · ')
  loading.value = false
}
async function loadBudgets() { try { const result = await api.getBudgets(); if (alive) budgets.value = result.items ?? [] } catch (e) { if (alive) error.value = message(e) } }
async function saveConfig() {
  if (!allowed.value || !configLoaded.value || !config.value || busy.value || (needsEnableConfirmation.value && !enableConfirmed.value)) return
  const input = { ...config.value }; busy.value = true; error.value = notice.value = ''
  try { const value = await stepUp.run(() => api.saveConfig(input)); if (alive) { config.value = { ...value }; savedConfig.value = { ...value }; enableConfirmed.value = false; notice.value = text('采购开关已保存', 'Purchase switches saved') } }
  catch (e) { if (alive && !isStepUpCancelled(e)) error.value = message(e) }
  finally { if (alive) busy.value = false }
}
function newRule() { editing.value = { id: 0, revision: 0, name: '', enabled: false, group_id: 0, reserve_target: 3, forecast_hours: 24, max_in_flight: 2, capacity_used_percent: 80, capacity_observed_seconds: 120, quota_remaining_percent: 10, lease_remaining_minutes: 30, max_healthy_accounts: 0, unblock_after_minutes: 0, channel_id: 0, backup_channel_id: 0, procurement_failover: false, plan: '', backup_plan: '', max_unit_price: '0', admission_overrides: {} } }
async function ruleSaved() { editing.value = null; notice.value = text('补号规则已保存', 'Refill rule saved'); await load() }
function purchased() { setTab('orders'); void loadBudgets() }
onMounted(load)
onBeforeUnmount(() => { alive = false; sequence++; stepUp.onCancel() })
</script>
