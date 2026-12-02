<script setup lang="ts">
/**
 * 任务工作台：左侧项目树 + 中间任务列表 + 右侧详情。
 *
 * 布局用三栏是因为「移动任务到别的项目」是核心操作，
 * 把项目树和列表放在同一屏里就不必来回跳页面。
 */
import { computed, nextTick, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import AppShell from '@/components/AppShell.vue'
import ContextMenu from '@/components/ContextMenu.vue'
import DetailLayoutToggle from '@/components/DetailLayoutToggle.vue'
import ProjectTree from '@/components/ProjectTree.vue'
import QuickAdd from '@/components/QuickAdd.vue'
import SavedViewList from '@/components/SavedViewList.vue'
import TaskDetail from '@/components/TaskDetail.vue'
import TaskFilters from '@/components/TaskFilters.vue'
import TaskRow from '@/components/TaskRow.vue'
import { api } from '@/lib/api'
import { useDetailLayout } from '@/lib/detailLayout'
import type { MenuItem } from '@/lib/menu'
import { isOpen, type Task, type TaskStatus, type ViewFilter } from '@/lib/types'
import { useViewsStore } from '@/stores/views'
import { useWorkbenchStore } from '@/stores/workbench'

const wb = useWorkbenchStore()
const views = useViewsStore()
const route = useRoute()
const router = useRouter()

const selected = ref<Task | null>(null)

/*
 * 快速输入框的引用。
 *
 * 右键空白处的「新建任务」要聚焦它，而不是弹一个新对话框——这一页
 * 本来就常驻一条「新增任务，回车确定」，再开一个等于让同一个动作
 * 有两个形态。QuickAdd 通过 defineExpose 暴露了 focus()。
 */
const quickAddEl = ref<{ focus: () => void } | null>(null)

/* 详情呈现方式：右侧固定栏 / 浮层。偏好存在本机，见 lib/detailLayout.ts */
const { layout: detailLayout, toggle: toggleDetailLayout } = useDetailLayout()

/*
 * 详情此刻是否真的占着栅格里的第三列。
 *
 * 两种情况都不占：浮层模式下它被 Teleport 搬到了 body，或者压根没选中
 * 任务。用它去换栅格列数，而不是靠 `:empty` / `:has` 之类的 DOM 探测——
 * `<Teleport>` 会在原地留下一个注释节点，`.detail-slot` 是「空元素」但
 * 不是 `:empty`，那条选择器永远不匹配，结果是第三列空着 420px、
 * 中间列表被无故压窄（实测 gridTemplateColumns 仍是 184/456/420）。
 */
const detailInGrid = computed(() => Boolean(selected.value) && detailLayout.value === 'side')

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
  /* 空白处右键的兜底监听挂在 document 上（理由见 onDocumentContextMenu），
     卸载时必须摘掉，否则切到别的页面后右键还会冒出「新建任务」。 */
  document.addEventListener('contextmenu', onDocumentContextMenu)
  await Promise.all([wb.loadProjects(), views.load()])
  await wb.loadTasks()
  await openFromQuery()
})

