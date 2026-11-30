<template>
  <main class="login-page">
    <div class="login-theme"><ThemeSelect /></div>
    <section class="login-panel">
      <div class="login-brand"><div class="brand-mark large"><Activity :size="23" /></div><div><h1>账号批量测试</h1><p>管理员登录</p></div></div>
      <form v-if="!challenge" class="login-form" @submit.prevent="submitLogin">
        <label class="field"><span>邮箱</span><div class="input-with-icon"><Mail :size="17" /><input v-model.trim="form.email" type="email" autocomplete="email" required autofocus /></div></label>
        <label class="field"><span>密码</span><div class="input-with-icon"><LockKeyhole :size="17" /><input v-model="form.password" :type="showPassword ? 'text' : 'password'" autocomplete="current-password" required /><button class="input-action" type="button" :title="showPassword ? '隐藏密码' : '显示密码'" @click="showPassword = !showPassword"><EyeOff v-if="showPassword" :size="17"/><Eye v-else :size="17"/></button></div></label>
        <CaptchaGate v-if="settings" ref="captcha" :settings="settings" />
        <p v-if="error" class="alert error-alert"><CircleAlert :size="17" />{{ error }}</p>
        <button class="button primary wide" type="submit" :disabled="loading || !settings"><LoaderCircle v-if="loading" class="spin" :size="18"/><LogIn v-else :size="18"/>{{ loading ? '正在登录' : '登录' }}</button>
      </form>
      <form v-else class="login-form" @submit.prevent="submit2FA">
        <button class="back-link" type="button" @click="challenge = null; code = ''; error = ''"><ArrowLeft :size="16"/>返回</button>
        <div class="two-factor-heading"><ShieldCheck :size="26"/><h2>二次验证</h2><p>{{ challenge.user_email_masked || form.email }}</p></div>
        <label class="field"><span>6 位动态验证码</span><input v-model="code" class="totp-input" inputmode="numeric" autocomplete="one-time-code" maxlength="6" pattern="[0-9]{6}" required autofocus /></label>
        <p v-if="error" class="alert error-alert"><CircleAlert :size="17" />{{ error }}</p>
        <button class="button primary wide" type="submit" :disabled="loading || code.length !== 6"><LoaderCircle v-if="loading" class="spin" :size="18"/><ShieldCheck v-else :size="18"/>{{ loading ? '正在验证' : '验证并登录' }}</button>
      </form>
    </section>
  </main>
</template>
<script setup lang="ts">
import ThemeSelect from '@/components/ThemeSelect.vue'
import { onMounted, reactive, ref } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { Activity, ArrowLeft, CircleAlert, Eye, EyeOff, LoaderCircle, LockKeyhole, LogIn, Mail, ShieldCheck } from 'lucide-vue-next'
import type { LoginChallenge, PublicLoginSettings } from '@shared/types'
import { api, ApiError } from '@/api'
import CaptchaGate from '@/components/CaptchaGate.vue'
import { useAuthStore } from '@/stores/auth'
const auth = useAuthStore(); const router = useRouter(); const route = useRoute()
const form = reactive({ email: '', password: '' }); const settings = ref<PublicLoginSettings | null>(null); const captcha = ref<InstanceType<typeof CaptchaGate> | null>(null)
const challenge = ref<LoginChallenge | null>(null); const code = ref(''); const loading = ref(false); const showPassword = ref(false); const error = ref('')
onMounted(async () => { try { settings.value = await api.loginConfig() } catch (cause) { error.value = messageOf(cause) } })
function messageOf(cause: unknown) { return cause instanceof ApiError || cause instanceof Error ? cause.message : '请求失败' }
async function submitLogin() {
  error.value = ''; const proof = captcha.value?.getProof() ?? {}
  if (captcha.value?.enabled && !captcha.value?.verified) { error.value = '请先完成安全验证'; return }
  loading.value = true
  try { challenge.value = await auth.login({ ...form, ...proof }); if (!challenge.value) await router.push(String(route.query.redirect || '/accounts')) }
  catch (cause) { error.value = messageOf(cause); captcha.value?.reset() } finally { loading.value = false }
}
async function submit2FA() { if (!challenge.value) return; error.value = ''; loading.value = true; try { await auth.login2FA(challenge.value.challenge_id, code.value); await router.push(String(route.query.redirect || '/accounts')) } catch (cause) { error.value = messageOf(cause); code.value = '' } finally { loading.value = false } }
</script>
