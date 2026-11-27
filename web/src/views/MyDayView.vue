<script setup lang="ts">
import AppShell from '@/components/AppShell.vue'
</script>

<template>
  <AppShell>
    <header class="head">
      <h1>我的一天</h1>
    </header>

    <p class="hint">任务列表尚未接入。当前版本已具备账号、会话与偏好设置。</p>
  </AppShell>
</template>

<style scoped>
.head {
  margin-bottom: 8px;
}

h1 {
  margin: 0;
  font-size: 20px;
  font-weight: 600;
  letter-spacing: -0.02em;
}

.hint {
  color: var(--text-muted);
  font-size: 13.5px;
}
</style>