onBeforeUnmount(() => {
  document.removeEventListener('contextmenu', onDocumentContextMenu)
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

/**
 * 取消任务。
 *
 * 和「完成」走同样形状的专用端点（POST /cancel），不需要 version——
 * 这一点与详情面板里的按钮完全一致，免得两处对同一条任务给出不同的
 * 前置条件。
 */
async function cancelTask(t: Task) {
  try {
    const updated = await api.post<Task>(`/api/v1/tasks/${t.id}/cancel`)
    wb.replaceTask(updated)
    if (selected.value?.id === t.id) selected.value = updated
  } catch (e) {
    alert(e instanceof Error ? e.message : '取消任务失败')
  }
}

/**
 * 删除任务（进回收站）。
 *
 * 走 DELETE 且必须带 version——这是全项目里唯一要求 version 的任务
 * 写操作。文案照抄详情面板的「任务会进入回收站，可恢复」，让用户在
 * 两个入口看到同一句话，才不会怀疑右键删的更彻底。
 */
async function removeTask(t: Task) {
  if (!window.confirm(`删除「${t.title}」？任务会进入回收站，可恢复。`)) return
  try {
    await api.del(`/api/v1/tasks/${t.id}?version=${t.version}`)
    wb.removeTask(t.id)
    if (selected.value?.id === t.id) selected.value = null
  } catch (e) {
    alert(e instanceof Error ? e.message : '删除任务失败')
  }
}

/**
 * 改优先级。
 *
 * 用 PATCH + version。version 用的是列表里那一份——如果这条任务刚在
 * 别处被改过，服务端会回 409，这里把冲突翻译成人话提示用户重载，
 * 而不是假装成功（那会让用户以为优先级已经改好了）。
 */
async function setPriority(t: Task, level: number) {
  if (t.priority === level) return
  try {
    const updated = await api.patch<Task>(`/api/v1/tasks/${t.id}`, {
      version: t.version,
      priority: level,
    })
    wb.replaceTask(updated)
    if (selected.value?.id === t.id) selected.value = updated
  } catch (e) {
    const code = e && typeof e === 'object' && 'code' in e ? (e as { code: string }).code : ''
    alert(
      code === 'request.version_conflict'
        ? '这条任务刚在别处被改过，已重新加载，请再试一次。'
        : e instanceof Error
          ? e.message
          : '修改优先级失败',
    )
    // 冲突时拉一次，让列表回到服务端的事实。
    void wb.loadTasks()
  }
}

/* ------------------------------- 右键菜单 ------------------------------- */

/**
 * 右键菜单的两种上下文。
 *
 * 前者针对一条具体任务，后者针对列表的空白处（新建）。用同一个组件、
 * 两组 items，而不是「空白处也用 task 菜单只是禁用掉几项」——空白处
 * 右键时根本没有任务，把一整列灰色不可点的任务操作摆出来只会让人
 * 以为功能坏了。
 */
const menu = ref<{
  kind: 'task' | 'blank'
  x: number
  y: number
  task: Task | null
}>({ kind: 'blank', x: 0, y: 0, task: null })

const menuOpen = computed(() => menu.value.x !== 0 || menu.value.y !== 0)

function openTaskMenu(payload: { task: Task; x: number; y: number }) {
  menu.value = { kind: 'task', x: payload.x, y: payload.y, task: payload.task }
}

/**
 * 空白处右键 = 新建任务。
 *
 * 挂在**整页**（document）上，而不是挂在 .work 或 .center 这些容器上。
 *
 * 这里踩过两次坑，都是「以为挂对了容器，其实有一块够不着」：
 *
 *   1. 先挂 .center —— 它的高度只到内容底部。列表只有两条时 .center 就是
 *      455px，下方那一大片在视觉上和空白毫无区别，右键却毫无反应，而那块
 *      恰恰是用户「想在空白处新建一条」时最自然会去点的地方。
 *   2. 改挂 .work 并给它 min-height 撑满 —— 好了一些，但 .work 之外还有
 *      .content-inner 的内边距（上 32 / 下 64 / 左右 40）。那几条带也是
 *      纯背景、看起来就是空白，右键照样没反应。验收脚本在视口右下角
 *      (1438, 998) 右键直接穿透，elementFromPoint 返回 content-inner。
 *
 * 结论是：**「看起来像空白」的区域不等于任何一个容器的盒子**，靠调容器的
 * 尺寸去追它永远会漏边。改成在 document 上兜底，只排除真正不该响应右键
 * 的几块：
 *
 *   - .row：任务行自己处理右键（不排除的话会同时冒出两个菜单）；
 *   - .left：左栏是项目树，将来的右键该是项目操作；
 *   - .detail-slot：详情面板里的输入框，右键要留给系统的复制/粘贴；
 *   - .ctx-menu：菜单自己身上的右键不该再开一个新菜单；
 *   - 侧边栏 / 顶部栏：AppShell 的导航区，不属于「工作台的空白」。
 *
 * 用事件委托而不是给每块补命中区：工作台里任何一个新加的居中/留白容器
 * 都不需要再去想「右键有没有覆盖到」，这才是这类需求该有的稳定形态。
 */
function onDocumentContextMenu(ev: MouseEvent) {
  const target = ev.target as HTMLElement | null
  if (!target) return
  if (target.closest('.row, .left, .detail-slot, .ctx-menu, .sidebar, .topbar')) return
  /* 只接管落在主内容区里的右键。侧边栏、导航这些已经排除了，
     剩下的用 .content 兜一层，免得将来壳层加东西时被误接管。 */
  if (!target.closest('.content')) return
  ev.preventDefault()
  menu.value = { kind: 'blank', x: ev.clientX, y: ev.clientY, task: null }
}

function closeMenu() {
  menu.value = { kind: 'blank', x: 0, y: 0, task: null }
}

/* 任务菜单的项目随任务状态变化：已完成的没有「完成」，已取消的也没有；
   而「重新打开」只对已结束的任务出现。把不能做的操作禁掉而不是隐藏，
   会让菜单在每一条上都不一样长——用户每次右键都要重新找位置。 */
const taskMenuItems = computed<MenuItem[]>(() => {
  const t = menu.value.task
  if (!t) return []
  const done = !isOpen(t.status)
  const items: MenuItem[] = [
    // 「编辑」放在第一项：右键之后最常想做的就是改它。
    { key: 'edit', label: '编辑详情…', hint: 'Enter' },
  ]
  if (done) {
    items.push({ key: 'reopen', label: '重新打开' })
  } else {
    items.push({ key: 'complete', label: '标记完成' })
    items.push({ key: 'cancel', label: '取消任务', divider: true })
  }

  items.push({ key: 'priority-2', label: '优先级：紧急', divider: true, disabled: t.priority === 2 })
  items.push({ key: 'priority-1', label: '优先级：重要', disabled: t.priority === 1 })
  items.push({ key: 'priority-0', label: '优先级：普通', disabled: t.priority === 0 })

  items.push({ key: 'copy', label: '复制标题', divider: true })
  items.push({ key: 'delete', label: '删除任务…', danger: true, divider: true })
  return items
})

const blankMenuItems = computed<MenuItem[]>(() => [
  {
    key: 'new-task',
    label: wb.filter.projectId ? '在此项目新建任务' : '新建任务',
    hint: 'N',
  },
  { key: 'refresh', label: '刷新列表', divider: true },
])

async function onMenuSelect(key: string) {
  const t = menu.value.task
  const kind = menu.value.kind
  closeMenu()

  if (kind === 'blank') {
    if (key === 'new-task') {
      // 聚焦已有的快速输入框，而不是另开一个弹窗：这一页本来就有一条
      // 常驻的「新增任务，回车确定」，再弹一个对话框等于让同一个动作
      // 有两个形态。
      quickAddEl.value?.focus()
      // 输入框可能在视口外（列表很长），滚过去才看得见。
      document.getElementById('quick-add')?.scrollIntoView({ block: 'center', behavior: 'smooth' })
    } else if (key === 'refresh') {
      await wb.loadTasks()
    }
    return
  }

  if (!t) return
  switch (key) {
    case 'edit':
      selected.value = t
      break
    case 'complete':
      await complete(t)
      break
    case 'reopen':
      await reopen(t)
      break
    case 'cancel':
      await cancelTask(t)
      break
    case 'priority-2':
      await setPriority(t, 2)
      break
    case 'priority-1':
      await setPriority(t, 1)
      break
    case 'priority-0':
      await setPriority(t, 0)
      break
    case 'copy':
      await copyTitle(t)
      break
    case 'delete':
      await removeTask(t)
      break
    default:
      break
  }
}

/**
 * 复制标题。
 *
 * navigator.clipboard 在非安全上下文（http + 非 localhost）里不可用，
 * 而自托管部署经常就是 http 加 IP。这时不能静默失败——用户会以为
 * 复制成功了，粘贴出来是空的。退回到一个临时 textarea + execCommand。
 */
async function copyTitle(t: Task): Promise<void> {
  try {
    if (navigator.clipboard && window.isSecureContext) {
      await navigator.clipboard.writeText(t.title)
      return
    }
    const ta = document.createElement('textarea')
    ta.value = t.title
    ta.setAttribute('readonly', '')
    ta.style.position = 'fixed'
    ta.style.opacity = '0'
    document.body.appendChild(ta)
    ta.select()
    const ok = document.execCommand('copy')
    document.body.removeChild(ta)
    if (!ok) throw new Error('copy failed')
  } catch {
    alert('复制失败，请手动选中标题复制。')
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

/** 浮层模式下 Esc 关闭。右侧栏模式不接管 Esc——那一栏本来就在视线里。 */
function onModalKey(e: KeyboardEvent) {
  if (e.key === 'Escape') selected.value = null
}

/*
 * 浮层打开时给 body 加个类，用来锁背景滚动。
 *
 * 直接给 document.body 加内联 style.overflow 也能做到，但详情浮层可能
 * 由「删除任务」「切换任务」等多种路径关闭，散落的手动还原很容易漏一处，
 * 漏了就是整页从此不能滚——所以用一个 watch 单点管理进出。
 *
 * 只在浮层模式且确有选中项时才锁：右侧栏模式下列表必须能继续滚。
 */
watch([selected, detailLayout], ([sel, layout]) => {
  const lock = Boolean(sel) && layout === 'modal'
  document.body.classList.toggle('detail-modal-open', lock)
})

onBeforeUnmount(() => {
  // 离开工作台时浮层随之消失，body 上的锁必须一并摘掉，
  // 否则跳到别的页面会滚不动。
  document.body.classList.remove('detail-modal-open')
})

/* 键盘监听只在浮层模式下挂。挂一次销毁一次的写法比常驻监听更干净：
   常驻监听得靠「当前是不是浮层」再判一次，判断漏了就会在右侧栏模式
   下被 Esc 关掉详情。 */
watch(
  [selected, detailLayout],
  ([sel, layout], [prev, prevLayout]) => {
    const was = Boolean(prev) && prevLayout === 'modal'
    const now = Boolean(sel) && layout === 'modal'
    if (was === now) return
    if (now) window.addEventListener('keydown', onModalKey)
    else window.removeEventListener('keydown', onModalKey)
  },
)

onBeforeUnmount(() => {
  window.removeEventListener('keydown', onModalKey)
})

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
    <div class="work" :class="{ 'has-detail': detailInGrid }">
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
          <div class="head-text">
            <p class="eyebrow head-eyebrow">{{ wb.filter.projectId ? '项目' : '工作台' }}</p>
            <h1>{{ headingTitle }}</h1>
          </div>

          <!--
            呈现方式的切换。

            放在标题行右侧而不是设置页里：这个选择和「现在要看多少条任务」
            直接相关，用户是在列表和详情争夺宽度的那一刻想要切一下，
            跑去设置页会打断手上正在做的事。

            浮层模式下**不渲染**这一个：遮罩盖着它，点不到；而半透明遮罩
            会把它透出来，看着像两个都能用的按钮。那时同一个切换入口在
            面板自己的头部里（见下面的插槽）——任何时刻都切得回来，但同一
            时刻只有一个。
          -->
          <DetailLayoutToggle
            v-if="detailLayout === 'side'"
            class="head-toggle"
            :layout="detailLayout"
            @toggle="toggleDetailLayout"
          />
        </header>

        <QuickAdd ref="quickAddEl" :project-id="wb.filter.projectId" @created="onCreated" />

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
              @context="openTaskMenu"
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
              @context="openTaskMenu"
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

      <!--
        详情：右侧固定栏，或者浮在页面之上的窗口。

        两种呈现共用同一个 <TaskDetail>，靠 <Teleport> 的 disabled 开关
        搬家，**不重建组件**。这一点很关键：容器一变就重新挂载，Vditor
        要重新拉 lute.min.js、重新初始化，用户正在写还没保存的正文会整块
        丢掉，而「觉得列表太挤，切个浮层」是个随手动作，不该有数据代价。

        Teleport 到 body 而不是原地 absolute 定位：浮层要盖住 AppShell 的
        侧边导航和顶栏，留在 .work 里就得跟每一层的 z-index 和
        transform/overflow 打架——祖先元素一旦有 overflow: hidden 或
        transform，fixed 会退化成相对它定位。
      -->
      <Teleport to="body" :disabled="detailLayout !== 'modal'">
        <div
          v-if="selected"
          class="detail-slot"
          :class="detailLayout"
          :role="detailLayout === 'modal' ? 'dialog' : undefined"
          :aria-modal="detailLayout === 'modal' ? 'true' : undefined"
          :aria-label="detailLayout === 'modal' ? '任务详情' : undefined"
          :tabindex="detailLayout === 'modal' ? -1 : undefined"
          ref="detailEl"
        >
          <!--
            遮罩用 @click.self 而不是 @click：点面板内部冒泡上来的事件
            不该关窗，而 @click.self 只在点中遮罩本身时触发，是这件事
            最短的写法。
          -->
          <div v-if="detailLayout === 'modal'" class="detail-scrim" @click="selected = null" />

          <TaskDetail
            :task="selected"
            :floating="detailLayout === 'modal'"
            @close="selected = null"
            @updated="onUpdated"
            @deleted="onDeleted"
            @worklog-changed="onWorkLogChanged"
          >
            <!--
              浮层里必须再给一次切换入口：遮罩盖住了列表标题行上的那个
              按钮（那里在浮层模式下干脆不渲染），没有这一处，用户进了
              浮层就切不回侧栏。
            -->
            <template v-if="detailLayout === 'modal'" #head-actions>
              <DetailLayoutToggle :layout="detailLayout" @toggle="toggleDetailLayout" />
            </template>
          </TaskDetail>
        </div>
      </Teleport>

      <!--
        右键菜单。整个页面只有这一个实例，任务菜单与空白菜单共用它，
        靠 kind 切换 items。两处各挂一个的话，同一个时刻可能出现两个
        菜单（右键任务时冒泡到 .center）。
      -->
      <ContextMenu
        :open="menuOpen"
        :x="menu.x"
        :y="menu.y"
        :items="menu.kind === 'task' ? taskMenuItems : blankMenuItems"
        @select="onMenuSelect"
        @close="closeMenu"
      />
    </div>
  </AppShell>
</template>

<style scoped>
.work {
  display: grid;
  /*
   * 默认两栏：详情没选中、或者详情以浮层呈现时，第三列根本不该存在。
   *
   * 详情栏 420px 只在 .work.has-detail 时加上，理由记在那条规则里。
   */
  grid-template-columns: 184px minmax(0, 1fr);
  gap: var(--sp-5);
  align-items: start;
  /*
   * 这里**不**用 min-height 去撑满视口。
   *
   * 曾经为了让列表下方那片空白能响应右键，给这里写过
   * `min-height: calc(100vh - ...)`，还补了一个 ::after 去填
   * .content-inner 的底内边距。两版都只是把死区往边上挪：先漏掉 .center
   * 之外的部分，再漏掉 .work 之外的内边距，最后在视口右下角
   * (1438, 998) 照样穿透。
   *
   * 根因是「看起来像空白」的区域横跨了多层容器，容器尺寸永远追不全。
   * 现在右键兜底挂在 document 上（见 onDocumentContextMenu），布局
   * 不必再为这件事让步，也就不用担心撑高之后 .content 多出滚动条。
   */
}

/*
 * 详情作为第三列出现时分配宽度。
 *
 * 三列宽度的分工：
 *
 *   项目树   184px            固定（项目名最多两行，不需要更宽）
 *   列表     minmax(0, 1fr)   吃掉所有剩余，下限 0
 *   详情     420px            固定下限（见下）
 *
 * 为什么列表下限写 0：`minmax` 的下限是硬的，三列各自的硬下限之和
 * 超过容器时，栅格会被撑破、右侧内容直接溢出到窗口外——第一版把列表
 * 写成 minmax(560px, 1fr)，1440 的屏幕上测出详情右边界跑到 1480
 * （窗口才 1440）。列表这一列的职责就是「吸收剩余」，给它硬下限等于
 * 取消了它的这个职责。想让它别太窄，靠断点调整配比。
 *
 * 为什么详情是固定 420 而不是 minmax(420px, 500px)：试过 minmax，
 * 实测在 1440 上详情直接吃满 500、把列表压到 400——`minmax` 的上限
 * 一旦够得着就会吃满，它不知道「列表还需要多宽」。详情该长多大取决于
 * 窗口够不够宽，那是断点的判断，不该交给栅格算法去猜。
 *
 * 420 的由来：正文编辑器（Vditor）在 420 减去两侧 padding 后约 360px，
 * 工具栏刚好排一行、源码/预览分屏各约 180px，再窄分屏就没有意义。
 * 详情是这个应用最重的编辑动作。
 */
.work.has-detail {
  grid-template-columns: 184px minmax(0, 1fr) 420px;
}

/*
 * 宽屏（≥1600）：详情长到 500。
 *
 * 这是「侧边栏编辑时略微宽一点」的落点。1600 这个门槛是算出来的：
 * 此时内容区已经吃满 1400 的上限，三列 184 + 500 + 40 之后列表还剩
 * 560——正好是一条任务行不折行的宽度。门槛再低（比如 1500）列表就
 * 只剩 460，标题开始和右侧的「项目 · 日期 · 时长」挤在一起。
 *
 * 500 的上限：正文一行约 55 个汉字，再宽读者要摇头找下一行。
 *
 * 注意这里故意不写成「详情宽度随视口线性增长」：1580 时列表 520、
 * 1600 时列表 560，详情从 420 跳到 500 的那一帧列表反而变宽了——跳变
 * 是列宽配置切换造成的，不是 bug。想消除它就得让详情用一个连续函数
 * （比如 clamp(420px, 34vw, 500px)），但那样列表的宽度会变得不可预测，
 * 在 1440 这类主流尺寸上反而更差。宁可要一个台阶，不要一个一路变化的数。
 */
@media (min-width: 1600px) {
  .work.has-detail {
    grid-template-columns: 184px minmax(0, 1fr) 500px;
  }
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
  display: flex;
  align-items: flex-start;
  justify-content: space-between;
  gap: var(--sp-3);
  margin-bottom: var(--sp-4);
}

/* 按钮本身的样式在 DetailLayoutToggle.vue 里，这里只管它和标题的
   垂直对齐：标题 28px 高，按钮 24px 高，往上错 2px 才齐平。 */
.head-toggle {
  margin-top: 2px;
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
   比整块重绘更能让人看清发生了什么。

   三条曲线各司其职，这是「有物理感」与「只是会动」的分界：
     进入  ease-out  从上方落下 → 逐渐减速 → 落定
     离开  ease-in   向右滑走 → 逐渐加速 → 干脆消失
     让位  ease-out  被挤开的行迅速归位，不拖泥带水

   原来进入用 ease-out 是对的，但离开也用 --ease（settle，两头都慢），
   一行被删掉时会「软软地」消失，缺少离场该有的决断感。 */
.row-enter-active {
  transition:
    opacity var(--dur) var(--ease-out),
    transform var(--dur) var(--ease-out);
}

.row-leave-active {
  position: absolute;
  width: 100%;
  /* 离场略快于入场：用户的注意力已经移到下一件事上了 */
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

/* 排序移动：被挤开的行是「被动让位」，落定要果断。
   用 ease-out 而不是 settle，连续上移三四行时才不会显得拖沓。 */
.row-move {
  transition: transform var(--dur-slow) var(--ease-out);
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

/* ------------------------- 详情的两种呈现 ------------------------- */

/*
 * .detail-slot 只是「详情放哪儿」的容器，自身不画任何东西；
 * 视觉（边框、圆角、阴影）由 TaskDetail 的 .panel 负责。
 */

/* 侧栏模式：作为 .work 的第三列参与栅格。sticky 让它在列表滚动时
   停在视口里，否则滚到第 20 条任务时右边就是一整片空白。 */
.detail-slot.side {
  position: sticky;
  top: var(--sp-6);
  min-width: 0;
}

/*
 * 浮层模式：全屏容器 + 居中卡片。
 *
 * 用 flex 居中而不是 translate(-50%, -50%)：面板高度是
 * calc(100vh - var(--sp-12))，absolute 居中在内容超高时会把顶栏切掉，
 * 而 flex 的 align-items: center 配 max-height 会自己收住。
 */
.detail-slot.modal {
  position: fixed;
  z-index: 60;
  inset: 0;
  display: flex;
  align-items: center;
  justify-content: center;
  padding: var(--sp-5);
  animation: fade-in var(--dur) var(--ease-out) both;
}

/*
 * 遮罩单独一层，而不是给容器整个加半透明底。
 *
 * 分开的好处是容器仍然吃得到点击（面板要能滚动、要能选中文字），
 * 遮罩只负责「点空白处关闭」这一件事。z-index 也不用调：遮罩是
 * 容器里的第一个子元素，面板是第二个，自然在上面。
 */
.detail-scrim {
  position: absolute;
  inset: 0;
  background: hsl(220 20% 8% / 46%);
}

/* 浮层里的面板要给出明确边界：背景是列表内容，没有边框就分不清
   面板边缘在哪。宽度上限 700px——再宽正文行长超过 100 字符，读起来
   眼睛要往回换行。

   700 而不是 620：浮层是「专心写这一条」的形态，不该比侧栏还窄。
   侧栏现在最宽能到 500（见 .work.has-detail），浮层作为同一个面板的
   「放大版」给到 700 才说得通，正文一行约 70 个汉字仍在舒适区间。 */
.detail-slot.modal > :deep(.panel) {
  position: relative;
  width: min(700px, 100%);
  box-shadow: var(--shadow-lg);
  animation: scale-in var(--dur) var(--ease-out) both;
}

/*
 * 浮层打开时锁背景滚动的那条规则写在 styles.css（`.detail-modal-open`），
 * 因为 scoped 样式够不到 body。这里不重复实现。
 */

/* 窄屏时浮层改满屏：居中卡片在 13 寸屏上只剩 500px 宽，正文和工具栏
   两头挤，不如让出整屏专心写这一条。 */
@media (max-width: 860px) {
  .detail-slot.modal {
    padding: 0;
  }

  .detail-slot.modal > :deep(.panel) {
    width: 100%;
    height: 100%;
    max-height: none;
    border: none;
    border-radius: 0;
  }
}

/*
 * 中档（<1400）：详情回到 420 的硬下限，把富余让给列表。
 *
 * 这个区间里内容区还没吃满上限，三列 184 + 列表 + 420 之后列表已经不
 * 宽；若详情还按 500 去占，列表会被压到 340 左右，一条任务行的
 * 「标题 …… 项目 · 日期」就开始互相挤。
 */
@media (max-width: 1400px) {
  .work.has-detail {
    grid-template-columns: 184px minmax(0, 1fr) 420px;
  }
}

@media (max-width: 1240px) {
  .work,
  .work.has-detail {
    grid-template-columns: 164px minmax(0, 1fr);
  }

  /* 窄屏时详情无论选的哪种模式都让位给内容：右侧栏在这个宽度下
     会把中间列表压到 400px 以内，标题折成两三行。改成浮层由用户
     主动关闭。这条规则给的是「贴边全高」的样子，和浮层的居中卡片
     是两套外观，所以只作用于 .side。

     宽度 460 而不是原来的 400：这个宽度下详情顶满右侧，它本来就是
     用户要看的那块（列表已经让开），多给 60px 让正文编辑器工具栏
     排成一行、分屏两边各多 30px。92vw 的上限保留，手机上仍是通的。 */
  .detail-slot.side {
    position: fixed;
    z-index: 30;
    top: 0;
    right: 0;
    bottom: 0;
    width: min(460px, 92vw);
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
  .work.has-detail {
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