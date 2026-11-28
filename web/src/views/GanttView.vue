<script setup lang="ts">
/**
 * 甘特图。
 *
 * 自研 SVG 而不是引第三方图表库，理由都很具体：
 *   1. 这里要画的是「任务条 + 依赖连线 + 可拖动的日期轴」，不是通用图表。
 *      通用库能画柱状和折线，但要实现「拖动整条并落在日期格上」还得自己
 *      写一层 pointer 逻辑，反而多一层要绕过的抽象。
 *   2. 要把父子任务缩进、未排期待排区、虚拟发生这三种语义画在同一张图上。
 *      它们的交互完全不同（待排区拖进去是「设置排期」，虚拟发生拖动是
 *      「建一条正式任务」），通用库没有这个概念。
 *   3. 横向尺寸完全由「一天多少像素」决定，用绝对定位比让布局引擎排一遍
 *      更可控，横向滚动也不会错位。
 *
 * 坐标口径（贯穿整个文件）：
 *   x = dayIndex * DAY_W，dayIndex = 本地日期 - 窗口起始日。
 *   条从格线左端开始，宽度 = 覆盖天数 * DAY_W。这与后端的左闭右开一致：
 *   覆盖 11/27~11/29 的任务占 3 格（27、28、29）。
 */
import { computed, onMounted, ref, watch } from 'vue'
import AppShell from '@/components/AppShell.vue'
import { ApiError, api } from '@/lib/api'
import {
  addDays,
  dateRange,
  daysBetween,
  formatCompact,
  localDateOf,
  shiftInstant,
  todayIn,
  weekdayLabel,
} from '@/lib/datetime'
import { getGantt, getTask, reschedule, startTask } from '@/lib/schedule'
import type { GanttBar, GanttVirtualBar, GanttWindow } from '@/lib/types'
import { useWorkbenchStore } from '@/stores/workbench'

const wb = useWorkbenchStore()

/* --------------------------------- 状态 --------------------------------- */

/** 窗口起始日。翻页与拖动都只改这个值和天数。 */
const anchor = ref(todayIn(wb.timeZone))
const spanDays = ref(28)
const includeSub = ref(true)
const loading = ref(false)
const err = ref('')
const data = ref<GanttWindow | null>(null)

/** 项目大了以后未排期任务会占掉半屏，给一个开关收起来。 */
const showUnplanned = ref(true)

/** 一次拖动。非空时整张图处于拖动态，条按 previewStart 定位。 */
interface DragState {
  /** 被拖的那一行的 key，用来在模板里判断哪一条在动。 */
  rowKey: string
  /** 真实任务走改期，虚拟发生走新建。 */
  virtual: boolean
  /** 拖动前的起始日，失败回滚与位移计算都用它。 */
  origStart: string
  /** 按下时指针落在条内的第几天，避免条「跳一下」才对上指针。 */
  grabOffset: number
  /** 当前预览的起始日。 */
  previewStart: string
  /** 相对原始位置的位移天数。 */
  delta: number
}
const drag = ref<DragState | null>(null)

/* --------------------------------- 几何 --------------------------------- */

const DAY_W = 34
const ROW_H = 30
const ROW_GAP = 4
const LABEL_W = 208
const HEADER_H = 46

const days = computed(() => dateRange(anchor.value, spanDays.value))
const chartW = computed(() => days.value.length * DAY_W)
const today = computed(() => todayIn(wb.timeZone))

/* --------------------------------- 取数 --------------------------------- */

async function load() {
  const projectID = wb.filter.projectId
  if (!projectID) {
    data.value = null
    return
  }
  loading.value = true
  err.value = ''
  try {
    data.value = await getGantt({
      projectId: projectID,
      from: anchor.value,
      to: addDays(anchor.value, spanDays.value),
      timeZone: wb.timeZone,
      includeSubprojects: includeSub.value,
    })
  } catch (e) {
    err.value = describe(e, '加载甘特图失败')
    data.value = null
  } finally {
    loading.value = false
  }
}

onMounted(async () => {
  await wb.loadProjects()
  // 没选项目时默认落在收件箱：这一页按项目展示排期，没有项目等于没内容。
  if (!wb.filter.projectId) {
    const fallback = wb.inboxID || wb.projects[0]?.id
    if (fallback) wb.patchFilter({ projectId: fallback })
  }
  await load()
})

watch([anchor, spanDays, includeSub, () => wb.filter.projectId], () => void load())

/* --------------------------------- 行模型 -------------------------------- */

type RowKind = 'task' | 'virtual' | 'unplanned'

interface Row {
  key: string
  kind: RowKind
  bar: GanttBar
  virtual?: GanttVirtualBar
  title: string
  /** 父子任务的缩进层级。 */
  depth: number
  /** 开始日（含）。 */
  startDate: string
  /** 结束日（含）。单日任务两端相同。 */
  endDate: string
  /** 分钟精度要在条上写具体时刻。 */
  timed: boolean
}

/**
 * 把一条 bar 归一成「起始日 + 结束日（含）」。
 *
 * 日期精度直接用后端给的 startDate / endDate：端到端都是「这一天的日期」，
 * 不需要再换算时区，也不该减一天——ganttBar.endDate 已经是用户填的那一天。
 * 分钟精度才需要按窗口时区把绝对时刻折算成日期。
 */
