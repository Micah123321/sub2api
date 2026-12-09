<template>
  <section class="w-52 max-w-full space-y-1 whitespace-normal text-xs" :aria-label="t('admin.accounts.dot.usage')" :aria-busy="loading">
    <div class="flex items-center justify-between gap-2">
      <span class="font-semibold text-gray-800 dark:text-gray-100">{{ t('admin.accounts.dot.usage') }}</span>
      <button
        type="button"
        class="rounded p-1 text-primary-600 hover:bg-primary-50 focus-visible:ring-2 focus-visible:ring-primary-500 disabled:opacity-50 dark:text-primary-400 dark:hover:bg-dark-700"
        :aria-label="t('admin.accounts.dot.refresh')"
        :title="t('admin.accounts.dot.refresh')"
        :disabled="loading"
        @click="$emit('refresh')"
      >
        <Icon name="refresh" size="xs" :class="{ 'animate-spin': loading }" />
      </button>
    </div>
    <p class="text-[10px] text-gray-500 dark:text-gray-400">{{ t(scopeLabel) }}</p>
    <p v-if="message" role="status" class="break-words text-amber-700 dark:text-amber-400">
      {{ t('admin.accounts.dot.error') }}: {{ message }}
    </p>
    <div v-if="usage?.limits?.length" class="space-y-2">
      <div v-for="limit in usage.limits" :key="limit.id" class="space-y-0.5">
        <div class="flex flex-wrap items-baseline gap-x-1.5 break-all">
          <span v-if="limit.name" class="font-medium text-gray-700 dark:text-gray-200">{{ limit.name }}</span>
          <code v-if="limit.id !== limit.name" class="text-[10px] text-gray-500 dark:text-gray-400">{{ limit.id }}</code>
        </div>
        <template v-for="slot in slots" :key="slot">
          <UsageProgressBar
            v-if="limit[slot]"
            :label="windowLabel(limit, slot)"
            :utilization="limit[slot].utilization"
            :resets-at="limit[slot].resets_at"
            :window-stats="limit[slot].window_stats"
            :color="slot === 'primary' ? 'indigo' : 'emerald'"
          />
        </template>
        <p v-if="!limit.primary && !limit.secondary" class="text-[10px] text-gray-500 dark:text-gray-400">
          {{ t('admin.accounts.dot.emptyLimit') }}
        </p>
      </div>
    </div>
    <p v-else-if="!message" role="status" class="text-gray-500 dark:text-gray-400">
      {{ loading ? t('common.loading') : t('admin.accounts.dot.empty') }}
    </p>
    <p v-if="usage?.fetched_at" class="text-[10px] text-gray-500 dark:text-gray-400">
      {{ t('admin.accounts.dot.fetched') }}:
      <time :datetime="usage.fetched_at" :title="usage.fetched_at">{{ formatDateTime(usage.fetched_at) }}</time>
    </p>
  </section>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import Icon from '@/components/icons/Icon.vue'
import type { DotUsageInfo } from '@/types'
import { formatDateTime } from '@/utils/format'
import UsageProgressBar from './UsageProgressBar.vue'

const props = defineProps<{ usage?: DotUsageInfo; loading?: boolean; error?: string | null }>()
defineEmits<{ refresh: [] }>()
const { t } = useI18n()
const slots = ['primary', 'secondary'] as const
const windowLabel = (limit: DotUsageInfo['limits'][number], slot: typeof slots[number]) => {
  const minutes = limit[`${slot}_window_minutes`]
  if (minutes && minutes > 0) {
    if (minutes % 1440 === 0) return `${minutes / 1440}d`
    if (minutes % 60 === 0) return `${minutes / 60}h`
    return `${minutes}m`
  }
  return t(slot === 'primary' ? 'admin.accounts.dot.primary' : 'admin.accounts.dot.secondary')
}
const message = computed(() => props.error || props.usage?.error)
const scopeLabel = computed(() => {
  if (props.usage?.quota_scope === 'shared') return 'admin.accounts.dot.shared'
  if (props.usage?.quota_scope === 'independent') return 'admin.accounts.dot.independent'
  return 'admin.accounts.dot.unknown'
})
</script>
