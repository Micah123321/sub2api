<template>
  <section class="usage-alert-card" aria-label="Plus 用量邮件提醒">
    <header class="alert-heading"><div class="heading-copy"><span class="heading-icon"><BellRing :size="20" aria-hidden="true" /></span><h2>Plus 用量邮件提醒</h2></div><span class="status-badge" :class="{ active: status?.enabled }"><span class="status-dot" />{{ status ? (status.running ? '检查中' : status.enabled ? '已启用' : '已停用') : '待同步' }}</span></header>
    <template v-if="status">
      <div class="alert-summary">
        <div class="recipient-box"><Mail :size="19" aria-hidden="true" /><div><span class="detail-label">管理员收件邮箱</span><strong>{{ status.recipient_email || '尚未设置管理员邮箱' }}</strong></div></div>
        <div class="rule-pills" aria-label="提醒规则"><span><Gauge :size="16" aria-hidden="true" />5h 平均或 7d 整体达到 <b>{{ status.threshold_percent }}%</b></span><span><Clock3 :size="16" aria-hidden="true" />每 {{ status.interval_ms / 60000 }} 分钟检查</span><span><Repeat2 :size="16" aria-hidden="true" />{{ status.reminder_cooldown_ms / 3600000 }} 小时内最多一封</span></div>
      </div>
      <p v-if="!status.recipient_email" class="feedback warning-feedback"><Info :size="16" aria-hidden="true" />请先保存管理员授权，并设置有效邮箱。</p>
      <p v-if="status.last_error" class="feedback error-feedback" role="alert"><CircleAlert :size="16" aria-hidden="true" />{{ errorLabel(status.last_error) }}</p>
    </template>
    <p v-else-if="loading" class="empty-state"><LoaderCircle :size="18" class="spinning" aria-hidden="true" />正在读取提醒状态…</p>
    <p v-if="error" class="feedback error-feedback" role="alert"><CircleAlert :size="16" aria-hidden="true" />刷新失败：{{ error }}</p>
    <p v-if="sendError" class="feedback error-feedback" role="alert"><CircleAlert :size="16" aria-hidden="true" />{{ sendError }}</p>
    <p v-if="success" class="feedback success-feedback" role="status"><CircleCheck :size="16" aria-hidden="true" />{{ success }}</p>
    <footer class="alert-footer">
      <details v-if="status" class="alert-details"><summary>规则与运行记录</summary><div class="details-content"><p class="rule-note">仅按 Plus 账号的 5h 平均用量或 7d 整体利用率判断，5h 排除 7d 已用尽账号。两个窗口共用每小时一封的频率限制，持续达到阈值时满一小时再次提醒。</p><dl class="activity-grid"><div><dt>最近检查</dt><dd>{{ formatTime(status.last_checked_at) }}</dd></div><div><dt>下次检查</dt><dd>{{ status.running ? '正在检查…' : formatTime(status.next_run_at) }}</dd></div><div><dt>最近提醒</dt><dd>{{ formatTime(status.last_sent_at) }}</dd></div><div><dt>最近测试</dt><dd>{{ formatTime(status.last_test_sent_at) }}</dd></div></dl></div></details>
      <div class="alert-actions"><button class="alert-button primary" type="button" :disabled="sending || loading || !status?.recipient_email || cooldown > 0" :aria-busy="sending" @click="sendTestEmail"><LoaderCircle v-if="sending" :size="16" class="spinning" aria-hidden="true" /><Send v-else :size="16" aria-hidden="true" />{{ sending ? '正在发送…' : cooldown > 0 ? '发送测试邮件（' + cooldown + 's）' : '发送测试邮件' }}</button><button class="alert-button secondary" type="button" :disabled="loading || sending" :aria-busy="loading" @click="load"><RefreshCw :size="16" :class="{ spinning: loading }" aria-hidden="true" />{{ loading ? '刷新中…' : '刷新状态' }}</button></div>
    </footer>
  </section>
</template>

<script setup lang="ts">
import { onMounted, onUnmounted, ref } from 'vue'
import { BellRing, CircleAlert, CircleCheck, Clock3, Gauge, Info, LoaderCircle, Mail, RefreshCw, Repeat2, Send } from 'lucide-vue-next'
import { api, ApiError } from '@/api'
import type { PlusUsageAlertStatus } from '@shared/plus-usage-alerts'

