<template>
  <div class="app-shell">
    <aside class="sidebar" :class="{ open: menuOpen }">
      <div class="brand"><div class="brand-mark"><Activity :size="19" /></div><div><strong>账号批测</strong><span>Sidecar Console</span></div></div>
      <nav class="nav-list">
        <RouterLink to="/transparency" @click="menuOpen = false"><Activity :size="18" /><span>服务透明看板</span></RouterLink>
        <RouterLink v-if="auth.isAdmin" to="/accounts" @click="menuOpen = false"><ListChecks :size="18" /><span>账号测试</span></RouterLink>
        <RouterLink v-if="auth.isAdmin" to="/jobs" @click="menuOpen = false"><History :size="18" /><span>任务历史</span></RouterLink>
        <RouterLink v-if="auth.isAdmin" to="/agents" @click="menuOpen = false"><Users :size="18" /><span>业务代理</span></RouterLink>
        <RouterLink v-if="auth.isAdmin" to="/plus-usage" @click="menuOpen = false"><Gauge :size="18" /><span>Plus / Team 用量</span></RouterLink>
        <RouterLink v-if="auth.isAdmin" to="/operating-pricing" @click="menuOpen = false"><Coins :size="18" /><span>运营模型价格</span></RouterLink>
        <RouterLink v-if="!auth.isAdmin || auth.isAgent" to="/agent" @click="menuOpen = false"><BadgeDollarSign :size="18" /><span>代理看板</span></RouterLink>
      </nav>
      <div class="sidebar-theme"><span>外观</span><ThemeSelect /></div>
      <div class="sidebar-user">
        <div class="user-copy"><strong>{{ auth.user?.username || auth.user?.email }}</strong><span>{{ auth.user?.email }}</span></div>
        <button class="icon-button" type="button" title="退出登录" @click="handleLogout"><LogOut :size="17" /></button>
      </div>
    </aside>
    <div v-if="menuOpen" class="sidebar-scrim" @click="menuOpen = false"></div>
    <main class="main-area">
      <header class="mobile-header"><button class="icon-button" type="button" title="打开导航" @click="menuOpen = true"><Menu :size="20" /></button><strong>账号批测</strong><ThemeSelect /></header>
      <slot />
    </main>
  </div>
</template>
<script setup lang="ts">
import { ref } from 'vue'
import ThemeSelect from '@/components/ThemeSelect.vue'
import { useRouter, RouterLink } from 'vue-router'
import { Activity, BadgeDollarSign, Coins, Gauge, History, ListChecks, LogOut, Menu, Users } from 'lucide-vue-next'
import { useAuthStore } from '@/stores/auth'
const auth = useAuthStore(); const router = useRouter(); const menuOpen = ref(false)
async function handleLogout() { await auth.logout(); await router.push('/login') }
</script>
