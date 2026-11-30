<template>
  <div v-if="enabled" class="captcha-area">
    <div v-if="settings.turnstile_enabled && settings.turnstile_site_key" ref="turnstileContainer" class="turnstile-container"></div>
    <template v-else-if="settings.tencent_captcha_enabled && settings.tencent_captcha_app_id">
      <div v-if="settings.tencent_captcha_region === 'intl'" ref="tencentContainer" class="tencent-container"></div>
      <button class="button secondary captcha-button" type="button" :disabled="busy || verified" @click="verifyTencent">
        <ShieldCheck :size="17" />{{ verified ? '安全验证已完成' : busy ? '正在验证' : '完成安全验证' }}
      </button>
    </template>
    <template v-else-if="settings.aliyun_captcha_enabled && settings.aliyun_captcha_scene_id && settings.aliyun_captcha_prefix">
      <button :id="aliyunButtonId" class="button secondary captcha-button" type="button" :disabled="busy || verified">
        <ShieldCheck :size="17" />{{ verified ? '安全验证已完成' : busy ? '正在验证' : '完成安全验证' }}
      </button>
      <div :id="aliyunElementId"></div>
    </template>
    <p v-if="error" class="field-error">{{ error }}</p>
  </div>
</template>
<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, onMounted, ref } from 'vue'
import { ShieldCheck } from 'lucide-vue-next'
import type { PublicLoginSettings } from '@shared/types'

interface TurnstileApi { render: (element: HTMLElement, options: Record<string, unknown>) => string; reset: (id?: string) => void; remove: (id?: string) => void }
interface TencentResult { ret: number; ticket?: string; randstr?: string }
interface TencentInstance { show: () => void; destroy?: () => void }
type TencentConstructor = new (...args: unknown[]) => TencentInstance
declare global { interface Window { turnstile?: TurnstileApi; onPluginTurnstileLoad?: () => void; TencentCaptcha?: TencentConstructor; TCaptchaGlobal?: boolean; AliyunCaptchaConfig?: Record<string, string>; initAliyunCaptcha?: (options: Record<string, unknown>) => void } }

const props = defineProps<{ settings: PublicLoginSettings }>()
const turnstileContainer = ref<HTMLElement | null>(null); const tencentContainer = ref<HTMLElement | null>(null)
const proof = ref<Record<string, string>>({}); const busy = ref(false); const error = ref(''); let widgetId: string | undefined; let tencentInstance: TencentInstance | null = null
const uid = Math.random().toString(36).slice(2, 10); const aliyunButtonId = 'aliyun-button-' + uid; const aliyunElementId = 'aliyun-element-' + uid
const enabled = computed(() => Boolean(props.settings.turnstile_enabled || props.settings.tencent_captcha_enabled || props.settings.aliyun_captcha_enabled))
const verified = computed(() => Object.keys(proof.value).length > 0)
function loadScript(src: string, marker: string): Promise<void> {
  const existing = document.querySelector('script[data-plugin-captcha="' + marker + '"]') as HTMLScriptElement | null
  if (existing) return new Promise((resolve, reject) => { if (existing.dataset.loaded === '1') resolve(); else { existing.addEventListener('load', () => resolve(), { once: true }); existing.addEventListener('error', () => reject(new Error('验证码脚本加载失败')), { once: true }) } })
  return new Promise((resolve, reject) => { const script = document.createElement('script'); script.src = src; script.async = true; script.dataset.pluginCaptcha = marker; script.onload = () => { script.dataset.loaded = '1'; resolve() }; script.onerror = () => reject(new Error('验证码脚本加载失败')); document.head.appendChild(script) })
}
async function initTurnstile() {
  await loadScript('https://challenges.cloudflare.com/turnstile/v0/api.js?render=explicit', 'turnstile')
  await nextTick()
  if (!window.turnstile || !turnstileContainer.value) throw new Error('Turnstile 不可用')
  widgetId = window.turnstile.render(turnstileContainer.value, { sitekey: props.settings.turnstile_site_key, size: 'flexible', callback: (token: string) => { proof.value = { turnstile_token: token }; error.value = '' }, 'expired-callback': () => { proof.value = {} }, 'error-callback': () => { error.value = '安全验证失败，请重试' } })
}
async function verifyTencent() {
  busy.value = true; error.value = ''
  try {
    const intl = props.settings.tencent_captcha_region === 'intl'
    await loadScript(intl ? 'https://ca.turing.captcha.qcloud.com/TJNCaptcha-global.js' : 'https://turing.captcha.qcloud.com/TJCaptcha.js', intl ? 'tencent-intl' : 'tencent-cn')
    const Constructor = window.TencentCaptcha
    if (!Constructor) throw new Error('腾讯验证码不可用')
    await new Promise<void>((resolve, reject) => {
      const callback = (result: TencentResult) => { if (result.ret === 0 && result.ticket && result.randstr) { proof.value = { tencent_captcha_ticket: result.ticket, tencent_captcha_randstr: result.randstr }; resolve() } else if (result.ret === 2) resolve(); else reject(new Error('安全验证未通过')) }
      const options = { userLanguage: 'zh-cn' }
      tencentInstance = intl && tencentContainer.value ? new Constructor(tencentContainer.value, props.settings.tencent_captcha_app_id as string, callback, options) : new Constructor(props.settings.tencent_captcha_app_id as string, callback, options)
      tencentInstance.show()
    })
  } catch (cause) { error.value = cause instanceof Error ? cause.message : '安全验证失败' } finally { busy.value = false }
}
async function initAliyun() {
  window.AliyunCaptchaConfig = { region: props.settings.aliyun_captcha_region === 'sgp' ? 'sgp' : 'cn', prefix: props.settings.aliyun_captcha_prefix as string }
  await loadScript('https://o.alicdn.com/captcha-frontend/aliyunCaptcha/AliyunCaptcha.js', 'aliyun')
  await nextTick()
  if (!window.initAliyunCaptcha) throw new Error('阿里云验证码不可用')
  window.initAliyunCaptcha({ SceneId: props.settings.aliyun_captcha_scene_id, prefix: props.settings.aliyun_captcha_prefix, mode: 'popup', element: '#' + aliyunElementId, button: '#' + aliyunButtonId, captchaVerifyCallback: (token: string) => { proof.value = { turnstile_token: token }; busy.value = false; return { captchaResult: true } }, onBizResultCallback: () => {}, getInstance: () => {}, slideStyle: { width: 320, height: 40 }, language: 'cn' })
  document.getElementById(aliyunButtonId)?.addEventListener('click', () => { busy.value = true })
}
function getProof(): Record<string, string> | null { return enabled.value && !verified.value ? null : proof.value }
function reset() { proof.value = {}; busy.value = false; if (widgetId) window.turnstile?.reset(widgetId) }
defineExpose({ getProof, reset, enabled, verified })
onMounted(async () => { try { if (props.settings.turnstile_enabled) await initTurnstile(); else if (props.settings.aliyun_captcha_enabled) await initAliyun() } catch (cause) { error.value = cause instanceof Error ? cause.message : '验证码初始化失败' } })
onBeforeUnmount(() => { if (widgetId) window.turnstile?.remove(widgetId); tencentInstance?.destroy?.() })
</script>
