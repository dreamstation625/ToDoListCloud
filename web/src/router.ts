import { createRouter, createWebHistory } from 'vue-router'
import { useAuthStore } from '@/stores/auth'

export const router = createRouter({
  history: createWebHistory(),
  routes: [
    {
      path: '/login',
      name: 'login',
      component: () => import('@/views/LoginView.vue'),
      meta: { public: true },
    },
    {
      path: '/',
      name: 'my-day',
      component: () => import('@/views/MyDayView.vue'),
    },
    {
      path: '/inbox',
      name: 'inbox',
      component: () => import('@/views/InboxView.vue'),
    },
    {
      path: '/settings',
      name: 'settings',
      component: () => import('@/views/SettingsView.vue'),
    },
    {
      path: '/:pathMatch(.*)*',
      name: 'not-found',
      component: () => import('@/views/NotFoundView.vue'),
    },
  ],
})

/** 未登录访问受保护页面时跳转登录，登录后回跳原地址。 */
router.beforeEach(async (to) => {
  const auth = useAuthStore()
  if (!auth.resolved) {
    await auth.fetchMe().catch(() => undefined)
  }

  if (to.meta.public) {
    // 已登录再访问登录页，直接回首页。
    if (auth.user && to.name === 'login') return { name: 'my-day' }
    return true
  }

  if (!auth.user) {
    return { name: 'login', query: { next: to.fullPath } }
  }
  return true
})