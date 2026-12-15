<template>
  <USelectMenu
    v-model:open="isOpen"
    v-model:search-term="searchQuery"
    :model-value="modelValue === null ? NO_PROXY : modelValue"
    :items="items"
    value-key="value"
    ignore-filter
    :disabled="disabled"
    :search-input="{ placeholder: labelSearchProxies, icon: 'i-lucide-search' }"
    class="w-full"
    :ui="{ content: 'min-w-80' }"
    data-test="proxy-selector"
    @update:model-value="selectOption"
  >
    <template #default>
      <span class="truncate">{{ selectedLabel }}</span>
    </template>

    <template #content-top>
      <div v-if="proxies.length > 0" class="flex items-center justify-between gap-2 px-2.5 pt-1.5">
        <span class="text-xs text-muted">{{ labelBatchTest }}</span>
        <UButton
          color="neutral"
          variant="ghost"
          size="xs"
          icon="i-lucide-play"
          :loading="batchTesting"
          :title="labelBatchTest"
          :aria-label="labelBatchTest"
          data-test="proxy-batch-test"
          @click.stop="handleBatchTest"
        />
      </div>
    </template>

    <template #item-label="{ item }">
      <span v-if="(item as ProxyItem).proxy === null" class="truncate">{{ (item as ProxyItem).label }}</span>
      <span v-else class="block min-w-0">
        <span class="flex min-w-0 items-center gap-1.5">
          <span class="truncate font-medium">{{ (item as ProxyItem).proxy!.name }}</span>
          <!-- Account count badge -->
          <UBadge
            v-if="(item as ProxyItem).proxy!.account_count !== undefined"
            color="neutral"
            variant="subtle"
            size="sm"
            :label="String((item as ProxyItem).proxy!.account_count)"
          />
          <!-- Test result badges -->
          <template v-if="testResults[(item as ProxyItem).proxy!.id]">
            <UBadge
              v-if="testResults[(item as ProxyItem).proxy!.id].success"
              color="success"
              variant="subtle"
              size="sm"
              class="gap-1 tabular-nums"
            >
              <span v-if="testResults[(item as ProxyItem).proxy!.id].country">{{ testResults[(item as ProxyItem).proxy!.id].country }}</span>
              <span v-if="testResults[(item as ProxyItem).proxy!.id].latency_ms">{{ testResults[(item as ProxyItem).proxy!.id].latency_ms }}ms</span>
            </UBadge>
            <UBadge v-else color="error" variant="subtle" size="sm" :label="labelTestFailed" />
          </template>
        </span>
        <span class="block truncate text-xs text-muted">
          {{ addressLabel((item as ProxyItem).proxy!) }}
        </span>
      </span>
    </template>

    <template #item-trailing="{ item }">
      <!-- Individual test button; does not select the row -->
      <UButton
        v-if="(item as ProxyItem).proxy"
        color="neutral"
        variant="ghost"
        size="xs"
        icon="i-lucide-play"
        :loading="testingProxyIds.has((item as ProxyItem).proxy!.id)"
        :title="labelTestConnection"
        :aria-label="labelTestConnection"
        data-test="proxy-test"
        @click.stop="handleTestProxy((item as ProxyItem).proxy!)"
        @keydown.enter.stop
        @keydown.space.stop
      />
    </template>

    <template #empty>
      <span class="text-sm text-muted">{{ t('common.noOptionsFound') }}</span>
    </template>
  </USelectMenu>
</template>
<script setup lang="ts">
import { ref, reactive, computed, watch, onMounted } from 'vue'
import { useI18n } from 'vue-i18n'
import { adminAPI } from '@/api/admin'
import type { Proxy } from '@/types'
import { getIpv6Status } from '@/api/admin/nativeIpv6'
import { getAutomation } from '@/api/admin/opsAutomation'

const { t, te } = useI18n()
const hasKey = (key: string) => (typeof te === 'function' ? te(key) : true)

const labelSearchProxies = computed(() =>
  hasKey('admin.proxies.searchProxies')
    ? t('admin.proxies.searchProxies')
    : t('subsiteAdmin.selfOperated.proxies.searchPlaceholder'),
)
const labelBatchTest = computed(() =>
  hasKey('admin.proxies.batchTest')
    ? t('admin.proxies.batchTest')
    : t('subsiteAdmin.selfOperated.proxies.testButton'),
)
const labelTestFailed = computed(() =>
  hasKey('admin.proxies.testFailed')
    ? t('admin.proxies.testFailed')
    : t('subsiteAdmin.selfOperated.proxies.testFailed'),
)
const labelTestConnection = computed(() =>
  hasKey('admin.proxies.testConnection')
    ? t('admin.proxies.testConnection')
    : t('subsiteAdmin.selfOperated.proxies.testButton'),
)

interface ProxyTestResult {
  success: boolean
  message: string
  latency_ms?: number
  ip_address?: string
  city?: string
  region?: string
  country?: string
}

interface Props {
  modelValue: number | null
  proxies: Proxy[]
  disabled?: boolean
  testProxyFn?: (id: number) => Promise<ProxyTestResult>
  allowIpv6?: boolean
  inheritDefault?: boolean
  platform?: string
  template?: boolean
}

