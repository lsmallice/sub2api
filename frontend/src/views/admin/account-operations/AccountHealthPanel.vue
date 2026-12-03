<template>
    <div class="min-w-0 space-y-4">
      <div class="automation-section-heading">
        <h3 class="text-base font-semibold">{{ section === 'fallback' ? text('API 应急接管', 'API emergency takeover') : section === 'events' ? text('运营事件', 'Operations events') : text('请求健康规则', 'Request health rules') }}</h3>
        <UTooltip :text="text('刷新', 'Refresh')">
          <UButton icon="i-lucide-refresh-cw" class="shrink-0" color="neutral" variant="outline" :disabled="busy || !allowed" :aria-label="text('刷新', 'Refresh')" @click="load" />
        </UTooltip>
      </div>
      <UAlert v-if="!allowed" role="alert" color="warning" :title="text('需要主管理员权限', 'Primary administrator access required')" />
      <template v-else>
        <UAlert v-if="error" role="alert" color="error" variant="subtle" :title="error" />
        <UAlert v-if="notice" role="status" color="success" variant="subtle" :title="notice" />
        <form v-if="draft && (section === 'rules' || section === 'fallback')" class="min-w-0 space-y-6" @submit.prevent="save">
          <section v-if="section === 'rules'" class="space-y-3 border-b border-default pb-5">
            <div class="automation-feature-heading">
              <h4>{{ text('健康状态观察', 'Observe account health') }}</h4>
              <USwitch v-model="draft.observation_enabled" :disabled="busy" :label="text('启用', 'Enabled')" :aria-label="text('健康状态观察', 'Observe account health')" />
            </div>
            <p class="automation-help">{{ text('根据完整请求结果更新健康状态。自动暂停与 API 应急接管分别启用。', 'Updates health from complete request outcomes. Automatic pauses and API emergency takeover are enabled separately.') }}</p>
          </section>
          <section v-if="section === 'rules'" class="space-y-4" :aria-label="text('健康规则', 'Health rules')">
            <div class="automation-feature-heading">
              <h4>{{ text('自动暂停规则', 'Automatic pause rules') }}</h4>
              <USwitch v-model="draft.health_enabled" :disabled="busy" :label="text('启用', 'Enabled')" :aria-label="text('启用健康策略', 'Enable health policies')" />
            </div>
            <dl class="grid gap-3 border-y border-default py-3 text-sm sm:grid-cols-2">
              <div><dt class="font-medium">{{ text('触发动作：暂停整个 OAuth 账号', 'On trigger: pause the entire OAuth account') }}</dt><dd class="mt-1 text-muted">{{ text('所有分组停止向该账号分配新请求，运行中的请求继续。已启用的 API 应急接管会在停调前检查。', 'All groups stop assigning new requests to this account; existing requests continue. Enabled API takeover is checked before the pause.') }}</dd></div>
              <div><dt class="font-medium">{{ text('恢复方式：等待后核验恢复', 'Recovery: wait, verify, then recover') }}</dt><dd class="mt-1 text-muted">{{ text('最短暂停时间结束后，验证账号并执行核验恢复；不会到点自动恢复。人工暂停保持不变。', 'After the minimum pause, test the account and verify recovery. Time alone does not restore it. Manual pauses remain in place.') }}</dd></div>
            </dl>
            <UFormField :label="text('健康证据有效期（秒）', 'Health evidence freshness (seconds)')"><UInput v-model.number="draft.freshness_seconds" type="number" min="30" max="86400" required class="w-full sm:w-48" /></UFormField>
            <div class="divide-y divide-default border-y border-default">
              <fieldset v-for="(rule, index) in draft.rules" :key="rule.id" class="min-w-0 space-y-3 py-4" :disabled="busy">
                <div class="flex items-center justify-between gap-2">
                  <legend class="text-sm font-medium">{{ text('规则', 'Rule') }} {{ index + 1 }}</legend>
                  <UTooltip :text="text('删除规则', 'Remove rule')"><UButton icon="i-lucide-trash-2" color="neutral" variant="ghost" :aria-label="text('删除规则', 'Remove rule')" @click="draft.rules.splice(index, 1)" /></UTooltip>
                </div>
                <div class="automation-fields automation-fields--four">
                  <UFormField :label="text('计数方式', 'Count mode')"><USelect v-model="rule.mode" :items="modes" class="w-full" /></UFormField>
                  <UFormField :label="text('达到次数', 'Trigger at count')"><UInput v-model.number="rule.threshold" type="number" min="1" max="1000" required class="w-full" /></UFormField>
                  <UFormField :label="text('时间窗（秒）', 'Window (seconds)')"><UInput v-model.number="rule.window_seconds" :disabled="rule.mode !== 'window'" type="number" min="1" max="86400" class="w-full" /></UFormField>
                  <UFormField :label="text('最短暂停时间（秒）', 'Minimum pause (seconds)')"><UInput v-model.number="rule.cooldown_seconds" type="number" min="1" max="604800" required class="w-full" /></UFormField>
                  <UFormField :label="text('账号所属分组', 'Account groups')" :description="text('暂停会影响该账号的全部分组。', 'A pause affects all groups of the account.')" class="automation-field--half" required><GroupSelector v-model="rule.group_ids" :label="null" :groups="groups" :searchable="true" /></UFormField>
                  <UFormField :label="text('计入的错误类型', 'Counted error classes')" :error="matcherErrors[rule.id]?.required" class="automation-field--half"><USelect v-model="rule.error_classes" multiple :items="errorClasses" class="w-full" /></UFormField>
                  <UFormField :label="text('自定义错误码（逗号分隔）', 'Custom error codes (comma separated)')" :description="text('最多 32 项，忽略大小写精确匹配。', 'Up to 32 identifiers. Exact match, case insensitive.')" :error="matcherErrors[rule.id]?.codes" class="automation-field--half"><UInput v-model="matcherDrafts[rule.id].codes" :aria-label="text('自定义错误码（逗号分隔）', 'Custom error codes (comma separated)')" autocomplete="off" :spellcheck="false" class="w-full" /></UFormField>
                  <UFormField :label="text('HTTP 状态码（逗号分隔）', 'HTTP statuses (comma separated)')" :description="text('最多 32 项，范围 400–599，不含 499。', 'Up to 32 statuses, from 400 to 599, excluding 499.')" :error="matcherErrors[rule.id]?.statuses" class="automation-field--half"><UInput v-model="matcherDrafts[rule.id].statuses" :aria-label="text('HTTP 状态码（逗号分隔）', 'HTTP statuses (comma separated)')" autocomplete="off" :spellcheck="false" class="w-full" /></UFormField>
                </div>
                <p class="automation-help">{{ rule.mode === 'consecutive' ? text('连续计数在完整成功后清零；忽略的错误不计入，也不清零。', 'A complete success resets the consecutive count. Ignored errors neither increment nor reset it.') : text('统计时间窗内的匹配失败；期间的成功不会清空窗口计数。', 'Counts matching failures in the window. Successes do not clear the window count.') }}</p>
                <p class="automation-help">{{ text('错误类型、错误码、状态码至少选择一项；任一条件命中即计数，同请求只计一次。取消、本站容量和明确的内容或上下文错误始终排除。', 'Select at least one class, code or status. Any condition can match; each request counts once. Cancellation, local capacity and explicit content or context errors are always excluded.') }}</p>
              </fieldset>
              <p v-if="!draft.rules.length" class="py-4 text-sm text-muted">{{ text('尚未配置健康规则', 'No health rules configured') }}</p>
            </div>
            <UButton icon="i-lucide-plus" color="neutral" variant="outline" :disabled="busy" :label="text('添加规则', 'Add rule')" @click="addRule" />
          </section>
          <section v-if="section === 'fallback'" class="space-y-4" :aria-label="text('API 应急接管', 'API emergency takeover')">
            <div class="automation-feature-heading">
              <h4>{{ text('自动启停指定 API 账号', 'Automatically activate designated API accounts') }}</h4>
              <USwitch v-model="draft.request_fallback.enabled" :disabled="busy" :label="text('启用', 'Enabled')" :aria-label="text('自动启停指定 API 账号', 'Automatically activate designated API accounts')" />
            </div>
            <p class="automation-help">{{ text('分组内确认没有健康 OAuth 时开启，恢复后退出。状态未知不触发接管，人工启用的账号不会被关闭。', 'Activates when a group has no healthy OAuth accounts and withdraws after recovery. Unknown health does not trigger takeover; manually enabled accounts remain enabled.') }}</p>
            <div class="flex flex-wrap items-center justify-between gap-3 border-t border-default pt-4">
              <h4 class="text-sm font-medium">{{ text('接管目标', 'Takeover targets') }} <span class="ml-1 text-muted tabular-nums">{{ draft.request_fallback.targets.length }}</span></h4>
              <UButton icon="i-lucide-plus" color="neutral" variant="outline" :disabled="busy" :label="text('添加分组兜底', 'Add group fallback')" @click="draft.request_fallback.targets.push({ group_id: 0, account_id: 0, models: [], protocols: ['responses'] })" />
            </div>
            <div v-if="draft.request_fallback.targets.length" class="divide-y divide-default">
              <fieldset v-for="(target, index) in draft.request_fallback.targets" :key="index" class="min-w-0 space-y-3 py-4" :disabled="busy">
                <div class="flex items-center justify-between gap-2">
                  <legend class="text-sm font-medium">{{ text('分组兜底', 'Group fallback') }} {{ index + 1 }}</legend>
                  <UTooltip :text="text('删除兜底目标', 'Remove fallback target')"><UButton icon="i-lucide-trash-2" color="neutral" variant="ghost" :aria-label="text('删除兜底目标', 'Remove fallback target')" @click="draft.request_fallback.targets.splice(index, 1)" /></UTooltip>
                </div>
                <div class="automation-fields">
                  <UFormField :label="text('分组', 'Group')"><Select v-model="target.group_id" :options="groupOptions" :searchable="true" /></UFormField>
                  <UFormField :label="text('指定 API Key 账号', 'API-key account')"><Select :model-value="target.account_id" :options="accountOptions(target.account_id)" :searchable="true" :remote="true" :loading="accountsLoading" @search="searchAccounts" @update:model-value="target.account_id = Number($event) || 0" /></UFormField>
                  <UFormField :label="text('明确模型（逗号分隔，不支持通配）', 'Explicit models (comma separated, no wildcards)')"><UInput :model-value="target.models.join(', ')" required class="w-full" @update:model-value="target.models = split($event)" /></UFormField>
                  <UFormField :label="text('请求协议', 'Request protocols')"><USelect v-model="target.protocols" multiple :items="protocols" class="w-full" /></UFormField>
                </div>
              </fieldset>
            </div>
            <p v-else class="automation-empty"><UIcon name="i-lucide-arrow-left-right" class="size-4 shrink-0" />{{ text('尚未指定接管账号', 'No takeover accounts configured') }}</p>
            <p class="automation-help">{{ text('API 接管不参与采购，也不计入 OAuth 健康储备。', 'API takeover does not participate in procurement or count toward healthy OAuth reserves.') }}</p>
          </section>
          <div class="automation-footer">
            <UButton type="submit" icon="i-lucide-save" :loading="busy" :disabled="busy || !configLoaded" :label="section === 'fallback' ? text('保存接管配置', 'Save takeover settings') : text('保存健康配置', 'Save health settings')" />
          </div>
        </form>
        <USkeleton v-else-if="loading" class="h-40 w-full" />

        <section v-if="section === 'rules' || section === 'fallback'" class="space-y-3 border-t border-default pt-5" :aria-label="text('运营快照', 'Operations snapshot')">
          <div class="flex flex-wrap items-center justify-between gap-2">
            <h3 class="text-sm font-semibold">{{ text('OAuth 健康快照', 'OAuth health snapshot') }}</h3>
            <span class="text-xs tabular-nums text-muted">{{ text('更新于', 'Updated') }} {{ time(snapshot?.observed_at) }}</span>
          </div>
          <UAlert v-if="!snapshotComplete" role="status" color="warning" variant="subtle" :title="text('健康状态未知或快照已过期', 'Health unknown or snapshot expired')" :description="text('未知账号不会按零健康储备处理。恢复以该账号的最新成功证据和后端核验为准。', 'Unknown accounts are not treated as zero reserve. Recovery uses each account\'s fresh success evidence and server verification.')" />
          <UAlert v-if="snapshotError" role="alert" color="warning" variant="subtle" :title="snapshotError" />
          <div class="flex flex-wrap items-center gap-x-5 gap-y-2 text-sm">
            <span class="text-muted">{{ text('健康 OAuth', 'Healthy OAuth') }} <strong class="ml-1 text-highlighted tabular-nums">{{ snapshotComplete ? healthyCount : text('未知', 'Unknown') }}</strong></span>
            <span v-if="snapshotFresh" class="text-muted">{{ text('账号总数', 'Total accounts') }} <strong class="ml-1 text-highlighted tabular-nums">{{ snapshot?.accounts.length ?? 0 }}</strong></span>
          </div>
          <div class="divide-y divide-default border-y border-default">
            <article v-for="account in visibleAccounts" :key="account.account_id" class="grid min-w-0 gap-3 py-4 sm:grid-cols-[1fr_auto]">
              <div class="min-w-0 space-y-2">
                <div class="flex flex-wrap items-center gap-2"><span class="font-medium">#{{ account.account_id }}</span><UBadge :color="snapshotFresh && account.health === 'healthy' ? 'success' : 'neutral'" variant="subtle">{{ snapshotFresh ? status(account.health) : status('unknown') }}</UBadge><span class="text-xs text-muted">{{ account.platform }}</span></div>
                <dl class="grid gap-x-5 gap-y-2 text-sm sm:grid-cols-2">
                  <div><dt class="text-muted">{{ text('真实租期截止', 'Real lease expiry') }}</dt><dd>{{ account.lease_known ? time(account.lease_until) : text('未知，需核对', 'Unknown, review required') }}</dd></div>
                  <div><dt class="text-muted">{{ text('最近完整成功', 'Last completed success') }}</dt><dd>{{ time(account.last_success_at) }}</dd></div>
                  <div v-if="account.pause_owner"><dt class="text-muted">{{ text('暂停归属', 'Pause owner') }}</dt><dd class="break-all">{{ account.pause_owner }}</dd></div>
                  <div v-if="account.pause_until"><dt class="text-muted">{{ text('最早核验恢复时间', 'Earliest verified recovery') }}</dt><dd>{{ time(account.pause_until) }}</dd></div>
                </dl>
              </div>
              <div v-if="account.pause_token" class="flex flex-wrap items-start gap-2">
                <UButton class="h-fit w-fit" icon="i-lucide-flask-conical" color="neutral" variant="outline" :disabled="busy" :label="text('验证账号', 'Test account')" @click="openAccountTest(account.account_id)" />
                <UButton class="h-fit w-fit" icon="i-lucide-play" color="neutral" variant="outline" :disabled="busy || !canRecover(account)" :label="text('核验并恢复', 'Verify & recover')" @click="recovery = account; recoveryConfirmed = false" />
              </div>
            </article>
            <p v-if="snapshotFresh && !snapshot?.accounts.length" class="flex items-center justify-center gap-2 py-5 text-sm text-muted"><UIcon name="i-lucide-users" class="size-4 shrink-0" />{{ text('没有 OAuth 账号', 'No OAuth accounts') }}</p>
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
        <section v-if="section === 'events'" class="space-y-3" :aria-label="text('运营事件', 'Operations events')">
          <ol class="divide-y divide-default">
            <li v-for="event in events" :key="event.id" class="space-y-1 py-3 text-sm"><div class="flex flex-wrap gap-x-3 gap-y-1"><span>{{ status(event.kind) }}</span><span v-if="event.account_id">#{{ event.account_id }}</span><time class="text-muted">{{ time(event.created_at) }}</time></div><p class="break-all text-muted">{{ status(event.reason) }}</p></li>
          </ol>
          <p v-if="!events.length && !loading" class="automation-empty"><UIcon name="i-lucide-list" class="size-4 shrink-0" />{{ text('暂无运营事件', 'No operations events') }}</p>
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
</template>

