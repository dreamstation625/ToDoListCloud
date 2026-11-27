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
      <span class="label">项目</span>
      <button class="mini" type="button" title="新建根级项目" @click="startCreate(null)">＋</button>
    </header>

    <button class="node all" type="button" :class="{ on: !wb.filter.projectId }" @click="select(null)">
      全部任务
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

    <form v-if="creating" class="create" @submit.prevent="submitCreate">
      <input
        v-model="newName"
        class="input tiny"
        type="text"
        maxlength="100"
        placeholder="项目名称，回车保存"
        autofocus
        @keydown.esc="creating = false"
      />
      <p v-if="err" class="err">{{ err }}</p>
    </form>
  </section>
</template>

<style scoped>
.tree {
  display: flex;
  flex-direction: column;
  gap: 4px;
}

.tree-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  padding: 0 10px;
}

.label {
  color: var(--text-faint);
  font-size: 11.5px;
  letter-spacing: 0.04em;
  text-transform: uppercase;
}

.mini {
  padding: 0 6px;
  background: transparent;
  border: none;
  border-radius: 4px;
  color: var(--text-faint);
  font-size: 14px;
  line-height: 20px;
}

.mini:hover {
  background: var(--bg-elevated);
  color: var(--text);
}

.all {
  padding: 7px 10px;
  background: transparent;
  border: none;
  border-radius: var(--radius-sm);
  color: var(--text-muted);
  font-size: 13.5px;
  text-align: left;
}

.all:hover {
  background: var(--bg-elevated);
  color: var(--text);
}

.all.on {
  background: var(--accent-soft);
  color: var(--accent);
  font-weight: 500;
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
  padding: 4px 10px;
}

.tiny {
  padding: 5px 8px;
  font-size: 12.5px;
}

.err {
  margin: 4px 0 0;
  color: var(--danger);
  font-size: 12px;
}
</style>