function spanOf(bar: GanttBar): { start: string; end: string } | null {
  if (bar.allDay) {
    if (!bar.startDate) return null
    return { start: bar.startDate, end: bar.endDate ?? bar.startDate }
  }
  if (!bar.startAt) return null
  const start = localDateOf(bar.startAt, wb.timeZone)
  let end = localDateOf(bar.endAt ?? bar.startAt, wb.timeZone)
  if (end < start) end = start
  return { start, end }
}

function depthOf(bar: GanttBar, byID: Map<string, GanttBar>, seen = new Set<string>()): number {
  if (!bar.parentId) return 0
  if (seen.has(bar.id)) return 0
  seen.add(bar.id)
  const parent = byID.get(bar.parentId)
  if (!parent) return 0
  return Math.min(3, depthOf(parent, byID, seen) + 1)
}

const rows = computed<Row[]>(() => {
  const d = data.value
  if (!d) return []

  const byID = new Map<string, GanttBar>()
  for (const b of d.bars) byID.set(b.id, b)

  // 父任务必须排在其子任务之前，否则缩进出来的层级会像随机缩进。
  const children = new Map<string, GanttBar[]>()
  const roots: GanttBar[] = []
  for (const b of d.bars) {
    if (b.parentId && byID.has(b.parentId)) {
      const arr = children.get(b.parentId) ?? []
      arr.push(b)
      children.set(b.parentId, arr)
    } else {
      roots.push(b)
    }
  }
  const ordered: GanttBar[] = []
  const walk = (b: GanttBar) => {
    ordered.push(b)
    for (const c of children.get(b.id) ?? []) walk(c)
  }
  for (const r of roots) walk(r)

  const out: Row[] = []
  for (const b of ordered) {
    const sp = spanOf(b)
    if (!sp) continue
    out.push({
      key: b.id,
      kind: 'task',
      bar: b,
      title: b.title,
      depth: depthOf(b, byID),
      startDate: sp.start,
      endDate: sp.end,
      timed: !b.allDay,
    })
  }

  // 虚拟发生跟在真实任务之后。它们没有 id，拖动等于建正式记录。
  for (const v of d.virtual) {
    const sp = spanOf(v)
    if (!sp) continue
    out.push({
      key: `v:${v.seriesId}:${v.occurrenceKey}`,
      kind: 'virtual',
      bar: v,
      virtual: v,
      title: v.title,
      depth: 0,
      startDate: sp.start,
      endDate: sp.end,
      timed: !v.allDay,
    })
  }

  // 后端把「没排期」和「只排一端」都放进 unplanned。只排一端的能画
  // （落在有值的那一端），两端都没有的画不进时间轴，进下方待排区。
  if (showUnplanned.value) {
    for (const b of d.unplanned) {
      const sp = spanOf(b)
      if (!sp) continue
      out.push({
        key: `u:${b.id}`,
        kind: 'unplanned',
        bar: b,
        title: b.title,
        depth: 0,
        startDate: sp.start,
        endDate: sp.end,
        timed: !b.allDay,
      })
    }
  }
  return out
})

/** 完全没有任何日期、画不进时间轴的任务。 */
const pendingOnly = computed(() => (data.value?.unplanned ?? []).filter((b) => !spanOf(b)))

/** 真正的依赖冲突（前置完成晚于后续开始）。 */
const realWarnings = computed(() => (data.value?.warnings ?? []).filter((w) => !w.missing))
/** 缺少排期、无法判断的那些。它们不是错误，只是判断不了。 */
const missingWarnings = computed(() => (data.value?.warnings ?? []).filter((w) => w.missing))

/**
 * 告警涉及的后续任务集合。
 *
 * 关闭 ganttWarn 时**不清空数据**，只是不把红边画上去——「不显示」和
 * 「不知道」是两件事，后端仍然如实返回 warnings，界面自己决定拿它做什么。
 */
const warnedSuccessors = computed(() => {
  const s = new Set<string>()
  if (!data.value?.warnEnabled) return s
  for (const w of realWarnings.value) s.add(w.successorId)
  return s
})

/* ------------------------------- 坐标计算 ------------------------------- */

function xOf(date: string): number {
  return daysBetween(anchor.value, date) * DAY_W
}

function widthOf(start: string, end: string): number {
  return Math.max(1, daysBetween(start, end) + 1) * DAY_W
}

/** 条被裁到窗口内显示：它可能向左或向右溢出很多。 */
function clampBar(start: string, end: string) {
  const from = daysBetween(anchor.value, start)
  const to = daysBetween(anchor.value, end)
  const n = spanDays.value
  const s = Math.max(0, from)
  const e = Math.min(n - 1, to)
  return {
    x: s * DAY_W,
    w: Math.max(DAY_W * 0.4, (e - s + 1) * DAY_W),
    clippedLeft: from < 0,
    clippedRight: to > n - 1,
  }
}

function rowY(i: number): number {
  return i * (ROW_H + ROW_GAP)
}

const bodyH = computed(() => Math.max(rows.value.length * (ROW_H + ROW_GAP), 60))

