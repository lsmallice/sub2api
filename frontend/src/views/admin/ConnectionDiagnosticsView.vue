<template>
  <AppLayout>
    <div class="min-w-0 space-y-5">
      <AdminPageHeader :title="title" />
      <nav class="flex min-w-0 gap-2 overflow-x-auto border-b border-default pb-3" :aria-label="title">
        <UButton :to="{ query: { ...route.query, tab: 'requests' } }" class="shrink-0 whitespace-nowrap" color="neutral" :variant="smartWs ? 'ghost' : 'soft'" :aria-current="!smartWs ? 'page' : undefined" :label="text('请求连接', 'Request connections')" />
        <UButton :to="{ query: { ...route.query, tab: 'smartws' } }" class="shrink-0 whitespace-nowrap" color="neutral" :variant="smartWs ? 'soft' : 'ghost'" :aria-current="smartWs ? 'page' : undefined" label="SmartWS" />
      </nav>
      <NativeSmartWsPanel v-if="smartWs" detailed />
      <template v-else>
        <div class="flex flex-wrap items-end gap-3">
          <UFormField :label="text('开始时间', 'Start time')" class="min-w-0 w-full sm:w-auto"><UInput v-model="start" class="w-full" type="datetime-local" /></UFormField>
          <UFormField :label="text('结束时间', 'End time')" class="min-w-0 w-full sm:w-auto"><UInput v-model="end" class="w-full" type="datetime-local" /></UFormField>
          <UButton icon="i-lucide-search" :label="text('查询', 'Search')" @click="apply" />
        </div>
        <UsageConnections :filters="filters" :refresh-key="refreshKey" />
      </template>
    </div>
  </AppLayout>
</template>
<script setup lang="ts">
import {computed,ref} from 'vue'
import {useI18n} from 'vue-i18n'
import {useRoute} from 'vue-router'
import AppLayout from '@/components/layout/AppLayout.vue'
import AdminPageHeader from '@/components/admin/page/AdminPageHeader.vue'
import UsageConnections from '@/components/admin/usage/UsageConnections.vue'
import NativeSmartWsPanel from './gateway/NativeSmartWsPanel.vue'
const {locale}=useI18n()
const title=computed(()=>locale.value==='zh'?'连接诊断':'Connection diagnostics')
const text=(zh:string,en:string)=>locale.value.startsWith('zh')?zh:en
const route=useRoute()
const smartWs=computed(()=>route.query.tab==='smartws')
const local=(d:Date)=>new Date(d.getTime()-d.getTimezoneOffset()*60000).toISOString().slice(0,16)
const start=ref(local(new Date(Date.now()-3600000))),end=ref(local(new Date())),refreshKey=ref(0)
const filters=ref({start_time:new Date(start.value).toISOString(),end_time:new Date(end.value).toISOString()})
function apply(){const a=new Date(start.value),b=new Date(end.value);if(!Number.isFinite(a.getTime())||!Number.isFinite(b.getTime())||a>=b)return;filters.value={start_time:a.toISOString(),end_time:b.toISOString()};refreshKey.value++}
</script>
