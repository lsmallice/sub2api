<template>
  <section class="min-w-0 space-y-4" aria-label="SmartWS">
    <div class="flex flex-wrap items-center justify-between gap-3">
      <div class="flex flex-wrap items-center gap-2">
        <UBadge :color="stateColor" variant="subtle">{{ stateLabel }}</UBadge>
        <span class="text-xs text-muted">{{ text('当前响应实例', 'Current serving instance') }}</span>
      </div>
      <UTooltip :text="text('刷新', 'Refresh')"><UButton icon="i-lucide-refresh-cw" color="neutral" variant="outline" :loading="loading" :aria-label="text('刷新 SmartWS 状态', 'Refresh SmartWS status')" @click="refresh" /></UTooltip>
    </div>
    <UAlert v-if="error" color="warning" variant="subtle" role="alert" :title="error" />
    <dl class="grid min-w-0 gap-x-6 gap-y-4 text-sm sm:grid-cols-2">
      <div><dt class="text-muted">{{ text('原生 WS 优先', 'Native WS preference') }}</dt><dd class="mt-1 font-medium">{{ flag(status?.configured_enabled) }}</dd></div>
      <div><dt class="text-muted">{{ text('部署允许的分组（兜底）', 'Deployment allowlist (fallback)') }}</dt><dd class="mt-1 break-words font-medium">{{ status?.group_ids?.length ? status.group_ids.map(id => '#' + id).join(', ') : '—' }}</dd></div>
      <div><dt class="text-muted">{{ text('全局 WS 条件', 'Global WS eligibility') }}</dt><dd class="mt-1 font-medium">{{ status?.gateway_ready === undefined ? '—' : status.gateway_ready ? text('已满足', 'Ready') : status.force_http ? text('强制 HTTP', 'HTTP forced') : text('未满足', 'Not ready') }}</dd></div>
      <div><dt class="text-muted">{{ text('连接池', 'Connection pool') }}</dt><dd class="mt-1 font-medium">{{ status?.closed ? text('已关闭', 'Closed') : status?.pool_initialized === undefined ? '—' : status.pool_initialized ? text('已初始化', 'Initialized') : text('尚未初始化', 'Not initialized') }}</dd></div>
    </dl>
    <p class="text-sm text-muted">{{ text('开关现在按分组生效：在分组编辑里打开 SmartWS 传输即可，无需改动部署参数。全局开关与上面的部署兜底分组仍由启动参数管理，变更需随实例发布生效。账号模式、分组开关和强制 HTTP 设置共同决定请求协议。', 'The switch is now per group: enable SmartWS transport in the group editor, no deployment change needed. The global switch and the deployment fallback list above are still managed by startup parameters and take effect with an instance rollout. Account modes, group switches and force-HTTP settings also determine the request protocol.') }}</p>
    <template v-if="detailed">
      <dl class="grid grid-cols-2 gap-x-5 gap-y-5 border-t border-default pt-4 sm:grid-cols-3 lg:grid-cols-4">
        <div v-for="metric in metrics" :key="metric.key" class="min-w-0"><dt class="text-xs text-muted">{{ metric.label }}</dt><dd class="mt-1 break-words text-xl font-semibold tabular-nums">{{ metricValue(metric.key, metric.counter) }}</dd></div>
      </dl>
      <dl class="grid gap-x-6 gap-y-3 border-t border-default pt-4 text-sm sm:grid-cols-2">
        <div v-for="limit in limits" :key="limit.key" class="flex flex-wrap justify-between gap-2"><dt class="text-muted">{{ limit.label }}</dt><dd class="tabular-nums">{{ metricValue(limit.key) }}</dd></div>
      </dl>
      <p class="text-xs text-muted">{{ text('蓝绿实例分别计数，当前数据不代表全站合计。', 'Blue and green instances have separate counters; these are not site-wide totals.') }} <span v-if="updatedAt">{{ text('更新于', 'Updated') }} {{ updatedAt }}</span></p>
    </template>
    <div class="flex flex-wrap gap-2 border-t border-default pt-4">
      <UButton v-if="!detailed" to="/admin/connections?tab=smartws" icon="i-lucide-activity" color="neutral" variant="outline" :label="text('连接诊断', 'Connection diagnostics')" />
      <UButton v-else to="/admin/settings?tab=gateway#settings-native-smartws" icon="i-lucide-settings-2" color="neutral" variant="outline" :label="text('网关设置', 'Gateway settings')" />
      <UButton to="/admin/ops-automation" icon="i-lucide-sliders-horizontal" color="neutral" variant="ghost" :label="text('账号默认模板', 'Account defaults')" />
    </div>
  </section>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { getNativeSmartWsStatus, type NativeSmartWsStatus } from '@/api/admin/nativeSmartWs'
