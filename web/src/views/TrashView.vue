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
    <div class="tbody">
    <header class="head">
      <div class="head-main">
        <p class="eyebrow">回收站</p>
        <h1 class="display">已删除</h1>
        <p class="sub">删除的任务会先进入这里。</p>
      </div>
      <!-- 空的时候不显示。
           留一个 disabled 的红框在那儿，等于在最显眼的位置挂一句
           「你不能这么做」——既没有信息量，又让空页面看着像出错了。
           有东西可清才出现，且是描边而非实心：这是不可逆操作，
           不该长得比页面标题更吸引人。 -->
      <button
        v-if="items.length"
        class="btn btn-ghost danger sm"
        type="button"
        :disabled="loading"
        @click="purgeAll"
      >
        清空回收站
      </button>
    </header>

    <label class="searchbar">
      <svg viewBox="0 0 16 16" width="14" height="14" aria-hidden="true">
        <circle cx="7.1" cy="7.1" r="4.4" />
        <path d="M10.5 10.5l3 3" />
      </svg>
      <input
        v-model="search"
        class="input bare"
        type="search"
        placeholder="在回收站里搜索"
        aria-label="在回收站里搜索"
        @input="onSearchInput"
      />
    </label>

    <p v-if="err" class="alert alert-error">{{ err }}</p>

    <!-- 空状态：这一页的空不等于「没数据」，要解释为什么这里会空 -->
    <div v-if="!loading && !items.length" class="empty anim-fade-rise">
      <svg class="empty-mark" viewBox="0 0 48 48" width="44" height="44" aria-hidden="true">
        <path d="M9.5 14h29" />
        <path d="M19 14v-3.2a2 2 0 0 1 2-2h6a2 2 0 0 1 2 2V14" />
        <path d="M13 14l1.6 22.4A2.6 2.6 0 0 0 17.2 39h13.6a2.6 2.6 0 0 0 2.6-2.6L35 14" />
        <path d="M20 21.5v10M28 21.5v10" class="faint" />
      </svg>
      <p class="empty-title">回收站是空的</p>
      <p class="empty-hint">删除的任务会保留一段时间，期间可以恢复。</p>
    </div>

    <TransitionGroup v-if="roots.length" name="row" tag="ul" class="list">
      <li v-for="t in roots" :key="t.id" class="item" :class="{ busy: busy === t.id }">
        <div class="main">
          <p class="title">{{ t.title }}</p>
          <p class="meta">
            <span v-if="projectName(t)" class="meta-item">{{ projectName(t) }}</span>
            <span class="meta-item">删除于 {{ formatInstant(t.deletedAt, wb.timeZone) }}</span>
          </p>
        </div>
        <div class="actions">
          <button class="btn btn-ghost sm" type="button" :disabled="busy === t.id" @click="restore(t)">
            {{ busy === t.id ? '处理中…' : '恢复' }}
          </button>
          <button class="btn btn-ghost sm danger" type="button" :disabled="busy === t.id" @click="purge(t)">
            彻底删除
          </button>
        </div>
      </li>
    </TransitionGroup>

    <!-- 父任务不在本页时，子任务没有可依附的父行，单独列出来 -->
    <section v-if="orphans.length" class="group">
      <h2 class="group-title">随父任务删除的子任务 · {{ orphans.length }}</h2>
      <ul class="list">
        <li v-for="t in orphans" :key="t.id" class="item sub" :class="{ busy: busy === t.id }">
          <div class="main">
            <p class="title">{{ t.title }}</p>
            <p class="meta">
              <span class="meta-item">随上级任务一起删除</span>
              <span class="meta-item">删除于 {{ formatInstant(t.deletedAt, wb.timeZone) }}</span>
            </p>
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
      {{ loading ? '加载中…' : '加载更多' }}
    </button>

    <!-- 计数放右侧与列表左边缘对齐，而不是居中。
         这一页是单列清单，居中会正好落在「标题」和「操作按钮」之间
         那片空地上，看起来像一个孤立的数字。 -->
    <p v-if="items.length" class="foot">共 {{ total }} 条</p>
    </div>
  </AppShell>
</template>

<style scoped>
/* 整页收在 760px。
   回收站是列表页，每行只有「标题 + 元信息 …… 恢复 / 彻底删除」。
   铺满 1180px 时标题在最左、按钮在最右，中间隔了近一千像素，
   用户要点「彻底删除」得先把视线横穿整屏去找——既慢又容易点错行。

   margin: 0 auto 是必须的：只写 max-width 的话这 760px 会贴着
   .content-inner 的左边缘站住，右边空出 380px（实测 1440 宽下左留白
   40px、右留白 380px），和左右各 40px 的其它页面一比就成了「没对齐」。
   收窄是为了缩短视线距离，靠左却会让它看起来像布局坏了。 */
.tbody {
  max-width: 760px;
  margin: 0 auto;
}

.head {
  display: flex;
  align-items: flex-start;
  justify-content: space-between;
  gap: var(--sp-4);
  margin-bottom: var(--sp-5);
}

/* 窄屏下标题与按钮上下排。
   390px 里「已删除」这个标题被按钮挤到只剩一半宽时会折行，
   而这是页面上最大的一个字，折行看着像排版事故。 */
@media (max-width: 640px) {
  .head {
    flex-direction: column;
    align-items: stretch;
    gap: var(--sp-3);
  }
}

.head-main {
  min-width: 0;
}

.head .eyebrow {
  margin-bottom: 6px;
}

h1 {
  margin: 0;
}

.sub {
  margin-top: 6px;
  color: var(--text-faint);
  font-size: var(--fs-base);
}

