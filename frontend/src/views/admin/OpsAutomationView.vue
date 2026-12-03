<template>
  <AppLayout>
    <div class="automation-workspace mx-auto min-w-0 max-w-6xl space-y-6">
      <AdminPageHeader :title="text('账号自动化', 'Account automation')" />
      <nav class="automation-tabs flex min-w-0 gap-1 overflow-x-auto border-b border-default" :aria-label="text('账号自动化', 'Account automation')">
        <UButton v-for="tab in tabs" :key="tab.id" :to="tab.to" color="neutral" variant="ghost" class="automation-tab shrink-0 justify-center whitespace-nowrap rounded-none px-3 py-3" :aria-current="area === tab.id ? 'page' : undefined" :label="tab.label" />
      </nav>
      <UAlert v-if="!allowed" role="alert" color="warning" :title="text('需要主管理员权限', 'Primary administrator access required')" />
      <template v-else>
        <div :id="area === 'health' ? 'ops-admission' : 'ops-settings'" class="scroll-mt-6">
          <KeepAlive>
            <AutomationSettingsPanel v-if="settingsSection" :section="settingsSection" />
          </KeepAlive>
        </div>
        <div id="ops-rules" class="scroll-mt-6">
          <KeepAlive>
            <AccountHealthPanel v-if="healthSection" :section="healthSection" class="border-t border-default pt-6" />
          </KeepAlive>
        </div>
        <div id="ops-credentials" class="scroll-mt-6">
          <KeepAlive>
            <CredentialInspectionPanel v-if="area === 'health'" class="border-t border-default pt-6" />
          </KeepAlive>
        </div>
        <div id="ops-quality" class="scroll-mt-6">
          <KeepAlive>
            <AutomationSettingsPanel v-if="area === 'health'" section="quality" class="border-t border-default pt-6" />
          </KeepAlive>
        </div>
      </template>
    </div>
  </AppLayout>
</template>

<script setup lang="ts">
import { computed, defineAsyncComponent, nextTick, watch } from 'vue'
import AppLayout from '@/components/layout/AppLayout.vue'
import AdminPageHeader from '@/components/admin/page/AdminPageHeader.vue'
import { useAuthStore } from '@/stores/auth'
import { useAccountOperationsUi } from './account-operations/useAccountOperationsUi'

type Section = 'defaults' | 'admission' | 'rules' | 'credentials' | 'quality' | 'scheduling' | 'events'
const props = withDefaults(defineProps<{ section?: Section }>(), { section: 'defaults' })
const { text } = useAccountOperationsUi()
const auth = useAuthStore()
const allowed = computed(() => auth.isAdmin && !auth.isAdminObserver)
const AutomationSettingsPanel = defineAsyncComponent(() => import('./account-operations/AutomationSettingsPanel.vue'))
const AccountHealthPanel = defineAsyncComponent(() => import('./account-operations/AccountHealthPanel.vue'))
const CredentialInspectionPanel = defineAsyncComponent(() => import('./account-operations/CredentialInspectionPanel.vue'))
const area = computed(() => ['admission', 'rules', 'credentials', 'quality'].includes(props.section) ? 'health' : props.section)
const settingsSection = computed(() => {
  const section = props.section
  return area.value === 'health' ? 'admission' : section === 'defaults' || section === 'scheduling' ? section : null
})
const healthSection = computed(() => area.value === 'health' ? 'rules' : props.section === 'scheduling' ? 'fallback' : props.section === 'events' ? 'events' : null)
const tabs = computed(() => [
  { id: 'defaults', to: '/admin/ops-automation', label: text('默认模板', 'Defaults') },
  { id: 'health', to: '/admin/ops-automation/health', label: text('健康与巡检', 'Health and inspection') },
  { id: 'scheduling', to: '/admin/ops-automation/scheduling', label: text('调度与兜底', 'Scheduling and fallback') },
  { id: 'events', to: '/admin/ops-automation/events', label: text('事件记录', 'Event history') },
])
// The four deep links under "Health and inspection" all render the same
// workspace, so a click used to change only the URL. Bring the requested panel
// into view instead: same page, but the navigation visibly does something.
const anchors: Partial<Record<Section, string>> = { admission: 'ops-admission', rules: 'ops-rules', credentials: 'ops-credentials', quality: 'ops-quality' }
watch(() => props.section, section => {
  const id = anchors[section]
  if (!id || typeof document === 'undefined') return
  void nextTick(() => document.getElementById(id)?.scrollIntoView({ block: 'start', behavior: 'smooth' }))
}, { immediate: true })
</script>

