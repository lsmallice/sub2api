<template>
  <AppLayout>
    <div class="mx-auto min-w-0 max-w-6xl space-y-6">
      <AdminPageHeader :title="tx('title')" :description="tx('subtitle')">
        <template #actions>
          <span v-if="state?.observed_at" class="text-xs text-muted tabular-nums">{{ tx('updated') }} {{ date(state.observed_at) }}</span>
          <UTooltip :text="tx('refresh')"><UButton icon="i-lucide-refresh-cw" :aria-label="tx('refresh')" color="neutral" variant="outline" :loading="loading" @click="refresh" /></UTooltip>
        </template>
      </AdminPageHeader>
      <UAlert v-if="error" color="warning" icon="i-lucide-triangle-alert" :title="error" />
      <UAlert v-if="stale && state" color="warning" :title="tx('stale')" />
      <UAlert v-if="state?.drift" color="error" :title="tx('drift')" />
      <UAlert v-if="state && !state.configured" color="info" :title="tx('unavailable')" />
      <USkeleton v-if="!state && loading" class="h-56 w-full" />
      <template v-if="state?.configured">
        <section class="grid min-w-0 gap-6 border-y border-default py-5 md:grid-cols-2 md:gap-10" :aria-label="tx('instances')">
          <div v-for="slot in slots" :key="slot" class="min-w-0 space-y-3">
            <div class="flex flex-wrap items-center gap-2">
              <span class="size-2.5 shrink-0 rounded-full" :class="slot === 'blue' ? 'bg-sky-500' : 'bg-emerald-500'" />
              <h2 class="text-base font-semibold">{{ tx(slot) }}</h2>
              <span class="font-mono text-sm text-muted">{{ state.slots[slot].version }}</span>
              <UBadge color="neutral" variant="subtle">{{ tx(slot === candidate ? 'candidate' : percent(slot) > 0 ? 'serving' : 'reserve') }}</UBadge>
              <span class="ml-auto text-2xl font-semibold tabular-nums">{{ percent(slot) }}<span class="ml-0.5 text-sm text-muted">%</span></span>
            </div>
                  <div class="h-1 overflow-hidden rounded-sm bg-elevated"><div class="h-full transition-[width]" :class="slot === 'blue' ? 'bg-sky-500' : 'bg-emerald-500'" :style="{ width: percent(slot) + '%' }" /></div>
            <div class="flex flex-wrap items-center gap-x-4 gap-y-2 text-xs">
              <span class="inline-flex items-center gap-1" :class="state.slots[slot].healthy ? 'text-success' : 'text-warning'"><UIcon :name="state.slots[slot].healthy ? 'i-lucide-circle-check' : 'i-lucide-triangle-alert'" class="size-3.5" />{{ tx(!state.slots[slot].running ? 'stopped' : state.slots[slot].healthy ? 'healthy' : 'unhealthy') }}</span>
              <span class="text-muted">{{ tx('background') }} · {{ tx(state.slots[slot].background ? 'owner' : 'standby') }}</span>
            </div>
            <dl class="grid grid-cols-3 gap-2 text-sm">
              <div><dt class="text-xs text-muted">{{ tx('connections') }}</dt><dd class="mt-1 font-medium tabular-nums">{{ state.slots[slot].connections ?? '—' }}</dd></div>
              <div><dt class="text-xs text-muted">{{ tx('requests') }}</dt><dd class="mt-1 font-medium tabular-nums">{{ state.slots[slot].requests }}</dd></div>
              <div><dt class="text-xs text-muted">{{ tx('errors') }}</dt><dd class="mt-1 font-medium tabular-nums" :class="state.slots[slot].errors ? 'text-warning' : ''">{{ state.slots[slot].errors }}</dd></div>
            </dl>
          </div>
        </section>

        <section class="space-y-6" :aria-label="tx('workflow')">
          <ol class="grid grid-cols-3 gap-2 border-b border-default pb-4 sm:gap-6">
            <li v-for="(step, index) in steps" :key="step" class="flex min-w-0 items-center gap-2 text-sm" :class="phase === index ? 'font-semibold text-highlighted' : 'text-muted'" :aria-current="phase === index ? 'step' : undefined">
              <span class="flex size-6 shrink-0 items-center justify-center rounded-full text-xs" :class="phase === index ? 'bg-primary text-inverted' : 'bg-elevated'">
                <UIcon v-if="phase > index" name="i-lucide-check" class="size-3.5" /><template v-else>{{ index + 1 }}</template>
              </span>
              <span>{{ tx(step) }}</span>
            </li>
          </ol>
          <div class="grid min-w-0 gap-8 lg:grid-cols-[minmax(0,1fr)_minmax(220px,0.55fr)]">
            <div class="min-w-0 space-y-5">
              <template v-if="!candidate">
                <div class="flex flex-wrap items-end gap-3">
                  <UFormField :label="tx('release')" class="min-w-0 grow sm:grow-0 sm:w-64">
                    <USelect v-model="tag" :items="releases.map(r => ({ value: r.tag, label: r.tag }))" :placeholder="tx('noRelease')" class="w-full" :disabled="locked || active" />
                  </UFormField>
                  <UButton icon="i-lucide-download" :label="tx('prepare')" :disabled="!canPrepare" @click="ask('prepare')" />
                  <UButton to="https://github.com/lsmallice/sub2api/releases" target="_blank" trailing-icon="i-lucide-external-link" color="neutral" variant="link" :label="tx('source')" />
                </div>
                <div class="flex flex-wrap items-center gap-2 text-sm text-muted">
                  <UIcon :name="sameVersion ? 'i-lucide-circle-check' : 'i-lucide-arrow-right'" class="size-4 shrink-0" />
                  <span v-if="sameVersion">{{ tx('currentVersion') }}</span>
                  <template v-else-if="prepareSlot"><span>{{ tx('prepareDestination') }}</span><span class="font-medium text-highlighted">{{ tx(prepareSlot) }}</span><span>0%</span></template>
                </div>
              </template>
              <template v-else>
                <div class="flex flex-wrap items-center gap-2" data-testid="candidate-target">
                  <UIcon name="i-lucide-lock-keyhole" class="size-4 text-muted" />
                  <span class="text-sm text-muted">{{ tx('candidate') }}</span>
                  <span class="font-semibold">{{ tx(candidate) }}</span>
                  <span class="font-mono text-sm">{{ state.slots[candidate].version }}</span>
                  <UButton :to="previewURL" target="_blank" trailing-icon="i-lucide-external-link" color="neutral" variant="link" size="sm" :label="tx('preview')" />
                </div>
                <div v-if="!state.can_finalize || isRolloutRunning" class="space-y-4">
                  <ol class="grid grid-cols-4 gap-2" :aria-label="tx('rolloutStages')">
                    <li v-for="value in milestones" :key="value" class="space-y-2 text-center text-xs tabular-nums" :class="percent(candidate) >= value ? 'text-primary' : 'text-muted'">
                      <div class="h-1 rounded-sm" :class="percent(candidate) >= value ? 'bg-primary' : 'bg-elevated'" />{{ value }}%
                    </li>
                  </ol>
                  <div class="flex flex-wrap items-end gap-3">
                    <UFormField v-if="!active && !paused" :label="tx('observe')" class="w-48 max-w-full"><UInput v-model.number="observe" type="number" min="30" max="1800" step="30" class="w-full" :disabled="locked" /></UFormField>
                    <UButton v-if="isRolloutRunning" icon="i-lucide-pause" color="warning" :label="tx('pause')" :disabled="locked" @click="execute(command('pause'))" />
                    <UButton v-else-if="paused" icon="i-lucide-play" :label="tx('resume')" :disabled="locked" @click="ask('resume')" />
                    <UButton v-else icon="i-lucide-play" :label="tx('rollout')" :disabled="locked || active || !validObserve" @click="ask('rollout')" />
                  </div>
                </div>
                <template v-else>
                  <div class="flex items-center gap-2 text-sm text-success"><UIcon name="i-lucide-circle-check" class="size-4 shrink-0" />{{ tx('fullTraffic') }}</div>
                  <UButton icon="i-lucide-check" :label="tx('finalize')" :disabled="locked || active" @click="ask('finalize')" />
                </template>
                <div class="flex flex-wrap items-center gap-3 border-t border-default pt-4">
                  <UButton icon="i-lucide-undo-2" color="warning" variant="outline" :label="tx('rollback')" :disabled="locked || active || !state.can_rollback" @click="ask('rollback')" />
                </div>
                <details class="border-t border-default pt-4" data-testid="manual-traffic">
                  <summary class="cursor-pointer text-sm text-muted">{{ tx('advanced') }}</summary>
                  <div class="mt-4 flex flex-wrap items-end gap-3">
                    <UFormField :label="tx('candidateTraffic') + ' (%)'" class="w-48 max-w-full"><UInput v-model.number="traffic" type="number" min="0" max="100" class="w-full" :disabled="locked || active" /></UFormField>
                    <UButton icon="i-lucide-sliders-horizontal" color="neutral" variant="outline" :label="tx('apply')" :disabled="locked || active || !validTraffic" @click="ask('traffic')" />
                  </div>
                  <p class="mt-3 text-sm tabular-nums" data-testid="manual-allocation">{{ tx('allocation') }} · {{ tx('blue') }} {{ manualAllocation.blue }}% / {{ tx('green') }} {{ manualAllocation.green }}%</p>
                  <div v-if="percent(candidate) === 0" class="mt-4 flex flex-wrap items-end gap-3 border-t border-default pt-4">
                    <UFormField :label="tx('replaceCandidate')" class="min-w-0 grow sm:grow-0 sm:w-64"><USelect v-model="tag" :items="releases.map(r => ({ value: r.tag, label: r.tag }))" class="w-full" :disabled="locked || active" /></UFormField>
                    <UButton icon="i-lucide-download" color="neutral" variant="outline" :label="tx('prepare')" :disabled="!canPrepare" @click="ask('prepare')" />
                  </div>
                </details>
              </template>
            </div>
            <aside class="min-w-0 space-y-3 border-t border-default pt-4 lg:border-l lg:border-t-0 lg:pl-6 lg:pt-0" aria-live="polite">
              <div class="flex flex-wrap items-center gap-2"><h2 class="text-sm font-semibold">{{ tx('job') }}</h2><UBadge v-if="state.job" :color="jobColor" variant="subtle">{{ statusLabel(state.job.status) }}</UBadge></div>
              <p class="break-words text-sm" :class="active ? 'text-highlighted' : 'text-muted'">{{ state.job?.message || tx('none') }}</p>
              <template v-if="state.job"><p class="text-xs text-muted">{{ tx('actor') }} #{{ state.job.actor_id }}</p><p class="text-xs text-muted">{{ date(state.job.updated_at) }}</p></template>
            </aside>
          </div>
        </section>
        <details class="min-w-0 border-t border-default pt-5">
          <summary class="cursor-pointer text-sm font-semibold">{{ tx('history') }} <span class="ml-1 font-normal text-muted">{{ history.length }}</span></summary>
          <UTable :data="history" :columns="columns" class="mt-4" :ui="{ root: 'max-w-full overflow-x-auto', base: 'min-w-[640px]' }">
            <template #action-cell="{ row }">{{ statusLabel(row.original.action) }}</template>
            <template #status-cell="{ row }">{{ statusLabel(row.original.status) }}</template>
            <template #updated_at-cell="{ row }">{{ date(row.original.updated_at) }}</template>
            <template #empty>{{ tx('none') }}</template>
          </UTable>
        </details>
      </template>
      <div v-if="retryCommand" class="flex flex-wrap items-center gap-2"><p class="text-sm text-warning">{{ tx('pending') }}</p><UButton color="neutral" variant="outline" :label="tx('retry')" :disabled="sending" @click="execute(retryCommand)" /></div>
      <BaseDialog :show="!!confirmation" :title="tx('confirm')" @close="confirmation = null">
        <div class="space-y-4">
          <p class="text-sm">{{ confirmMessage }}</p>
          <p v-if="confirmation?.tag" class="font-mono font-medium">{{ confirmation.tag }}</p>
          <template v-if="confirmation?.slot">
            <p class="text-sm">{{ tx('candidate') }} · <strong>{{ tx(confirmation.slot) }}</strong></p>
            <dl class="grid grid-cols-3 gap-2 border-y border-default py-3 text-sm tabular-nums" data-testid="confirm-allocation">
              <dt /><dt class="text-right text-muted">{{ tx('before') }}</dt><dt class="text-right text-muted">{{ tx('after') }}</dt>
              <template v-for="slot in slots" :key="slot"><dt>{{ tx(slot) }}</dt><dd class="text-right">{{ percent(slot) }}%</dd><dd class="text-right font-semibold">{{ confirmationAllocation[slot] }}%</dd></template>
            </dl>
            <p v-if="confirmation.action === 'rollout'" class="text-sm text-muted">{{ tx('stages') }} · {{ confirmation.observe_seconds }} {{ tx('secondsPerStage') }}</p>
          </template>
          <div class="flex justify-end gap-2"><UButton color="neutral" variant="outline" :label="tx('cancel')" @click="confirmation = null" /><UButton :label="tx('submit')" :disabled="locked || (confirmation?.slot != null && confirmation.slot !== candidate)" @click="confirmAction" /></div>
        </div>
      </BaseDialog>
    </div>
  </AppLayout>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import type { TableColumn } from '@nuxt/ui'
