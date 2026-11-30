<script setup lang="ts">
/**
 * 任务详情呈现方式的切换按钮（右侧栏 ↔ 浮层）。
 *
 * 为什么单独做成组件而不是在两处各写一遍：
 * 这个按钮要出现在两个地方——侧栏模式下在列表标题行右侧，浮层模式下
 * 在面板自己的头部里。原因很实际：浮层打开时遮罩盖住了整页，标题行上
 * 那个按钮点不到，用户会以为「进了浮层就出不去」。两处渲染同一个组件，
 * 就不存在两份图标和两份文案走偏的问题。
 */
import type { DetailLayout } from '@/lib/detailLayout'

const props = defineProps<{ layout: DetailLayout }>()
const emit = defineEmits<{ (e: 'toggle'): void }>()
</script>

<template>
  <button
    class="layout-toggle"
    type="button"
    :aria-pressed="props.layout === 'modal'"
    :title="props.layout === 'modal' ? '改为右侧栏显示' : '改为浮层显示'"
    @click.stop="emit('toggle')"
  >
    <svg viewBox="0 0 16 16" width="14" height="14" aria-hidden="true">
      <!--
        图标画的是**点下去会变成什么**，和按钮文案保持同一套语义：
        当前是浮层时，图标显示「右侧有一块实心栏」＝侧栏的样子。
      -->
      <template v-if="props.layout === 'modal'">
        <rect x="1.5" y="2.5" width="13" height="11" rx="2.5" />
        <path d="M10 2.5v11" class="glyph-split" />
        <path d="M10 2.5h2a2.5 2.5 0 012.5 2.5v6a2.5 2.5 0 01-2.5 2.5h-2z" class="glyph-solid" />
      </template>
      <template v-else>
        <rect x="1.5" y="2.5" width="13" height="11" rx="2.5" />
        <rect x="4.5" y="5" width="7" height="6" rx="1.5" class="glyph-solid" />
      </template>
    </svg>
    <span>{{ props.layout === 'modal' ? '侧栏' : '浮层' }}</span>
  </button>
</template>

<style scoped>
.layout-toggle {
  display: inline-flex;
  flex: 0 0 auto;
  align-items: center;
  gap: 5px;
  padding: 5px 9px;
  background: transparent;
  border: 1px solid var(--border);
  border-radius: var(--radius-sm);
  color: var(--text-muted);
  font-size: var(--fs-xs);
  line-height: 1;
  transition:
    background-color var(--dur-fast) var(--ease),
    border-color var(--dur-fast) var(--ease),
    color var(--dur-fast) var(--ease);
}

.layout-toggle:hover {
  background: var(--bg-elevated);
  border-color: var(--border-strong);
  color: var(--text);
}

.layout-toggle svg {
  flex: 0 0 auto;
  fill: none;
  stroke: currentcolor;
  stroke-width: 1.2;
}

/* 图标里表示「详情」的那一块用实心，一眼能分出栏位在哪边 */
.layout-toggle .glyph-solid {
  fill: currentcolor;
  stroke: none;
  opacity: 0.55;
}

.layout-toggle .glyph-split {
  opacity: 0.5;
}
</style>