<script setup lang="ts">
import { computed, defineAsyncComponent, onActivated, onBeforeUnmount, onDeactivated, onMounted, ref, toRaw } from 'vue'
import BaseDialog from '@/components/common/BaseDialog.vue'
import GroupSelector from '@/components/common/GroupSelector.vue'
import Select from '@/components/common/Select.vue'
import { useAuthStore } from '@/stores/auth'
import * as api from '@/api/admin/accountOperations'
import * as groupsApi from '@/api/admin/groups'
import * as accountsApi from '@/api/admin/accounts'
import type { Account, AdminGroup } from '@/types'
import { extractApiErrorMessage } from '@/utils/apiError'
import { useAccountOperationsUi } from './useAccountOperationsUi'

const { text, status, time } = useAccountOperationsUi()
const props = withDefaults(defineProps<{ section?: 'rules' | 'fallback' | 'events' }>(), { section: 'rules' })
const auth = useAuthStore()
const allowed = computed(() => auth.isAdmin && !auth.isAdminObserver)
const draft = ref<api.AccountOperationsConfig | null>(null), configLoaded = ref(false)
const savedConfig = ref<api.AccountOperationsConfig | null>(null)
const matcherDrafts = ref<Record<string, { codes: string; statuses: string }>>({})
const matcherErrors = ref<Record<string, { codes?: string; statuses?: string; required?: string }>>({})
const snapshot = ref<api.AccountOperationsSnapshot | null>(null), clock = ref(Date.now())
const snapshotError = ref(''), savedFreshness = ref(300)
const groups = ref<AdminGroup[]>([]), accountRows = ref<Array<{ id: number; name: string }>>([])
const busy = ref(false), loading = ref(false), accountsLoading = ref(false), error = ref(''), notice = ref('')
const recovery = ref<api.AccountHealthSnapshot | null>(null), recoveryConfirmed = ref(false)
const AccountTestModal = defineAsyncComponent(() => import('@/components/admin/account/AccountTestModal.vue'))
const testingAccount = ref<Account | null>(null)
const events = ref<api.AccountOperationsEvent[]>([]), eventsMore = ref(false), eventCursors = ref<Array<number | undefined>>([undefined])
const accountPage = ref(1), pageSize = 20
let alive = true, active = true, sequence = 0, accountSequence = 0, timer: ReturnType<typeof setInterval> | undefined, snapshotRequest: Promise<void> | null = null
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
  const results = await Promise.allSettled([api.getConfig(), refreshSnapshot(), groupsApi.getAll(), loadEvents()])
  if (!alive || current !== sequence) return
  const [config, , groupResult] = results
  if (config.status === 'fulfilled') {
    const value = structuredClone(config.value)
    const rules = (value.rules ?? []).map(rule => ({ ...rule, group_ids: rule.group_ids ?? [], error_classes: rule.error_classes ?? [] }))
    matcherDrafts.value = Object.fromEntries(rules.map(rule => [rule.id, { codes: (rule.error_codes ?? []).join(', '), statuses: (rule.http_statuses ?? []).join(', ') }]))
    matcherErrors.value = {}
    draft.value = { ...value, observation_enabled: value.observation_enabled ?? false, rules, request_fallback: { enabled: value.request_fallback?.enabled ?? false, targets: value.request_fallback?.targets ?? [] } }
    savedConfig.value = structuredClone(toRaw(draft.value))
    savedFreshness.value = value.freshness_seconds; configLoaded.value = true
  }
  if (groupResult.status === 'fulfilled') groups.value = groupResult.value
  error.value = results.filter(r => r.status === 'rejected').map(r => message(r.reason)).join(' · ')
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
  if (!allowed.value || !draft.value || !savedConfig.value || busy.value || !configLoaded.value || props.section === 'events') return
  const section = props.section
  const input = structuredClone(toRaw(savedConfig.value))
  if (section === 'rules') {
    if (draft.value.rules.some(r => !r.group_ids.length)) { error.value = text('每条健康规则至少选择一个分组', 'Select at least one group for each health rule'); return }
    const rules = validatedRules()
    if (!rules) { error.value = text('请检查健康规则的错误匹配条件', 'Check the error conditions in your health rules'); return }
    input.rules = rules; input.observation_enabled = draft.value.observation_enabled; input.health_enabled = draft.value.health_enabled; input.freshness_seconds = draft.value.freshness_seconds
  } else input.request_fallback = structuredClone(toRaw(draft.value.request_fallback))
  busy.value = true; error.value = notice.value = ''
  try {
    const saved = await api.saveConfig(input)
    if (!alive || !draft.value) return
    savedConfig.value = structuredClone(saved); draft.value.revision = saved.revision; savedFreshness.value = saved.freshness_seconds
    if (section === 'rules') {
      draft.value.observation_enabled = saved.observation_enabled; draft.value.health_enabled = saved.health_enabled; draft.value.freshness_seconds = saved.freshness_seconds; draft.value.rules = structuredClone(saved.rules)
      matcherDrafts.value = Object.fromEntries(saved.rules.map(rule => [rule.id, { codes: (rule.error_codes ?? []).join(', '), statuses: (rule.http_statuses ?? []).join(', ') }]))
    } else draft.value.request_fallback = structuredClone(saved.request_fallback)
    notice.value = text('配置已保存', 'Configuration saved')
    await refreshSnapshot()
  }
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
onActivated(() => { active = true; clock.value = Date.now() })
onDeactivated(() => { active = false })
onMounted(() => { void load(); void searchAccounts(); timer = setInterval(() => { clock.value = Date.now(); if (active && props.section !== 'events' && allowed.value && !loading.value && document.visibilityState !== 'hidden') void refreshSnapshot() }, 4000) })
onBeforeUnmount(() => { alive = false; sequence++; accountSequence++; if (timer) clearInterval(timer) })
</script>
