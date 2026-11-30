<script setup lang="ts">
/**
 * 任务工作台：左侧项目树 + 中间任务列表 + 右侧详情。
 *
 * 布局用三栏是因为「移动任务到别的项目」是核心操作，
 * 把项目树和列表放在同一屏里就不必来回跳页面。
 */
import { computed, nextTick, onMounted, ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import AppShell from '@/components/AppShell.vue'
import ProjectTree from '@/components/ProjectTree.vue'
import QuickAdd from '@/components/QuickAdd.vue'
import SavedViewList from '@/components/SavedViewList.vue'
import TaskDetail from '@/components/TaskDetail.vue'
import TaskFilters from '@/components/TaskFilters.vue'
import TaskRow from '@/components/TaskRow.vue'
import { api } from '@/lib/api'
import type { Task, TaskStatus, ViewFilter } from '@/lib/types'
import { useViewsStore } from '@/stores/views'
import { useWorkbenchStore } from '@/stores/workbench'

const wb = useWorkbenchStore()
const views = useViewsStore()
const route = useRoute()
const router = useRouter()

const selected = ref<Task | null>(null)
const activeViewID = ref('')
const savingView = ref(false)
const savingViewBusy = ref(false)
const saveViewName = ref('')
const saveViewErr = ref('')
const saveViewInput = ref<HTMLInputElement | null>(null)
/* 手机上项目树的展开状态。桌面端 CSS 直接忽略它。 */
const treeOpen = ref(false)

/*
  autofocus 属性只在页面初次挂载时生效，这个输入框是 v-if 后来插进 DOM 的，
  写 autofocus 白写。打开表单后手动聚焦，用户才能直接开始打字。
*/
watch(savingView, async (open) => {
  if (!open) return
  await nextTick()
  saveViewInput.value?.focus()
})

const headingTitle = computed(() => {
  if (wb.filter.projectId) {
    return wb.projectIndex.get(wb.filter.projectId)?.name ?? '任务'
  }
  return '全部任务'
})

onMounted(async () => {
  await Promise.all([wb.loadProjects(), views.load()])
  await wb.loadTasks()
  await openFromQuery()
})

/**
 * 认领 `?task=<id>`。
 *
 * 通知中心与 Web Push 的通知都靠这个参数跳回来。用查询参数而不是
 * 全局状态，是因为用户可能从来没打开过工作台——他从推送点进来时，
 * 工作台是「被新建」的，没有机会接收任何外部塞进去的选中项。
 *
 * 认领后立刻把参数抹掉（replace 而不是 push）：不抹的话，用户关掉
 * 详情面板再刷新页面，那个任务又自己弹出来了。
 */
async function openFromQuery() {
  const id = typeof route.query.task === 'string' ? route.query.task : ''
  if (!id) return
  try {
    // 不能只从 wb.tasks 里找：那条任务可能不满足当前筛选条件
    // （例如已完成的任务，而列表在筛未完成），直接取一遍最稳。
    const t = await api.get<Task>(`/api/v1/tasks/${id}`)
    selected.value = t
  } catch {
    // 任务已被删除或进了回收站：安静地什么都不做，比弹个错误好。
  }
  const rest = { ...route.query }
  delete rest.task
  await router.replace({ name: 'tasks', query: rest })
}

/** 同一页内再次从通知跳过来时，onMounted 不会再跑，靠这个 watch 接手。 */
watch(
  () => route.query.task,
  (id) => {
    if (id) void openFromQuery()
  },
)

function onFilterChange(next: ViewFilter) {
  wb.setFilter(next)
  // 手动改条件后就不属于任何保存视图了，清掉高亮。
  activeViewID.value = ''
  void wb.loadTasks()
}

function applyView(filter: ViewFilter, id: string) {
  wb.setFilter(filter)
  activeViewID.value = id
  void wb.loadTasks()
}

async function onCreated(title: string) {
  try {
    await wb.quickCreate(title, wb.filter.projectId)
  } catch (e) {
    alert(e instanceof Error ? e.message : '新建任务失败')
  }
}

async function complete(t: Task) {
  try {
    const updated = await api.post<Task>(`/api/v1/tasks/${t.id}/complete`)
    wb.replaceTask(updated)
    if (selected.value?.id === t.id) selected.value = updated
  } catch (e) {
    alert(e instanceof Error ? e.message : '标记完成失败')
  }
}

async function reopen(t: Task) {
  try {
    const updated = await api.post<Task>(`/api/v1/tasks/${t.id}/reopen`)
    wb.replaceTask(updated)
    if (selected.value?.id === t.id) selected.value = updated
  } catch (e) {
    alert(e instanceof Error ? e.message : '重新打开失败')
  }
}

function onUpdated(updated: Task) {
  wb.replaceTask(updated)
  selected.value = updated
}

function onDeleted(id: string) {
  wb.removeTask(id)
  if (selected.value?.id === id) selected.value = null
}

/**
 * 工时变动后刷新统计。
 *
 * 只刷统计 store 的缓存标记，不在这里直接请求：工作台通常没打开
 * 统计页，多打一次请求是白费；而统计页自己在 onMounted 时会拉最新。
 * 真正需要这里做的是**让统计页知道数据脏了**，避免它用上一轮的
 * 结果渲染。这条通路靠 stats store 已经在每次进入时无条件重新拉取
 * 来保证，所以这里只需把选中任务上的本地状态对齐。
 *
 * 唯一必须立刻做的：任务本身的预计工时可能刚被改过，详情面板里
 * 「实际 / 预计」的对照要跟着变——那个数字来自 props.task，
 * 而 props.task 是列表里的那份副本。
 */
function onWorkLogChanged() {
  if (!selected.value) return
  const fresh = wb.tasks.find((t) => t.id === selected.value?.id)
  if (fresh) selected.value = fresh
}

/**
 * 把当前筛选条件存成视图。
 *
 * 状态里存的是数组，深拷贝一份再提交：直接把响应式对象
 * 交给 fetch 序列化，会在 setState 之前的微任务里读到中间态。
 */
async function saveCurrentView() {
  const name = saveViewName.value.trim()
  if (!name || savingViewBusy.value) return
  savingViewBusy.value = true
  saveViewErr.value = ''
  try {
    const filter: ViewFilter = JSON.parse(JSON.stringify(wb.filter)) as ViewFilter
    const v = await views.create(name, filter)
    activeViewID.value = v.id
    saveViewName.value = ''
    savingView.value = false
  } catch (e) {
    saveViewErr.value = e instanceof Error ? e.message : '保存视图失败'
  } finally {
    savingViewBusy.value = false
  }
}

const statusOrder: TaskStatus[] = ['not_started', 'in_progress']
const openTasks = computed(() => wb.tasks.filter((t) => statusOrder.includes(t.status)))
const closedTasks = computed(() => wb.tasks.filter((t) => !statusOrder.includes(t.status)))

/*
  空状态要分两种说法：「还没有任务」和「筛不到任务」。
  同一个「这里没有任务」，在用户刚设了三个筛选条件时是误导——
  他会以为数据丢了。
*/
const hasActiveFilter = computed(() => {
  const f = wb.filter
  return Boolean(
    f.search ||
      f.status?.length ||
      f.labels?.length ||
      f.overdue ||
      f.priority !== undefined ||
      f.from ||
      f.to,
  )
})
</script>

<template>
  <AppShell>
    <div class="work">
      <!-- 左栏：项目树 + 保存视图 -->
      <aside class="left" :class="{ open: treeOpen }">
        <!--
          手机上项目树默认收起：一屏高度只有 844px，项目树一展开就吃掉
          大半屏，用户得先滚过整棵项目树才能看到任务——而任务才是他
          打开这一页的目的。桌面端这个按钮不显示。
        -->
        <button
          class="tree-toggle"
          type="button"
          :aria-expanded="treeOpen"
          @click="treeOpen = !treeOpen"
        >
          <span class="eyebrow">项目与视图</span>
          <svg viewBox="0 0 14 14" width="13" height="13" aria-hidden="true" :class="{ fold: !treeOpen }">
            <path d="M3.2 5.4L7 9.2l3.8-3.8" />
          </svg>
        </button>

        <div class="left-body">
          <ProjectTree ref="treeRef" />
          <SavedViewList :active-id="activeViewID" @apply="applyView" />

          <form v-if="savingView" class="save-view anim-scale-in" @submit.prevent="saveCurrentView">
            <input
              ref="saveViewInput"
              v-model="saveViewName"
              class="input tiny"
              type="text"
              maxlength="60"
              placeholder="视图名称"
              aria-label="视图名称"
              @keydown.esc="savingView = false"
            />
            <!--
              必须有可见的提交按钮。只有「回车保存」时，用鼠标操作的
              用户（尤其触屏）根本提交不了；而且 placeholder 里那句
              提示不会一直显示，输入内容后就消失了。
            -->
            <div class="save-actions">
              <button class="btn sm" type="submit" :disabled="savingViewBusy || !saveViewName.trim()">
                {{ savingViewBusy ? '保存中…' : '保存' }}
              </button>
              <button class="btn btn-ghost sm" type="button" @click="savingView = false">取消</button>
            </div>
            <p v-if="saveViewErr" class="err">{{ saveViewErr }}</p>
          </form>
        </div>
      </aside>

      <!-- 中栏：任务列表 -->
      <main class="center">
        <header class="head">
          <p class="eyebrow head-eyebrow">{{ wb.filter.projectId ? '项目' : '工作台' }}</p>
          <h1>{{ headingTitle }}</h1>
        </header>

        <QuickAdd :project-id="wb.filter.projectId" @created="onCreated" />

        <TaskFilters
          :model-value="wb.filter"
          :total="wb.total"
          :loading="wb.loading"
          @update:model-value="onFilterChange"
          @save="savingView = true"
        />

        <p v-if="wb.error" class="alert alert-error">{{ wb.error }}</p>

        <!-- 空状态不是一句「没有数据」就完事：给出下一步该做什么，
             并用图标让这块空白有个视觉落点。 -->
        <div v-if="!wb.loading && !wb.tasks.length" class="empty anim-fade-rise">
          <svg class="empty-mark" viewBox="0 0 48 48" width="44" height="44" aria-hidden="true">
            <rect x="8.5" y="10.5" width="31" height="27" rx="4" />
            <path d="M15 19.5h13M15 25.5h9M15 31h5.5" />
            <path d="M28.5 32.5l3.5 3.5 6-7" class="tick" />
          </svg>
          <p class="empty-title">还没有任务</p>
          <p class="empty-hint">
            <template v-if="hasActiveFilter">当前条件没有匹配的任务。</template>
            <template v-else>在上方输入标题，回车添加。</template>
          </p>
        </div>

        <!-- 骨架屏：加载时不闪一片空白，也不出现跳动 -->
        <div v-if="wb.loading && !wb.tasks.length" class="skeleton-list" aria-hidden="true">
          <div v-for="i in 6" :key="i" class="skeleton-row">
            <span class="skeleton dot" />
            <span class="skeleton line" :style="{ width: `${[62, 78, 48, 84, 55, 70][i - 1]}%` }" />
          </div>
        </div>

        <section v-if="openTasks.length" class="group">
          <h2 class="group-title">未完成 · {{ openTasks.length }}</h2>
          <TransitionGroup name="row" tag="div" class="rows">
            <TaskRow
              v-for="t in openTasks"
              :key="t.id"
              :task="t"
              show-project
              @complete="complete"
              @reopen="reopen"
              @open="selected = $event"
            />
          </TransitionGroup>
        </section>

        <section v-if="closedTasks.length" class="group">
          <h2 class="group-title">已完成与已取消 · {{ closedTasks.length }}</h2>
          <TransitionGroup name="row" tag="div" class="rows">
            <TaskRow
              v-for="t in closedTasks"
              :key="t.id"
              :task="t"
              show-project
              @complete="complete"
              @reopen="reopen"
              @open="selected = $event"
            />
          </TransitionGroup>
        </section>

        <button
          v-if="wb.nextCursor"
          class="btn btn-ghost more"
          type="button"
          :disabled="wb.loading"
          @click="wb.loadMore()"
        >
          {{ wb.loading ? '加载中…' : '加载更多' }}
        </button>
      </main>

      <!-- 右栏：详情 -->
      <TaskDetail
        v-if="selected"
        :task="selected"
        @close="selected = null"
        @updated="onUpdated"
        @deleted="onDeleted"
        @worklog-changed="onWorkLogChanged"
      />
    </div>
  </AppShell>
</template>

<style scoped>
.work {
  display: grid;
  /*
   * 详情栏 420px。
   *
   * 原因很具体：正文编辑器（Vditor）在 320px 减去两侧 padding 后只剩
   * 约 240px 可用宽度，工具栏被挤成两行，所见表里表格完全看不见，
   * 源码/预览分屏两边各约 120px——那个宽度下分屏没有意义。
   * 详情是这个应用最重的编辑动作，宁可让中间的列表窄一点。
   */
  grid-template-columns: 184px minmax(0, 1fr) 420px;
  gap: var(--sp-5);
  align-items: start;
}

.work:has(> .center:last-child) {
  grid-template-columns: 184px minmax(0, 1fr);
}

/* 左栏与列表之间画一条发丝线。
   这里的取舍是：两列文字紧挨着且都是左对齐的列表，光靠间距分不开，
   扫视时会互相串行。一条 1px、透明度 6% 的线足以分开，又不至于
   变成「表格化的界面」。 */
.left {
  position: sticky;
  top: var(--sp-6);
  display: flex;
  flex-direction: column;
  gap: var(--sp-5);
  /* 项目多到超出一屏时，左栏自己滚，不带着中间列表一起走 */
  max-height: calc(100vh - var(--sp-12));
  padding-right: var(--sp-4);
  overflow-y: auto;
  border-right: 1px solid var(--hairline);
  overscroll-behavior: contain;
}

/* 折叠按钮只在窄屏出现，桌面端项目树常驻 */
.tree-toggle {
  display: none;
}

.left-body {
  display: flex;
  flex-direction: column;
  gap: var(--sp-5);
}

.center {
  min-width: 0;
  /* TaskRow 内部用容器查询决定「元信息在右侧」还是「在标题下方」。
     容器宽度取 .center 的宽度（详情面板开合会改变它），
     正好对应「这一栏有多宽」，而不是窗口有多宽。 */
  container-type: inline-size;
  container-name: tasklist;
}

/*
  列表内容宽度上限。

  中间栏最宽能到 896px（1440 窗口、详情关闭）。但一条任务的标题通常只有
  200~350px，元信息又是固定几十像素——中间就会空出 300~650px 不等的
  空白。实测下来这个空隙大到读的时候要在两截之间来回跳，反而比之前
  缩成一团更难扫。

  限制在 760px 后：标题 + 元信息是一段连续的、可以用余光扫完的行，
  右边也留出足够余量不至于贴边。上限只作用于内容，不是把栏缩窄，
  所以窗口再宽也只是外边距变大，不会出现「栏窄了但内容居中偏移」。
*/
.head,
:deep(.quick),
:deep(.filters),
:deep(.empty),
:deep(.skeleton-list),
.group,
.alert,
.more {
  max-width: 760px;
}

.head {
  margin-bottom: var(--sp-4);
}

h1 {
  margin: 0;
  font-family: var(--font-display);
  font-size: var(--fs-2xl);
  font-weight: 500;
  letter-spacing: -0.026em;
  line-height: 1.2;
}

.group {
  margin-bottom: var(--sp-5);
}

.group-title {
  display: flex;
  align-items: center;
  gap: var(--sp-2);
  padding: 0 10px;
  margin: 0 0 var(--sp-1);
  color: var(--text-faint);
  font-size: var(--fs-2xs);
  font-weight: 600;
  letter-spacing: 0.1em;
  text-transform: uppercase;
}

/* 分组标题右侧拖一条渐隐细线，把「分组」这件事视觉上封口 */
.group-title::after {
  flex: 1;
  height: 1px;
  background: linear-gradient(90deg, var(--hairline), transparent);
  content: '';
}

.empty {
  padding: var(--sp-16) var(--sp-6);
  border: 1px dashed var(--border);
  border-radius: var(--radius-lg);
  background: var(--bg-subtle);
}

.empty .dim {
  color: var(--text-faint);
  font-size: var(--fs-base);
}

.empty-mark {
  margin-bottom: var(--sp-1);
  color: var(--text-ghost);
  fill: none;
  stroke: currentColor;
  stroke-linecap: round;
  stroke-linejoin: round;
  stroke-width: 1.5;
}

.empty-mark .tick {
  color: var(--accent);
  stroke: var(--accent);
}

/* 骨架屏与本体的行高、缩进保持一致，加载完成后不会跳一下 */
.skeleton-list {
  display: flex;
  flex-direction: column;
  gap: 2px;
}

.skeleton-row {
  display: flex;
  align-items: center;
  gap: 10px;
  padding: 9px 10px;
}

.skeleton.dot {
  flex: 0 0 auto;
  width: 18px;
  height: 18px;
  border-radius: var(--radius-full);
}

.skeleton.line {
  height: 11px;
  border-radius: var(--radius-xs);
}

.rows {
  display: flex;
  flex-direction: column;
  gap: 1px;
}

/* 列表项的进出。删除/完成时行会「收回」，新增时从上往下展开，
   比整块重绘更能让人看清发生了什么。 */
.row-enter-active {
  transition:
    opacity var(--dur) var(--ease-out),
    transform var(--dur) var(--ease-out);
}

.row-leave-active {
  position: absolute;
  width: 100%;
  transition:
    opacity var(--dur-fast) var(--ease),
    transform var(--dur-fast) var(--ease);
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
  transition: transform var(--dur) var(--ease);
}

.more {
  width: 100%;
  margin-top: var(--sp-2);
}

.save-view {
  display: flex;
  flex-direction: column;
  gap: var(--sp-2);
  padding: 0 10px;
}

.save-actions {
  display: flex;
  gap: var(--sp-2);
}

.sm {
  padding: 5px 12px;
  font-size: var(--fs-sm);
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

@media (max-width: 1240px) {
  .work,
  .work:has(> .center:last-child) {
    grid-template-columns: 164px minmax(0, 1fr);
  }

  /* 窄屏时详情挤掉列表会更难用，改成浮在上层由用户主动关闭。 */
  .work > :last-child:not(.center) {
    position: fixed;
    z-index: 30;
    top: 0;
    right: 0;
    bottom: 0;
    width: min(400px, 92vw);
    max-height: none;
    box-shadow: var(--shadow-lg);
    animation: slide-in var(--dur) var(--ease-out) both;
  }

  @keyframes slide-in {
    from {
      opacity: 0;
      transform: translateX(18px);
    }

    to {
      opacity: 1;
      transform: none;
    }
  }
}

@media (max-width: 860px) {
  .work,
  .work:has(> .center:last-child) {
    grid-template-columns: minmax(0, 1fr);
  }

  .left {
    position: static;
    max-height: none;
    padding-right: 0;
    padding-bottom: 0;
    border-right: none;
    border-bottom: 1px solid var(--hairline);
    overflow-y: visible;
    /* 收起状态下这里必须没有行间距。
       .left 是 flex 列，gap 对「高度归零但仍在布局里」的 .left-body
       照样生效，于是折叠条下方会空出 20px，再叠上下内边距和 .work 的
       行间距，标题上方就多出五十几像素的空白，看着像布局坏了。
       展开时的间距改由 .left-body 的 padding-top 提供。 */
    gap: 0;
  }

  /* 折叠按钮：一行「项目与视图」加箭头，36px 高，够点 */
  .tree-toggle {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: var(--sp-2);
    width: 100%;
    padding: 8px 10px;
    background: transparent;
    border: none;
    border-radius: var(--radius-sm);
    color: var(--text-muted);
    transition: background-color var(--dur-fast) var(--ease);
  }

  .tree-toggle:hover {
    background: hsl(220 14% 13% / 4%);
  }

  .tree-toggle svg {
    flex: 0 0 auto;
    color: var(--text-ghost);
    fill: none;
    stroke: currentColor;
    stroke-linecap: round;
    stroke-linejoin: round;
    stroke-width: 1.5;
    transition: transform var(--dur) var(--ease);
  }

  .tree-toggle svg.fold {
    transform: rotate(-90deg);
  }

  /* 收起时高度归零，但保留 transition 让它滑出来而不是闪出来 */
  .left-body {
    max-height: 0;
    padding-top: 0;
    overflow: hidden;
    transition:
      max-height var(--dur-slow) var(--ease-out),
      padding-top var(--dur-slow) var(--ease-out);
  }

  /* 展开时先给 8px 间距，再在底部留出与分隔线的距离 */
  .left.open {
    padding-bottom: var(--sp-3);
  }

  .left.open .left-body {
    max-height: 70vh;
    padding-top: var(--sp-3);
    overflow-y: auto;
  }
}
</style>