<script setup lang="ts">
/**
 * 回收站。
 *
 * 恢复与彻底删除分开，且彻底删除要二次确认：前者可撤销，
 * 后者不可逆。界面上把「彻底删除」的危险色和确认文案都做实，
 * 是因为误点一次的代价是数据永久消失。
 */
import { computed, onMounted, ref } from 'vue'
import AppShell from '@/components/AppShell.vue'
import { api, buildQuery } from '@/lib/api'
import { formatInstant } from '@/lib/datetime'
import type { TrashedTask } from '@/lib/types'
import { useWorkbenchStore } from '@/stores/workbench'

const wb = useWorkbenchStore()

const items = ref<TrashedTask[]>([])
const total = ref(0)
const nextCursor = ref('')
const search = ref('')
const loading = ref(false)
const err = ref('')
const busy = ref('')

let timer: number | undefined

onMounted(async () => {
  await wb.loadProjects()
  await load()
})

async function load(more = false) {
  loading.value = true
  err.value = ''
  try {
    const q = buildQuery({
      search: search.value.trim(),
      limit: 50,
      cursor: more ? nextCursor.value : undefined,
    })
    const res = await api.get<{ items: TrashedTask[]; total: number; nextCursor?: string }>(
      `/api/v1/trash${q}`,
    )
    items.value = more ? [...items.value, ...(res.items ?? [])] : (res.items ?? [])
    total.value = res.total ?? 0
    nextCursor.value = res.nextCursor ?? ''
  } catch (e) {
    err.value = e instanceof Error ? e.message : '加载回收站失败'
  } finally {
    loading.value = false
  }
}

function onSearchInput() {
  window.clearTimeout(timer)
  timer = window.setTimeout(() => void load(), 250)
}

async function restore(t: TrashedTask) {
  busy.value = t.id
  err.value = ''
  try {
    await api.post(`/api/v1/trash/${t.id}/restore`)
    await load()
  } catch (e) {
    err.value = e instanceof Error ? e.message : '恢复失败'
  } finally {
    busy.value = ''
  }
}

async function purge(t: TrashedTask) {
  const extra = t.deletedByTask ? '\n（它的子任务会一并被彻底删除）' : ''
  if (!window.confirm(`彻底删除「${t.title}」？\n此操作不可撤销，附件也会被清理。${extra}`)) {
    return
  }
  busy.value = t.id
  err.value = ''
  try {
    await api.del(`/api/v1/trash/${t.id}`)
    await load()
  } catch (e) {
    err.value = e instanceof Error ? e.message : '彻底删除失败'
  } finally {
    busy.value = ''
  }
}

/**
 * 清空回收站。后端一次只清一批（200 条）并返回实际条数，
 * 这里循环调用直到返回 0，避免留下「点了清空却还剩一半」的疑惑。
 */
async function purgeAll() {
  if (!window.confirm('清空回收站？所有条目将被永久删除，不可撤销。')) return
  loading.value = true
  err.value = ''
  try {
    let removed = 0
    for (;;) {
      const res = await api.del<{ purged: number }>('/api/v1/trash')
      removed += res.purged ?? 0
      if (!res.purged) break
    }
    if (removed === 0) err.value = '回收站已经是空的。'
    await load()
  } catch (e) {
    err.value = e instanceof Error ? e.message : '清空失败'
  } finally {
    loading.value = false
  }
}

/** 随父任务一起进来的子任务用缩进和说明区分，避免看起来像独立删除的。 */
const roots = computed(() => items.value.filter((t) => !t.deletedByTask))
const orphans = computed(() => items.value.filter((t) => t.deletedByTask))

function projectName(t: TrashedTask): string {
  return t.projectName || wb.projectIndex.get(t.projectId)?.name || ''
}
</script>

