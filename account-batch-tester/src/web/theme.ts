import { readonly, ref } from 'vue'

export type ThemePreference = 'light' | 'dark' | 'system'
const storageKey = 'sub2api-plugin-theme'
const systemTheme = window.matchMedia('(prefers-color-scheme: dark)')
const preference = ref<ThemePreference>(readPreference())

function readPreference(): ThemePreference {
  try {
    const value = localStorage.getItem(storageKey)
    return value === 'light' || value === 'dark' ? value : 'system'
  } catch { return 'system' }
}

function applyTheme() {
  const dark = preference.value === 'dark' || (preference.value === 'system' && systemTheme.matches)
  document.documentElement.classList.toggle('dark', dark)
  document.documentElement.style.colorScheme = dark ? 'dark' : 'light'
}

function setTheme(value: ThemePreference) {
  preference.value = value
  // Storage may be blocked in private or embedded browsing; switching still works.
  try { localStorage.setItem(storageKey, value) } catch { /* Keep the preference in memory. */ }
  applyTheme()
}

applyTheme()
systemTheme.addEventListener('change', applyTheme)
window.addEventListener('storage', (event) => {
  if (event.key === storageKey || event.key === null) {
    preference.value = readPreference()
    applyTheme()
  }
})

export function useTheme() {
  return { preference: readonly(preference), setTheme }
}
