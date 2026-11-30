import { defineStore } from 'pinia'
import { api } from '@/api'
import type { LoginChallenge, PluginRole, SessionInfo, UpstreamUser } from '@shared/types'

export const useAuthStore = defineStore('auth', {
  state: () => ({ user: null as UpstreamUser | null, pluginRole: null as PluginRole | null, isAgent: false, checked: false }),
  getters: { authenticated: (state) => state.user !== null, isAdmin: (state) => state.pluginRole === 'admin' },
  actions: {
    applySession(session: SessionInfo) { this.user = session.user ?? null; this.pluginRole = session.plugin_role ?? null; this.isAgent = session.is_agent === true },
    async load() { const session = await api.me(); this.applySession(session); this.checked = true },
    async login(payload: Record<string, unknown>): Promise<LoginChallenge | null> {
      const result = await api.login(payload)
      if ('requires_2fa' in result) return result
      this.applySession(result); this.checked = true; return null
    },
    async login2FA(challengeId: string, code: string) { const result = await api.login2FA(challengeId, code); this.applySession(result); this.checked = true },
    async logout() { try { await api.logout() } finally { this.user = null; this.pluginRole = null; this.isAgent = false; this.checked = true } },
    expire() { this.user = null; this.pluginRole = null; this.isAgent = false; this.checked = true }
  }
})
