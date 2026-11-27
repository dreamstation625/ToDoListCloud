<script setup lang="ts">
import { onMounted } from 'vue'
import { RouterView } from 'vue-router'
import { applyTheme, useAuthStore } from '@/stores/auth'

const auth = useAuthStore()

onMounted(async () => {
  // 首次加载时读取身份并应用主题，避免闪一下默认配色。
  if (!auth.resolved) {
    await auth.fetchMe().catch(() => undefined)
  }
  if (auth.user) {
    applyTheme(auth.user.preferences.theme)
  }
})
</script>

<template>
  <RouterView />
</template>