/* -------------------------------- 搜索条 -------------------------------- */

.searchbar {
  display: flex;
  align-items: center;
  gap: 7px;
  margin-bottom: var(--sp-4);
  padding: 0 12px;
  background: var(--bg-elevated);
  border: 1px solid var(--border);
  border-radius: var(--radius);
  box-shadow: var(--shadow-xs);
  transition:
    border-color var(--dur-fast) var(--ease),
    box-shadow var(--dur) var(--ease);
}

.searchbar:focus-within {
  border-color: var(--accent);
  box-shadow:
    0 0 0 3px var(--accent-ring),
    var(--shadow-sm);
}

.searchbar svg {
  flex: 0 0 auto;
  color: var(--text-ghost);
  fill: none;
  stroke: currentColor;
  stroke-linecap: round;
  stroke-linejoin: round;
  stroke-width: 1.5;
}

.input.bare {
  flex: 1;
  padding: 9px 0;
  background: transparent;
  border: none;
  border-radius: 0;
}

.input.bare:hover:not(:disabled):not(:focus) {
  border: none;
}

.input.bare:focus {
  border: none;
  box-shadow: none;
}

.input.bare::-webkit-search-cancel-button {
  appearance: none;
}

/* -------------------------------- 列表 --------------------------------- */

.list {
  display: flex;
  flex-direction: column;
  gap: 0;
  margin: 0;
  padding: 0;
  list-style: none;
}

.item {
  display: flex;
  align-items: center;
  gap: var(--sp-3);
  padding: 11px 10px;
  transition:
    background-color var(--dur-fast) var(--ease),
    opacity var(--dur-fast) var(--ease);
}

/* 行间用发丝线分开，而不是靠 gap。
   条目自带操作按钮（恢复 / 彻底删除），两行贴得太近时很容易
   把鼠标移到上一行去点——不可逆操作点错行的代价太大，
   一条 1px 的线是最省事的防线。
   用 border-top 不用 box-shadow：圆角元素的 box-shadow 在
   hover 换背景时会被背景层挡住，线就时有时无。 */
.item + .item {
  border-top: 1px solid var(--hairline);
}

.item:hover {
  background: hsl(220 14% 13% / 3.2%);
}

.item.busy {
  opacity: 0.45;
  pointer-events: none;
}

/* 子任务用一条左侧细线表示从属，而不是纯缩进 */
.item.sub {
  padding-left: 20px;
  box-shadow: inset 2px 0 0 var(--hairline);
}

.main {
  flex: 1;
  min-width: 0;
}

.title {
  overflow: hidden;
  color: var(--text);
  font-size: var(--fs-md);
  text-overflow: ellipsis;
  white-space: nowrap;
}

.meta {
  display: flex;
  flex-wrap: wrap;
  gap: 12px;
  margin-top: 3px;
  color: var(--text-faint);
  font-size: var(--fs-xs);
}

/* 操作按钮平时半透明，悬停才清晰——回收站里这一屏都是待处理项，
   五个实心按钮会把注意力全拉到右侧 */
.actions {
  display: flex;
  flex: 0 0 auto;
  gap: 6px;
  opacity: 0.55;
  transition: opacity var(--dur-fast) var(--ease);
}

.item:hover .actions,
.item:focus-within .actions {
  opacity: 1;
}

.sm {
  padding: 5px 11px;
  font-size: var(--fs-sm);
}

.danger {
  color: var(--danger);
}

.danger:hover:not(:disabled) {
  background: var(--danger-soft);
  border-color: var(--danger);
}

.group {
  margin-top: var(--sp-6);
}

.group-title {
  padding: 0 10px;
  margin: 0 0 var(--sp-1);
  color: var(--text-faint);
  font-size: var(--fs-2xs);
  font-weight: 600;
  letter-spacing: 0.1em;
  text-transform: uppercase;
}

.more {
  width: 100%;
  margin-top: var(--sp-3);
}

.foot {
  margin-top: var(--sp-4);
  color: var(--text-ghost);
  font-size: var(--fs-xs);
}

/* ------------------------------- 空状态 -------------------------------- */

.empty-mark {
  margin-bottom: var(--sp-1);
  color: var(--text-ghost);
  fill: none;
  stroke: currentColor;
  stroke-linecap: round;
  stroke-linejoin: round;
  stroke-width: 1.5;
}

.empty-mark .faint {
  opacity: 0.5;
}

/* 列表转场 */
.row-enter-active {
  transition:
    opacity var(--dur) var(--ease-out),
    transform var(--dur) var(--ease-out);
}

.row-leave-active {
  /* 离场加速（ease-in）而不是 settle：物件要走，干脆比缠绵好看 */
  transition:
    opacity var(--motion-hover) var(--ease-in),
    transform var(--motion-hover) var(--ease-in);
}

.row-enter-from {
  opacity: 0;
  transform: translateY(-5px);
}

.row-leave-to {
  opacity: 0;
  transform: translateX(10px);
}

.row-move {
  /* 被动让位要果断落定，settle 曲线连续移动时会显得拖沓 */
  transition: transform var(--dur-slow) var(--ease-out);
}

@media (max-width: 640px) {
  .head {
    flex-direction: column;
    align-items: stretch;
  }

  /* 手机上一行放不下「标题 + 两个按钮」，改成上下叠 */
  .item {
    flex-direction: column;
    align-items: stretch;
    gap: var(--sp-2);
  }

  .actions {
    justify-content: flex-end;
    opacity: 1;
  }

  .item.sub {
    padding-left: 14px;
  }
}
</style>