/** 依赖连线的路径。用三次贝塞尔从右侧中点拉到左侧中点。 */
const edgePaths = computed(() => {
  const d = data.value
  if (!d) return []
  const index = new Map<string, number>()
  rows.value.forEach((r, i) => {
    if (r.kind === 'task') index.set(r.bar.id, i)
  })

  const out: { key: string; d: string; warn: boolean }[] = []
  for (const e of d.edges) {
    const pi = index.get(e.predecessorId)
    const si = index.get(e.successorId)
    if (pi === undefined || si === undefined) continue

    const p = clampBar(rows.value[pi].startDate, rows.value[pi].endDate)
    const s = clampBar(rows.value[si].startDate, rows.value[si].endDate)
    const x1 = p.x + p.w
    const y1 = rowY(pi) + ROW_H / 2
    const x2 = s.x
    const y2 = rowY(si) + ROW_H / 2

    let path: string
    if (x2 >= x1 + 12) {
      // 正常情况：后续在前置右边，一条平滑的 S 形。
      const mid = (x1 + x2) / 2
      path = `M${x1} ${y1} C${mid} ${y1} ${mid} ${y2} ${x2} ${y2}`
    } else {
      // 后续排在前置左边（数据上允许，只是排期不合理）：绕一圈再回来，
      // 否则线会横穿中间那一堆条，看起来像把所有任务都连起来了。
      const back = x1 + 12
      const drop = y2 > y1 ? y2 - 13 : y2 + 13
      const left = Math.max(x2 - 12, 2)
      path = `M${x1} ${y1} L${back} ${y1} L${back} ${drop} L${left} ${drop} L${left} ${y2} L${x2 - 3} ${y2}`
    }
    out.push({
      key: `${e.predecessorId}>${e.successorId}`,
      d: path,
      warn: warnedSuccessors.value.has(e.successorId),
    })
  }
  return out
})

/* --------------------------------- 拖动 --------------------------------- */

/**
 * 按下条。
 *
 * 只记状态，不写库：一次点击（没有移动）应该什么也不发生，
 * 而不是把任务「拖」了 0 天却产生一次 PATCH。
 */
function onBarDown(ev: PointerEvent, row: Row) {
  if (ev.button !== 0) return
  const el = ev.currentTarget as HTMLElement
  el.setPointerCapture?.(ev.pointerId)
  drag.value = {
    rowKey: row.key,
    virtual: row.kind === 'virtual',
    origStart: row.startDate,
    // offsetX 是相对这条 bar 的，除以 DAY_W 得到「抓住了第几天」。
    grabOffset: Math.floor(ev.offsetX / DAY_W),
    previewStart: row.startDate,
    delta: 0,
  }
  window.addEventListener('pointermove', onPointerMove)
  window.addEventListener('pointerup', onPointerUp, { once: true })
}

function onPointerMove(ev: PointerEvent) {
  const g = drag.value
  if (!g) return
  const el = document.querySelector<HTMLElement>('.timeline')
  if (!el) return

  const rect = el.getBoundingClientRect()
  const x = ev.clientX - rect.left
  const dayIndex = Math.floor(x / DAY_W)
  const targetStart = dayIndex - g.grabOffset
  const origIndex = daysBetween(anchor.value, g.origStart)

  // 位移限制在一个窗口宽度内：拖出可视范围没有意义，也没法看清落点。
  g.delta = Math.max(-origIndex, Math.min(spanDays.value - 1 - origIndex, targetStart - origIndex))
  g.previewStart = addDays(g.origStart, g.delta)
}

async function onPointerUp() {
  window.removeEventListener('pointermove', onPointerMove)
  const g = drag.value
  drag.value = null
  if (!g || g.delta === 0) return

  const row = rows.value.find((r) => r.key === g.rowKey)
  if (!row) return
  err.value = ''
  try {
    if (row.kind === 'virtual') {
      await createFromVirtual(row, g.previewStart)
    } else {
      await moveTask(row.bar.id, g.delta)
    }
    await load()
  } catch (e) {
    // 失败时什么都不改，直接重拉一次服务端状态，条会回到原位。
    // 「回滚」不是手工把坐标改回去，而是把事实重新读一遍——
    // 手工改回坐标只对纯前端的错有效，对 409 这种服务端拒绝是错的。
    err.value = describe(e, '改期失败，已还原')
    await load()
  }
}

/** 真实任务改期：按精度分别平移，日期型走日历日、分钟型走墙钟。 */
async function moveTask(id: string, delta: number) {
  const cur = await getTask(id)
  const tz = wb.timeZone
  const start = cur.plannedStart
  const end = cur.plannedEnd

  const shift = (v: typeof start) => {
    if (!v) return null
    if (v.kind === 'date' && v.date) {
      return { kind: 'date' as const, date: addDays(v.date, delta), timeZone: tz }
    }
    if (v.kind === 'date_time' && v.at) {
      const z = v.timeZone || tz
      return { kind: 'date_time' as const, at: shiftInstant(v.at, z, delta), timeZone: z }
    }
    return null
  }
  await reschedule(id, cur.version, shift(start), shift(end))
}

/**
 * 虚拟发生被拖动 → 建一条正式任务。
 *
 * 它还不是一条记录，所以不能「改期」。后端的契约也这么写：
 * 拖动虚拟发生时应当建正式记录，而不是改一个不存在的任务。
 * 系列本身不动，它自己还会继续按规则发生。
 */
async function createFromVirtual(row: Row, start: string) {
  await api.post('/api/v1/tasks', {
    projectId: row.bar.projectId || wb.filter.projectId,
    title: row.title,
    plannedStart: { kind: 'date', date: start, timeZone: wb.timeZone },
    plannedEnd: { kind: 'date', date: start, timeZone: wb.timeZone },
  })
}

