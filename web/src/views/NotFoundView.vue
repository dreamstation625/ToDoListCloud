<script setup lang="ts">
/**
 * 404。
 *
 * 这一页最容易被忽略，但它往往出现在「用户点了一个过期链接」
 * 的场景里——此时他手上没有上下文，页面必须自己解释清楚并把
 * 出口放得足够显眼。
 */
import { RouterLink } from 'vue-router'
import AppShell from '@/components/AppShell.vue'
</script>

<template>
  <AppShell>
    <div class="wrap anim-fade-rise">
      <p class="code" aria-hidden="true">404</p>
      <h1 class="display">这里没有东西</h1>
      <p class="hint">
        这个地址可能已经失效，或者任务被删除了。回到「我的一天」继续吧。
      </p>
      <RouterLink class="btn" to="/">返回我的一天</RouterLink>
    </div>
  </AppShell>
</template>

<style scoped>
.wrap {
  display: flex;
  flex-direction: column;
  align-items: flex-start;
  gap: var(--sp-3);
  max-width: 460px;
  padding: var(--sp-16) 0;
}

/* 大号的 404 用极细字重 + 极淡颜色，作为背景装饰而非主体 */
.code {
  margin: 0;
  color: var(--text-ghost);
  font-family: var(--font-display);
  font-size: 72px;
  font-weight: 400;
  letter-spacing: -0.05em;
  line-height: 0.9;
  opacity: 0.5;
}

h1 {
  margin: 0;
}

.hint {
  max-width: 36ch;
  margin-bottom: var(--sp-3);
  color: var(--text-muted);
  font-size: var(--fs-md);
  line-height: 1.7;
}

@media (max-width: 640px) {
  .wrap {
    padding: var(--sp-10) 0;
  }

  .code {
    font-size: 56px;
  }
}
</style>