<template>
  <AppShell>
    <header class="head">
      <div>
        <h1>回收站</h1>
        <p class="sub">删除的任务会先到这里，恢复后回到原项目。</p>
      </div>
      <button class="btn btn-ghost danger" type="button" :disabled="loading || !items.length" @click="purgeAll">
        清空回收站
      </button>
    </header>

    <input
      v-model="search"
      class="input search"
      type="search"
      placeholder="在回收站里搜索…"
      @input="onSearchInput"
    />

    <p v-if="err" class="alert alert-error">{{ err }}</p>

    <p v-if="!loading && !items.length" class="empty">回收站是空的。</p>

    <ul class="list">
      <li v-for="t in roots" :key="t.id" class="item" :class="{ busy: busy === t.id }">
        <div class="main">
          <div class="title">{{ t.title }}</div>
          <div class="meta">
            <span v-if="projectName(t)">{{ projectName(t) }}</span>
            <span>删除于 {{ formatInstant(t.deletedAt, wb.timeZone) }}</span>
          </div>
        </div>
        <div class="actions">
          <button class="btn btn-ghost sm" type="button" :disabled="busy === t.id" @click="restore(t)">
            恢复
          </button>
          <button class="btn btn-ghost sm danger" type="button" :disabled="busy === t.id" @click="purge(t)">
            彻底删除
          </button>
        </div>
      </li>
    </ul>

    <!-- 父任务不在本页时，子任务没有可依附的父行，单独列出来 -->
    <section v-if="orphans.length" class="group">
      <h2 class="group-title">随父任务删除的子任务 {{ orphans.length }}</h2>
      <ul class="list">
        <li v-for="t in orphans" :key="t.id" class="item sub">
          <div class="main">
            <div class="title">{{ t.title }}</div>
            <div class="meta">
              <span>随上级任务一起删除</span>
              <span>删除于 {{ formatInstant(t.deletedAt, wb.timeZone) }}</span>
            </div>
          </div>
          <div class="actions">
            <button class="btn btn-ghost sm" type="button" :disabled="busy === t.id" @click="restore(t)">
              恢复为顶层
            </button>
            <button class="btn btn-ghost sm danger" type="button" :disabled="busy === t.id" @click="purge(t)">
              彻底删除
            </button>
          </div>
        </li>
      </ul>
    </section>

    <button
      v-if="nextCursor"
      class="btn btn-ghost more"
      type="button"
      :disabled="loading"
      @click="load(true)"
    >
      加载更多
    </button>

    <p v-if="items.length" class="foot">共 {{ total }} 条</p>
  </AppShell>
</template>

<style scoped>
.head {
  display: flex;
  align-items: flex-start;
  justify-content: space-between;
  gap: 16px;
  margin-bottom: 16px;
}

h1 {
  margin: 0;
  font-size: 20px;
  font-weight: 600;
  letter-spacing: -0.02em;
}

.sub {
  margin: 2px 0 0;
  color: var(--text-faint);
  font-size: 13px;
}

.search {
  margin-bottom: 16px;
}

.list {
  display: flex;
  flex-direction: column;
  gap: 2px;
  margin: 0;
  padding: 0;
  list-style: none;
}

.item {
  display: flex;
  align-items: center;
  gap: 12px;
  padding: 9px 10px;
  border-radius: var(--radius-sm);
}

.item:hover {
  background: var(--bg-subtle);
}

.item.busy {
  opacity: 0.5;
}

.item.sub {
  padding-left: 26px;
}

.main {
  flex: 1;
  min-width: 0;
}

.title {
  overflow: hidden;
  color: var(--text);
  text-overflow: ellipsis;
  white-space: nowrap;
}

.meta {
  display: flex;
  flex-wrap: wrap;
  gap: 10px;
  color: var(--text-faint);
  font-size: 12px;
}

.actions {
  display: flex;
  flex: 0 0 auto;
  gap: 6px;
}

.sm {
  padding: 5px 10px;
  font-size: 12.5px;
}

.danger {
  color: var(--danger);
}

.danger:hover:not(:disabled) {
  background: var(--danger-soft);
}

.group {
  margin-top: 20px;
}

.group-title {
  margin: 0 0 4px;
  padding: 0 10px;
  color: var(--text-faint);
  font-size: 12px;
  font-weight: 500;
}

.more {
  width: 100%;
  margin-top: 10px;
}

.foot {
  margin-top: 12px;
  color: var(--text-faint);
  font-size: 12.5px;
  text-align: center;
}

.empty {
  padding: 50px 0;
  color: var(--text-muted);
  text-align: center;
}
</style>