import AppLayout from '@/components/layout/AppLayout.vue'
import AdminPageHeader from '@/components/admin/page/AdminPageHeader.vue'
import BaseDialog from '@/components/common/BaseDialog.vue'
import * as api from '@/api/admin/deployments'
import { extractApiErrorMessage } from '@/utils/apiError'

const { t, te } = useI18n()
const tx = (key: string) => t('deployment.' + key)
const slots: api.Slot[] = ['blue', 'green'], milestones = [5, 25, 50, 100]
const steps = ['prepare', 'verifyRollout', 'finalize']
const state = ref<api.DeploymentStatus | null>(null), releases = ref<api.Release[]>([])
const loading = ref(false), sending = ref(false), stale = ref(false), error = ref('')
const tag = ref(''), traffic = ref(5), observe = ref(60)
const confirmation = ref<api.DeploymentCommand | null>(null), retryCommand = ref<api.DeploymentCommand | null>(null)
const candidate = computed(() => state.value?.candidate ?? null)
const active = computed(() => ['queued', 'running'].includes(state.value?.job?.status || ''))
const paused = computed(() => state.value?.job?.action === 'rollout' && state.value.job.status === 'paused')
const isRolloutRunning = computed(() => active.value && state.value?.job?.action === 'rollout')
const locked = computed(() => sending.value || stale.value || !state.value?.configured || state.value.drift)
const validTraffic = computed(() => Number.isInteger(traffic.value) && traffic.value >= 0 && traffic.value <= 100)
const validObserve = computed(() => Number.isInteger(observe.value) && observe.value >= 30 && observe.value <= 1800)
const percent = (slot: api.Slot) => slot === 'green' ? state.value?.green_percent || 0 : 100 - (state.value?.green_percent || 0)
const prepareSlot = computed<api.Slot | null>(() => state.value?.green_percent === 100 ? 'blue' : state.value?.green_percent === 0 ? 'green' : null)
const sameVersion = computed(() => !!tag.value && slots.every(slot => state.value?.slots[slot]?.version.replace(/^v/, '') === tag.value.replace(/^v/, '')))
const canPrepare = computed(() => !locked.value && !active.value && !!tag.value && !!prepareSlot.value && (!candidate.value || percent(candidate.value) === 0) && !sameVersion.value)
const phase = computed(() => !candidate.value ? sameVersion.value ? 3 : 0 : state.value?.can_finalize && !isRolloutRunning.value ? 2 : 1)
const previewURL = computed(() => candidate.value ? `https://${candidate.value}.2jarvis.com` : undefined)
const history = computed(() => state.value ? [...(state.value.job ? [state.value.job] : []), ...state.value.history] : [])
const jobColor = computed(() => state.value?.job?.status === 'succeeded' ? 'success' : ['failed', 'interrupted', 'paused'].includes(state.value?.job?.status || '') ? 'warning' : 'neutral')
const allocation = (slot: api.Slot | undefined | null, value: number) => ({ blue: slot === 'blue' ? value : 100 - value, green: slot === 'green' ? value : 100 - value })
const manualAllocation = computed(() => allocation(candidate.value, validTraffic.value ? traffic.value : 0))
const confirmationAllocation = computed(() => allocation(confirmation.value?.slot, confirmation.value?.action === 'rollout' ? 100 : confirmation.value?.percent || 0))
const date = (value: string) => new Date(value).toLocaleString()
const statusLabel = (value: string) => te('deployment.' + value) ? tx(value) : value
const columns = computed<TableColumn<api.DeploymentJob>[]>(() => [
  { accessorKey: 'action', header: tx('action') }, { accessorKey: 'status', header: tx('status') },
  { accessorKey: 'message', header: tx('details') }, { accessorKey: 'actor_id', header: tx('actor') }, { accessorKey: 'updated_at', header: tx('time') },
])
const confirmMessage = computed(() => tx(({ prepare: 'confirmPrepare', traffic: 'confirmTraffic', rollout: 'confirmRollout', resume: 'confirmResume', rollback: 'confirmRollback', finalize: 'confirmFinalize' } as Record<string, string>)[confirmation.value?.action || ''] || 'confirm'))
function command(action: api.DeploymentCommand['action']): api.DeploymentCommand {
  return { action, revision: state.value?.revision || 0, request_id: crypto.randomUUID(),
    ...(action === 'prepare' ? { tag: tag.value } : {}),
    ...(['traffic', 'rollout'].includes(action) && candidate.value ? { slot: candidate.value, percent: action === 'rollout' ? 5 : traffic.value, observe_seconds: observe.value } : {}) }
}
function ask(action: api.DeploymentCommand['action']) { confirmation.value = command(action) }
function confirmAction() { const value = confirmation.value; confirmation.value = null; if (value) void execute(value) }
let alive = true, timer: ReturnType<typeof setTimeout> | undefined
async function refresh() {
  if (loading.value || sending.value) return
  loading.value = true
  try { const value = await api.getDeploymentStatus(); if (alive) { state.value = value; stale.value = false } }
  catch (e) { if (alive) { stale.value = true; error.value = extractApiErrorMessage(e) } }
  finally { loading.value = false }
}
async function execute(value: api.DeploymentCommand) {
  if (sending.value) return
  sending.value = true; error.value = ''; retryCommand.value = null
  try { await api.runDeploymentAction(value) }
  catch (e) {
    if (alive) {
      error.value = extractApiErrorMessage(e)
      const status = (e as { status?: number; response?: { status?: number } }).status ?? (e as { response?: { status?: number } }).response?.status
      if (!status || status >= 500) retryCommand.value = value
    }
  } finally { sending.value = false; if (alive) await refresh() }
}
async function poll() { if (!document.hidden) await refresh(); if (alive) timer = setTimeout(poll, 5000) }
function visible() { if (!document.hidden) void refresh() }
onMounted(async () => {
  document.addEventListener('visibilitychange', visible)
  void poll()
  try { const value = await api.getDeploymentReleases(); if (alive) { releases.value = value; tag.value = value[0]?.tag || '' } }
  catch (e) { if (alive) error.value = extractApiErrorMessage(e) }
})
onBeforeUnmount(() => { alive = false; clearTimeout(timer); document.removeEventListener('visibilitychange', visible) })
</script>
