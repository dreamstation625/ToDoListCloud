import { createRouter, createWebHistory } from 'vue-router'
import { useAuthStore } from '@/stores/auth'
import { useSetupStore } from '@/stores/setup'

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
      path: '/tasks',
      name: 'tasks',
      component: () => import('@/views/WorkbenchView.vue'),
    },
    {
      path: '/inbox',
      // 收件箱就是「全部任务」按收件箱项目过滤，复用同一个视图，
      // 避免两份几乎相同的任务列表逻辑各自演化。
      redirect: '/tasks',
    },
    {
      path: '/gantt',
      name: 'gantt',
      component: () => import('@/views/GanttView.vue'),
    },
    {
      path: '/calendar',
      name: 'calendar',
      component: () => import('@/views/CalendarView.vue'),
    },
    {
      path: '/stats',
      name: 'stats',
      component: () => import('@/views/StatsView.vue'),
    },
    {
      path: '/backups',
      name: 'backups',
      component: () => import('@/views/BackupsView.vue'),
    },
    {
      path: '/trash',
      name: 'trash',
      component: () => import('@/views/TrashView.vue'),
    },
    {
      path: '/settings',
      name: 'settings',
      component: () => import('@/views/SettingsView.vue'),
    },
    {
      path: '/notifications',
      name: 'notifications',
      component: () => import('@/views/NotificationsView.vue'),
    },
    {
      path: '/:pathMatch(.*)*',
      name: 'not-found',
      component: () => import('@/views/NotFoundView.vue'),
    },
  ],
})

/**
 * 未登录访问受保护页面时跳转登录，登录后回跳原地址。
 *
 * 首启实例（还没有账号）一律先落到登录页——那里会自动变成
 * 「创建账号」形态。不做这一步的话，用户打开 `/` 会看到一屏
 * 加载中的空壳再被弹走，而实际上他连账号都还没有。
 */
router.beforeEach(async (to) => {
  const auth = useAuthStore()
  const setup = useSetupStore()

  if (!auth.resolved) {
    await auth.fetchMe().catch(() => undefined)
  }

  // 只查一次。注意这里不 catch 成「已初始化」——查不到状态时
  // 宁可当作需要设置（登录页会据此显示创建表单，提交时服务端
  // 会用 409 纠正），也不要让一个还没建号的实例直接把用户放去
  // 访问主界面然后全部 401。
  if (setup.needsSetup === null) {
    await setup.load().catch(() => setup.markConfigured())
  }

  // 还没建号：无论要去哪，都去登录页（它此时是设置页）。
  if (setup.needsSetup === true) {
    if (to.name === 'login') return true
    return { name: 'login' }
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