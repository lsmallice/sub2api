<template>
    <div class="min-w-0 space-y-4">
      <div class="automation-section-heading">
        <h3 class="text-base font-semibold">{{ heading }}</h3>
        <UTooltip :text="t('opsAutomation.refresh')"><UButton icon="i-lucide-refresh-cw" color="neutral" variant="outline" :disabled="busy" :aria-label="t('opsAutomation.refresh')" @click="load" /></UTooltip>
      </div>
      <UAlert v-if="error" role="alert" color="warning" variant="subtle" icon="i-lucide-triangle-alert" :title="error" />
      <UAlert v-if="notice" role="status" color="success" variant="subtle" :title="notice" />
      <UAlert v-if="section === 'scheduling' && draft?.ramp_suspended" role="alert" color="warning" variant="subtle" :title="t('opsAutomation.rampSuspended')" />
      <form v-if="draft && section !== 'quality'" class="space-y-4" @submit.prevent="save">
        <section v-if="section === 'defaults'" class="min-w-0 space-y-3" :aria-label="t('opsAutomation.oauth')">
          <h4 class="text-sm font-semibold">{{ t('opsAutomation.oauth') }}</h4>
          <p class="text-sm text-muted">{{ t('opsAutomation.oauthHint') }}</p>
          <UTable :data="draft.oauth" :columns="oauthColumns" :ui="{ root: 'max-w-full overflow-x-auto', base: 'min-w-[760px]' }">
            <template #enabled-cell="{ row }"><USwitch v-model="row.original.enabled" :aria-label="`${row.original.platform} ${t('opsAutomation.enabled')}`" /></template>
            <template #concurrency-cell="{ row }"><UInput v-model.number="row.original.concurrency" type="number" min="1" max="10000" class="w-24" :aria-label="t('opsAutomation.concurrency')" /></template>
            <template #priority-cell="{ row }"><UInput v-model.number="row.original.priority" type="number" min="0" max="10000" class="w-24" :aria-label="t('opsAutomation.priority')" /></template>
            <template #load_factor-cell="{ row }"><UInput v-model.number="row.original.load_factor" type="number" min="1" max="10000" class="w-24" :aria-label="t('opsAutomation.loadFactor')" /></template>
            <template #groups-cell="{ row }"><div class="min-w-64"><GroupSelector v-model="row.original.group_ids" :label="null" :groups="groupOptions.filter(g => g.platform === row.original.platform)" :searchable="true" /></div></template>
            <template #proxy-cell="{ row }"><div class="min-w-60"><ProxySelector :model-value="row.original.proxy_id ?? null" :proxies="proxyOptions" allow-ipv6 inherit-default template @update:model-value="row.original.proxy_id = $event" /></div></template>
            <template #ws-cell="{ row }">
              <USelect v-if="row.original.platform === 'openai'" :model-value="row.original.ws_mode || 'inherit'" :items="wsOptions" class="w-48" :aria-label="t('opsAutomation.ws')" @update:model-value="row.original.ws_mode = $event === 'inherit' ? '' : String($event)" />
              <span v-else class="text-sm text-muted">{{ t('opsAutomation.unsupported') }}</span>
            </template>
          </UTable>
        </section>
        <section v-if="section === 'scheduling'" class="min-w-0 divide-y divide-default border-t border-default" :aria-label="t('opsAutomation.schedulingTitle')">
          <section class="automation-policy" :aria-label="t('opsAutomation.ramp')">
            <div class="automation-feature-heading">
              <h4>{{ t('opsAutomation.ramp') }}</h4>
              <USwitch v-model="draft.ramp.enabled" :label="t('opsAutomation.enabled')" :aria-label="t('opsAutomation.ramp')" />
            </div>
            <p class="automation-help">{{ t('opsAutomation.rampHint') }}</p>
            <div class="automation-fields automation-fields--four">
                <UFormField :label="t('opsAutomation.groups')" class="automation-field--full"><GroupSelector v-model="draft.ramp.group_ids" :label="null" :groups="groupOptions" :searchable="true" /></UFormField>
                <UFormField :label="t('opsAutomation.successes')"><UInput v-model.number="draft.ramp.successes_per_step" class="w-full" type="number" min="1" max="100000" /></UFormField>
                <UFormField :label="t('opsAutomation.step')"><UInput v-model.number="draft.ramp.step" class="w-full" type="number" min="1" max="1000" /></UFormField>
                <UFormField :label="t('opsAutomation.maximum')"><UInput v-model.number="draft.ramp.maximum" class="w-full" type="number" min="1" max="10000" /></UFormField>
                <UFormField :label="t('opsAutomation.cooldown')"><UInput v-model.number="draft.ramp.cooldown_seconds" type="number" min="1" max="86400" class="w-full" /></UFormField>
            </div>
          </section>
          <section class="automation-policy" :aria-label="t('opsAutomation.ranking')">
            <div class="automation-feature-heading">
              <h4>{{ t('opsAutomation.ranking') }}</h4>
              <USwitch v-model="draft.ranking.enabled" :label="t('opsAutomation.enabled')" :aria-label="t('opsAutomation.ranking')" />
            </div>
            <p class="automation-help">{{ t('opsAutomation.rankingHint') }}</p>
            <div class="automation-fields automation-fields--three">
                <UFormField :label="t('opsAutomation.groups')" class="automation-field--full"><GroupSelector v-model="draft.ranking.group_ids" :label="null" :groups="groupOptions" :searchable="true" /></UFormField>
                <UFormField :label="t('opsAutomation.mode')"><USelect v-model="draft.ranking.mode" :items="['experience', 'balanced', 'cost', 'custom'].map(value => ({ value, label: t('opsAutomation.' + value) }))" class="w-full" /></UFormField>
                <UFormField :label="t('opsAutomation.window')"><UInput v-model.number="draft.ranking.window_minutes" class="w-full" type="number" min="5" max="1440" /></UFormField>
                <UFormField :label="t('opsAutomation.samples')"><UInput v-model.number="draft.ranking.minimum_samples" class="w-full" type="number" min="1" max="100000" /></UFormField>
                <UFormField v-for="key in ['quality_weight', 'latency_weight', 'cost_weight'] as const" :key="key" :label="t('opsAutomation.' + key)"><UInput v-model.number="draft.ranking[key]" class="w-full" type="number" min="0" max="100" :disabled="draft.ranking.mode !== 'custom'" /></UFormField>
            </div>
          </section>
          <section class="automation-policy" :aria-label="t('opsAutomation.fallback')">
            <div class="automation-feature-heading">
              <h4>{{ t('opsAutomation.fallback') }}</h4>
              <USwitch v-model="draft.oauth_fallback.enabled" :label="t('opsAutomation.enabled')" :aria-label="t('opsAutomation.fallback')" />
            </div>
            <p class="automation-help">{{ t('opsAutomation.fallbackHint') }}</p>
            <div class="automation-fields automation-fields--three">
                <UFormField :label="t('opsAutomation.groups')" class="automation-field--full"><GroupSelector v-model="draft.oauth_fallback.group_ids" :label="null" :groups="groupOptions" :searchable="true" /></UFormField>
                <UFormField :label="t('opsAutomation.minimumQuality')"><UInput v-model.number="draft.oauth_fallback.minimum_quality" class="w-full" type="number" min="0" max="1" step="0.01" /></UFormField>
                <UFormField :label="t('opsAutomation.minimumQuota')"><UInput v-model.number="draft.oauth_fallback.minimum_quota_percent" class="w-full" type="number" min="0" max="100" /></UFormField>
                <UFormField :label="t('opsAutomation.maximumLoad')"><UInput v-model.number="draft.oauth_fallback.maximum_load_percent" class="w-full" type="number" min="0" max="100" /></UFormField>
            </div>
          </section>
        </section>
        <section v-if="section === 'admission'" class="automation-policy border-t border-default">
          <div class="automation-feature-heading">
            <h4>{{ t('opsAutomation.admission') }}</h4>
            <USwitch v-model="draft.admission.enabled" :label="t('opsAutomation.enabled')" :aria-label="t('opsAutomation.admission')" />
          </div>
          <p class="automation-help">{{ t('opsAutomation.admissionHint') }}</p>
              <div class="automation-fields">
                <UFormField :label="t('opsAutomation.admissionPlatforms')"><UInput :model-value="draft.admission.platforms.join(', ')" class="w-full" placeholder="openai, anthropic" @update:model-value="draft.admission.platforms = String($event).split(',').map(p => p.trim()).filter(Boolean)" /></UFormField>
                <UFormField :label="t('opsAutomation.admissionModel')"><UInput v-model.trim="draft.admission.model" class="w-full" maxlength="200" /></UFormField>
              </div>
        </section>
        <div class="automation-footer"><UButton type="submit" icon="i-lucide-save" :disabled="busy" :loading="busy" :label="t('opsAutomation.' + (section === 'defaults' ? 'saveDefaults' : section === 'admission' ? 'saveAdmission' : 'saveScheduling'))" /></div>
      </form>
      <USkeleton v-else-if="!draft && !error && section !== 'quality'" class="h-48 w-full" />
      <section v-if="section === 'quality'" class="min-w-0 space-y-4" :aria-label="t('opsAutomation.reasoning')">
        <p class="text-sm text-muted">{{ t('opsAutomation.reasoningHint') }}</p>
        <UButton type="button" icon="i-lucide-plus" color="neutral" variant="outline" class="w-fit" :disabled="busy" :label="t('opsAutomation.newPlan')" @click="newPlan" />
        <UTable :data="plans" :columns="planColumns" :ui="{ root: 'max-w-full overflow-x-auto', base: 'min-w-[720px]' }">
          <template #id-cell="{ row }"><span class="tabular-nums">#{{ row.original.id }}</span></template>
          <template #account-cell="{ row }"><span class="tabular-nums">{{ accountNames.get(row.original.account_id) || '#' + row.original.account_id }}</span></template>
          <template #enabled-cell="{ row }"><UBadge color="neutral" variant="subtle">{{ row.original.enabled ? t('opsAutomation.yes') : t('opsAutomation.no') }}</UBadge></template>
          <template #outcome-cell="{ row }">{{ row.original.last_outcome ? t('opsAutomation.' + row.original.last_outcome) : '—' }}</template>
          <template #actions-cell="{ row }">
            <div class="flex gap-1">
              <UButton color="neutral" variant="ghost" size="sm" class="max-sm:min-h-11 pointer-coarse:min-h-11" :disabled="busy" :label="t('opsAutomation.edit')" @click="editPlan = { ...row.original }" />
              <UButton color="neutral" variant="ghost" size="sm" class="max-sm:min-h-11 pointer-coarse:min-h-11" :disabled="busy" :label="t('opsAutomation.run')" @click="run(row.original)" />
              <UButton color="neutral" variant="ghost" size="sm" class="max-sm:min-h-11 pointer-coarse:min-h-11" :disabled="busy" :label="t('opsAutomation.ownership')" @click="review(row.original)" />
            </div>
          </template>
          <template #empty>{{ t('common.noData') }}</template>
        </UTable>
      </section>
      <BaseDialog :show="!!editPlan" :title="t('opsAutomation.reasoning')" @close="!busy && (editPlan = null)">
        <form v-if="editPlan" class="space-y-4" @submit.prevent="savePlan">
          <UFormField :label="t('opsAutomation.account')"><Select :model-value="editPlan.account_id" :options="accountOptions" :searchable="true" :remote="true" :loading="accountsLoading" @search="searchAccounts" @update:model-value="editPlan.account_id = Number($event) || 0" /></UFormField>
          <UFormField :label="t('opsAutomation.model')"><UInput v-model.trim="editPlan.model" class="w-full" maxlength="200" required /></UFormField>
          <UFormField :label="t('opsAutomation.interval')"><UInput v-model.number="editPlan.interval_minutes" class="w-full" type="number" min="5" max="10080" required /></UFormField>
          <UFormField :label="t('opsAutomation.judge')">
            <USelect v-model="editPlan.judge_kind" class="w-full" :items="[{ value: 'local', label: t('opsAutomation.localJudge') }, { value: 'llm', label: t('opsAutomation.llmJudge') }, { value: 'jev', label: t('opsAutomation.jevJudge') }]" @update:model-value="editPlan.judge_group_id = 0; editPlan.judge_model = ''" />
          </UFormField>
          <p class="text-sm text-muted">{{ t('opsAutomation.judgeHint') }}</p>
          <template v-if="editPlan.judge_kind === 'llm'">
            <UFormField :label="t('opsAutomation.judgeGroup')"><Select :model-value="editPlan.judge_group_id" :options="groupSelectOptions" :searchable="true" @update:model-value="editPlan.judge_group_id = Number($event) || 0" /></UFormField>
            <UFormField :label="t('opsAutomation.judgeModel')"><UInput v-model.trim="editPlan.judge_model" class="w-full" maxlength="200" required /></UFormField>
          </template>
          <USwitch v-model="editPlan.enabled" :label="t('opsAutomation.enabled')" />
          <UFormField :label="t('opsAutomation.action')"><USelect v-model="editPlan.action" class="w-full" :items="[{ value: 'observe', label: t('opsAutomation.observe') }, { value: 'pause', label: t('opsAutomation.pause') }]" /></UFormField>
          <UFormField :label="t('opsAutomation.scope')"><USelect v-model="editPlan.pause_scope" class="w-full" :items="[{ value: 'model', label: t('opsAutomation.scopeModel') }, { value: 'group', label: t('opsAutomation.scopeGroup') }, { value: 'account', label: t('opsAutomation.scopeAccount') }]" @update:model-value="editPlan.target_group_id = 0" /></UFormField>
          <UFormField v-if="editPlan.pause_scope === 'group'" :label="t('opsAutomation.targetGroup')"><Select :model-value="editPlan.target_group_id" :options="groupSelectOptions" :searchable="true" @update:model-value="editPlan.target_group_id = Number($event) || 0" /></UFormField>
          <USwitch v-model="editPlan.auto_restore" :disabled="editPlan.action !== 'pause'" :label="t('opsAutomation.autoRestore')" />
          <UButton type="submit" :disabled="busy" :label="t('opsAutomation.save')" />
        </form>
      </BaseDialog>
      <BaseDialog :show="!!ownership" :title="t('opsAutomation.ownership')" @close="!busy && (ownership = null)">
        <div v-if="ownership" class="space-y-4">
          <p class="tabular-nums">{{ t('opsAutomation.account') }} #{{ ownership.account_id }} · {{ ownership.owned ? t('opsAutomation.owned') : t('opsAutomation.unowned') }}</p>
          <p class="text-sm text-muted">{{ t('opsAutomation.ownershipHint') }}</p>
          <div class="flex flex-wrap gap-3">
            <UButton color="neutral" variant="outline" :disabled="busy || !ownership.can_restore" :label="t('opsAutomation.restore')" @click="reconcile(false)" />
            <UButton color="error" variant="subtle" :disabled="busy" :label="t('opsAutomation.remove')" @click="reconcile(true)" />
          </div>
        </div>
      </BaseDialog>
    </div>
