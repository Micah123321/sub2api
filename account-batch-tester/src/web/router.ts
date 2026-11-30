import { createRouter, createWebHistory } from 'vue-router'
import AgentPortalView from '@/views/AgentPortalView.vue'
import LoginView from '@/views/LoginView.vue'

export const router = createRouter({
  history: createWebHistory(),
  routes: [
    { path: '/pricing', name: 'public-pricing', component: () => import('@/views/PublicPricingView.vue'), meta: { public: true, anonymous: true } },
    { path: '/transparency', name: 'public-transparency', component: () => import('@/views/PublicTransparencyView.vue'), meta: { public: true, anonymous: true } },
    { path: '/login', name: 'login', component: LoginView, meta: { public: true } },
    { path: '/', name: 'home', redirect: '/accounts' },
    { path: '/accounts', name: 'accounts', component: () => import('@/views/AccountsView.vue'), meta: { admin: true } },
    { path: '/jobs', name: 'jobs', component: () => import('@/views/HistoryView.vue'), meta: { admin: true } },
    { path: '/jobs/:id', name: 'job-detail', component: () => import('@/views/JobDetailView.vue'), meta: { admin: true } },
    { path: '/agents', name: 'agents', component: () => import('@/views/AgentAdminView.vue'), meta: { admin: true } },
    { path: '/plus-usage', name: 'plus-usage', component: () => import('@/views/PlusUsageView.vue'), meta: { admin: true } },
    { path: '/operating-pricing', name: 'operating-pricing', component: () => import('@/views/OperatingPricingView.vue'), meta: { admin: true } },
    { path: '/agents/:id', name: 'agent-bindings', component: () => import('@/views/AgentBindingsView.vue'), meta: { admin: true } },
    { path: '/agent', name: 'agent-portal', component: AgentPortalView },
    { path: '/:pathMatch(.*)*', redirect: '/accounts' }
  ]
})