const status = ref<PlusUsageAlertStatus | null>(null)
const loading = ref(false)
const sending = ref(false)
const error = ref('')
const sendError = ref('')
const success = ref('')
const cooldown = ref(0)
let cooldownUntil = 0
let timer: ReturnType<typeof setInterval> | undefined
let activeLoad: Promise<void> | null = null
let disposed = false

function updateCooldown(seconds: number) {
  cooldown.value = Math.min(60, Math.max(0, Math.ceil(seconds || 0)))
  cooldownUntil = Date.now() + cooldown.value * 1000
}
function formatTime(value: string | null | undefined): string {
  return value ? new Date(value).toLocaleString('zh-CN', { hour12: false }) : '暂无记录'
}
function errorLabel(code: string): string {
  const messages: Record<string, string> = {
    ADMIN_SESSION_REQUIRED: '请保存或更新代理看板管理员授权。',
    ADMIN_REQUIRED: '保存的读取授权对应账号已失去管理员权限。',
    ADMIN_EMAIL_REQUIRED: '请为管理员账号设置有效邮箱。',
    EMAIL_NOT_CONFIGURED: '请先在主服务系统设置中配置邮件发送服务。',
    EMAIL_DELIVERY_FAILED: '邮件发送失败，将在下一轮检查重试。',
    ALERT_ENDPOINT_UNAVAILABLE: '主服务尚未安装用量提醒接口，请同步更新主服务。'
  }
  return messages[code] ?? '本轮用量检查失败，将在下一轮重试。'
}
function load(): Promise<void> {
  // Share the in-flight read so older responses cannot overwrite fresh state.
  if (activeLoad) return activeLoad
  loading.value = true
  error.value = ''
  activeLoad = (async () => {
    try {
      const result = await api.plusUsageAlerts()
      if (disposed) return
      status.value = result
      updateCooldown(result.test_email_cooldown_seconds)
    } catch (cause) {
      if (!disposed) error.value = cause instanceof Error ? cause.message : '读取提醒状态失败'
    } finally {
      loading.value = false
      activeLoad = null
    }
  })()
  return activeLoad
}
async function sendTestEmail() {
  if (sending.value || loading.value || !status.value?.recipient_email || cooldown.value > 0) return
  sending.value = true
  sendError.value = ''
  success.value = ''
  try {
    const result = await api.sendPlusUsageTestEmail()
    if (disposed) return
    success.value = '已提交到邮件服务器，请查收管理员邮箱'
    status.value = { ...status.value, last_test_sent_at: result.sent_at, recipient_email: result.recipient_email }
    updateCooldown(60)
    await load()
  } catch (cause) {
    if (disposed) return
    sendError.value = cause instanceof Error ? cause.message : '测试邮件发送失败，请稍后重试。'
    if (!(cause instanceof ApiError) || cause.status !== 401) {
      updateCooldown(60)
      await load()
    }
  } finally {
    sending.value = false
  }
}
onMounted(() => {
  void load()
  timer = setInterval(() => {
    cooldown.value = Math.max(0, Math.ceil((cooldownUntil - Date.now()) / 1000))
  }, 1000)
})
onUnmounted(() => {
  disposed = true
  if (timer !== undefined) clearInterval(timer)
})
</script>