/** 待排区里点「排到窗口首日」：给它一个起点，之后就能拖了。 */
async function scheduleToStart(bar: GanttBar) {
  err.value = ''
  try {
    await moveInto(bar.id, anchor.value)
    await load()
  } catch (e) {
    err.value = describe(e, '设置排期失败')
    await load()
  }
}

async function moveInto(id: string, date: string) {
  const cur = await getTask(id)
  const tz = wb.timeZone
  const start = { kind: 'date' as const, date, timeZone: tz }
  // 只排了一端的任务保持原来的跨度：改开始日时结束日跟着平移，
  // 否则「3 天的任务」会被压成 1 天——那是用户没要求的改动。
  let end = start
  if (cur.plannedStart?.kind === 'date' && cur.plannedStart.date && cur.plannedEnd?.kind === 'date' && cur.plannedEnd.date) {
    const span = Math.max(0, daysBetween(cur.plannedStart.date, cur.plannedEnd.date))
    end = { kind: 'date' as const, date: addDays(date, span), timeZone: tz }
  }
  await reschedule(id, cur.version, start, end)
}

/* --------------------------------- 操作 --------------------------------- */

async function start(row: Row) {
  err.value = ''
  try {
    await startTask(row.bar.id)
    await load()
  } catch (e) {
    if (e instanceof ApiError && e.code === 'dependency.unscheduled') {
      err.value = '这个任务还有未完成的前置，先完成前置再开工。'
      return
    }
    err.value = describe(e, '开工失败')
  }
}

function shiftWindow(n: number) {
  anchor.value = addDays(anchor.value, n)
}

function gotoToday() {
  anchor.value = todayIn(wb.timeZone)
}

/* ------------------------------- 展示辅助 ------------------------------- */

function statusClass(s: string): string {
  if (s === 'completed') return 'done'
  if (s === 'canceled') return 'canceled'
  if (s === 'in_progress') return 'doing'
  return 'todo'
}

/** 条上的文字：日期型写区间跨度，分钟型写起止时刻。 */
function barLabel(row: Row): string {
  if (row.kind === 'virtual') return '待生成'
  if (row.timed) {
    if (!row.bar.startAt) return ''
    const hm = (iso: string) => {
      try {
        const parts = new Intl.DateTimeFormat('en-CA', {
          timeZone: wb.timeZone,
          hour: '2-digit',
          minute: '2-digit',
          hour12: false,
        }).formatToParts(new Date(iso))
        const g = (k: string) => parts.find((p) => p.type === k)?.value ?? ''
        return `${g('hour')}:${g('minute')}`
      } catch {
        return ''
      }
    }
    const s = hm(row.bar.startAt)
    if (!row.bar.endAt) return s
    const e = hm(row.bar.endAt)
    return s === e ? s : `${s}–${e}`
  }
  const n = daysBetween(row.startDate, row.endDate) + 1
  return n > 1 ? `${formatCompact(row.startDate)} · ${n} 天` : formatCompact(row.startDate)
}

function describe(e: unknown, fallback: string): string {
  if (e instanceof ApiError) {
    if (e.code === 'request.version_conflict') {
      return '这条任务刚在别处被改过，已重新加载最新排期。'
    }
    return e.message
  }
  if (e instanceof Error) return e.message
  return fallback
}

const projectName = computed(() => {
  const id = wb.filter.projectId
  return id ? (wb.projectIndex.get(id)?.name ?? '甘特图') : '甘特图'
})

const headRange = computed(() => {
  const d = days.value
  if (!d.length) return ''
  return `${formatCompact(d[0])} – ${formatCompact(d[d.length - 1])}`
})

/** 每遇到周一画一条较深的竖线，作为「周」的视觉锚点。 */
const mondayIndexes = computed(() =>
  days.value.reduce<number[]>((acc, d, i) => {
    if (weekdayLabel(d) === '一') acc.push(i)
    return acc
  }, []),
)

function isWeekend(d: string): boolean {
  const w = weekdayLabel(d)
  return w === '六' || w === '日'
}

/** 这条是不是正在被拖动。模板里要判两次（定位与样式），抽出来。 */
function isDragging(row: Row): boolean {
  return drag.value?.rowKey === row.key
}

function barX(row: Row): number {
  if (isDragging(row) && drag.value) return xOf(drag.value.previewStart)
  return clampBar(row.startDate, row.endDate).x
}
</script>

