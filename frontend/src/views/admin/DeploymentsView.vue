<template>
  <AppLayout>
    <div class="mx-auto max-w-6xl min-w-0 space-y-6">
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
        <section class="border-y border-default py-4">
          <div class="grid min-w-0 gap-6 md:grid-cols-2">
            <div v-for="slot in slots" :key="slot" class="min-w-0 space-y-3">
              <div class="flex flex-wrap items-center gap-2">
                <span class="size-2.5 rounded-full" :class="slot === 'blue' ? 'bg-sky-500' : 'bg-emerald-500'" />
                <h2 class="text-base font-semibold">{{ tx(slot) }}</h2>
                <UBadge :color="state.slots[slot].healthy ? 'success' : 'warning'" variant="subtle">{{ tx(!state.slots[slot].running ? 'stopped' : state.slots[slot].healthy ? 'healthy' : 'unhealthy') }}</UBadge>
                <span class="ml-auto text-xl font-semibold tabular-nums">{{ percent(slot) }}%</span>
              </div>
              <div class="h-1.5 overflow-hidden rounded-sm bg-elevated"><div class="h-full transition-all" :class="slot === 'blue' ? 'bg-sky-500' : 'bg-emerald-500'" :style="{ width: percent(slot) + '%' }" /></div>
              <dl class="grid grid-cols-2 gap-x-4 gap-y-2 text-sm">
                <dt class="text-muted">{{ tx('version') }}</dt><dd class="break-all text-right font-mono">{{ state.slots[slot].version }}</dd>
                <dt class="text-muted">{{ tx('connections') }}</dt><dd class="text-right tabular-nums">{{ state.slots[slot].connections ?? '—' }}</dd>
                <dt class="text-muted">{{ tx('background') }}</dt><dd class="text-right">{{ tx(state.slots[slot].background ? 'owner' : 'standby') }}</dd>
                <dt class="text-muted">{{ tx('requests') }}</dt><dd class="text-right tabular-nums">{{ state.slots[slot].requests }}</dd>
                <dt class="text-muted">{{ tx('errors') }}</dt><dd class="text-right tabular-nums">{{ state.slots[slot].errors }}</dd>
              </dl>
            </div>
          </div>
        </section>
        <section class="space-y-4">
          <div class="flex flex-wrap items-end gap-3">
            <UFormField :label="tx('release')" class="min-w-0 grow sm:grow-0 sm:w-72">
              <USelect v-model="tag" :items="releases.map(r => ({ value: r.tag, label: r.tag }))" :placeholder="tx('noRelease')" class="w-full" :disabled="locked || active" />
            </UFormField>
            <UButton icon="i-lucide-download" :label="tx('prepare')" :disabled="locked || active || !tag || (state.green_percent !== 0 && state.green_percent !== 100) || (!!state.candidate && percent(state.candidate) !== 0)" @click="ask('prepare')" />
            <UButton to="https://github.com/lsmallice/sub2api/releases" target="_blank" trailing-icon="i-lucide-external-link" color="neutral" variant="link" :label="tx('source')" />
          </div>
          <div class="grid gap-4 sm:grid-cols-2 lg:grid-cols-3">
            <UFormField :label="tx('target')"><USelect v-model="target" :items="slots.map(value => ({ value, label: tx(value) }))" class="w-full" :disabled="locked || active" /></UFormField>
            <UFormField :label="tx('traffic') + ' (%)'"><UInput v-model.number="traffic" type="number" min="0" max="100" class="w-full" :disabled="locked || active" /></UFormField>
            <UFormField :label="tx('observe')"><UInput v-model.number="observe" type="number" min="30" max="1800" step="30" class="w-full" :disabled="locked || active" /></UFormField>
          </div>
          <div class="flex flex-wrap items-center gap-2">
            <UButton icon="i-lucide-git-merge" color="neutral" variant="outline" :label="tx('apply')" :disabled="locked || active || !validTraffic" @click="ask('traffic')" />
            <UButton icon="i-lucide-play" :label="tx('rollout')" :disabled="locked || active || observe < 30 || observe > 1800" @click="ask('rollout')" />
            <span class="text-xs text-muted">{{ tx('stages') }}</span>
            <UButton v-if="state.job?.status === 'running' && state.job.action === 'rollout'" icon="i-lucide-pause" color="warning" variant="outline" :label="tx('pause')" :disabled="locked" @click="execute(command('pause'))" />
            <UButton v-if="state.job?.status === 'paused'" icon="i-lucide-play" color="neutral" variant="outline" :label="tx('resume')" :disabled="locked" @click="execute(command('resume'))" />
          </div>
          <div class="flex flex-wrap gap-2 border-t border-default pt-4">
            <UButton icon="i-lucide-undo-2" color="warning" variant="outline" :label="tx('rollback')" :disabled="locked || active || !state.can_rollback" @click="ask('rollback')" />
            <UButton icon="i-lucide-check" color="success" variant="outline" :label="tx('finalize')" :disabled="locked || active || !state.can_finalize" @click="ask('finalize')" />
          </div>
        </section>
        <section v-if="state.job" class="space-y-2 border-y border-default py-4" aria-live="polite">
          <div class="flex flex-wrap items-center gap-2"><h2 class="text-base font-semibold">{{ tx('job') }}</h2><UBadge color="neutral" variant="subtle">{{ statusLabel(state.job.status) }}</UBadge></div>
          <p class="break-words text-sm">{{ state.job.message }}</p>
          <p class="text-xs text-muted">{{ tx('actor') }} #{{ state.job.actor_id }} · {{ date(state.job.updated_at) }}</p>
        </section>
        <section class="min-w-0 space-y-3">
          <h2 class="text-base font-semibold">{{ tx('history') }}</h2>
          <UTable :data="state.history" :columns="columns" :ui="{ root: 'max-w-full overflow-x-auto', base: 'min-w-[640px]' }">
            <template #action-cell="{ row }">{{ statusLabel(row.original.action) }}</template>
            <template #status-cell="{ row }">{{ statusLabel(row.original.status) }}</template>
            <template #updated_at-cell="{ row }">{{ date(row.original.updated_at) }}</template>
            <template #empty>{{ tx('none') }}</template>
          </UTable>
        </section>
      </template>
      <div v-if="retryCommand" class="flex flex-wrap items-center gap-2"><p class="text-sm text-warning">{{ tx('pending') }}</p><UButton color="neutral" variant="outline" :label="tx('retry')" :disabled="sending" @click="execute(retryCommand)" /></div>
      <BaseDialog :show="!!confirmation" :title="tx('confirm')" @close="confirmation = null">
        <div class="space-y-4">
          <p class="text-sm">{{ confirmMessage }}</p>
          <p class="break-words font-medium">{{ confirmation?.tag || (confirmation?.slot ? `${tx(confirmation.slot)} · ${confirmation.action === 'rollout' ? tx('stages') : confirmation.percent + '%'}` : '') }}</p>
          <div class="flex justify-end gap-2"><UButton color="neutral" variant="outline" :label="tx('cancel')" @click="confirmation = null" /><UButton :label="tx('submit')" :disabled="locked" @click="confirmAction" /></div>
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
const slots: api.Slot[] = ['blue', 'green']
const state = ref<api.DeploymentStatus | null>(null), releases = ref<api.Release[]>([])
const loading = ref(false), sending = ref(false), stale = ref(false), error = ref('')
const tag = ref(''), target = ref<api.Slot>('blue'), traffic = ref(5), observe = ref(60)
const confirmation = ref<api.DeploymentCommand | null>(null), retryCommand = ref<api.DeploymentCommand | null>(null)
const active = computed(() => ['queued', 'running'].includes(state.value?.job?.status || ''))
const locked = computed(() => sending.value || stale.value || !state.value?.configured || state.value.drift)
const validTraffic = computed(() => Number.isInteger(traffic.value) && traffic.value >= 0 && traffic.value <= 100)
const percent = (slot: api.Slot) => slot === 'green' ? state.value?.green_percent || 0 : 100 - (state.value?.green_percent || 0)
const date = (value: string) => new Date(value).toLocaleString()
const statusLabel = (value: string) => te('deployment.' + value) ? tx(value) : value
const columns = computed<TableColumn<api.DeploymentJob>[]>(() => [
  { accessorKey: 'action', header: tx('action') }, { accessorKey: 'status', header: tx('status') },
  { accessorKey: 'message', header: tx('details') }, { accessorKey: 'actor_id', header: tx('actor') }, { accessorKey: 'updated_at', header: tx('time') },
])
const confirmMessage = computed(() => tx(({ prepare: 'confirmPrepare', traffic: 'confirmTraffic', rollout: 'confirmRollout', rollback: 'confirmRollback', finalize: 'confirmFinalize' } as Record<string, string>)[confirmation.value?.action || ''] || 'confirm'))
function command(action: api.DeploymentCommand['action']): api.DeploymentCommand {
  return { action, revision: state.value?.revision || 0, request_id: crypto.randomUUID(),
    ...(action === 'prepare' ? { tag: tag.value } : {}),
    ...(['traffic', 'rollout'].includes(action) ? { slot: target.value, percent: traffic.value, observe_seconds: observe.value } : {}) }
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