<style scoped>
.usage-alert-card { min-width: 0; padding: 24px; border: 1px solid var(--border); border-radius: 16px; background: var(--surface); color: var(--text); }
.alert-heading { display: flex; justify-content: space-between; align-items: center; gap: 16px; }
.heading-copy { display: flex; align-items: center; gap: 12px; min-width: 0; }
.heading-icon { display: grid; place-items: center; flex: 0 0 38px; height: 38px; border-radius: 11px; color: var(--accent-hover); background: var(--accent-soft); }
.heading-copy h2 { margin: 0; font-size: 18px; line-height: 1.5; font-weight: 650; }
.status-badge { display: inline-flex; align-items: center; gap: 7px; flex-shrink: 0; padding: 5px 10px; border: 1px solid var(--border); border-radius: 99px; color: var(--muted); background: var(--surface-subtle); font-size: 13px; }
.status-badge.active { color: var(--success); background: var(--success-soft); border-color: var(--success-border); }
.status-dot { width: 6px; height: 6px; border-radius: 50%; background: currentColor; }
.alert-summary { display: flex; justify-content: space-between; align-items: center; gap: 24px; margin-top: 24px; }
.recipient-box { display: flex; align-items: center; gap: 12px; min-width: 0; }
.recipient-box > svg { flex-shrink: 0; color: var(--muted); }
.recipient-box > div { min-width: 0; }
.detail-label { display: block; color: var(--muted); font-size: 13px; margin-bottom: 6px; }
.recipient-box strong { display: block; font-size: 15px; font-weight: 550; overflow-wrap: anywhere; line-height: 1.5; }
.rule-pills { display: grid; gap: 10px; }
.rule-pills > span { display: inline-flex; align-items: center; gap: 8px; color: var(--text-secondary); font-size: 14px; line-height: 1.5; }
.rule-pills svg { color: var(--muted); flex-shrink: 0; }
.rule-pills b { color: var(--accent-hover); }
.alert-footer { position: relative; display: flex; justify-content: space-between; align-items: flex-start; flex-wrap: wrap; gap: 18px; margin-top: 24px; padding-top: 20px; border-top: 1px solid var(--border); }
.alert-details { flex: 1; min-width: 200px; }
.alert-details > summary { width: fit-content; padding: 10px 0; cursor: pointer; color: var(--muted); font-size: 13px; }
.alert-details > summary:focus-visible { outline: 2px solid var(--accent); outline-offset: 4px; border-radius: 4px; }
.details-content { padding-right: 20px; }
.rule-note { margin: 12px 0 0; font-size: 14px; line-height: 1.8; color: var(--muted); }
.activity-grid { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 18px; margin: 20px 0 0; }
.activity-grid dt { color: var(--muted); font-size: 13px; }
.activity-grid dd { margin: 6px 0 0; font-size: 14px; font-variant-numeric: tabular-nums; line-height: 1.6; overflow-wrap: anywhere; }
.alert-actions { display: flex; flex-wrap: wrap; gap: 10px; margin-left: auto; }
.alert-button { display: inline-flex; min-height: 40px; padding: 0 14px; align-items: center; justify-content: center; gap: 8px; border: 1px solid var(--border-strong); border-radius: 9px; font-size: 14px; font-weight: 500; cursor: pointer; }
.alert-button.primary { background: var(--accent); border-color: var(--accent); color: var(--surface); }
.alert-button.secondary { color: var(--text-secondary); background: var(--surface); }
.alert-button:hover:not(:disabled) { filter: brightness(.96); }
.alert-button:focus-visible { outline: 2px solid var(--accent); outline-offset: 3px; }
.alert-button:disabled { opacity: .55; cursor: default; }
.feedback { display: flex; align-items: center; gap: 8px; margin: 18px 0 0; padding: 12px 14px; border: 1px solid; border-radius: 9px; font-size: 14px; line-height: 1.6; overflow-wrap: anywhere; }
.feedback > svg { flex-shrink: 0; }
.error-feedback { color: var(--danger); background: var(--danger-soft); border-color: var(--danger-border); }
.warning-feedback { color: var(--warning); background: var(--warning-soft); border-color: var(--warning-border); }
.success-feedback { color: var(--success); background: var(--success-soft); border-color: var(--success-border); }
.empty-state { display: flex; gap: 8px; align-items: center; color: var(--muted); font-size: 14px; margin: 22px 0; }
.spinning { animation: alert-spin 1s linear infinite; }
@keyframes alert-spin { to { transform: rotate(360deg); } }
@media (prefers-reduced-motion: reduce) { .spinning { animation: none; } }
@media (max-width: 760px) { .alert-summary { align-items: flex-start; flex-direction: column; gap: 20px; } .alert-footer { flex-direction: column; align-items: stretch; } .alert-actions { order: -1; margin-left: 0; } .alert-details { min-width: 0; } .details-content { padding-right: 0; } }
@media (max-width: 520px) { .usage-alert-card { padding: 20px 16px; } .heading-copy { gap: 9px; } .heading-copy h2 { font-size: 18px; } .heading-icon { display: none; } .alert-actions { display: grid; grid-template-columns: 1fr 1fr; } .alert-button { padding: 0 10px; } .activity-grid { grid-template-columns: 1fr; } }
</style>