<template>
  <AppShell>
    <div class="page">
      <header class="head">
        <div>
          <p class="eyebrow">甘特图</p>
          <h1 class="display">{{ projectName }}</h1>
        </div>

        <div class="head-tools">
          <div class="seg" role="group" aria-label="窗口长度">
            <button
              v-for="n in [14, 28, 56]"
              :key="n"
              type="button"
              class="seg-btn"
              :class="{ on: spanDays === n }"
              @click="spanDays = n"
            >
              {{ n }} 天
            </button>
          </div>
          <button class="btn btn-ghost sm" type="button" @click="gotoToday">回到今天</button>
          <button
            class="chip"
            type="button"
            :class="{ on: includeSub }"
            :aria-pressed="includeSub"
            @click="includeSub = !includeSub"
          >
            含子项目
          </button>
          <button
            class="chip"
            type="button"
            :class="{ on: showUnplanned }"
            :aria-pressed="showUnplanned"
            @click="showUnplanned = !showUnplanned"
          >
            显示待排
          </button>
        </div>
      </header>

      <p v-if="err" class="alert alert-error">{{ err }}</p>

      <!-- 提示开关只决定「显示不显示」，检测本身从没停过。
           关闭时明确说一句，免得用户以为冲突检测被关掉了。 -->
      <p v-if="data && !data.warnEnabled && realWarnings.length" class="alert alert-warn">
        已关闭排期冲突提示，当前仍有 {{ realWarnings.length }} 条「前置晚于后续」。
        在设置里可以重新打开。
      </p>
      <p v-else-if="realWarnings.length" class="alert alert-warn">
        有 {{ realWarnings.length }} 条依赖冲突：前置任务的计划完成晚于后续任务的计划开始。
      </p>

      <div v-if="!wb.filter.projectId" class="empty">
        <p class="empty-title">先选一个项目</p>
        <p class="empty-hint">甘特图按项目展示排期。去「全部任务」左侧挑一个项目。</p>
      </div>

      <div v-else-if="loading && !data" class="chart-skeleton skeleton" aria-hidden="true" />

      <template v-else-if="data">
        <div class="chart">
          <!-- 左侧固定列。横向滚动时它不动，否则一边滚一边把标题滚丢。 -->
          <div class="labels" :style="{ width: `${LABEL_W}px` }">
            <div class="labels-head" :style="{ height: `${HEADER_H}px` }">
              <span class="col-title">任务</span>
              <span class="col-sub">{{ rows.length }} 条</span>
            </div>
            <div class="labels-body">
              <div
                v-for="row in rows"
                :key="row.key"
                class="label-row"
                :class="[row.kind, { conflict: row.bar.conflict, dragging: isDragging(row) }]"
                :style="{ height: `${ROW_H}px`, marginBottom: `${ROW_GAP}px` }"
                :title="row.title"
              >
                <span class="indent" :style="{ width: `${row.depth * 12}px` }" />
                <span class="dot" :class="statusClass(row.bar.status)" aria-hidden="true" />
                <span class="label-text">{{ row.title }}</span>
                <button
                  v-if="row.kind === 'task' && row.bar.status === 'not_started'"
                  class="mini"
                  type="button"
                  title="把这条置为进行中"
                  @click="start(row)"
                >
                  开工
                </button>
              </div>
              <div v-if="!rows.length" class="label-empty">窗口内没有排期任务</div>
            </div>
          </div>

          <!-- 时间轴：日期表头 + SVG 网格 + 绝对定位的条 -->
          <div class="timeline-wrap">
            <div class="timeline" :style="{ width: `${chartW}px` }">
              <div class="thead" :style="{ height: `${HEADER_H}px` }">
                <div
                  v-for="d in days"
                  :key="d"
                  class="day-cell"
                  :class="{ today: d === today, weekend: isWeekend(d) }"
                  :style="{ width: `${DAY_W}px` }"
                >
                  <span class="wd">{{ weekdayLabel(d) }}</span>
                  <span class="dd">{{ formatCompact(d).split('/')[1] }}</span>
                </div>
              </div>

              <div class="canvas" :style="{ height: `${bodyH}px` }">
                <svg
                  class="grid"
                  :width="chartW"
                  :height="bodyH"
                  :viewBox="`0 0 ${chartW} ${bodyH}`"
                  aria-hidden="true"
                >
                  <defs>
                    <pattern
                      id="daygrid"
                      :width="DAY_W"
                      :height="bodyH"
                      patternUnits="userSpaceOnUse"
                    >
                      <line x1="0" y1="0" x2="0" :y2="bodyH" class="grid-line" />
                    </pattern>
                  </defs>

                  <rect :width="chartW" :height="bodyH" fill="url(#daygrid)" />
                  <rect
                    v-for="(d, i) in days"
                    v-show="isWeekend(d)"
                    :key="`we-${d}`"
                    :x="i * DAY_W"
                    y="0"
                    :width="DAY_W"
                    :height="bodyH"
                    class="weekend-bg"
                  />
                  <rect
                    v-if="days.includes(today)"
                    :x="days.indexOf(today) * DAY_W"
                    y="0"
                    :width="DAY_W"
                    :height="bodyH"
                    class="today-bg"
                  />
                  <line
                    v-for="i in mondayIndexes"
                    :key="`wk-${i}`"
                    :x1="i * DAY_W"
                    y1="0"
                    :x2="i * DAY_W"
                    :y2="bodyH"
                    class="week-line"
                  />
                  <!-- 连线画在条下层，避免盖住文字 -->
                  <path
                    v-for="e in edgePaths"
                    :key="e.key"
                    :d="e.d"
                    class="edge"
                    :class="{ warn: e.warn }"
                  />
                </svg>

                <!-- 条用 div 而不是 SVG rect：它们要放文字、要独立 hover
                     与拖动，在 SVG 里做这些要反复算 text 基线。 -->
                <div
                  v-for="(row, i) in rows"
                  :key="`bar-${row.key}`"
                  class="bar-slot"
                  :style="{ top: `${rowY(i)}px`, height: `${ROW_H}px` }"
                >
                  <div
                    class="bar"
                    :class="[
                      statusClass(row.bar.status),
                      row.kind,
                      {
                        conflict: row.bar.conflict,
                        warn: warnedSuccessors.has(row.bar.id),
                        dragging: isDragging(row),
                        'clip-left': clampBar(row.startDate, row.endDate).clippedLeft,
                        'clip-right': clampBar(row.startDate, row.endDate).clippedRight,
                      },
                    ]"
                    :style="{ left: `${barX(row)}px`, width: `${widthOf(row.startDate, row.endDate)}px` }"
                    :title="`${row.title} — 拖动可改期`"
                    @pointerdown="onBarDown($event, row)"
                  >
                    <span class="bar-text">{{ barLabel(row) }}</span>
                    <span v-if="row.bar.conflict" class="flag" title="与同项目其它任务排期重叠">
                      冲突
                    </span>
                  </div>
                </div>
              </div>
            </div>
          </div>

          <div class="pager">
            <button class="pager-btn" type="button" title="前一屏" @click="shiftWindow(-spanDays)">
              ‹
            </button>
            <span class="pager-text">{{ headRange }}</span>
            <button class="pager-btn" type="button" title="后一屏" @click="shiftWindow(spanDays)">
              ›
            </button>
          </div>
        </div>

        <div class="panels">
          <section v-if="showUnplanned && pendingOnly.length" class="panel">
            <h2 class="panel-title">
              未排期 · {{ pendingOnly.length }}
              <span class="panel-hint">给个起点之后就能在时间轴上拖动</span>
            </h2>
            <ul class="pending">
              <li v-for="b in pendingOnly" :key="b.id" class="pending-item">
                <span class="dot" :class="statusClass(b.status)" aria-hidden="true" />
                <span class="pending-title">{{ b.title }}</span>
                <button class="chip tiny" type="button" @click="scheduleToStart(b)">
                  排到 {{ formatCompact(anchor) }}
                </button>
              </li>
            </ul>
          </section>

          <section
            v-if="data.warnEnabled && (realWarnings.length || missingWarnings.length)"
            class="panel"
          >
            <h2 class="panel-title">依赖检查</h2>
            <ul class="warns">
              <li
                v-for="w in realWarnings"
                :key="`${w.predecessorId}-${w.successorId}`"
                class="warn-row"
              >
                <span class="warn-mark" aria-hidden="true">!</span>
                <span>{{ w.reason }}</span>
              </li>
              <li
                v-for="w in missingWarnings"
                :key="`m-${w.predecessorId}-${w.successorId}`"
                class="warn-row muted"
              >
                <span class="warn-mark quiet" aria-hidden="true">?</span>
                <span>{{ w.reason }}</span>
              </li>
            </ul>
          </section>

          <!-- 这块是解释而不是操作区：把「虚线条是什么」讲清楚，
               用户才不会误以为数据没同步。 -->
          <section v-if="data.virtual.length" class="panel">
            <h2 class="panel-title">重复预览 · {{ data.virtual.length }}</h2>
            <p class="panel-hint block">
              虚线条是重复系列里还没到期的发生。它们还没有成为真实任务，
              不出现在任务列表、搜索和统计里。拖动它会在那一天生成一条正式任务，
              系列本身仍按规则继续发生。
            </p>
          </section>
        </div>
      </template>
    </div>
  </AppShell>
