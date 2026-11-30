<template>
  <div class="theme-select">
    <Sun v-if="preference === 'light'" :size="16" aria-hidden="true" />
    <Moon v-else-if="preference === 'dark'" :size="16" aria-hidden="true" />
    <Monitor v-else :size="16" aria-hidden="true" />
    <select aria-label="外观主题" :value="preference" @change="setTheme(($event.target as HTMLSelectElement).value as ThemePreference)">
      <option value="system">跟随系统</option>
      <option value="light">浅色模式</option>
      <option value="dark">黑夜模式</option>
    </select>
  </div>
</template>
<script setup lang="ts">
import { Monitor, Moon, Sun } from 'lucide-vue-next'
import { useTheme, type ThemePreference } from '@/theme'
const { preference, setTheme } = useTheme()
</script>
<style scoped>
.theme-select { position: relative; display: inline-flex; flex: 0 0 auto; color: var(--muted); }
.theme-select > svg { position: absolute; left: 11px; top: 50%; transform: translateY(-50%); pointer-events: none; }
.theme-select select { width: 132px; padding-left: 34px; font-size: 12px; cursor: pointer; }
</style>