const props = withDefaults(defineProps<Props>(), {
  disabled: false
})

const emit = defineEmits<{
  'update:modelValue': [value: number | null]
}>()

/** The menu needs a non-null value for "no proxy"; it maps back to null. */
const NO_PROXY = 'none'
type ProxyItem = { value: number | typeof NO_PROXY; label: string; proxy: Proxy | null }

const isOpen = ref(false)
const searchQuery = ref('')
const added = ref<Proxy[]>([])
const globalAutomatic = ref(false)
const templates = ref<Awaited<ReturnType<typeof getAutomation>>['oauth']>([])
onMounted(async () => {
  if (!props.allowIpv6 || !props.inheritDefault) return
  try { globalAutomatic.value = (await getIpv6Status()).policy.auto_assign } catch { /* Server validates unavailable defaults. */ }
  if (!props.template && props.platform) {
    try { templates.value = (await getAutomation()).oauth } catch { /* Keep the global default label. */ }
  }
})
const defaultLabel = computed(() => {
  const template = templates.value.find(v => v.enabled && v.platform === props.platform)
  const id = template?.proxy_id
  if (id === -1) return t('ipv6.automatic')
  if (id === 0) return t('ipv6.direct')
  if (id && id > 0) return props.proxies.find(p => p.id === id)?.name || `${t('ipv6.templateDefault')} #${id}`
  return t(globalAutomatic.value ? 'ipv6.globalAutomatic' : 'ipv6.globalDirect')
})
const availableProxies = computed(() => {
  const all = new Map([...props.proxies, ...added.value].map(p => [p.id, p]))
  return [...all.values()].filter(p => p.protocol !== 'ipv6' || p.id === props.modelValue)
})
function addressLabel(p: Proxy) { return p.protocol === 'ipv6' ? `Ipv6 [${p.host}]` : `${p.protocol}://${p.host}:${p.port}` }
watch(() => props.modelValue, async id => {
  if (!props.allowIpv6 || !id || id < 0 || availableProxies.value.some(p => p.id === id)) return
  try { added.value.push(await adminAPI.proxies.getById(id)) } catch { /* Keep the selection until the administrator resolves the unavailable proxy. */ }
}, { immediate: true })

// Test state
const testResults = reactive<Record<number, ProxyTestResult>>({})
const testingProxyIds = reactive(new Set<number>())
const batchTesting = ref(false)

const selectedProxy = computed(() => {
  if (props.modelValue === null) return null
  return availableProxies.value.find((p) => p.id === props.modelValue) || null
})

const selectedLabel = computed(() => {
  if (!selectedProxy.value) {
    if (props.modelValue === -1) return t('ipv6.automatic')
    if (props.inheritDefault && props.modelValue === null) return defaultLabel.value
    if (props.modelValue && props.modelValue > 0) return `#${props.modelValue}`
    return t('admin.accounts.noProxy')
  }
  const proxy = selectedProxy.value
  return `${proxy.name} (${addressLabel(proxy)})`
})

const filteredProxies = computed(() => {
  if (!searchQuery.value) {
    return availableProxies.value
  }
  const query = searchQuery.value.toLowerCase()
  return availableProxies.value.filter((proxy) => {
    const name = proxy.name.toLowerCase()
    const host = proxy.host.toLowerCase()
    return name.includes(query) || host.includes(query)
  })
})

// "No proxy" stays on top while searching; an empty search result shows the empty state.
const items = computed<ProxyItem[]>(() => {
  const proxyItems = filteredProxies.value.map((proxy) => ({ value: proxy.id, label: proxy.name, proxy }))
  if (searchQuery.value && proxyItems.length === 0) return []
  const defaults: ProxyItem[] = props.inheritDefault
    ? [{ value: NO_PROXY, label: defaultLabel.value, proxy: null }, { value: 0, label: t('ipv6.direct'), proxy: null }]
    : [{ value: NO_PROXY, label: t('admin.accounts.noProxy'), proxy: null }]
  if (props.allowIpv6) defaults.push({ value: -1, label: t('ipv6.automatic'), proxy: null })
  return [...defaults, ...proxyItems]
})

watch(isOpen, (open) => {
  if (!open) searchQuery.value = ''
})

const selectOption = (value: unknown) => {
  emit('update:modelValue', value === NO_PROXY || value == null ? null : Number(value))
  isOpen.value = false
  searchQuery.value = ''
}

const handleTestProxy = async (proxy: Proxy) => {
  if (testingProxyIds.has(proxy.id)) return

  testingProxyIds.add(proxy.id)
  try {
    const tester = props.testProxyFn ?? adminAPI.proxies.testProxy
    const result = await tester(proxy.id)
    testResults[proxy.id] = result
  } catch (error: any) {
    testResults[proxy.id] = {
      success: false,
      message: error.response?.data?.detail || 'Test failed'
    }
  } finally {
    testingProxyIds.delete(proxy.id)
  }
}

const handleBatchTest = async () => {
  if (batchTesting.value || props.proxies.length === 0) return

  batchTesting.value = true

  // Test all proxies in parallel
  const testPromises = props.proxies.map(handleTestProxy)

  await Promise.all(testPromises)
  batchTesting.value = false
}
</script>
