<template>
  <fieldset class="min-w-0 space-y-4" :disabled="disabled">
    <legend class="mb-3 text-sm font-medium">{{ text('交付入库设置', 'Delivery admission settings') }}</legend>
    <p class="text-sm text-muted">{{ text('未覆盖的项目沿用下单时的 OAuth 默认模板。下单只固定入库设置，需要的新 IPv6 地址在实际交付时分配。', 'Unset fields use the OAuth defaults at purchase time. Purchase fixes the admission settings; any new IPv6 address is allocated at delivery.') }}</p>
    <UButton to="/admin/ops-automation" icon="i-lucide-external-link" color="neutral" variant="link" :label="text('查看账号默认模板', 'Account defaults')" />
    <UCheckbox :model-value="model.group_ids !== undefined" :label="text('覆盖分组', 'Override groups')" @update:model-value="model.group_ids = $event ? [] : undefined" />
    <GroupSelector v-if="model.group_ids !== undefined" v-model="model.group_ids" :groups="groups.filter(g => g.platform === 'openai')" :searchable="true" />
    <div class="grid min-w-0 gap-4 sm:grid-cols-3">
      <UFormField v-for="field in numericFields" :key="field.key" :label="field.label">
        <UInput :model-value="model[field.key]" type="number" :min="field.key === 'priority' ? 0 : 1" max="10000" class="w-full" :placeholder="text('沿用模板', 'Use defaults')" @update:model-value="setNumber(field.key, $event)" />
      </UFormField>
    </div>
    <UCheckbox :model-value="model.proxy_id !== undefined" :label="text('覆盖代理出口', 'Override proxy')" @update:model-value="model.proxy_id = $event ? 0 : undefined" />
    <ProxySelector v-if="model.proxy_id !== undefined" :model-value="model.proxy_id" :proxies="proxies" @update:model-value="model.proxy_id = $event ?? 0" />
    <UFormField :label="text('WS 模式', 'WS mode')">
      <USelect :model-value="model.ws_mode === undefined ? 'defaults' : model.ws_mode || 'inherit'" :items="wsModes" class="w-full" @update:model-value="model.ws_mode = $event === 'defaults' ? undefined : $event === 'inherit' ? '' : String($event)" />
    </UFormField>
  </fieldset>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import type { AdmissionOverrides } from '@/api/admin/accountOperations'
import type { AdminGroup, Proxy } from '@/types'
import GroupSelector from '@/components/common/GroupSelector.vue'
import ProxySelector from '@/components/common/ProxySelector.vue'
import { useAccountOperationsUi } from './useAccountOperationsUi'

defineProps<{ groups: AdminGroup[]; proxies: Proxy[]; disabled?: boolean }>()
const model = defineModel<AdmissionOverrides>({ required: true })
const { text } = useAccountOperationsUi()
type NumericKey = 'concurrency' | 'priority' | 'load_factor'
const numericFields = computed<Array<{ key: NumericKey; label: string }>>(() => [
  { key: 'concurrency', label: text('并发', 'Concurrency') }, { key: 'priority', label: text('优先级', 'Priority') }, { key: 'load_factor', label: text('负载权重', 'Load factor') },
])
const wsModes = computed(() => [
  { value: 'defaults', label: text('沿用 OAuth 默认模板', 'Use OAuth defaults') }, { value: 'inherit', label: text('继承全局 WS 策略', 'Global WS policy') },
  { value: 'off', label: text('强制 HTTP', 'Force HTTP') }, { value: 'ctx_pool', label: 'WS pool' }, { value: 'passthrough', label: 'WS passthrough' }, { value: 'http_bridge', label: 'HTTP bridge' },
])
function setNumber(key: NumericKey, value: string | number) { model.value[key] = value === '' ? undefined : Number(value) }
</script>
