<script setup lang="ts">
/**
 * 任务工作台：左侧项目树 + 中间任务列表 + 右侧详情。
 *
 * 布局用三栏是因为「移动任务到别的项目」是核心操作，
 * 把项目树和列表放在同一屏里就不必来回跳页面。
 */
import { computed, nextTick, onMounted, ref, watch } from 'vue'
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

const selected = ref<Task | null>(null)
const activeViewID = ref('')
const savingView = ref(false)
const savingViewBusy = ref(false)
const saveViewName = ref('')
const saveViewErr = ref('')
const saveViewInput = ref<HTMLInputElement | null>(null)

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
})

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
</script>

<template>
  <AppShell>
    <div class="work">
      <!-- 左栏：项目树 + 保存视图 -->
      <aside class="left">
        <ProjectTree ref="treeRef" />
        <SavedViewList :active-id="activeViewID" @apply="applyView" />

        <form v-if="savingView" class="save-view" @submit.prevent="saveCurrentView">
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
      </aside>

      <!-- 中栏：任务列表 -->
      <main class="center">
        <header class="head">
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

        <div v-if="!wb.loading && !wb.tasks.length" class="empty">
          <p>这里还没有任务。</p>
          <p class="dim">在上面输入标题回车，就能建一条。</p>
        </div>

        <section v-if="openTasks.length" class="group">
          <h2 class="group-title">未完成 {{ openTasks.length }}</h2>
          <TaskRow
            v-for="t in openTasks"
            :key="t.id"
            :task="t"
            show-project
            @complete="complete"
            @reopen="reopen"
            @open="selected = $event"
          />
        </section>

        <section v-if="closedTasks.length" class="group">
          <h2 class="group-title">已完成与已取消 {{ closedTasks.length }}</h2>
          <TaskRow
            v-for="t in closedTasks"
            :key="t.id"
            :task="t"
            show-project
            @complete="complete"
            @reopen="reopen"
            @open="selected = $event"
          />
        </section>

        <button
          v-if="wb.nextCursor"
          class="btn btn-ghost more"
          type="button"
          :disabled="wb.loading"
          @click="wb.loadMore()"
        >
          加载更多
        </button>
      </main>

      <!-- 右栏：详情 -->
      <TaskDetail
        v-if="selected"
        :task="selected"
        @close="selected = null"
        @updated="onUpdated"
        @deleted="onDeleted"
      />
    </div>
  </AppShell>
</template>

<style scoped>
.work {
  display: grid;
  /*
   * 详情栏从 320px 放宽到 420px。
   *
   * 原因很具体：正文编辑器（Vditor）在 320px 减去两侧 padding 后只剩
   * 约 240px 可用宽度，工具栏被挤成两行，所见表里表格完全看不见，
   * 源码/预览分屏两边各约 120px——那个宽度下分屏没有意义。
   * 详情是这个应用最重的编辑动作，宁可让中间的列表窄一点。
   */
  grid-template-columns: 208px minmax(0, 1fr) 420px;
  gap: 20px;
  align-items: start;
}

.work:has(> .center:last-child) {
  grid-template-columns: 208px minmax(0, 1fr);
}

.left {
  display: flex;
  flex-direction: column;
  gap: 18px;
  position: sticky;
  top: 0;
}

.center {
  min-width: 0;
}

.head {
  margin-bottom: 12px;
}

h1 {
  margin: 0;
  font-size: 20px;
  font-weight: 600;
  letter-spacing: -0.02em;
}

.group {
  margin-bottom: 18px;
}

.group-title {
  margin: 0 0 4px;
  padding: 0 10px;
  color: var(--text-faint);
  font-size: 12px;
  font-weight: 500;
}

.empty {
  padding: 40px 0;
  color: var(--text-muted);
  text-align: center;
}

.empty .dim {
  color: var(--text-faint);
  font-size: 13px;
}

.more {
  width: 100%;
  margin-top: 8px;
}

.save-view {
  display: flex;
  flex-direction: column;
  gap: 6px;
  padding: 0 10px;
}

.save-actions {
  display: flex;
  gap: 6px;
}

.sm {
  padding: 5px 12px;
  font-size: 12.5px;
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

@media (max-width: 1080px) {
  .work {
    grid-template-columns: 180px minmax(0, 1fr);
  }

  /* 窄屏时详情挤掉列表会更难用，改成浮在上层由用户主动关闭。 */
  .work > :last-child:not(.center) {
    position: fixed;
    top: 0;
    right: 0;
    bottom: 0;
    width: min(360px, 92vw);
    z-index: 20;
    box-shadow: var(--shadow);
  }
}

@media (max-width: 720px) {
  .work {
    grid-template-columns: 1fr;
  }

  .left {
    position: static;
  }
}
</style>