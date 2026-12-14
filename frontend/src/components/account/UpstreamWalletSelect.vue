<template>
  <UFormField :label="text('归属钱包', 'Wallet attribution')" class="min-w-0 border-t border-default py-3">
    <USelect v-model="channelId" :items="options" :loading="loading" :aria-label="text('归属钱包', 'Wallet attribution')" class="w-full min-w-0" />
    <p v-if="failed" role="status" class="mt-1 text-xs text-warning">{{ text('渠道列表加载失败', 'Could not load channels') }}</p>
  </UFormField>
</template>

<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { listChannels } from '@/api/admin/upstreamChannel'

const channelId = defineModel<number>({ required: true })
const props = defineProps<{ baseUrl: string }>()
const { locale } = useI18n()
const text = (zh: string, en: string) => locale.value.startsWith('zh') ? zh : en
const loading = ref(false)
const failed = ref(false)
const matches = ref<{ label: string; value: number }[]>([])
const options = computed(() => {
  const items = [{ label: text('自动识别', 'Automatic'), value: 0 }, ...matches.value]
  if (channelId.value && !matches.value.some(item => item.value === channelId.value)) {
    items.push({ label: `${text('原渠道', 'Previous channel')} #${channelId.value}`, value: channelId.value })
  }
  return items
})

function site(raw: string) {
  try {
    const url = new URL(raw)
    if (!['http:', 'https:'].includes(url.protocol) || url.username || url.password || url.search || url.hash) return ''
    return url.origin + url.pathname.replace(/\/+$/, '').replace(/\/v1$/, '')
  } catch { return '' }
}

watch(() => site(props.baseUrl), async (base, _, cancel) => {
  let current = true
  cancel(() => { current = false })
  matches.value = []
  failed.value = false
  loading.value = !!base
  if (!base) return
  try {
    const options = []
    for (let page = 1; page <= 20; page++) {
      const result = await listChannels({ page, pageSize: 200, status: 'active', siteKind: 'sub2api' })
      if (!current) return
      for (const channel of result.items) {
        if (channel.site_kind === 'sub2api' && channel.status === 'active' && site(channel.site_url) === base) {
          options.push({ label: `${channel.name} #${channel.id}`, value: channel.id })
        }
      }
      if (page >= result.pages || !result.items.length) break
    }
    matches.value = options
  } catch {
    if (current) failed.value = true
  } finally { if (current) loading.value = false }
}, { immediate: true })
</script>
