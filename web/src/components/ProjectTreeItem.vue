<script setup lang="ts">
/**
 * 项目树的一个节点，递归渲染子项目。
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

function toggleCollapse(e: MouseEvent) {
  e.stopPropagation()
  collapsed.value = !collapsed.value
}
</script>

<template>
  <li>
    <div class="node" :class="{ on: activeId === node.id }" :style="{ paddingLeft: `${10 + depth * 14}px` }">
      <button
        v-if="hasChildren"
        class="twist"
        type="button"
        :aria-label="collapsed ? '展开' : '收起'"
        @click="toggleCollapse"
      >
        {{ collapsed ? '▸' : '▾' }}
      </button>
      <span v-else class="twist placeholder" />

      <button class="name" type="button" :title="node.name" @click="emit('select', node.id)">
        {{ node.name }}
      </button>

      <button
        v-if="!node.isInbox && depth < 2"
        class="add"
        type="button"
        title="在下面新建子项目"
        @click="emit('add-child', node.id)"
      >
        ＋
      </button>
    </div>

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
  </li>
</template>

<style scoped>
.node {
  display: flex;
  align-items: center;
  gap: 2px;
  padding-right: 6px;
  border-radius: var(--radius-sm);
}

.node:hover {
  background: var(--bg-elevated);
}

.node.on {
  background: var(--accent-soft);
}

.node.on .name {
  color: var(--accent);
  font-weight: 500;
}

.twist {
  flex: 0 0 auto;
  width: 14px;
  padding: 0;
  background: transparent;
  border: none;
  color: var(--text-faint);
  font-size: 9px;
}

.twist.placeholder {
  display: inline-block;
}

.name {
  flex: 1;
  overflow: hidden;
  padding: 7px 0;
  background: transparent;
  border: none;
  color: var(--text-muted);
  font-size: 13.5px;
  text-align: left;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.name:hover {
  color: var(--text);
}

.add {
  flex: 0 0 auto;
  padding: 0 5px;
  background: transparent;
  border: none;
  border-radius: 4px;
  color: var(--text-faint);
  font-size: 13px;
  opacity: 0;
}

.node:hover .add {
  opacity: 1;
}

.add:hover {
  background: var(--bg);
  color: var(--accent);
}

.children {
  margin: 0;
  padding: 0;
  list-style: none;
}
</style>