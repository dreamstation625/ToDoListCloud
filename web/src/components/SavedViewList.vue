<script setup lang="ts">
/**
 * 保存视图列表。
 *
 * 点一项把它的条件整体套用为当前筛选；这也是「视图只存条件、
 * 不存结果」在界面上的体现——点开时查的是此刻的数据。
 */
import { ref } from 'vue'
import type { SavedView, ViewFilter } from '@/lib/types'
import { useViewsStore } from '@/stores/views'

defineProps<{
  activeId?: string
}>()

const emit = defineEmits<{
  (e: 'apply', filter: ViewFilter, id: string): void
}>()

const views = useViewsStore()
const renaming = ref('')
const newName = ref('')
const err = ref('')

async function rename(v: SavedView) {
  const name = newName.value.trim()
  if (!name) {
    renaming.value = ''
    return
  }
  try {
    await views.rename(v, name)
    renaming.value = ''
  } catch (e) {
    err.value = e instanceof Error ? e.message : '重命名失败'
  }
}

async function remove(v: SavedView) {
  if (!window.confirm(`删除视图「${v.name}」？只会删掉这组筛选条件，任务不受影响。`)) return
  try {
    await views.remove(v.id)
  } catch (e) {
    err.value = e instanceof Error ? e.message : '删除失败'
  }
}

function startRename(v: SavedView) {
  renaming.value = v.id
  newName.value = v.name
}

async function move(v: SavedView, delta: -1 | 1) {
  try {
    await views.move(v.id, delta)
  } catch (e) {
    err.value = e instanceof Error ? e.message : '调整顺序失败'
  }
}
</script>

<template>
  <section v-if="views.items.length" class="views">
    <header class="views-head">
      <span class="label">保存的视图</span>
    </header>

    <p v-if="err" class="err">{{ err }}</p>

    <ul class="list">
      <li v-for="(v, i) in views.items" :key="v.id" class="item">
        <form v-if="renaming === v.id" class="rename" @submit.prevent="rename(v)">
          <input
            v-model="newName"
            class="input tiny"
            type="text"
            maxlength="60"
            autofocus
            @keydown.esc="renaming = ''"
          />
        </form>

        <button v-else class="name" type="button" :title="v.name" @click="emit('apply', v.filter, v.id)">
          {{ v.name }}
        </button>

        <span class="tools">
          <button class="mini" type="button" title="上移" :disabled="i === 0" @click="move(v, -1)">
            ↑
          </button>
          <button
            class="mini"
            type="button"
            title="下移"
            :disabled="i === views.items.length - 1"
            @click="move(v, 1)"
          >
            ↓
          </button>
          <button class="mini" type="button" title="重命名" @click="startRename(v)">✎</button>
          <button class="mini" type="button" title="删除视图" @click="remove(v)">✕</button>
        </span>
      </li>
    </ul>
  </section>
</template>

<style scoped>
.views {
  display: flex;
  flex-direction: column;
  gap: 4px;
}

.views-head {
  padding: 0 10px;
}

.label {
  color: var(--text-faint);
  font-size: 11.5px;
  letter-spacing: 0.04em;
  text-transform: uppercase;
}

.list {
  display: flex;
  flex-direction: column;
  gap: 1px;
  margin: 0;
  padding: 0;
  list-style: none;
}

.item {
  display: flex;
  align-items: center;
  gap: 2px;
  padding: 0 4px 0 10px;
  border-radius: var(--radius-sm);
}

.item:hover {
  background: var(--bg-elevated);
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

.tools {
  display: flex;
  gap: 1px;
  opacity: 0;
}

.item:hover .tools {
  opacity: 1;
}

.mini {
  padding: 0 4px;
  background: transparent;
  border: none;
  border-radius: 3px;
  color: var(--text-faint);
  font-size: 11.5px;
  line-height: 18px;
}

.mini:hover:not(:disabled) {
  background: var(--bg);
  color: var(--text);
}

.mini:disabled {
  opacity: 0.3;
  cursor: default;
}

.rename {
  flex: 1;
}

.tiny {
  padding: 4px 6px;
  font-size: 12.5px;
}

.err {
  margin: 0 10px;
  color: var(--danger);
  font-size: 12px;
}
</style>