<script setup lang="ts">
import { onMounted } from 'vue'
import { RouterView } from 'vue-router'
import { applyTheme, useAuthStore } from '@/stores/auth'

const auth = useAuthStore()

/**
 * 注册推送接收端。
 *
 * 注册本身不需要权限，也不需要用户点任何东西——只在真正
 * `pushManager.subscribe()` 时才弹授权框。所以这里无条件注册：
 * 用户之后在设置页点「开启本机推送」时，`navigator.serviceWorker.ready`
 * 才可能立刻拿到 registration；等到那时才注册会多一次网络往返，
 * 而 `ready` 的等待在某些浏览器上表现为「点了没反应」。
 *
 * 失败静默：注册不了说明浏览器不支持（或不是安全上下文，
 * 例如用 http 访问了局域网 IP）。此时推送用不了，但站内通知照常，
 * 弹一个错误框只会让人以为整个应用坏了。
 */
function registerServiceWorker() {
  if (!('serviceWorker' in navigator)) return
  window.addEventListener('load', () => {
    navigator.serviceWorker.register('/sw.js').catch(() => undefined)
  })
}

onMounted(async () => {
  // 首次加载时读取身份并应用主题，避免闪一下默认配色。
  if (!auth.resolved) {
    await auth.fetchMe().catch(() => undefined)
  }
  if (auth.user) {
    applyTheme(auth.user.preferences.theme)
    registerServiceWorker()
  }
})
</script>

<template>
  <RouterView />
</template>