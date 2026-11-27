<script setup lang="ts">
import AppShell from '@/components/AppShell.vue'
</script>

<template>
  <AppShell>
    <header class="head">
      <h1>收件箱</h1>
    </header>

    <p class="hint">收件箱已在数据层建立，任务列表将在下一阶段接入。</p>
  </AppShell>
</template>

<style scoped>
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