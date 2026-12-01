<script setup lang="ts">
import { onMounted } from 'vue'
import { RouterView } from 'vue-router'
import { applyTheme, useAuthStore } from '@/stores/auth'

/**
 * 页面切换的过渡为什么是「淡入 + 4px 上浮」而不是横向滑动：
 *
 * `AppShell` 是 `grid-template-columns: 240px minmax(0,1fr)` 的两列网格，
 * 侧边栏与内容区并排。若给整页做左右滑入，滑动的其实是「整块网格」，
 * 侧边栏会跟着一起横移——看起来像整个应用在漂，而不是内容在换。
 *
 * 4px 的纵向位移足够让「换了页」被眼睛捕捉到，又不会引起前庭不适。
 * 侧边栏在切页时保持静止，这本身就是「应用没变，只是内容变了」的暗示。
 */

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
  <!--
    路由过渡。

    mode="out-in" 而不是默认的并发：两个视图同时存在会各占一份网格，
    切换瞬间把内容区挤出桌面宽度。out-in 是「旧的先淡出、新的再淡入」，
    代价是总时长翻倍，所以单段只给 120ms。

    key 用 path 而不是 fullPath。
    试过 fullPath，但那样 `/tasks?project=a` → `?project=b` 会让整个
    视图**重新挂载**：滚动位置归零、数据重新拉一次、详情栏被关掉。
    换筛选条件是「同一个页面的局部变化」，不该付出重新挂载的代价。
    所以这里只在真正换页面（path 变）时过渡，query 变化由各视图
    自己处理。
  -->
  <RouterView v-slot="{ Component, route }">
    <Transition name="page" mode="out-in">
      <component :is="Component" :key="route.path" />
    </Transition>
  </RouterView>
</template>
