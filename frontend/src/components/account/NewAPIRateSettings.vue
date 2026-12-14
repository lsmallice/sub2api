<template>
  <div class="min-w-0 space-y-3 border-t border-default py-3" data-testid="newapi-rate-settings">
    <div class="grid min-w-0 gap-3 sm:grid-cols-2">
      <UFormField :label="text('New API 倍率来源', 'New API rate source')">
        <USelect class="w-full min-w-0" :model-value="binding.source" :items="sources" :aria-label="text('倍率来源', 'Rate source')" @update:model-value="changeSource" />
      </UFormField>
      <UFormField v-if="binding.source === 'public'" :label="text('公开分组名', 'Public group name')">
        <UInput class="w-full" :model-value="binding.group" :maxlength="128" :placeholder="text('完整分组名', 'Exact group name')" @update:model-value="binding = { ...binding, group: String($event) }" />
      </UFormField>
      <UFormField v-if="binding.source === 'channel'" :label="text('上游渠道', 'Managed channel')">
        <USelect class="w-full min-w-0" :model-value="binding.channel_id" :items="channels" :loading="loadingChannels" :placeholder="text('选择渠道', 'Choose channel')" @update:model-value="selectChannel" />
      </UFormField>
    </div>
    <UFormField v-if="binding.source === 'channel'" :label="text('上游 Key 与分组', 'Upstream key and group')">
      <USelect class="w-full min-w-0" :model-value="binding.token_id" :items="tokens" :loading="loadingTokens" :disabled="!binding.channel_id || loadingTokens" :placeholder="text('选择上游 Key', 'Choose upstream key')" @update:model-value="selectToken" />
    </UFormField>
    <p v-if="error" class="break-words text-xs text-warning" role="status">{{ error }}</p>
    <p v-else-if="binding.source === 'public'" class="text-xs text-muted">{{ text('公开报价仅用于变价提醒，不更新成本或触发停调。', 'Public rates are for alerts only. Cost and scheduling stay unchanged.') }}</p>
    <p v-else-if="binding.source === 'channel'" class="text-xs text-muted">{{ text('上游隐藏 Key 时仅作参考，不更新成本或触发停调。', 'Masked keys provide reference rates only. Cost and scheduling stay unchanged.') }}</p>
    <div v-if="binding.source === 'channel' && binding.channel_id && binding.token_id" class="flex items-center justify-between gap-3">
      <span class="text-sm">{{ text('Key 被隐藏时也按此渠道合并余额', 'Group this balance by channel even if the key is masked') }}</span>
      <USwitch :model-value="walletChannelId === binding.channel_id" :aria-label="text('确认共用钱包', 'Confirm shared wallet')" @update:model-value="walletChannelId = $event ? Number(binding.channel_id) : 0" />
    </div>
    <div class="flex items-center justify-between gap-3">
      <span class="text-sm">{{ text('任意涨价提醒', 'Alert on every increase') }}</span>
      <USwitch :model-value="!!binding.notify_increase" :aria-label="text('任意涨价提醒', 'Alert on every increase')" @update:model-value="binding = { ...binding, notify_increase: $event, notify_email: $event && !!binding.notify_email }" />
    </div>
    <div v-if="binding.notify_increase" class="flex items-center justify-between gap-3">
      <span class="text-sm">{{ text('同时发送至主管理员邮箱', 'Also email the primary admin') }}</span>
      <USwitch :model-value="!!binding.notify_email" :aria-label="text('涨价邮件提醒', 'Email rate alerts')" @update:model-value="binding = { ...binding, notify_email: $event }" />
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { listChannels, listUpstreamAPIKeys } from '@/api/admin/upstreamChannel'
import type { NewAPIRateBinding } from '@/types'

const binding = defineModel<NewAPIRateBinding>({ required: true })
const walletChannelId = defineModel<number>('walletChannelId', { default: 0 })
const props = defineProps<{ baseUrl: string }>()
const { locale } = useI18n()
const text = (zh: string, en: string) => locale.value.startsWith('zh') ? zh : en
const sources = computed(() => [
  { label: text('自动匹配', 'Automatic'), value: 'auto' as const },
  { label: text('绑定渠道 Key', 'Link channel key'), value: 'channel' as const },
  { label: text('公开分组报价', 'Public pricing'), value: 'public' as const },
])
type Option = { label: string; value: number }
const channels = ref<Option[]>([])
const tokens = ref<Option[]>([])
const loadingChannels = ref(false)
const loadingTokens = ref(false)
const error = ref('')

function changeSource(source: NewAPIRateBinding['source']) {
  walletChannelId.value = 0
  binding.value = { source, notify_increase: binding.value.notify_increase, notify_email: binding.value.notify_email }
}
function selectChannel(channel_id: number) {
  walletChannelId.value = 0
  binding.value = { ...binding.value, channel_id, token_id: undefined }
}
function selectToken(token_id: number) {
  if (binding.value.token_id !== token_id) walletChannelId.value = 0
  binding.value = { ...binding.value, token_id }
}
function site(value: string) {
  try {
    const url = new URL(value)
    return `${url.protocol}//${url.host.replace(/^www\./, '')}`
  } catch { return '' }
}

watch([() => binding.value.source, () => site(props.baseUrl)], async ([source, host], _, cancel) => {
  let current = true
  cancel(() => { current = false })
  channels.value = []
  loadingChannels.value = false
  error.value = ''
  if (source !== 'channel' || !host) return
  loadingChannels.value = true
  try {
    const page = await listChannels({ status: 'active', siteKind: 'newapi', pageSize: 200 })
    if (!current) return
    channels.value = page.items.filter(c => site(c.site_url) === host).map(c => ({ value: c.id, label: `${c.name} #${c.id}` }))
    if (!channels.value.length) error.value = text('该站点尚未接入 New API 渠道', 'No New API channel for this site')
  } catch {
    if (current) error.value = text('渠道加载失败', 'Could not load channels')
  } finally { if (current) loadingChannels.value = false }
}, { immediate: true })

watch([channels, () => binding.value.channel_id], async ([options, id], _, cancel) => {
  let current = true
  cancel(() => { current = false })
  tokens.value = []
  loadingTokens.value = false
  if (!id || !options.some(c => c.value === id)) return
  error.value = ''
  loadingTokens.value = true
  try {
    const items: Option[] = []
    for (let page = 1; page <= 20; page++) {
      const result = await listUpstreamAPIKeys(id, { page, pageSize: 100 })
      if (!current) return
      for (const key of result.items) {
        items.push({ value: key.id, label: `${key.name} #${key.id} · ${key.group_name || '—'}` })
      }
      if (page >= result.pages || !result.items.length) break
    }
    tokens.value = items
    if (!items.length) error.value = text('该渠道没有可用的 Key', 'No keys for this channel')
  } catch {
    if (current) error.value = text('上游 Key 列表加载失败', 'Could not load upstream keys')
  } finally { if (current) loadingTokens.value = false }
}, { immediate: true })
</script>
