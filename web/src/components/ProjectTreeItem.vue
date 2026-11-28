<script setup lang="ts">
/**
 * 项目树的一个节点，递归渲染子项目。
 *
 * 只在悬停/选中时才浮出「新建子项目」按钮，但触屏设备永远没有
 * hover——所以用 @media (hover: none) 常驻显示，否则手机端无法建子项目。
 */
import { computed, ref } from 'vue'
import type { ProjectNode } from '@/lib/types'

const props = defineProps<{
  node: ProjectNode
  activeId?: string
  depth: number
}>()

const emit = defineEmits<{
  (e: 'select', id: string): void
  (e: 'add-child', parentId: string): void
  (e: 'changed'): void
}>()

const collapsed = ref(false)
const hasChildren = computed(() => Boolean(props.node.children?.length))
const on = computed(() => props.activeId === props.node.id)

function toggleCollapse(e: MouseEvent) {
  e.stopPropagation()
  collapsed.value = !collapsed.value
}
</script>

<template>
  <li>
    <div
      class="node"
      :class="{ on }"
      :style="{ paddingLeft: `${6 + depth * 13}px` }"
    >
      <button
        v-if="hasChildren"
        class="twist"
        type="button"
        :aria-label="collapsed ? '展开子项目' : '收起子项目'"
        :aria-expanded="!collapsed"
        @click="toggleCollapse"
      >
        <svg viewBox="0 0 10 10" width="9" height="9" aria-hidden="true" :class="{ fold: collapsed }">
          <path d="M2.4 3.6L5 6.4l2.6-2.8" />
        </svg>
      </button>
      <span v-else class="twist placeholder" aria-hidden="true" />

      <button class="name" type="button" :title="node.name" @click="emit('select', node.id)">
        {{ node.name }}
      </button>

      <button
        v-if="!node.isInbox && depth < 2"
        class="add"
        type="button"
        title="在下面新建子项目"
        aria-label="新建子项目"
        @click="emit('add-child', node.id)"
      >
        <svg viewBox="0 0 12 12" width="11" height="11" aria-hidden="true">
          <path d="M6 2.6v6.8M2.6 6h6.8" />
        </svg>
      </button>
    </div>

    <Transition name="fold">
      <ul v-if="hasChildren && !collapsed" class="children">
        <ProjectTreeItem
          v-for="c in node.children"
          :key="c.id"
          :node="c"
          :active-id="activeId"
          :depth="depth + 1"
          @select="(id) => emit('select', id)"
          @add-child="(id) => emit('add-child', id)"
          @changed="emit('changed')"
        />
      </ul>
    </Transition>
  </li>
</template>

<style scoped>
.node {
  display: flex;
  align-items: center;
  gap: 4px;
  padding-right: 4px;
  border-radius: var(--radius-sm);
  transition: background-color var(--dur-fast) var(--ease);
}

.node:hover {
  background: hsl(220 14% 13% / 4%);
}

.node.on {
  background: var(--bg-elevated);
  box-shadow: var(--shadow-xs);
}

.node.on .name {
  color: var(--accent);
  font-weight: 550;
}

.twist {
  display: grid;
  flex: 0 0 auto;
  place-items: center;
  width: 16px;
  height: 16px;
  padding: 0;
  background: transparent;
  border: none;
  border-radius: var(--radius-xs);
  color: var(--text-ghost);
}

.twist svg {
  fill: none;
  stroke: currentColor;
  stroke-linecap: round;
  stroke-linejoin: round;
  stroke-width: 1.5;
  transition: transform var(--dur-fast) var(--ease);
}

/* 折叠时箭头转 -90°，与子项的展开收起是同一个动作 */
.twist svg.fold {
  transform: rotate(-90deg);
}

.twist:hover {
  background: hsl(220 14% 13% / 6%);
  color: var(--text);
}

.twist.placeholder {
  display: inline-block;
}

.name {
  flex: 1;
  overflow: hidden;
  padding: 6px 0;
  background: transparent;
  border: none;
  color: var(--text-muted);
  font-size: var(--fs-base);
  text-align: left;
  text-overflow: ellipsis;
  white-space: nowrap;
  transition: color var(--dur-fast) var(--ease);
}

.name:hover {
  color: var(--text);
}

.add {
  display: grid;
  flex: 0 0 auto;
  place-items: center;
  width: 18px;
  height: 18px;
  padding: 0;
  background: transparent;
  border: none;
  border-radius: var(--radius-xs);
  color: var(--text-ghost);
  opacity: 0;
  transition:
    opacity var(--dur-fast) var(--ease),
    color var(--dur-fast) var(--ease),
    transform var(--dur) var(--ease-spring);
}

.add svg {
  fill: none;
  stroke: currentColor;
  stroke-linecap: round;
  stroke-width: 1.6;
}

.node:hover .add,
.add:focus-visible {
  opacity: 1;
}

.add:hover {
  color: var(--accent);
  transform: rotate(90deg);
}

/* 触屏没有 hover，按钮必须常驻 */
@media (hover: none) {
  .add {
    opacity: 0.55;
  }
}

.children {
  margin: 0;
  padding: 0;
  list-style: none;
}

/* 子项用一条极细的竖线串起来（靠左边框），层级关系一眼可见，
   也不需要再加深缩 */
.children {
  margin-left: 12px;
  padding-left: 2px;
  border-left: 1px solid var(--hairline);
}

.fold-enter-active,
.fold-leave-active {
  overflow: hidden;
  transition:
    opacity var(--dur-fast) var(--ease),
    transform var(--dur-fast) var(--ease);
}

.fold-enter-from,
.fold-leave-to {
  opacity: 0;
  transform: translateY(-3px);
}
</style>