</template>

<style scoped>
.page {
  max-width: none;
}

.head {
  display: flex;
  flex-wrap: wrap;
  align-items: flex-end;
  justify-content: space-between;
  gap: var(--sp-3);
  margin-bottom: var(--sp-4);
}

.head .eyebrow {
  margin-bottom: 5px;
}

h1 {
  margin: 0;
}

.head-tools {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: var(--sp-2);
}

.seg {
  display: inline-flex;
  gap: 2px;
  padding: 3px;
  background: var(--bg-sunken);
  border: 1px solid var(--border);
  border-radius: var(--radius);
}

.seg-btn {
  padding: 4px 10px;
  background: transparent;
  border: none;
  border-radius: var(--radius-xs);
  color: var(--text-muted);
  font-size: var(--fs-sm);
  transition:
    background-color var(--dur-fast) var(--ease),
    color var(--dur-fast) var(--ease);
}

.seg-btn:hover:not(.on) {
  color: var(--text);
}

.seg-btn.on {
  background: var(--bg-elevated);
  box-shadow: var(--shadow-xs);
  color: var(--text);
  font-weight: 550;
}

.sm {
  padding: 5px 12px;
  font-size: var(--fs-sm);
}

.chip.tiny {
  padding: 2px 9px;
  font-size: var(--fs-xs);
}

/* 告警条：与 .alert-error 同构，只是换成琥珀色。
   冲突不是错误——它只是「排期上有一处不合理」，所以不用红色。 */
.alert-warn {
  padding-left: 10px;
  background: var(--warning-soft);
  border-color: transparent;
  border-left: 3px solid var(--warning);
  color: var(--warning);
}

/* -------------------------------- 图表框架 ------------------------------- */

.chart {
  position: relative;
  display: flex;
  background: var(--bg-elevated);
  border: 1px solid var(--border);
  border-radius: var(--radius-lg);
  box-shadow: var(--shadow-xs);
  overflow: hidden;
}

.chart-skeleton {
  height: 420px;
  border-radius: var(--radius-lg);
}

/* 左列固定。用一条右边线而不是阴影：阴影在纸面上会显脏。 */
.labels {
  flex: 0 0 auto;
  background: var(--bg-elevated);
  border-right: 1px solid var(--border);
}

.labels-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: var(--sp-2);
  padding: 0 var(--sp-3);
  border-bottom: 1px solid var(--border);
}

