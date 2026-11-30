<template><span class="status-badge" :class="tone">{{ label }}</span></template>
<script setup lang="ts">
import { computed } from 'vue'
const props = defineProps<{ status: string }>()
const labels: Record<string, string> = { queued: '排队中', running: '运行中', auth_required: '需要登录', completed: '已完成', partial_failed: '部分失败', failed: '失败', cancelling: '取消中', cancelled: '已取消', pending: '待执行', success: '正常', account_invalid: '账号失效', rate_limit_active: '还在限流中', business_failed: '测试失败', http_failed: '请求失败', timeout: '超时', interrupted: '结果未知', active: '正常', inactive: '停用', error: '异常', rate_limited: '限流中' }
const label = computed(() => labels[props.status] ?? props.status)
const tone = computed(() => ({ success: ['completed','success','active'].includes(props.status), danger: ['failed','business_failed','http_failed','error','account_invalid'].includes(props.status), warning: ['partial_failed','timeout','interrupted','auth_required','inactive','rate_limited','rate_limit_active'].includes(props.status), neutral: ['queued','pending','cancelled'].includes(props.status), info: ['running','cancelling'].includes(props.status) }))
</script>
