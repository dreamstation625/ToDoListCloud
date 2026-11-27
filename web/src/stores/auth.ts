import { defineStore } from 'pinia'
import { ref } from 'vue'
import { api, ApiError } from '@/lib/api'

export type Theme = 'light' | 'dark' | 'system'

export interface Preferences {
  timeZone: string
  theme: Theme
  ganttWarn: boolean
  overdueLimit: number
}

export interface Me {
  username: string
  preferences: Preferences
}

export const useAuthStore = defineStore('auth', () => {
  const user = ref<Me | null>(null)
  const loading = ref(false)
  /** 已尝试过读取身份。用于区分「未登录」和「还没查」。 */
  const resolved = ref(false)

  async function fetchMe(): Promise<void> {
    loading.value = true
    try {
      user.value = await api.get<Me>('/api/v1/me')
    } catch (err) {
      // 未登录是正常状态，不当作错误上报。
      if (err instanceof ApiError && err.status === 401) {
        user.value = null
      } else {
        throw err
      }
    } finally {
      loading.value = false
      resolved.value = true
    }
  }

  async function login(username: string, password: string): Promise<void> {
    await api.post('/api/v1/sessions', { username, password })
    await fetchMe()
  }

  async function logout(): Promise<void> {
    try {
      await api.del('/api/v1/sessions/current')
    } finally {
      user.value = null
      resolved.value = true
    }
  }

  async function updatePreferences(patch: Partial<Preferences>): Promise<void> {
    const updated = await api.patch<Preferences & { version: number }>(
      '/api/v1/preferences',
      patch,
    )
    if (user.value) {
      user.value.preferences = {
        timeZone: updated.timeZone,
        theme: updated.theme,
        ganttWarn: updated.ganttWarn,
        overdueLimit: updated.overdueLimit,
      }
    }
    applyTheme(updated.theme)
  }

  return { user, loading, resolved, fetchMe, login, logout, updatePreferences }
})

/** 把主题偏好落到 <html data-theme>。system 时跟随系统。 */
export function applyTheme(theme: Theme): void {
  const root = document.documentElement
  if (theme === 'system') {
    root.removeAttribute('data-theme')
  } else {
    root.setAttribute('data-theme', theme)
  }
}