.col-title {
  color: var(--text-faint);
  font-size: var(--fs-2xs);
  font-weight: 600;
  letter-spacing: 0.1em;
  text-transform: uppercase;
}

.col-sub {
  color: var(--text-ghost);
  font-size: var(--fs-2xs);
  font-variant-numeric: tabular-nums;
}

.labels-body {
  padding: 10px 0;
}

.label-row {
  display: flex;
  align-items: center;
  gap: 6px;
  padding: 0 10px;
  border-radius: var(--radius-xs);
  font-size: var(--fs-sm);
  transition: background-color var(--dur-fast) var(--ease);
}

.label-row:hover {
  background: var(--bg-subtle);
}

.label-row.virtual {
  color: var(--text-faint);
  font-style: italic;
}

.label-row.unplanned {
  color: var(--text-faint);
}

.label-row.dragging {
  background: var(--bg-subtle);
}

.indent {
  flex: 0 0 auto;
}

.dot {
  flex: 0 0 auto;
  width: 6px;
  height: 6px;
  background: var(--text-ghost);
  border-radius: var(--radius-full);
}

.dot.doing {
  background: var(--accent);
}

.dot.done {
  background: var(--success);
}

.dot.canceled {
  background: var(--border-strong);
}

.label-text {
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.label-row.conflict .label-text {
  color: var(--danger);
}

.mini {
  flex: 0 0 auto;
  padding: 1px 7px;
  margin-left: auto;
  background: transparent;
  border: 1px solid var(--border);
  border-radius: var(--radius-full);
  color: var(--text-faint);
  font-size: var(--fs-2xs);
  opacity: 0;
  transition:
    opacity var(--dur-fast) var(--ease),
    color var(--dur-fast) var(--ease),
    border-color var(--dur-fast) var(--ease);
}

.label-row:hover .mini {
  opacity: 1;
}

.mini:hover {
  border-color: var(--accent);
  color: var(--accent);
}

.label-empty {
  padding: var(--sp-6) 10px;
  color: var(--text-ghost);
  font-size: var(--fs-sm);
}

/* --------------------------------- 时间轴 -------------------------------- */

.timeline-wrap {
  flex: 1;
  min-width: 0;
  overflow-x: auto;
  overflow-y: hidden;
  overscroll-behavior-x: contain;
}

.timeline {
  position: relative;
  min-width: 100%;
}

.thead {
  display: flex;
  background: var(--bg-subtle);
  border-bottom: 1px solid var(--border);
}

.day-cell {
  display: flex;
  flex: 0 0 auto;
  flex-direction: column;
  align-items: center;
  justify-content: center;
  height: 100%;
  gap: 1px;
  border-left: 1px solid var(--hairline);
  color: var(--text-faint);
  line-height: 1;
}

.day-cell.weekend {
  background: hsl(220 14% 13% / 2.5%);
}

.day-cell.today {
  background: var(--accent-soft);
  color: var(--accent);
  font-weight: 650;
}

.wd {
  font-size: 9.5px;
  opacity: 0.78;
}

.dd {
  font-size: var(--fs-xs);
  font-weight: 550;
  font-variant-numeric: tabular-nums;
}

.canvas {
  position: relative;
}

.grid {
  position: absolute;
  top: 0;
  left: 0;
  display: block;
}

/* SVG 内部的元素是运行时生成在另一个作用域里的，scoped 选择器带不上
   属性前缀，必须用 :deep 穿透。 */
.grid :deep(.grid-line) {
  stroke: hsl(220 14% 13% / 4%);
  stroke-width: 1;
}

.grid :deep(.week-line) {
  stroke: hsl(220 14% 13% / 9%);
  stroke-width: 1;
}

.grid :deep(.weekend-bg) {
  fill: hsl(220 14% 13% / 2.4%);
}

.grid :deep(.today-bg) {
  fill: hsl(var(--accent-h) 60% 50% / 7%);
}

.grid :deep(.edge) {
  fill: none;
  stroke: var(--text-ghost);
  stroke-width: 1.2;
  stroke-opacity: 0.55;
}

.grid :deep(.edge.warn) {
  stroke: var(--warning);
  stroke-dasharray: 3 3;
  stroke-opacity: 0.95;
}

/* ---------------------------------- 任务条 -------------------------------- */

.bar-slot {
  position: absolute;
  right: 0;
  left: 0;
}

.bar {
  position: absolute;
  top: 50%;
  display: flex;
  align-items: center;
  gap: 5px;
  height: 20px;
  padding: 0 7px;
  overflow: hidden;
  background: var(--bg-elevated);
  border: 1px solid var(--border-strong);
  border-radius: var(--radius-xs);
  color: var(--text);
  font-size: var(--fs-2xs);
  font-variant-numeric: tabular-nums;
  white-space: nowrap;
  cursor: grab;
  transform: translateY(-50%);
  transition:
    box-shadow var(--dur-fast) var(--ease),
    border-color var(--dur-fast) var(--ease);
}

.bar:hover {
  border-color: var(--text-ghost);
  box-shadow: var(--shadow-xs);
}

.bar:active {
  cursor: grabbing;
}

.bar.doing {
  background: var(--accent-soft);
  border-color: hsl(var(--accent-h) 55% 40% / 30%);
  color: var(--accent);
}

.bar.done {
  background: var(--success-soft);
  border-color: hsl(152 40% 40% / 26%);
  color: var(--success);
}

.bar.canceled {
  background: var(--bg-subtle);
  border-color: var(--border);
  color: var(--text-ghost);
  text-decoration: line-through;
}

/* 虚拟发生：虚线 + 半透明。它必须「看起来还没发生」。 */
.bar.virtual {
  background: transparent;
  border-style: dashed;
  border-color: var(--accent);
  color: var(--accent);
  opacity: 0.72;
}

.bar.unplanned {
  border-style: dashed;
  border-color: var(--text-ghost);
  color: var(--text-faint);
}

/* 冲突整条染红。这是要被看见的信息，不能只靠一个小角标。 */
.bar.conflict {
  border-color: var(--danger);
  box-shadow: inset 0 0 0 1px var(--danger-ring);
}

.bar.warn {
  border-color: var(--warning);
  border-style: dashed;
}

.bar.dragging {
  z-index: 6;
  box-shadow: var(--shadow-md);
  cursor: grabbing;
  transition: none;
}

/* 被窗口裁掉的那一端削平圆角，暗示「这条还有更多在外面」 */
.bar.clip-left {
  border-top-left-radius: 1px;
  border-bottom-left-radius: 1px;
}

.bar.clip-right {
  border-top-right-radius: 1px;
  border-bottom-right-radius: 1px;
}

.bar-text {
  overflow: hidden;
  text-overflow: ellipsis;
}

.flag {
  flex: 0 0 auto;
  padding: 0 4px;
  background: var(--danger-soft);
  border-radius: 3px;
  color: var(--danger);
  font-size: 9.5px;
  line-height: 1.5;
}

/* ---------------------------------- 翻页 --------------------------------- */

.pager {
  position: absolute;
  right: var(--sp-3);
  bottom: var(--sp-3);
  display: flex;
  align-items: center;
  gap: var(--sp-2);
  padding: 3px 4px;
  background: color-mix(in srgb, var(--bg-elevated) 92%, transparent);
  border: 1px solid var(--border);
  border-radius: var(--radius-full);
  box-shadow: var(--shadow-sm);
  backdrop-filter: blur(8px);
}

.pager-btn {
  display: grid;
  place-items: center;
  width: 22px;
  height: 22px;
  padding: 0;
  background: transparent;
  border: none;
  border-radius: var(--radius-full);
  color: var(--text-muted);
  font-size: 15px;
  line-height: 1;
  transition: background-color var(--dur-fast) var(--ease);
}

.pager-btn:hover {
  background: var(--bg-subtle);
  color: var(--text);
}

.pager-text {
  color: var(--text-faint);
  font-size: var(--fs-2xs);
  font-variant-numeric: tabular-nums;
}

/* ---------------------------------- 面板 --------------------------------- */

.panels {
  display: flex;
  flex-direction: column;
  gap: var(--sp-3);
  margin-top: var(--sp-4);
}

.panel {
  padding: var(--sp-4) var(--sp-5);
  background: var(--bg-elevated);
  border: 1px solid var(--border);
  border-radius: var(--radius);
}

.panel-title {
  display: flex;
  flex-wrap: wrap;
  align-items: baseline;
  gap: var(--sp-2);
  margin: 0 0 var(--sp-2);
  color: var(--text);
  font-size: var(--fs-sm);
  font-weight: 600;
  letter-spacing: -0.006em;
}

.panel-hint {
  color: var(--text-faint);
  font-size: var(--fs-xs);
  font-weight: 400;
}

.panel-hint.block {
  display: block;
  line-height: 1.68;
  text-wrap: pretty;
}

.pending,
.warns {
  display: flex;
  flex-direction: column;
  margin: 0;
  padding: 0;
  list-style: none;
}

.pending-item {
  display: flex;
  align-items: center;
  gap: 8px;
  padding: 5px 0;
  border-top: 1px solid var(--hairline);
  font-size: var(--fs-sm);
}

.pending-item:first-child {
  border-top: none;
}

.pending-title {
  flex: 1;
  overflow: hidden;
  color: var(--text-muted);
  text-overflow: ellipsis;
  white-space: nowrap;
}

.warn-row {
  display: flex;
  align-items: flex-start;
  gap: 8px;
  padding: 5px 0;
  color: var(--warning);
  font-size: var(--fs-sm);
  line-height: 1.55;
}

.warn-row.muted {
  color: var(--text-faint);
}

.warn-mark {
  display: grid;
  flex: 0 0 auto;
  place-items: center;
  width: 15px;
  height: 15px;
  margin-top: 2px;
  background: var(--warning-soft);
  border-radius: var(--radius-full);
  color: var(--warning);
  font-size: 9.5px;
  font-weight: 700;
}

.warn-mark.quiet {
  background: var(--bg-subtle);
  color: var(--text-ghost);
}

/* --------------------------------- 响应式 -------------------------------- */

@media (max-width: 900px) {
  .head {
    align-items: flex-start;
  }

  .head-tools {
    width: 100%;
  }

  /* 窄屏把左列收窄，宽度让给时间轴 */
  .labels {
    width: 132px !important;
  }

  .label-row {
    font-size: var(--fs-xs);
  }

  .pager {
    right: var(--sp-2);
    bottom: var(--sp-2);
  }
}

@media (max-width: 640px) {
  .seg-btn {
    padding: 3px 8px;
  }

  .panel {
    padding: var(--sp-3) var(--sp-4);
  }
}
</style>