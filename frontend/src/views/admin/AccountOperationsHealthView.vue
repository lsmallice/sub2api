<template>
  <AppLayout>
    <div class="mx-auto min-w-0 max-w-6xl space-y-5">
      <AdminPageHeader :title="text('账号健康与请求兜底', 'Account health & request fallback')">
        <template #actions><UButton icon="i-lucide-refresh-cw" color="neutral" variant="outline" :disabled="busy || !allowed" :label="text('刷新', 'Refresh')" @click="load" /></template>
      </AdminPageHeader>
      <nav class="flex flex-wrap gap-2 border-b border-default pb-3" :aria-label="text('账号自动化', 'Account automation')">
        <UButton to="/admin/ops-automation" color="neutral" variant="ghost" :label="text('默认模板与自动化', 'Defaults & automation')" />
        <UButton to="/admin/ops-automation/health" color="neutral" variant="soft" aria-current="page" :label="text('健康与请求兜底', 'Health & request fallback')" />
      </nav>
      <UAlert v-if="!allowed" role="alert" color="warning" :title="text('需要主管理员权限', 'Primary administrator access required')" />
      <template v-else>
        <div class="flex flex-wrap items-center justify-between gap-3 border-b border-default pb-3 text-sm">
          <span class="font-medium">{{ text('原生 SmartWS 传输', 'Native SmartWS transport') }}</span>
          <UBadge color="neutral" variant="subtle">{{ transport ? transport.closed ? text('连接池已关闭', 'Pool closed') : transport.enabled ? text('进程已启用', 'Enabled in this process') : text('未启用 / 尚未初始化', 'Disabled / not initialized') : text('状态未读取', 'Status unavailable') }}</UBadge>
        </div>
        <UAlert v-if="error" role="alert" color="error" variant="subtle" :title="error" />
        <UAlert v-if="notice" role="status" color="success" variant="subtle" :title="notice" />
        <form v-if="draft" class="min-w-0 space-y-6" @submit.prevent="save">
          <section class="space-y-3 border-b border-default pb-4">
            <USwitch v-model="draft.observation_enabled" :disabled="busy" :label="text('健康状态观察', 'Observe account health')" />
            <p class="text-sm text-muted">{{ text('记录请求结果，为健康快照和采购预测提供证据。自动暂停与请求兜底分别启用。', 'Records request outcomes for health snapshots and procurement forecasts. Automatic pauses and request fallback have separate switches.') }}</p>
          </section>
          <section class="space-y-4" :aria-label="text('健康规则', 'Health rules')">
            <div class="flex flex-wrap items-center justify-between gap-3">
              <h3 class="text-base font-semibold">{{ text('健康规则', 'Health rules') }}</h3>
              <USwitch v-model="draft.health_enabled" :disabled="busy" :label="text('启用健康策略', 'Enable health policies')" />
            </div>
            <p class="text-sm text-muted">{{ text('仅处理已拥有账号。通知或补号关闭后，健康策略仍独立运行。', 'Applies to owned accounts. Health policies run independently of notifications and procurement.') }}</p>
            <UFormField :label="text('健康证据有效期（秒）', 'Health evidence freshness (seconds)')"><UInput v-model.number="draft.freshness_seconds" type="number" min="30" max="86400" required class="w-full sm:w-48" /></UFormField>
            <div class="divide-y divide-default border-y border-default">
              <fieldset v-for="(rule, index) in draft.rules" :key="rule.id" class="min-w-0 space-y-3 py-4" :disabled="busy">
                <div class="flex items-center justify-between gap-2">
                  <legend class="text-sm font-medium">{{ text('规则', 'Rule') }} {{ index + 1 }}</legend>
                  <UTooltip :text="text('删除规则', 'Remove rule')"><UButton icon="i-lucide-trash-2" color="neutral" variant="ghost" :aria-label="text('删除规则', 'Remove rule')" @click="draft.rules.splice(index, 1)" /></UTooltip>
                </div>
                <div class="grid min-w-0 gap-4 sm:grid-cols-2 lg:grid-cols-4">
                  <UFormField :label="text('计数方式', 'Count mode')"><USelect v-model="rule.mode" :items="modes" class="w-full" /></UFormField>
                  <UFormField :label="text('达到次数', 'Trigger at count')"><UInput v-model.number="rule.threshold" type="number" min="1" max="1000" required class="w-full" /></UFormField>
                  <UFormField :label="text('时间窗（秒）', 'Window (seconds)')"><UInput v-model.number="rule.window_seconds" :disabled="rule.mode !== 'window'" type="number" min="1" max="86400" class="w-full" /></UFormField>
                  <UFormField :label="text('冷却期（秒）', 'Cooldown (seconds)')"><UInput v-model.number="rule.cooldown_seconds" type="number" min="1" max="604800" required class="w-full" /></UFormField>
                  <UFormField :label="text('适用分组（必选）', 'Groups (required)')" class="sm:col-span-2" required><GroupSelector v-model="rule.group_ids" :groups="groups" :searchable="true" /></UFormField>
                  <UFormField :label="text('计入的错误类型', 'Counted error classes')" :error="matcherErrors[rule.id]?.required" class="sm:col-span-2"><USelect v-model="rule.error_classes" multiple :items="errorClasses" class="w-full" /></UFormField>
                  <UFormField :label="text('自定义错误码（逗号分隔）', 'Custom error codes (comma separated)')" :description="text('最多 32 项，每项 1–80 个字母、数字、下划线、短横线或点；忽略大小写精确匹配。', 'Up to 32 identifiers, each 1–80 ASCII letters, digits, underscores, hyphens or dots. Exact match, case insensitive.')" :error="matcherErrors[rule.id]?.codes" class="min-w-0 sm:col-span-2"><UInput v-model="matcherDrafts[rule.id].codes" :aria-label="text('自定义错误码（逗号分隔）', 'Custom error codes (comma separated)')" autocomplete="off" :spellcheck="false" class="w-full" /></UFormField>
                  <UFormField :label="text('HTTP 状态码（逗号分隔）', 'HTTP statuses (comma separated)')" :description="text('最多 32 项，范围 400–599，不含取消状态 499。', 'Up to 32 statuses, from 400 to 599, excluding cancellation status 499.')" :error="matcherErrors[rule.id]?.statuses" class="min-w-0 sm:col-span-2"><UInput v-model="matcherDrafts[rule.id].statuses" :aria-label="text('HTTP 状态码（逗号分隔）', 'HTTP statuses (comma separated)')" autocomplete="off" :spellcheck="false" class="w-full" /></UFormField>
                </div>
                <p class="text-sm text-muted">{{ text('错误类型、错误码、状态码至少选择一项；任一条件命中即计数，同请求只计一次。取消、本站容量和明确的内容或上下文错误始终排除。', 'Select at least one class, code or status. Any condition can match; each request counts once. Cancellation, local capacity and explicit content or context errors are always excluded.') }}</p>
              </fieldset>
              <p v-if="!draft.rules.length" class="py-4 text-sm text-muted">{{ text('尚未配置健康规则', 'No health rules configured') }}</p>
            </div>
            <UButton icon="i-lucide-plus" color="neutral" variant="outline" :disabled="busy" :label="text('添加规则', 'Add rule')" @click="addRule" />
          </section>
          <section class="space-y-4 border-t border-default pt-5" :aria-label="text('请求兜底', 'Request fallback')">
            <div class="flex flex-wrap items-center justify-between gap-3">
              <h3 class="text-base font-semibold">{{ text('请求兜底：OAuth → 指定 API Key 账号', 'Request fallback: OAuth to a specified API-key account') }}</h3>
              <USwitch v-model="draft.request_fallback.enabled" :disabled="busy" :label="text('启用请求兜底', 'Enable request fallback')" />
            </div>
            <p class="text-sm text-muted">{{ text('按分组启停，只在该组缺少健康 OAuth 时生效。API 兜底容量不计入补号储备。', 'Activated per group when healthy OAuth is unavailable. API fallback capacity never counts toward procurement reserve.') }}</p>
            <div class="divide-y divide-default border-y border-default">
              <fieldset v-for="(target, index) in draft.request_fallback.targets" :key="index" class="min-w-0 space-y-3 py-4" :disabled="busy">
                <div class="flex items-center justify-between gap-2">
                  <legend class="text-sm font-medium">{{ text('分组兜底', 'Group fallback') }} {{ index + 1 }}</legend>
                  <UTooltip :text="text('删除兜底目标', 'Remove fallback target')"><UButton icon="i-lucide-trash-2" color="neutral" variant="ghost" :aria-label="text('删除兜底目标', 'Remove fallback target')" @click="draft.request_fallback.targets.splice(index, 1)" /></UTooltip>
                </div>
                <div class="grid min-w-0 gap-4 sm:grid-cols-2">
                  <UFormField :label="text('分组', 'Group')"><Select v-model="target.group_id" :options="groupOptions" :searchable="true" /></UFormField>
                  <UFormField :label="text('指定 API Key 账号', 'API-key account')"><Select :model-value="target.account_id" :options="accountOptions(target.account_id)" :searchable="true" :remote="true" :loading="accountsLoading" @search="searchAccounts" @update:model-value="target.account_id = Number($event) || 0" /></UFormField>
                  <UFormField :label="text('明确模型（逗号分隔，不支持通配）', 'Explicit models (comma separated, no wildcards)')"><UInput :model-value="target.models.join(', ')" required class="w-full" @update:model-value="target.models = split($event)" /></UFormField>
                  <UFormField :label="text('请求协议', 'Request protocols')"><USelect v-model="target.protocols" multiple :items="protocols" class="w-full" /></UFormField>
                </div>
              </fieldset>
            </div>
            <UButton icon="i-lucide-plus" color="neutral" variant="outline" :disabled="busy" :label="text('添加分组兜底', 'Add group fallback')" @click="draft.request_fallback.targets.push({ group_id: 0, account_id: 0, models: [], protocols: ['responses'] })" />
          </section>
          <div class="flex flex-wrap items-center justify-between gap-3 border-t border-default pt-4">
            <span class="text-xs text-muted">{{ text('配置版本', 'Configuration revision') }} {{ draft.revision }}</span>
            <UButton type="submit" icon="i-lucide-save" :loading="busy" :disabled="busy || !configLoaded" :label="text('保存健康与兜底配置', 'Save health & fallback')" />
          </div>
        </form>
        <USkeleton v-else-if="loading" class="h-40 w-full" />

        <section class="space-y-3 border-t border-default pt-5" :aria-label="text('运营快照', 'Operations snapshot')">
          <h3 class="text-base font-semibold">{{ text('OAuth 健康快照', 'OAuth health snapshot') }}</h3>
          <UAlert v-if="!snapshotComplete" role="status" color="warning" variant="subtle" :title="text('健康状态未知或快照已过期', 'Health unknown or snapshot expired')" :description="text('未知账号不会按零健康储备处理。恢复以该账号的最新成功证据和后端核验为准。', 'Unknown accounts are not treated as zero reserve. Recovery uses each account\'s fresh success evidence and server verification.')" />
          <UAlert v-if="snapshotError" role="alert" color="warning" variant="subtle" :title="snapshotError" />
          <div class="flex flex-wrap gap-x-6 gap-y-2 text-sm">
            <span>{{ text('健康 OAuth', 'Healthy OAuth') }}: <strong>{{ snapshotComplete ? healthyCount : text('未知', 'Unknown') }}</strong></span>
            <span class="text-muted">{{ text('采集时间', 'Observed') }}: {{ time(snapshot?.observed_at) }}</span>
          </div>
          <div class="divide-y divide-default border-y border-default">
            <article v-for="account in visibleAccounts" :key="account.account_id" class="grid min-w-0 gap-3 py-4 sm:grid-cols-[1fr_auto]">
              <div class="min-w-0 space-y-2">
                <div class="flex flex-wrap items-center gap-2"><span class="font-medium">#{{ account.account_id }}</span><UBadge :color="snapshotFresh && account.health === 'healthy' ? 'success' : 'neutral'" variant="subtle">{{ snapshotFresh ? status(account.health) : status('unknown') }}</UBadge><span class="text-xs text-muted">{{ account.platform }}</span></div>
                <dl class="grid gap-x-5 gap-y-2 text-sm sm:grid-cols-2">
                  <div><dt class="text-muted">{{ text('真实租期截止', 'Real lease expiry') }}</dt><dd>{{ account.lease_known ? time(account.lease_until) : text('未知，需核对', 'Unknown, review required') }}</dd></div>
                  <div><dt class="text-muted">{{ text('最近完整成功', 'Last completed success') }}</dt><dd>{{ time(account.last_success_at) }}</dd></div>
                  <div v-if="account.pause_owner"><dt class="text-muted">{{ text('暂停归属', 'Pause owner') }}</dt><dd class="break-all">{{ account.pause_owner }}</dd></div>
                  <div v-if="account.pause_until"><dt class="text-muted">{{ text('冷却至', 'Cooldown until') }}</dt><dd>{{ time(account.pause_until) }}</dd></div>
                </dl>
              </div>
              <div v-if="account.pause_token" class="flex flex-wrap items-start gap-2">
                <UButton class="h-fit w-fit" icon="i-lucide-flask-conical" color="neutral" variant="outline" :disabled="busy" :label="text('验证账号', 'Test account')" @click="openAccountTest(account.account_id)" />
                <UButton class="h-fit w-fit" icon="i-lucide-play" color="neutral" variant="outline" :disabled="busy || !canRecover(account)" :label="text('核验并恢复', 'Verify & recover')" @click="recovery = account; recoveryConfirmed = false" />
              </div>
            </article>
            <p v-if="snapshotFresh && !snapshot?.accounts.length" class="py-4 text-sm text-muted">{{ text('没有 OAuth 账号', 'No OAuth accounts') }}</p>
          </div>
          <UPagination v-if="(snapshot?.accounts.length ?? 0) > pageSize" v-model:page="accountPage" :total="snapshot?.accounts.length ?? 0" :items-per-page="pageSize" :sibling-count="0" />
          <div v-if="snapshot?.fallback.length" class="divide-y divide-default">
            <div v-for="demand in snapshot.fallback" :key="demand.group_id" class="flex flex-wrap items-center gap-x-4 gap-y-2 py-3 text-sm">
              <span>{{ text('分组', 'Group') }} #{{ demand.group_id }} → API #{{ demand.account_id }}</span>
              <UBadge :color="demand.state === 'unavailable' ? 'error' : 'neutral'" variant="subtle">{{ snapshotFresh ? status(demand.state) : status('unknown') }}</UBadge>
              <span class="break-all text-muted">{{ status(demand.reason) }}</span>
            </div>
          </div>
        </section>
        <section class="space-y-3 border-t border-default pt-5" :aria-label="text('运营事件', 'Operations events')">
          <h3 class="text-base font-semibold">{{ text('运营事件', 'Operations events') }}</h3>
          <ol class="divide-y divide-default">
            <li v-for="event in events" :key="event.id" class="space-y-1 py-3 text-sm"><div class="flex flex-wrap gap-x-3 gap-y-1"><span>{{ status(event.kind) }}</span><span v-if="event.account_id">#{{ event.account_id }}</span><time class="text-muted">{{ time(event.created_at) }}</time></div><p class="break-all text-muted">{{ status(event.reason) }}</p></li>
          </ol>
          <p v-if="!events.length && !loading" class="text-sm text-muted">{{ text('暂无运营事件', 'No operations events') }}</p>
          <div class="flex flex-wrap gap-2"><UButton v-if="eventCursors.length > 1" color="neutral" variant="outline" :disabled="busy" :label="text('上一页', 'Previous')" @click="previousEvents" /><UButton v-if="eventsMore" color="neutral" variant="outline" :disabled="busy" :label="text('下一页', 'Next')" @click="nextEvents" /></div>
        </section>
      </template>
      <BaseDialog :show="!!recovery" :title="text('核验并恢复账号', 'Verify and recover account')" :close-button-disabled="busy" @close="!busy && (recovery = null)">
        <div v-if="recovery" class="space-y-4">
          <p class="text-sm">#{{ recovery.account_id }} · {{ text('先通过账号验证取得完整成功证据。仅解除账号运营或交付准入拥有的暂停；后端重新核验冷却期，人工暂停和其他控制器的暂停不会被清除。', 'Complete an account test first. Only an operations or delivery admission pause can be released. Cooldown is rechecked; manual and other controllers\' pauses stay in place.') }}</p>
          <UAlert v-if="error" role="alert" color="error" variant="subtle" :title="error" />
          <UCheckbox v-model="recoveryConfirmed" :disabled="busy" :label="text('确认核验此账号并尝试恢复', 'Verify this account and attempt recovery')" />
          <UButton icon="i-lucide-play" :loading="busy" :disabled="busy || !recoveryConfirmed || !canRecover(recovery)" :label="text('确认恢复', 'Confirm recovery')" @click="recover" />
        </div>
      </BaseDialog>
      <AccountTestModal v-if="testingAccount" :show="true" :account="testingAccount" @close="closeAccountTest" />
    </div>
  </AppLayout>
