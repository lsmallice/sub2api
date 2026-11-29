<template>
  <section class="my-4 min-w-0 border-y border-default py-4" aria-label="Ipv6">
    <div class="flex flex-wrap items-center gap-3">
      <h3 class="text-base font-semibold">Ipv6</h3>
      <UBadge v-if="status?.configured" :color="status.available ? 'success' : 'warning'" variant="subtle">
        {{ t('ipv6.ready', { count: status.ready }) }}
      </UBadge>
      <span v-if="status?.pending" class="text-sm text-warning">{{ t('ipv6.pending', { count: status.pending }) }}</span>
      <code v-if="status?.prefix" class="break-all text-xs text-muted">{{ status.prefix }}</code>
      <UButton icon="i-lucide-refresh-cw" variant="ghost" color="neutral" :loading="loading" :aria-label="t('common.refresh')" :title="t('common.refresh')" @click="load" />
    </div>
    <p v-if="status && !status.configured" class="mt-2 text-sm text-muted">{{ t('ipv6.unconfigured') }}</p>
    <UAlert v-if="error || status?.error" class="mt-3" color="warning" :title="error || status?.error" />
    <div v-if="draft && status?.configured" class="mt-3 flex flex-wrap items-end gap-4">
      <USwitch v-model="draft.auto_assign" :disabled="saving || !status.available" :label="t('ipv6.auto')" class="max-w-full pb-2" />
      <UButton icon="i-lucide-save" :loading="saving" :disabled="loading || !status.available" :label="t('common.save')" @click="save" />
    </div>
  </section>
</template>
<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { getIpv6Status, saveIpv6Policy, type Ipv6Policy, type Ipv6Status } from '@/api/admin/nativeIpv6'
import { useAppStore } from '@/stores/app'

const { t } = useI18n()
const app = useAppStore()
const status = ref<Ipv6Status>()
const draft = ref<Ipv6Policy>()
const loading = ref(false)
const saving = ref(false)
const error = ref('')
function message(e: unknown) {
  const err = e as { response?: { data?: { message?: string } }; message?: string }
  return err.response?.data?.message || err.message || t('ipv6.failed')
}
async function load() {
  loading.value = true
  error.value = ''
  try { status.value = await getIpv6Status(); draft.value = { ...status.value.policy } }
  catch (e) { error.value = message(e) }
  finally { loading.value = false }
}
async function save() {
  if (!draft.value) return
  saving.value = true
  error.value = ''
  try { draft.value = await saveIpv6Policy(draft.value); app.showSuccess(t('ipv6.saved')) }
  catch (e) { error.value = message(e) }
  finally { saving.value = false }
}
onMounted(load)
</script>
