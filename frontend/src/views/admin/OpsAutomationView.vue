<template>
  <AppLayout>
    <div class="mx-auto max-w-6xl min-w-0 space-y-5">
      <AdminPageHeader :title="t('opsAutomation.title')" :description="t('opsAutomation.description')">
        <template #actions><UButton icon="i-lucide-refresh-cw" color="neutral" variant="outline" :disabled="busy" :label="t('opsAutomation.refresh')" @click="load()" /></template>
      </AdminPageHeader>
      <UAlert v-if="error" role="alert" color="warning" variant="subtle" icon="i-lucide-triangle-alert" :title="error" />
      <UAlert v-if="notice" role="status" color="success" variant="subtle" :title="notice" />
      <UAlert v-if="draft?.ramp_suspended" role="alert" color="warning" variant="subtle" :title="t('opsAutomation.rampSuspended')" />
      <form v-if="draft" class="space-y-4" @submit.prevent="save">
        <UPageCard :title="t('opsAutomation.oauth')" :description="t('opsAutomation.oauthHint')" variant="outline" :ui="{ root: 'min-w-0 overflow-hidden', container: 'min-w-0', wrapper: 'min-w-0 w-full items-stretch', body: 'w-full min-w-0', description: 'whitespace-normal break-words' }">
          <UTable :data="draft.oauth" :columns="oauthColumns" :ui="{ root: 'max-w-full overflow-x-auto', base: 'min-w-[760px]' }">
            <template #enabled-cell="{ row }"><USwitch v-model="row.original.enabled" :aria-label="`${row.original.platform} ${t('opsAutomation.enabled')}`" /></template>
            <template #concurrency-cell="{ row }"><UInput v-model.number="row.original.concurrency" type="number" min="1" max="10000" class="w-24" :aria-label="t('opsAutomation.concurrency')" /></template>
            <template #priority-cell="{ row }"><UInput v-model.number="row.original.priority" type="number" min="0" max="10000" class="w-24" :aria-label="t('opsAutomation.priority')" /></template>
            <template #load_factor-cell="{ row }"><UInput v-model.number="row.original.load_factor" type="number" min="1" max="10000" class="w-24" :aria-label="t('opsAutomation.loadFactor')" /></template>
            <template #groups-cell="{ row }"><div class="min-w-64"><GroupSelector v-model="row.original.group_ids" :groups="groupOptions.filter(g => g.platform === row.original.platform)" :searchable="true" /></div></template>
            <template #proxy-cell="{ row }"><div class="min-w-60"><ProxySelector :model-value="row.original.proxy_id ?? null" :proxies="proxyOptions" allow-ipv6 inherit-default template @update:model-value="row.original.proxy_id = $event" /></div></template>
            <template #ws-cell="{ row }">
              <USelect v-if="row.original.platform === 'openai'" :model-value="row.original.ws_mode || 'inherit'" :items="wsOptions" class="w-48" :aria-label="t('opsAutomation.ws')" @update:model-value="row.original.ws_mode = $event === 'inherit' ? '' : String($event)" />
              <span v-else class="text-sm text-muted">{{ t('opsAutomation.unsupported') }}</span>
            </template>
          </UTable>
        </UPageCard>
        <UPageCard variant="outline" :ui="{ container: 'gap-y-0' }">
          <SettingRow :label="t('opsAutomation.ramp')" :hint="t('opsAutomation.rampHint')" :on="draft.ramp.enabled">
            <template #control><USwitch v-model="draft.ramp.enabled" :aria-label="t('opsAutomation.ramp')" /></template>
            <template #fields>
              <div class="grid gap-4 sm:grid-cols-2 lg:grid-cols-4">
                <UFormField :label="t('opsAutomation.groups')" class="sm:col-span-2"><GroupSelector v-model="draft.ramp.group_ids" :groups="groupOptions" :searchable="true" /></UFormField>
                <UFormField :label="t('opsAutomation.successes')"><UInput v-model.number="draft.ramp.successes_per_step" class="w-full" type="number" min="1" max="100000" /></UFormField>
                <UFormField :label="t('opsAutomation.step')"><UInput v-model.number="draft.ramp.step" class="w-full" type="number" min="1" max="1000" /></UFormField>
                <UFormField :label="t('opsAutomation.maximum')"><UInput v-model.number="draft.ramp.maximum" class="w-full" type="number" min="1" max="10000" /></UFormField>
              </div>
              <UCollapsible class="mt-3">
                <UButton type="button" color="neutral" variant="link" trailing-icon="i-lucide-chevron-down" :label="t('opsAutomation.advanced')" />
                <template #content><UFormField :label="t('opsAutomation.cooldown')" class="mt-3"><UInput v-model.number="draft.ramp.cooldown_seconds" type="number" min="1" max="86400" class="w-36" /></UFormField></template>
              </UCollapsible>
            </template>
          </SettingRow>
          <SettingRow :label="t('opsAutomation.ranking')" :hint="t('opsAutomation.rankingHint')" :on="draft.ranking.enabled">
            <template #control><USwitch v-model="draft.ranking.enabled" :aria-label="t('opsAutomation.ranking')" /></template>
            <template #fields>
              <div class="grid gap-4 sm:grid-cols-3">
                <UFormField :label="t('opsAutomation.groups')" class="sm:col-span-2"><GroupSelector v-model="draft.ranking.group_ids" :groups="groupOptions" :searchable="true" /></UFormField>
                <UFormField :label="t('opsAutomation.mode')"><USelect v-model="draft.ranking.mode" :items="['experience', 'balanced', 'cost', 'custom'].map(value => ({ value, label: t('opsAutomation.' + value) }))" class="w-full" /></UFormField>
                <UFormField :label="t('opsAutomation.window')"><UInput v-model.number="draft.ranking.window_minutes" class="w-full" type="number" min="5" max="1440" /></UFormField>
              </div>
              <UCollapsible class="mt-3">
                <UButton type="button" color="neutral" variant="link" trailing-icon="i-lucide-chevron-down" :label="t('opsAutomation.advanced')" />
                <template #content>
                  <div class="mt-3 grid gap-4 sm:grid-cols-4">
                    <UFormField :label="t('opsAutomation.samples')"><UInput v-model.number="draft.ranking.minimum_samples" class="w-full" type="number" min="1" max="100000" /></UFormField>
                    <UFormField v-for="key in ['quality_weight', 'latency_weight', 'cost_weight'] as const" :key="key" :label="t('opsAutomation.' + key)"><UInput v-model.number="draft.ranking[key]" class="w-full" type="number" min="0" max="100" :disabled="draft.ranking.mode !== 'custom'" /></UFormField>
                  </div>
                </template>
              </UCollapsible>
            </template>
          </SettingRow>
          <SettingRow :label="t('opsAutomation.fallback')" :hint="t('opsAutomation.fallbackHint')" :on="draft.oauth_fallback.enabled">
            <template #control><USwitch v-model="draft.oauth_fallback.enabled" :aria-label="t('opsAutomation.fallback')" /></template>
            <template #fields>
              <div class="grid gap-4 sm:grid-cols-4">
                <UFormField :label="t('opsAutomation.groups')" class="sm:col-span-2"><GroupSelector v-model="draft.oauth_fallback.group_ids" :groups="groupOptions" :searchable="true" /></UFormField>
                <UFormField :label="t('opsAutomation.minimumQuality')"><UInput v-model.number="draft.oauth_fallback.minimum_quality" class="w-full" type="number" min="0" max="1" step="0.01" /></UFormField>
                <UFormField :label="t('opsAutomation.minimumQuota')"><UInput v-model.number="draft.oauth_fallback.minimum_quota_percent" class="w-full" type="number" min="0" max="100" /></UFormField>
                <UFormField :label="t('opsAutomation.maximumLoad')"><UInput v-model.number="draft.oauth_fallback.maximum_load_percent" class="w-full" type="number" min="0" max="100" /></UFormField>
              </div>
            </template>
          </SettingRow>
          <SettingRow :label="t('opsAutomation.admission')" :hint="t('opsAutomation.admissionHint')" :on="draft.admission.enabled">
            <template #control><USwitch v-model="draft.admission.enabled" :aria-label="t('opsAutomation.admission')" /></template>
            <template #fields>
              <div class="grid gap-4 sm:grid-cols-2">
                <UFormField :label="t('opsAutomation.admissionPlatforms')"><UInput :model-value="draft.admission.platforms.join(', ')" class="w-full" placeholder="openai, anthropic" @update:model-value="draft.admission.platforms = String($event).split(',').map(p => p.trim()).filter(Boolean)" /></UFormField>
                <UFormField :label="t('opsAutomation.admissionModel')"><UInput v-model.trim="draft.admission.model" class="w-full" maxlength="200" /></UFormField>
              </div>
            </template>
          </SettingRow>
        </UPageCard>
        <div class="flex justify-end"><UButton type="submit" :disabled="busy || !groupsReady" :loading="busy" :label="t('opsAutomation.save')" /></div>
      </form>
      <USkeleton v-else-if="showInitialSkeleton && !error" class="h-48 w-full" />
    </div>
  </AppLayout>
