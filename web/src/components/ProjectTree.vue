<script setup lang="ts">
/**
 * 项目树。
 *
 * 用递归组件渲染任意层级。层级上限是三级（业务规则），
 * 但组件本身不设限——限制在服务端，前端再判一次只会产生
 * 「界面允许建、保存却失败」的割裂。
 */
import { ref } from 'vue'
import { api } from '@/lib/api'
import { useWorkbenchStore } from '@/stores/workbench'
import ProjectTreeItem from './ProjectTreeItem.vue'

const wb = useWorkbenchStore()

const creating = ref(false)
const newName = ref('')
const parentID = ref<string | null>(null)
const err = ref('')

function select(id: string | null) {
  wb.setFilter({ ...wb.filter, projectId: id ?? undefined, includeSubprojects: id ? true : undefined })
  wb.loadTasks()
}

function startCreate(parent: string | null) {
  creating.value = true
  parentID.value = parent
  newName.value = ''
  err.value = ''
}

async function submitCreate() {
  const name = newName.value.trim()
  if (!name) return
  try {
    await api.post('/api/v1/projects', { name, parentId: parentID.value })
    creating.value = false
    await wb.loadProjects(true)
  } catch (e) {
    err.value = e instanceof Error ? e.message : '新建项目失败'
  }
}

function onProjectsChanged() {
  void wb.loadProjects(true)
}

defineExpose({ startCreate })
</script>

<template>
  <section class="tree">
    <header class="tree-head">
      <span class="eyebrow">项目</span>
      <button class="add-root" type="button" title="新建根级项目" aria-label="新建项目" @click="startCreate(null)">
        <svg viewBox="0 0 14 14" width="13" height="13" aria-hidden="true">
          <path d="M7 2.8v8.4M2.8 7h8.4" />
        </svg>
      </button>
    </header>

    <button class="node all" type="button" :class="{ on: !wb.filter.projectId }" @click="select(null)">
      <svg class="glyph" viewBox="0 0 14 14" width="13" height="13" aria-hidden="true">
        <path d="M2 4.2h10M2 7h10M2 9.8h6.4" />
      </svg>
      <span class="label">全部任务</span>
    </button>

    <ul class="list">
      <ProjectTreeItem
        v-for="p in wb.projects"
        :key="p.id"
        :node="p"
        :active-id="wb.filter.projectId"
        :depth="0"
        @select="select"
        @add-child="startCreate"
        @changed="onProjectsChanged"
      />
    </ul>

    <Transition name="expand">
      <form v-if="creating" class="create" @submit.prevent="submitCreate">
        <input
          v-model="newName"
          class="input tiny"
          type="text"
          maxlength="100"
          placeholder="项目名称，回车保存"
          aria-label="项目名称"
          autofocus
          @keydown.esc="creating = false"
        />
        <p v-if="err" class="err">{{ err }}</p>
      </form>
    </Transition>
  </section>
</template>

<style scoped>
.tree {
  display: flex;
  flex-direction: column;
  gap: 2px;
}

.tree-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  padding: 0 10px;
  margin-bottom: var(--sp-2);
}

.add-root {
  display: grid;
  place-items: center;
  width: 20px;
  height: 20px;
  padding: 0;
  background: transparent;
  border: none;
  border-radius: var(--radius-xs);
  color: var(--text-ghost);
  transition:
    background-color var(--dur-fast) var(--ease),
    color var(--dur-fast) var(--ease),
    transform var(--dur) var(--ease-spring);
}

.add-root svg {
  fill: none;
  stroke: currentColor;
  stroke-linecap: round;
  stroke-width: 1.5;
}

.add-root:hover {
  background: var(--bg-elevated);
  color: var(--accent);
  transform: rotate(90deg);
}

.node {
  display: flex;
  align-items: center;
  gap: 7px;
  width: 100%;
  padding: 7px 10px;
  background: transparent;
  border: none;
  border-radius: var(--radius-sm);
  color: var(--text-muted);
  font-size: var(--fs-base);
  text-align: left;
  transition:
    background-color var(--dur-fast) var(--ease),
    color var(--dur-fast) var(--ease);
}

.node .glyph {
  flex: 0 0 auto;
  color: var(--text-ghost);
  fill: none;
  stroke: currentColor;
  stroke-linecap: round;
  stroke-width: 1.4;
  transition: color var(--dur-fast) var(--ease);
}

.node:hover {
  background: hsl(220 14% 13% / 4%);
  color: var(--text);
}

.node:hover .glyph {
  color: var(--text-faint);
}

.node.on {
  background: var(--bg-elevated);
  box-shadow: var(--shadow-xs);
  color: var(--accent);
  font-weight: 550;
}

.node.on .glyph {
  color: var(--accent);
}

.label {
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.list {
  display: flex;
  flex-direction: column;
  gap: 1px;
  margin: 0;
  padding: 0;
  list-style: none;
}

.create {
  padding: var(--sp-1) 10px 0;
}

.tiny {
  padding: 6px 9px;
  font-size: var(--fs-sm);
}

.err {
  margin: var(--sp-1) 0 0;
  color: var(--danger);
  font-size: var(--fs-xs);
}

.expand-enter-active,
.expand-leave-active {
  transition:
    opacity var(--dur-fast) var(--ease),
    transform var(--dur-fast) var(--ease);
}

.expand-enter-from,
.expand-leave-to {
  opacity: 0;
  transform: translateY(-4px);
}
</style>