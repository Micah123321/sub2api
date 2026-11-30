import { createPinia } from 'pinia'
import { createApp } from 'vue'
import App from '@/App.vue'
import { router } from '@/router'
import { useAuthStore } from '@/stores/auth'
import '@/styles.css'

const app = createApp(App)
const pinia = createPinia()
app.use(pinia)
app.use(router)
router.beforeEach(async (to) => {
  if (to.meta.anonymous) return
  const auth = useAuthStore(pinia)
  if (!auth.checked) {
    try { await auth.load() } catch { auth.expire() }
  }
  if (!to.meta.public && !auth.authenticated) return { name: 'login', query: { redirect: to.fullPath } }
  if (to.name === 'login' && auth.authenticated) return { name: auth.isAdmin ? 'accounts' : 'agent-portal' }
  if (auth.authenticated && to.meta.admin && !auth.isAdmin) return { name: 'agent-portal' }
  if (auth.authenticated && to.name === 'home') return { name: auth.isAdmin ? 'accounts' : 'agent-portal' }
})
window.addEventListener('plugin-auth-expired', () => { useAuthStore(pinia).expire(); if (!router.currentRoute.value.meta.anonymous) void router.push({ name: 'login' }) })
app.mount('#app')