</template>

<script setup lang="ts">
import { computed, defineAsyncComponent, onBeforeUnmount, onMounted, ref } from 'vue'
import AppLayout from '@/components/layout/AppLayout.vue'
import AdminPageHeader from '@/components/admin/page/AdminPageHeader.vue'
import BaseDialog from '@/components/common/BaseDialog.vue'
import GroupSelector from '@/components/common/GroupSelector.vue'
import Select from '@/components/common/Select.vue'
import { useAuthStore } from '@/stores/auth'
import * as api from '@/api/admin/accountOperations'
import * as groupsApi from '@/api/admin/groups'
import * as accountsApi from '@/api/admin/accounts'
import type { Account, AdminGroup } from '@/types'
import { extractApiErrorMessage } from '@/utils/apiError'
import { useAccountOperationsUi } from './account-operations/useAccountOperationsUi'

const { text, status, time } = useAccountOperationsUi()
const auth = useAuthStore()
const allowed = computed(() => auth.isAdmin && !auth.isAdminObserver)
const draft = ref<api.AccountOperationsConfig | null>(null), configLoaded = ref(false)
const matcherDrafts = ref<Record<string, { codes: string; statuses: string }>>({})
const matcherErrors = ref<Record<string, { codes?: string; statuses?: string; required?: string }>>({})
const snapshot = ref<api.AccountOperationsSnapshot | null>(null), clock = ref(Date.now())
const snapshotError = ref(''), savedFreshness = ref(300)
const transport = ref<{ enabled: boolean; closed?: boolean } | null>(null)
const groups = ref<AdminGroup[]>([]), accountRows = ref<Array<{ id: number; name: string }>>([])
const busy = ref(false), loading = ref(false), accountsLoading = ref(false), error = ref(''), notice = ref('')
const recovery = ref<api.AccountHealthSnapshot | null>(null), recoveryConfirmed = ref(false)
const AccountTestModal = defineAsyncComponent(() => import('@/components/admin/account/AccountTestModal.vue'))
const testingAccount = ref<Account | null>(null)
const events = ref<api.AccountOperationsEvent[]>([]), eventsMore = ref(false), eventCursors = ref<Array<number | undefined>>([undefined])
const accountPage = ref(1), pageSize = 20
let alive = true, sequence = 0, accountSequence = 0, timer: ReturnType<typeof setInterval> | undefined, snapshotRequest: Promise<void> | null = null
const snapshotFresh = computed(() => !!snapshot.value && !snapshot.value.degraded && Date.parse(snapshot.value.fresh_until) > clock.value)
const snapshotComplete = computed(() => snapshotFresh.value && snapshot.value?.known === true)
const healthyCount = computed(() => snapshot.value?.accounts.filter(a => a.health === 'healthy').length ?? 0)
const visibleAccounts = computed(() => snapshot.value?.accounts.slice((accountPage.value - 1) * pageSize, accountPage.value * pageSize) ?? [])
const groupOptions = computed(() => groups.value.filter(g => g.platform === 'openai' && g.status === 'active').map(g => ({ value: g.id, label: `${g.name} (#${g.id})` })))
const modes = computed(() => [{ value: 'consecutive', label: text('连续达到 N 次', 'N consecutive errors') }, { value: 'window', label: text('窗口内达到 N 次', 'N errors in a window') }])
const errorClasses = computed(() => [
  { value: 'account_auth', label: text('上游认证失败', 'Upstream authentication') }, { value: 'account_rate_limit', label: text('上游限流', 'Upstream rate limit') },
  { value: 'account_upstream', label: text('上游服务错误', 'Upstream server error') }, { value: 'account_transport', label: text('上游连接错误', 'Upstream connection error') },
])
const protocols = [{ value: 'responses', label: 'Responses' }, { value: 'chat_completions', label: 'Chat completions' }]
const split = (value: string | number) => String(value).split(',').map(v => v.trim()).filter(Boolean)
const message = (e: unknown) => extractApiErrorMessage(e, text('读取或保存失败，请重试', 'Unable to load or save. Please retry.'))
function accountOptions(selected: number) {
  const options = accountRows.value.map(a => ({ value: a.id, label: `${a.name} (#${a.id})` }))
  if (selected && !options.some(a => a.value === selected)) options.unshift({ value: selected, label: `#${selected}` })
  return options
}
async function searchAccounts(search = '') {
  if (!allowed.value) return
  const current = ++accountSequence; accountsLoading.value = true
  try { const data = await accountsApi.list(1, 30, { platform: 'openai', type: 'apikey', status: 'active', search, lite: 'true' }); if (alive && current === accountSequence) accountRows.value = data.items }
  catch (e) { if (alive && current === accountSequence) error.value = message(e) }
  finally { if (alive && current === accountSequence) accountsLoading.value = false }
}
async function loadEvents() {
  const result = await api.getEvents(eventCursors.value.at(-1), 20)
  if (alive) { events.value = result.items ?? []; eventsMore.value = result.has_more }
}
function canRecover(account: api.AccountHealthSnapshot) {
  const current = snapshot.value?.accounts.find(a => a.account_id === account.account_id)
  if (!current || !snapshotFresh.value || !current.pause_token || current.pause_token !== account.pause_token || !['account_operations', 'delivery_admission'].includes(current.pause_owner)) return false
  const success = Date.parse(current.last_success_at ?? '')
  return Number.isFinite(success) && clock.value - success <= savedFreshness.value * 1000 && (!current.last_failure_at || success > Date.parse(current.last_failure_at)) && (!current.pause_until || clock.value >= Date.parse(current.pause_until))
}
function refreshSnapshot(): Promise<void> {
  if (snapshotRequest) return snapshotRequest
  snapshotRequest = api.getSnapshot().then(value => {
    if (alive) { snapshot.value = { ...value, accounts: value.accounts ?? [], fallback: value.fallback ?? [] }; clock.value = Date.now(); snapshotError.value = '' }
  }).catch(e => { if (alive) { snapshot.value = null; snapshotError.value = message(e) } }).finally(() => { snapshotRequest = null })
  return snapshotRequest
}
async function load() {
  if (!allowed.value) return
  const current = ++sequence; loading.value = true; error.value = ''; configLoaded.value = false
  const results = await Promise.allSettled([api.getConfig(), refreshSnapshot(), groupsApi.getAll(), loadEvents(), api.getTransport()])
  if (!alive || current !== sequence) return
  const [config, , groupResult] = results
  if (config.status === 'fulfilled') {
    const value = structuredClone(config.value)
    const rules = (value.rules ?? []).map(rule => ({ ...rule, group_ids: rule.group_ids ?? [], error_classes: rule.error_classes ?? [] }))
    matcherDrafts.value = Object.fromEntries(rules.map(rule => [rule.id, { codes: (rule.error_codes ?? []).join(', '), statuses: (rule.http_statuses ?? []).join(', ') }]))
    matcherErrors.value = {}
    draft.value = { ...value, observation_enabled: value.observation_enabled ?? false, rules, request_fallback: { enabled: value.request_fallback?.enabled ?? false, targets: value.request_fallback?.targets ?? [] } }
    savedFreshness.value = value.freshness_seconds; configLoaded.value = true
  }
  if (groupResult.status === 'fulfilled') groups.value = groupResult.value
  const transportResult = results[4]
  transport.value = transportResult.status === 'fulfilled' ? transportResult.value : null
  error.value = results.slice(0, 4).filter(r => r.status === 'rejected').map(r => message(r.reason)).join(' · ')
  loading.value = false
}
function addRule() {
  const id = crypto.randomUUID()
  matcherDrafts.value[id] = { codes: '', statuses: '' }
  draft.value?.rules.push({ id, mode: 'consecutive', threshold: 3, window_seconds: 300, cooldown_seconds: 300, group_ids: [], error_classes: ['account_auth', 'account_upstream'] })
}
function validatedRules(): api.AccountHealthRule[] | null {
  matcherErrors.value = {}
  const rules = (draft.value?.rules ?? []).map(rule => {
    const codes = split(matcherDrafts.value[rule.id].codes)
    const statuses = split(matcherDrafts.value[rule.id].statuses)
    const errors: { codes?: string; statuses?: string; required?: string } = {}
    if (codes.length > 32 || codes.some(code => !/^[a-zA-Z0-9_.-]{1,80}$/.test(code))) errors.codes = text('错误码最多 32 项，每项仅支持 1–80 个 ASCII 字母、数字、下划线、短横线或点', 'Enter up to 32 error codes, each 1–80 ASCII letters, digits, underscores, hyphens or dots')
    if (statuses.length > 32 || statuses.some(status => !/^[45]\d{2}$/.test(status) || status === '499')) errors.statuses = text('状态码最多 32 项，须为 400–599 的整数且不能为 499', 'Enter up to 32 integer statuses from 400 to 599, excluding 499')
    if (!rule.error_classes.length && !codes.length && !statuses.length) errors.required = text('至少选择一种错误类型、错误码或状态码', 'Select at least one error class, code or status')
    if (Object.keys(errors).length) matcherErrors.value[rule.id] = errors
    return { ...rule, error_codes: codes.length ? codes : undefined, http_statuses: statuses.length ? statuses.map(Number) : undefined }
  })
  return Object.keys(matcherErrors.value).length ? null : rules
}
async function save() {
  if (!allowed.value || !draft.value || busy.value || !configLoaded.value) return
  if (draft.value.rules.some(r => !r.group_ids.length)) { error.value = text('每条健康规则至少选择一个分组', 'Select at least one group for each health rule'); return }
  const rules = validatedRules()
  if (!rules) { error.value = text('请检查健康规则的错误匹配条件', 'Check the error conditions in your health rules'); return }
  busy.value = true; error.value = notice.value = ''
  try { const saved = await api.saveConfig({ ...draft.value, rules }); if (alive) { draft.value = saved; notice.value = text('配置已保存', 'Configuration saved'); await load() } }
  catch (e) { if (alive) error.value = message(e) }
  finally { if (alive) busy.value = false }
}
async function recover() {
  if (!allowed.value || busy.value || !recoveryConfirmed.value || !recovery.value?.pause_token) return
  busy.value = true; error.value = ''
  try {
    await refreshSnapshot()
    if (!alive || !recovery.value) return
    if (!canRecover(recovery.value)) { error.value = text('该账号缺少新的成功验证或冷却尚未结束，请先验证账号', 'Fresh success evidence or completed cooldown is missing. Test the account first.'); return }
    await api.recoverAccount(recovery.value.account_id, recovery.value.pause_token!)
    if (alive) { recovery.value = null; notice.value = text('账号恢复核验已完成', 'Recovery verification completed'); await load() }
  }
  catch (e) { if (alive) error.value = message(e) }
  finally { if (alive) busy.value = false }
}
async function openAccountTest(id: number) {
  if (!allowed.value || busy.value) return
  busy.value = true; error.value = ''
  try { const account = await accountsApi.getById(id); if (alive) testingAccount.value = account }
  catch (e) { if (alive) error.value = message(e) }
  finally { if (alive) busy.value = false }
}
async function closeAccountTest() { testingAccount.value = null; await load() }
async function nextEvents() { if (!events.value.length) return; eventCursors.value.push(events.value.at(-1)!.id); try { await loadEvents() } catch (e) { eventCursors.value.pop(); error.value = message(e) } }
async function previousEvents() { const cursor = eventCursors.value.pop(); try { await loadEvents() } catch (e) { eventCursors.value.push(cursor); error.value = message(e) } }
onMounted(() => { void load(); void searchAccounts(); timer = setInterval(() => { clock.value = Date.now(); if (allowed.value && !loading.value && document.visibilityState !== 'hidden') void refreshSnapshot() }, 4000) })
onBeforeUnmount(() => { alive = false; sequence++; accountSequence++; if (timer) clearInterval(timer) })
</script>
