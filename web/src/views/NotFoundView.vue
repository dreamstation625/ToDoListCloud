<script setup lang="ts">
import { RouterLink } from 'vue-router'
import AppShell from '@/components/AppShell.vue'
</script>

<template>
  <AppShell>
    <h1>页面不存在</h1>
    <p class="hint">
      <RouterLink to="/">返回我的一天</RouterLink>
    </p>
  </AppShell>
</template>

<style scoped>
h1 {
  margin: 0 0 8px;
  font-size: 20px;
  font-weight: 600;
}

.hint {
  color: var(--text-muted);
  font-size: 13.5px;
}
</style>