import { extractApiErrorMessage } from '@/utils/apiError'

const props = defineProps<{ detailed?: boolean }>()
const { locale } = useI18n()
const text = (zh: string, en: string) => locale.value.startsWith('zh') ? zh : en
const status = ref<NativeSmartWsStatus | null>(null), loading = ref(false), error = ref(''), updatedAt = ref('')
let alive = true, timer: ReturnType<typeof setInterval> | undefined
const flag = (value: boolean | undefined) => value === undefined ? '—' : value ? text('已启用', 'Enabled') : text('已关闭', 'Disabled')
const stateLabel = computed(() => {
  if (!status.value?.available) return text('状态未知', 'Status unknown')
  const labels = {
    disabled: text('未启用', 'Disabled'), invalid_groups: text('分组配置无效', 'Invalid group configuration'),
    blocked_by_gateway: text('受全局 WS 设置限制', 'Blocked by global WS settings'), initialization_failed: text('连接池初始化失败', 'Pool initialization failed'),
    waiting_for_request: text('已配置，等待适用请求', 'Configured, awaiting eligible requests'), running: text('运行中', 'Running'), closed: text('已关闭', 'Closed'),
  }
  return status.value.state ? labels[status.value.state] ?? text('状态未知', 'Status unknown') : text('状态未知', 'Status unknown')
})
const stateColor = computed(() => status.value?.state === 'running' ? 'success' : ['invalid_groups', 'initialization_failed', 'blocked_by_gateway'].includes(status.value?.state ?? '') ? 'warning' : 'neutral')
const metrics = computed(() => [
  { key: 'connections', label: text('已建立连接', 'Connections') }, { key: 'active', label: text('执行中', 'Active') },
  { key: 'idle', label: text('空闲连接', 'Idle') }, { key: 'connecting', label: text('建连中', 'Connecting') },
  { key: 'waiting', label: text('等待中', 'Waiting') }, { key: 'dispatched', label: text('已发送请求', 'Dispatched'), counter: true },
  { key: 'reused', label: text('连接复用次数', 'Reuses'), counter: true }, { key: 'dispatch_uncertain', label: text('执行结果不确定', 'Uncertain dispatches'), counter: true },
] satisfies Array<{ key: keyof NativeSmartWsStatus; label: string; counter?: boolean }>)
const limits = computed(() => [
  { key: 'capacity_limit', label: text('进程连接上限', 'Process connection limit') }, { key: 'account_capacity', label: text('每账号连接上限', 'Per-account connection limit') },
  { key: 'identity_capacity', label: text('每身份连接上限', 'Per-identity connection limit') }, { key: 'wait_limit_ms', label: text('热池等待上限（毫秒）', 'Warm wait limit (ms)') },
  { key: 'cold_wait_limit_ms', label: text('冷池等待上限（毫秒）', 'Cold wait limit (ms)') }, { key: 'wait_timeout', label: text('等待超时次数', 'Wait timeouts') },
] satisfies Array<{ key: keyof NativeSmartWsStatus; label: string }>)
function metricValue(key: keyof NativeSmartWsStatus, counter = false) {
  if (!status.value?.pool_initialized) return '—'
  const value = status.value[key]
  return typeof value === 'number' ? value.toLocaleString(locale.value) : counter || key === 'wait_timeout' ? '0' : '—'
}
async function refresh() {
  if (loading.value) return
  loading.value = true
  try { const value = await getNativeSmartWsStatus(); if (alive) { status.value = value; error.value = ''; updatedAt.value = new Date().toLocaleTimeString(locale.value) } }
  catch (cause) { if (alive) { status.value = null; updatedAt.value = ''; error.value = extractApiErrorMessage(cause, text('无法读取 SmartWS 状态', 'Unable to load SmartWS status')) } }
  finally { if (alive) loading.value = false }
}
onMounted(() => { void refresh(); if (props.detailed) timer = setInterval(() => { if (document.visibilityState !== 'hidden') void refresh() }, 5000) })
onBeforeUnmount(() => { alive = false; if (timer) clearInterval(timer) })
</script>