</template>
<script setup lang="ts">
import ProxySelector from '@/components/common/ProxySelector.vue'
import * as proxiesApi from '@/api/admin/proxies'
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import type { TableColumn } from '@nuxt/ui'
import AppLayout from '@/components/layout/AppLayout.vue'
import AdminPageHeader from '@/components/admin/page/AdminPageHeader.vue'
import GroupSelector from '@/components/common/GroupSelector.vue'
import SettingRow from '@/components/common/SettingRow.vue'
import * as groupsApi from '@/api/admin/groups'
import type { AdminGroup, Proxy } from '@/types'
import * as api from '@/api/admin/opsAutomation'
import { extractApiErrorMessage } from '@/utils/apiError'
import { opsAutomationMessages } from '@/components/admin/operations/opsAutomationMessages'
import { getViewCache, getViewCacheGeneration, invalidateViewCache, isViewCacheGenerationCurrent, setViewCache } from '@/utils/viewCache'
import { useDelayedLoading } from '@/composables/useDelayedLoading'
const { t } = useI18n({ useScope: 'local', messages: opsAutomationMessages })
interface OpsAutomationCache {
  config: api.OpsAutomationConfig | null
  groups?: AdminGroup[]
}
const OPS_AUTOMATION_CACHE_KEY = 'admin:ops-automation:init'
const cloneValue = <T>(value: T): T => JSON.parse(JSON.stringify(value)) as T
const cachedAutomation = getViewCache<OpsAutomationCache>(OPS_AUTOMATION_CACHE_KEY)
const oauthColumns = computed<TableColumn<api.OAuthDefaults>[]>(() => [
  { id: 'enabled', header: t('opsAutomation.enabled') }, { accessorKey: 'platform', header: t('opsAutomation.platform') },
  { id: 'concurrency', header: t('opsAutomation.concurrency') }, { id: 'priority', header: t('opsAutomation.priority') },
  { id: 'load_factor', header: t('opsAutomation.loadFactor') }, { id: 'groups', header: t('opsAutomation.groups') },
  { id: 'proxy', header: t('opsAutomation.proxy') }, { id: 'ws', header: t('opsAutomation.ws') },
])
const activeGroups = (groups: AdminGroup[]) => groups.filter(group => group.status === 'active')
const groupOptions = ref<AdminGroup[]>(activeGroups(cachedAutomation?.groups ?? []))
const cachedDraft = cachedAutomation?.config && cachedAutomation.groups ? cloneValue(cachedAutomation.config) : null
if (cachedDraft) filterGroupSelections(cachedDraft, groupOptions.value)
const loadedDraftBaseline = ref<string | null>(cachedDraft ? JSON.stringify(cachedDraft) : null)
const draft = ref<api.OpsAutomationConfig | null>(cachedDraft)
const loading = ref(!draft.value), busy = ref(false), error = ref(''), notice = ref('')
const showInitialSkeleton = useDelayedLoading(loading, { delayMs: 180, hasData: () => Boolean(draft.value) })
let alive = true, sequence = 0
const groupsReady = ref(false)
const wsOptions = computed(() => [
  { value: 'inherit', label: t('opsAutomation.ws_inherit') },
  { value: 'off', label: t('opsAutomation.ws_off') },
  { value: 'ctx_pool', label: t('opsAutomation.ws_ctx_pool') },
  { value: 'passthrough', label: t('opsAutomation.ws_passthrough') },
  { value: 'http_bridge', label: t('opsAutomation.ws_http_bridge') },
])
const proxyOptions = ref<Proxy[]>([])
async function loadProxies() {
  try {
    const proxies = await proxiesApi.getAll()
    if (alive) proxyOptions.value = proxies
  } catch (e) {
    if (alive) error.value = message(e)
  }
}
const hasUnsavedDraftEdits = (): boolean => (
  draft.value !== null &&
  loadedDraftBaseline.value !== null &&
  JSON.stringify(draft.value) !== loadedDraftBaseline.value
)
function filterGroupSelections(config: api.OpsAutomationConfig, groups: AdminGroup[]) {
  const byId = new Map(groups.map(group => [group.id, group]))
  for (const template of config.oauth) {
    template.group_ids = (template.group_ids ?? []).filter(id => byId.get(id)?.platform === template.platform)
  }
  for (const rule of [config.ramp, config.ranking, config.oauth_fallback]) {
    const targets = rule.group_ids ?? []
    rule.group_ids = targets.filter(id => byId.has(id))
    if (targets.length && !rule.group_ids.length) rule.enabled = false
  }
}
const message = (e: unknown) => extractApiErrorMessage(e, t('opsAutomation.failedMessage'))
async function load(silent = false) {
  const current = ++sequence
  const cacheGen = getViewCacheGeneration()
  groupsReady.value = false
  if (!silent && !draft.value) loading.value = true
  try {
    const [config, groups] = await Promise.all([api.getAutomation(), groupsApi.getAll()])
    if (!alive || current !== sequence || !isViewCacheGenerationCurrent(cacheGen)) return
    const options = activeGroups(groups)
    const freshConfig = cloneValue(config)
    filterGroupSelections(freshConfig, options)
    const shouldApplyDraft = !silent || !hasUnsavedDraftEdits()
    groupOptions.value = options
    loadedDraftBaseline.value = JSON.stringify(freshConfig)
    if (shouldApplyDraft) draft.value = freshConfig
    else if (draft.value) filterGroupSelections(draft.value, options)
    setViewCache<OpsAutomationCache>(OPS_AUTOMATION_CACHE_KEY, {
      config: cloneValue(freshConfig), groups: options,
    }, { generation: cacheGen })
    error.value = ''
    groupsReady.value = true
  } catch (e) {
    if (!alive || current !== sequence || !isViewCacheGenerationCurrent(cacheGen)) return
    error.value = message(e)
  } finally {
    if (alive && current === sequence) loading.value = false
  }
}
async function action(fn: () => Promise<unknown>) { if (busy.value) return; busy.value = true; error.value = notice.value = ''; try { await fn(); invalidateViewCache('admin:ops-automation'); if (alive) { notice.value = t('opsAutomation.saved'); await load() } } catch (e) { if (alive) error.value = message(e) } finally { if (alive) busy.value = false } }
async function save() {
  if (!draft.value || !groupsReady.value) return
  const payload = cloneValue(draft.value)
  filterGroupSelections(payload, groupOptions.value)
  await action(() => api.saveAutomation(payload))
}
onMounted(() => { void load(Boolean(draft.value)); void loadProxies() })
onBeforeUnmount(() => { alive = false; sequence++ })
</script>