<style scoped>
.automation-workspace {
  container-type: inline-size;
  container-name: automation;
}
.automation-tab {
  border-bottom: 2px solid transparent;
  color: var(--ui-text-muted);
}
.automation-tab[aria-current='page'] {
  border-bottom-color: var(--ui-primary);
  color: var(--ui-primary);
  font-weight: 600;
}
:deep(.automation-section-heading),
:deep(.automation-feature-heading) {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 16px;
  min-width: 0;
}
:deep(.automation-section-heading h3) {
  font-size: 16px;
  font-weight: 600;
  line-height: 24px;
}
:deep(.automation-feature-heading h4) {
  font-size: 14px;
  font-weight: 600;
  line-height: 22px;
}
:deep(.automation-feature-heading > :last-child),
:deep(.automation-section-heading > :last-child) {
  flex-shrink: 0;
}
:deep(.automation-policy) {
  display: flex;
  min-width: 0;
  flex-direction: column;
  gap: 16px;
  padding-block: 20px;
}
:deep(.automation-help) {
  max-width: 80ch;
  color: var(--ui-text-muted);
  font-size: 13px;
  line-height: 1.65;
}
:deep(.automation-fields) {
  display: grid;
  min-width: 0;
  grid-template-columns: minmax(0, 1fr);
  align-items: start;
  gap: 16px;
}
:deep(.automation-fields > *) {
  min-width: 0;
}
:deep(.automation-field--full) {
  grid-column: 1 / -1;
}
:deep(.automation-field--half) {
  grid-column: 1 / -1;
}
:deep(.automation-fields input),
:deep(.automation-fields button[role='combobox']) {
  min-height: 40px;
  border-radius: 6px;
}
:deep(.automation-footer) {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: flex-end;
  gap: 12px;
  border-top: 1px solid var(--ui-border);
  padding-top: 16px;
}
:deep(.automation-empty) {
  display: flex;
  align-items: center;
  justify-content: center;
  gap: 8px;
  padding: 24px 16px;
  border-block: 1px solid var(--ui-border);
  color: var(--ui-text-muted);
  font-size: 13px;
}
@container automation (min-width: 20rem) {
  :deep(.automation-fields--three),
  :deep(.automation-fields--four) {
    grid-template-columns: repeat(2, minmax(0, 1fr));
  }
}
@container automation (min-width: 36rem) {
  :deep(.automation-fields) {
    grid-template-columns: repeat(2, minmax(0, 1fr));
  }
  :deep(.automation-field--half) {
    grid-column: auto;
  }
}
@container automation (min-width: 50rem) {
  :deep(.automation-fields--three) {
    grid-template-columns: repeat(3, minmax(0, 1fr));
  }
  :deep(.automation-fields--four) {
    grid-template-columns: repeat(4, minmax(0, 1fr));
  }
  :deep(.automation-field--half) {
    grid-column: span 2;
  }
}
@container automation (max-width: 35.99rem) {
  .automation-tab {
    flex: 1 0 auto;
    padding-inline: 8px;
    font-size: 13px;
  }
  :deep(.automation-footer > button) {
    width: 100%;
    min-height: 40px;
    justify-content: center;
  }
}
</style>