</template>
<script setup lang="ts">
import ProxySelector from '@/components/common/ProxySelector.vue'
import * as proxiesApi from '@/api/admin/proxies'
import { computed, onBeforeUnmount, onMounted, ref, toRaw } from 'vue'
import { useI18n } from 'vue-i18n'
import type { TableColumn } from '@nuxt/ui'
import BaseDialog from '@/components/common/BaseDialog.vue'
import GroupSelector from '@/components/common/GroupSelector.vue'
import Select from '@/components/common/Select.vue'
import * as groupsApi from '@/api/admin/groups'
import * as accountsApi from '@/api/admin/accounts'
import type { AdminGroup, Proxy } from '@/types'
import * as api from '@/api/admin/opsAutomation'
import { extractApiErrorMessage } from '@/utils/apiError'
import { opsAutomationMessages } from '@/components/admin/operations/opsAutomationMessages'
const { t } = useI18n({ useScope: 'local', messages: opsAutomationMessages })
const props = withDefaults(defineProps<{ section?: 'defaults' | 'admission' | 'scheduling' | 'quality' }>(), { section: 'defaults' })
const heading = computed(() => t('opsAutomation.' + (props.section === 'defaults' ? 'defaultsTitle' : props.section === 'quality' ? 'reasoning' : props.section === 'admission' ? 'admissionTitle' : 'schedulingTitle')))
const oauthColumns = computed<TableColumn<api.OAuthDefaults>[]>(() => [
  { id: 'enabled', header: t('opsAutomation.enabled') }, { accessorKey: 'platform', header: t('opsAutomation.platform') },
  { id: 'concurrency', header: t('opsAutomation.concurrency') }, { id: 'priority', header: t('opsAutomation.priority') },
  { id: 'load_factor', header: t('opsAutomation.loadFactor') }, { id: 'groups', header: t('opsAutomation.groups') },
  { id: 'proxy', header: t('opsAutomation.proxy') }, { id: 'ws', header: t('opsAutomation.ws') },
])
const wsOptions = computed(() => [
  { value: 'inherit', label: t('opsAutomation.ws_inherit') },
  { value: 'off', label: t('opsAutomation.ws_off') },
  { value: 'ctx_pool', label: t('opsAutomation.ws_ctx_pool') },
  { value: 'passthrough', label: t('opsAutomation.ws_passthrough') },
  { value: 'http_bridge', label: t('opsAutomation.ws_http_bridge') },
])
const proxyOptions = ref<Proxy[]>([])
async function loadProxies() { try { proxyOptions.value = await proxiesApi.getAll() } catch (e) { if (alive) error.value = message(e) } }
const planColumns = computed<TableColumn<api.LocalReasoningPlan>[]>(() => [
  { id: 'id', header: 'ID' }, { id: 'account', header: t('opsAutomation.account') }, { accessorKey: 'model', header: t('opsAutomation.model') },
  { id: 'enabled', header: t('opsAutomation.enabled') }, { id: 'outcome', header: t('opsAutomation.outcome') }, { id: 'actions', header: t('opsAutomation.actions') },
])
const draft = ref<api.OpsAutomationConfig | null>(null), plans = ref<api.LocalReasoningPlan[]>([]), editPlan = ref<api.LocalReasoningPlan | null>(null), ownership = ref<api.LocalOwnership | null>(null)
const savedConfig = ref<api.OpsAutomationConfig | null>(null)
const busy = ref(false), error = ref(''), notice = ref('')
let alive = true, sequence = 0
const groupOptions = ref<AdminGroup[]>([])
const accountRows = ref<Array<{ id: number; name: string }>>([]), accountsLoading = ref(false)
const accountNames = computed(() => new Map(accountRows.value.map(a => [a.id, a.name])))
const accountOptions = computed(() => { const values = accountRows.value.map(a => ({ value: a.id, label: a.name + ' (#' + a.id + ')' })); const selected = editPlan.value?.account_id; if (selected && !values.some(v => v.value === selected)) values.unshift({ value: selected, label: '#' + selected }); return values })
const groupSelectOptions = computed(() => groupOptions.value.map(g => ({ value: g.id, label: g.name + ' (#' + g.id + ')' })))
let accountSequence = 0
async function searchAccounts(query = '') { const current = ++accountSequence; accountsLoading.value = true; try { const value = await accountsApi.list(1, 30, { search: query, status: 'active', lite: 'true' }); if (alive && current === accountSequence) accountRows.value = value.items.map(a => ({ id: a.id, name: a.name })) } catch (e) { if (alive && current === accountSequence) error.value = message(e) } finally { if (alive && current === accountSequence) accountsLoading.value = false } }
async function loadGroups() { try { const value = await groupsApi.getAll(); if (alive) groupOptions.value = value } catch (e) { if (alive) error.value = message(e) } }
const message = (e: unknown) => extractApiErrorMessage(e, t('opsAutomation.failedMessage'))
async function load() {
  const current = ++sequence
  try {
    if (props.section === 'quality') { const list = await api.getReasoningPlans(); if (alive && current === sequence) plans.value = list }
    else { const config = await api.getAutomation(); if (alive && current === sequence) { savedConfig.value = config; draft.value = structuredClone(config) } }
    if (alive && current === sequence) error.value = ''
  } catch (e) { if (alive && current === sequence) error.value = message(e) }
}
async function action(fn: () => Promise<unknown>) { if (busy.value) return; busy.value = true; error.value = notice.value = ''; try { await fn(); if (alive) { notice.value = t('opsAutomation.saved'); plans.value = await api.getReasoningPlans() } } catch (e) { if (alive) error.value = message(e) } finally { if (alive) busy.value = false } }
async function save() {
  if (!draft.value || !savedConfig.value || busy.value || props.section === 'quality') return
  // The draft is one config object shown one section at a time. Submitting only
  // the active section left edits made on another tab on screen but never
  // persisted, while the toast still said "saved". Send the whole draft so what
  // the operator sees is what gets stored; the revision check still rejects a
  // conflicting write.
  const input = structuredClone(toRaw(draft.value))
  busy.value = true; error.value = notice.value = ''
  try {
    const saved = await api.saveAutomation(input)
    if (!alive || !draft.value) return
    savedConfig.value = saved
    draft.value.revision = saved.revision; draft.value.updated_at = saved.updated_at; draft.value.ramp_suspended = saved.ramp_suspended
    draft.value.oauth = structuredClone(saved.oauth)
    draft.value.admission = structuredClone(saved.admission)
    draft.value.ramp = structuredClone(saved.ramp); draft.value.ranking = structuredClone(saved.ranking); draft.value.oauth_fallback = structuredClone(saved.oauth_fallback)
    notice.value = t('opsAutomation.saved')
  } catch (e) { if (alive) error.value = message(e) }
  finally { if (alive) busy.value = false }
}
function newPlan() { editPlan.value = { id: 0, account_id: 0, model: '', enabled: false, interval_minutes: 60, action: 'observe', auto_restore: false, revision: 0, last_outcome: '', next_run_at: '', judge_kind: 'local', judge_group_id: 0, judge_model: '', pause_scope: 'model', target_group_id: 0 } }
async function savePlan() {
  if (!editPlan.value) return
  await action(async () => {
    const { last_outcome: _lastOutcome, next_run_at: _nextRunAt, ...input } = editPlan.value!
    await api.saveReasoningPlan(input)
    editPlan.value = null
  })
}
async function run(plan: api.LocalReasoningPlan) { await action(() => api.runReasoningPlan(plan.id)) }
async function review(plan: api.LocalReasoningPlan) { await action(async () => { ownership.value = await api.getReasoningOwnership(plan.id) }) }
async function reconcile(remove: boolean) { if (ownership.value) await action(async () => { const v = ownership.value!; await api.updateReasoningOwnership(v.plan_id, v.fence, v.owned && v.can_restore, remove); ownership.value = null }) }
// The panel is mounted once per route and the operations workspace mounts two
// instances, so loading every auxiliary list on mount meant roughly ten
// requests for one page view. Each section only asks for what it renders: the
// group picker appears in defaults, scheduling and quality, the proxy picker in
// defaults, and the account search only in the reasoning table.
onMounted(() => {
  void load()
  if (props.section === 'defaults' || props.section === 'scheduling' || props.section === 'quality') void loadGroups()
  if (props.section === 'defaults') void loadProxies()
  if (props.section === 'quality') void searchAccounts()
})
onBeforeUnmount(() => { alive = false; sequence++ })
</script>
