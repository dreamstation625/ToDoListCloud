<script setup lang="ts">
/**
 * 日历周视图。
 *
 * 为什么先做周视图而不是月视图：
 *   周视图才能容纳「定时日程」——会议有具体钟点，月视图的格子里塞不下
 *   一条 14:00 的会议还要保持可读。而任务只关心「落哪一天」，
 *   放在月视图里也不会有更多信息。所以周视图是信息密度最高、
 *   也最贴合「安排这周做什么」这个真实动作的形态。
 *
 * 布局取舍：7 列固定，每列顶上一个不可滚动的日期头，下面是可滚动的
 * 内容区。这样长列表在列内部滚动，日期头始终可见——否则滚到周三的
 * 午后时，你已经不知道自己看的是哪一天了。
 *
 * 排布的关键口径：
 *   全天条目（任务与全天日程）按服务端算好的 startDateLocal /
 *   endDateLocal 落在格子里，跨日的会在覆盖的每一天都出现一次。
 *   定时日程按 startAt 按窗口时区换算出钟点，放在小时轴上。
 *   两者不混排——混排会让「这天有没有空」变得读不出来。
 */
import { computed, onMounted, ref, watch } from 'vue'
import AppShell from '@/components/AppShell.vue'
import { ApiError } from '@/lib/api'
import {
  addDays,
  dateRange,
  formatCompact,
  formatLocalDate,
  localDateOf,
  daysBetween,
  shiftInstant,
  todayIn,
  weekdayLabel,
} from '@/lib/datetime'
import {
  createEvent,
  deleteEvent,
  getCalendar,
  updateEvent,
} from '@/lib/schedule'
import type { CalendarCell, CalendarEvent, CalendarResult } from '@/lib/types'
import { useWorkbenchStore } from '@/stores/workbench'

const wb = useWorkbenchStore()

/* --------------------------------- 状态 --------------------------------- */

/** 任意一天，用来定位「这一周」。存的是周一。 */
const weekStart = ref(mondayOf(todayIn(wb.timeZone)))
const loading = ref(false)
const err = ref('')
const data = ref<CalendarResult | null>(null)

/** 一小时在轴上占多少像素。48 让 9:00–18:00 正好落在一屏里。 */
const HOUR_H = 48
const DAY_START = 0
const DAY_END = 24

const days = computed(() => dateRange(weekStart.value, 7))
const today = computed(() => todayIn(wb.timeZone))
const nowY = ref(0)

/* --------------------------------- 取数 --------------------------------- */

async function load() {
  loading.value = true
  err.value = ''
  try {
    data.value = await getCalendar({
      from: weekStart.value,
      to: addDays(weekStart.value, 7),
      timeZone: wb.timeZone,
      projectId: wb.filter.projectId || undefined,
      includeSubprojects: true,
    })
    nowY.value = nowOffset()
  } catch (e) {
    err.value = describe(e, '加载日历失败')
    data.value = null
  } finally {
    loading.value = false
  }
}

/** 当前时刻在小时轴上的 y 坐标。不在今天时返回 -1。 */
function nowOffset(): number {
  try {
    const parts = new Intl.DateTimeFormat('en-CA', {
      timeZone: wb.timeZone,
      hour: '2-digit',
      minute: '2-digit',
      hour12: false,
    }).formatToParts(new Date())
    const g = (k: string) => Number(parts.find((p) => p.type === k)?.value ?? 0)
    return ((g('hour') % 24) + g('minute') / 60) * HOUR_H
  } catch {
    return -1
  }
}

onMounted(async () => {
  await wb.loadProjects()
  await load()
})

watch([weekStart, () => wb.filter.projectId], () => void load())

/* ------------------------------- 条目归一 ------------------------------- */

/**
 * 一条在某一格里出现的内容。
 *
 * 同一条跨日条目会在多天各出现一次，因此 `key` 必须带上日期——
 * 用 id 当 key 会让 Vue 认为「同一条」被渲染了七次而只保留一个。
 */
interface Slot {
  key: string
  /** 这条在「这一格」里是第几天（从 0 起），用于画「续」「止」角标。 */
  partIndex: number
  partTotal: number
  cell: CalendarCell
  /** 定时条目的起止钟点（小时，带小数）。全天条目为 null。 */
  startHour: number | null
  endHour: number | null
  title: string
}

function slotsFor(date: string): Slot[] {
  const items = data.value?.items ?? []
  const out: Slot[] = []
  for (const c of items) {
    const s = c.startDateLocal
    const e = c.endDateLocal || s
    if (!s) continue
    if (date < s || date > e) continue

    const partIndex = daysBetween(s, date)
    const partTotal = daysBetween(s, e) + 1

    if (c.allDay || c.type === 'event' && c.allDay) {
      out.push({ key: `${c.type}:${c.id || c.occurrenceKey}:${date}`, partIndex, partTotal, cell: c, startHour: null, endHour: null, title: c.title })
      continue
    }

    // 定时条目的钟点按窗口时区换算。跨日的定时条目在每一天的
    // 起点/终点不同（第一天从 22:00 到 24:00，第二天 0:00 到 2:00），
    // 所以按 partIndex 分别取端点。
    const startIso = c.startAt
    const endIso = c.endAt || c.startAt
    if (!startIso) continue
    const endValue = endIso || startIso

    const sDay = localDateOf(startIso, wb.timeZone)
    const eDay = localDateOf(endValue, wb.timeZone)

    let sh = hourOf(startIso)
    let eh = hourOf(endValue)
    if (date > sDay && date <= eDay) sh = 0
    if (date < eDay && date >= sDay) eh = 24
    if (!(eh > sh)) eh = Math.min(24, sh + 0.5)

    out.push({
      key: `${c.type}:${c.id || c.occurrenceKey}:${date}`,
      partIndex,
      partTotal,
      cell: c,
      startHour: Math.max(0, sh),
      endHour: Math.min(24, eh),
      title: c.title,
    })
  }
  // 全天的排前面（需求：全天条目固定在上方区域），定时按开始钟点排。
  out.sort((a, b) => {
    const aAll = a.startHour === null ? 0 : 1
    const bAll = b.startHour === null ? 0 : 1
    if (aAll !== bAll) return aAll - bAll
    return (a.startHour ?? 0) - (b.startHour ?? 0)
  })
  return out
}

function hourOf(iso: string): number {
  try {
    const parts = new Intl.DateTimeFormat('en-CA', {
      timeZone: wb.timeZone,
      hour: '2-digit',
      minute: '2-digit',
      hour12: false,
    }).formatToParts(new Date(iso))
    const g = (k: string) => Number(parts.find((p) => p.type === k)?.value ?? 0)
    return (g('hour') % 24) + g('minute') / 60
  } catch {
    return 0
  }
}

/** 一天里全天的条目与定时的条目分开取，界面上一上一下两个区域。 */
function allDaySlots(date: string): Slot[] {
  return slotsFor(date).filter((s) => s.startHour === null)
}

function timedSlots(date: string): Slot[] {
  return slotsFor(date).filter((s) => s.startHour !== null)
}

/** 一周里是否出现过任何定时条目。没有就整条小时轴都收起来省空间。 */
const hasTimed = computed(() =>
  days.value.some((d) => timedSlots(d).length > 0) || (data.value?.items ?? []).some((c) => !c.allDay),
)

const hours = computed(() => {
  const out: number[] = []
  for (let h = DAY_START; h < DAY_END; h++) out.push(h)
  return out
})

/* --------------------------------- 拖动 --------------------------------- */

/**
 * 拖动一条日程。
 *
 * 只有日程能拖。任务在这里不拖：任务不是「在这天有件事」，
 * 而是「这段时间要做这件事」，它的起止是一个区间，日历的格子里
 * 放不下这个区间的编辑语义。任务改期去甘特图。
 */
const drag = ref<{
  id: string
  version: number
  origDate: string
  currentDate: string
  allDay: boolean
  title: string
  note: string
  startDate: string | null
  endDate: string | null
  startAt: string | null
  endAt: string | null
  timeZone: string
  deltaDays: number
} | null>(null)

function onEventDown(ev: PointerEvent, slot: Slot, date: string) {
  if (ev.button !== 0) return
  const c = slot.cell
  // 虚拟发生与任务不参与拖动。
  if (c.type !== 'event' || !c.id) return
  ev.preventDefault()
  drag.value = {
    id: c.id,
    version: 0,
    origDate: c.startDateLocal,
    currentDate: date,
    allDay: c.allDay,
    title: c.title,
    note: '',
    startDate: c.startDate ?? null,
    endDate: c.endDate ?? null,
    startAt: c.startAt ?? null,
    endAt: c.endAt ?? null,
    timeZone: wb.timeZone,
    deltaDays: 0,
  }
  window.addEventListener('pointermove', onDragMove)
  window.addEventListener('pointerup', onDragUp, { once: true })
}

function onDragMove(ev: PointerEvent) {
  const g = drag.value
  if (!g) return
  const el = document.elementFromPoint(ev.clientX, ev.clientY) as HTMLElement | null
  const col = el?.closest<HTMLElement>('[data-date]')
  const date = col?.dataset.date
  if (!date || date === g.currentDate) return
  g.currentDate = date
  g.deltaDays = daysBetween(g.origDate, date)
}

async function onDragUp() {
  window.removeEventListener('pointermove', onDragMove)
  const g = drag.value
  drag.value = null
  if (!g || g.deltaDays === 0) return

  err.value = ''
  try {
    // 先读一次拿到最新 version：日程更新是整体替换且必须带 version。
    const fresh = await fetchEvent(g.id)
    const patch: Parameters<typeof updateEvent>[1] = {
      title: fresh.title,
      note: fresh.note,
      allDay: fresh.allDay,
      timeZone: fresh.timeZone,
      version: fresh.version,
    }
    if (fresh.allDay) {
      patch.startDate = fresh.startDate ? addDays(fresh.startDate, g.deltaDays) : null
      patch.endDate = fresh.endDate ? addDays(fresh.endDate, g.deltaDays) : null
    } else {
      // 定时日程按墙钟平移：跨夏令时的那一周不会把 09:00 的会漂走。
      patch.startAt = fresh.startAt ? shiftInstant(fresh.startAt, fresh.timeZone, g.deltaDays) : null
      patch.endAt = fresh.endAt ? shiftInstant(fresh.endAt, fresh.timeZone, g.deltaDays) : null
    }
    await updateEvent(g.id, patch)
    await load()
  } catch (e) {
    // 失败不做局部修补，直接重拉：服务端才是事实。
    err.value = describe(e, '拖动失败，已还原')
    await load()
  }
}

/**
 * 读一条日程。
 *
 * 这里没有单独导一个 getEvent，是因为只有拖动这一处需要「先读再改」，
 * 为它单独加一个导出会让 schedule.ts 的接口面多一条很少被用到的路径。
 * 直接走统一的 request 封装即可。
 */
async function fetchEvent(id: string): Promise<CalendarEvent> {
  const { api } = await import('@/lib/api')
  return api.get<CalendarEvent>(`/api/v1/events/${id}`)
}

/* -------------------------------- 新建日程 ------------------------------- */

const composer = ref<{ date: string; allDay: boolean; title: string; busy: boolean } | null>(null)

function openComposer(date: string, allDay = true) {
  composer.value = { date, allDay, title: '', busy: false }
}

async function submitComposer() {
  const c = composer.value
  if (!c || c.busy) return
  const title = c.title.trim()
  if (!title) return
  c.busy = true
  err.value = ''
  try {
    if (c.allDay) {
      // 只给开始日期，结束日由服务端落次日——这是「一整天」的正确定义，
      // 前端自己算次日只会重复一遍同一个规则并多一个出错点。
      await createEvent({ title, allDay: true, startDate: c.date, timeZone: wb.timeZone })
    } else {
      // 默认排在这天 09:00–10:00。
      const start = zonedLocalToISO(c.date, 9)
      const end = zonedLocalToISO(c.date, 10)
      await createEvent({ title, allDay: false, startAt: start, endAt: end, timeZone: wb.timeZone })
    }
    composer.value = null
    await load()
  } catch (e) {
    err.value = describe(e, '新建日程失败')
    c.busy = false
  }
}

/**
 * 把「某天的第 h 点」按窗口时区换算成绝对时刻。
 *
 * 不能用 new Date(`${date}T09:00`)：那会按浏览器本地时区解释，
 * 浏览器与实例时区不同时就会差几小时。两趟求偏移与 shiftInstant 同理。
 */
function zonedLocalToISO(date: string, hour: number): string {
  const naive = Date.parse(`${date}T${String(hour).padStart(2, '0')}:00:00Z`)
  if (Number.isNaN(naive)) return new Date().toISOString()
  let guess = naive
  for (let i = 0; i < 2; i++) {
    const p = offsetMinutes(guess, wb.timeZone)
    guess = naive - p * 60000
  }
  return new Date(guess).toISOString().replace(/\.\d{3}Z$/, 'Z')
}

/** 该时刻在指定时区相对 UTC 的偏移（分钟）。 */
function offsetMinutes(ms: number, timeZone: string): number {
  const d = new Date(ms)
  try {
    const fmt = new Intl.DateTimeFormat('en-CA', {
      timeZone,
      year: 'numeric',
      month: '2-digit',
      day: '2-digit',
      hour: '2-digit',
      minute: '2-digit',
      second: '2-digit',
      hour12: false,
    })
    const parts = fmt.formatToParts(d)
    const g = (k: string) => Number(parts.find((p) => p.type === k)?.value ?? 0)
    const asUTC = Date.UTC(g('year'), g('month') - 1, g('day'), g('hour') % 24, g('minute'), g('second'))
    return (asUTC - ms) / 60000
  } catch {
    return -d.getTimezoneOffset()
  }
}

/* --------------------------------- 操作 --------------------------------- */

async function removeEvent(slot: Slot) {
  const c = slot.cell
  if (!c.id) return
  if (!window.confirm(`删除日程「${c.title}」？日程没有回收站，删除即消失。`)) return
  err.value = ''
  try {
    const fresh = await fetchEvent(c.id)
    await deleteEvent(c.id, fresh.version)
    await load()
  } catch (e) {
    err.value = describe(e, '删除日程失败')
  }
}

function shiftWeek(n: number) {
  weekStart.value = addDays(weekStart.value, n * 7)
}

function gotoThisWeek() {
  weekStart.value = mondayOf(todayIn(wb.timeZone))
}

/** 该日期所在周的周一。 */
function mondayOf(date: string): string {
  const w = weekdayLabel(date)
  const idx = ['日', '一', '二', '三', '四', '五', '六'].indexOf(w)
  // 周一 = 1。周日（0）要回退 6 天，其余回退 idx-1 天。
  return addDays(date, idx === 0 ? -6 : 1 - idx)
}

/* ------------------------------- 展示辅助 ------------------------------- */

function describe(e: unknown, fallback: string): string {
  if (e instanceof ApiError) {
    if (e.code === 'request.version_conflict') {
      return '这条日程刚在别处被改过，已重新加载。'
    }
    return e.message
  }
  if (e instanceof Error) return e.message
  return fallback
}

/** 一个小时刻度上的标签：0 点不写，避免与上一天的分隔线混在一起。 */
function hourLabel(h: number): string {
  if (h === 0) return ''
  return `${h}:00`
}

const weekLabel = computed(() => {
  const d = days.value
  if (!d.length) return ''
  const end = d[d.length - 1]
  return `${formatLocalDate(d[0], true)} – ${formatLocalDate(end)}`
})

const projectName = computed(() => {
  const id = wb.filter.projectId
  return id ? (wb.projectIndex.get(id)?.name ?? '') : ''
})

/** 任务的状态决定它的底色：完成任务在日历上应当看得出已经完成。 */
function cellClass(c: CalendarCell): string {
  if (c.virtual) return 'virtual'
  if (c.type === 'event') return 'event'
  if (c.status === 'completed') return 'done'
  if (c.status === 'canceled') return 'canceled'
  if (c.conflict) return 'conflict'
  return 'task'
}

/** 跨日条目的角标：第一天写「始」，最后一天写「止」，中间不写。 */
function partMark(slot: Slot): string {
  if (slot.partTotal <= 1) return ''
  if (slot.partIndex === 0) return '始'
  if (slot.partIndex === slot.partTotal - 1) return '止'
  return '续'
}
</script>

<template>
  <AppShell>
    <div class="page">
      <header class="head">
        <div>
          <p class="eyebrow">日历{{ projectName ? ` · ${projectName}` : '' }}</p>
          <h1 class="display">{{ weekLabel }}</h1>
        </div>
        <div class="head-tools">
          <button class="btn btn-ghost sm" type="button" @click="shiftWeek(-1)">上一周</button>
          <button class="btn btn-ghost sm" type="button" @click="gotoThisWeek">本周</button>
          <button class="btn btn-ghost sm" type="button" @click="shiftWeek(1)">下一周</button>
        </div>
      </header>

      <p v-if="err" class="alert alert-error">{{ err }}</p>

      <div v-if="loading && !data" class="week-skeleton skeleton" aria-hidden="true" />

      <div v-else-if="data" class="week">
        <!-- 表头：星期 + 日期。今天用玉色标记，靠颜色而不是加粗边框，
             一屏七个格子里边框太多会显得脏。 -->
        <div class="week-head">
          <div class="gutter-head" aria-hidden="true" />
          <div
            v-for="d in days"
            :key="`h-${d}`"
            class="day-head"
            :class="{ today: d === today }"
          >
            <span class="wd">周{{ weekdayLabel(d) }}</span>
            <span class="dd">{{ formatCompact(d) }}</span>
            <button
              class="add"
              type="button"
              title="在这天加一条日程"
              @click="openComposer(d, true)"
            >
              +
            </button>
          </div>
        </div>

        <!-- 全天区：任务与全天日程都在这里。它与下面的小时轴分开，
             因为「这一天有这件事」和「这一天某个时刻有这件事」
             是两种不同的排期，混排后读不出空闲。 -->
        <div class="allday">
          <div class="gutter">
            <span class="gutter-label">全天</span>
          </div>
          <div
            v-for="d in days"
            :key="`a-${d}`"
            class="allday-col"
            :data-date="d"
            @dblclick="openComposer(d, true)"
          >
            <div
              v-for="slot in allDaySlots(d)"
              :key="slot.key"
              class="item"
              :class="[cellClass(slot.cell), { dragging: drag && drag.id === slot.cell.id }]"
              :title="slot.title"
              @pointerdown="onEventDown($event, slot, d)"
            >
              <span v-if="partMark(slot)" class="part">{{ partMark(slot) }}</span>
              <span class="item-text">{{ slot.title }}</span>
              <button
                v-if="slot.cell.type === 'event' && slot.cell.id"
                class="del"
                type="button"
                title="删除日程"
                @pointerdown.stop
                @click.stop="removeEvent(slot)"
              >
                ×
              </button>
            </div>
          </div>
        </div>

        <!-- 小时轴：只有定时条目时才有意义 -->
        <div v-if="hasTimed" class="timed">
          <div class="gutter">
            <div v-for="h in hours" :key="`g-${h}`" class="hour-mark" :style="{ height: `${HOUR_H}px` }">
              <span>{{ hourLabel(h) }}</span>
            </div>
          </div>
          <div
            v-for="d in days"
            :key="`t-${d}`"
            class="timed-col"
            :data-date="d"
            @dblclick="openComposer(d, false)"
          >
            <div
              v-for="h in hours"
              :key="`l-${d}-${h}`"
              class="hour-line"
              :style="{ top: `${(h - 0) * HOUR_H}px` }"
            />
            <div v-if="d === today && nowY >= 0" class="now-line" :style="{ top: `${nowY}px` }">
              <span class="now-dot" />
            </div>
            <div
              v-for="slot in timedSlots(d)"
              :key="slot.key"
              class="event-block"
              :class="{ dragging: drag && drag.id === slot.cell.id }"
              :style="{
                top: `${(slot.startHour ?? 0) * HOUR_H}px`,
                height: `${Math.max(18, ((slot.endHour ?? 0) - (slot.startHour ?? 0)) * HOUR_H - 2)}px`,
              }"
              :title="`${slot.title} ${Math.floor(slot.startHour ?? 0)}:${String(Math.round(((slot.startHour ?? 0) % 1) * 60)).padStart(2, '0')}`"
              @pointerdown="onEventDown($event, slot, d)"
            >
              <span class="event-time">
                {{ Math.floor(slot.startHour ?? 0) }}:{{
                  String(Math.round(((slot.startHour ?? 0) % 1) * 60)).padStart(2, '0')
                }}
              </span>
              <span class="item-text">{{ slot.title }}</span>
            </div>
          </div>
        </div>

        <!-- 只有全天条目时给一条提示，说明为什么看不到小时轴 -->
        <p v-else class="no-timed">
          这一周没有定时条目。在某一格双击可以新建一条日程。
        </p>
      </div>

      <!-- 新建日程的浮层。做成内联卡片而不是模态框：新建日程是轻动作，
           弹一个遮罩会打断「扫一眼这一周」的节奏。 -->
      <Transition name="composer">
        <form v-if="composer" class="composer anim-scale-in" @submit.prevent="submitComposer">
          <p class="composer-head">
            在 <strong>{{ formatLocalDate(composer.date) }}</strong> 加一条
          </p>
          <input
            v-model="composer.title"
            class="input"
            type="text"
            maxlength="500"
            placeholder="日程标题，例如「项目周会」"
            aria-label="日程标题"
            autofocus
            @keydown.esc="composer = null"
          />
          <div class="composer-row">
            <div class="kind" role="group" aria-label="日程类型">
              <button
                type="button"
                class="chip"
                :class="{ on: composer.allDay }"
                @click="composer.allDay = true"
              >
                全天
              </button>
              <button
                type="button"
                class="chip"
                :class="{ on: !composer.allDay }"
                @click="composer.allDay = false"
              >
                定时（09:00–10:00）
              </button>
            </div>
            <span class="spacer" />
            <button class="btn btn-ghost sm" type="button" @click="composer = null">取消</button>
            <button class="btn sm" type="submit" :disabled="composer.busy || !composer.title.trim()">
              {{ composer.busy ? '保存中…' : '加进日历' }}
            </button>
          </div>
        </form>
      </Transition>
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
  gap: var(--sp-2);
}

.sm {
  padding: 5px 12px;
  font-size: var(--fs-sm);
}

.week-skeleton {
  height: 480px;
  border-radius: var(--radius-lg);
}

/* --------------------------------- 周框架 -------------------------------- */

.week {
  background: var(--bg-elevated);
  border: 1px solid var(--border);
  border-radius: var(--radius-lg);
  box-shadow: var(--shadow-xs);
  overflow: hidden;
}

/* 七列等宽 + 一条 44px 的时间刻度槽。两处（表头、全天、小时轴）
   必须用同一套列宽，否则竖向的格线会对不齐。 */
.week-head,
.allday,
.timed {
  display: grid;
  grid-template-columns: 44px repeat(7, minmax(0, 1fr));
}

.week-head {
  border-bottom: 1px solid var(--border);
  background: var(--bg-subtle);
}

.gutter-head {
  border-right: 1px solid var(--hairline);
}

.day-head {
  position: relative;
  display: flex;
  align-items: baseline;
  justify-content: center;
  gap: 6px;
  padding: 9px 6px;
  border-left: 1px solid var(--hairline);
}

.day-head.today {
  background: var(--accent-soft);
}

.day-head .wd {
  color: var(--text-faint);
  font-size: var(--fs-2xs);
  letter-spacing: 0.04em;
}

.day-head .dd {
  color: var(--text);
  font-size: var(--fs-sm);
  font-weight: 600;
  font-variant-numeric: tabular-nums;
}

.day-head.today .wd,
.day-head.today .dd {
  color: var(--accent);
}

/* 加号只在悬停这一列时出现：常驻七个加号会很吵 */
.add {
  position: absolute;
  top: 50%;
  right: 4px;
  display: grid;
  place-items: center;
  width: 18px;
  height: 18px;
  padding: 0;
  background: var(--bg-elevated);
  border: 1px solid var(--border);
  border-radius: var(--radius-full);
  color: var(--text-faint);
  font-size: 12px;
  line-height: 1;
  opacity: 0;
  transform: translateY(-50%);
  transition:
    opacity var(--dur-fast) var(--ease),
    color var(--dur-fast) var(--ease),
    border-color var(--dur-fast) var(--ease);
}

.day-head:hover .add {
  opacity: 1;
}

.add:hover {
  border-color: var(--accent);
  color: var(--accent);
}

/* -------------------------------- 全天区 -------------------------------- */

.allday {
  border-bottom: 1px solid var(--border);
}

.gutter {
  display: flex;
  flex-direction: column;
  border-right: 1px solid var(--hairline);
  background: var(--bg-subtle);
}

.gutter-label {
  padding: 6px 4px;
  color: var(--text-ghost);
  font-size: 9.5px;
  letter-spacing: 0.08em;
  text-align: center;
  text-transform: uppercase;
}

.allday-col {
  display: flex;
  flex-direction: column;
  gap: 3px;
  min-height: 56px;
  padding: 5px 4px;
  border-left: 1px solid var(--hairline);
  transition: background-color var(--dur-fast) var(--ease);
}

.allday-col:hover {
  background: hsl(220 14% 13% / 1.6%);
}

/* --------------------------------- 条目 --------------------------------- */

.item {
  display: flex;
  align-items: center;
  gap: 4px;
  min-height: 19px;
  padding: 2px 5px;
  overflow: hidden;
  background: var(--bg-subtle);
  border: 1px solid transparent;
  border-left: 2px solid var(--text-ghost);
  border-radius: var(--radius-xs);
  color: var(--text);
  font-size: var(--fs-2xs);
  line-height: 1.4;
  cursor: pointer;
  transition:
    background-color var(--dur-fast) var(--ease),
    border-color var(--dur-fast) var(--ease);
}

.item:hover {
  background: var(--bg-sunken);
}

/* 任务：细左边线 + 中性底。它不是一个「事件」，不该和日程同样重。 */
.item.task {
  background: hsl(220 14% 13% / 3.5%);
  border-left-color: var(--text-ghost);
  color: var(--text-muted);
}

.item.task.done {
  opacity: 0.55;
  text-decoration: line-through;
}

.item.task.canceled {
  opacity: 0.45;
  text-decoration: line-through;
}

.item.task.conflict {
  border-left-color: var(--danger);
  color: var(--danger);
}

/* 日程：玉色左边线 + 略实的底。它是有确定时间的外部承诺。 */
.item.event {
  background: var(--accent-softer);
  border-left-color: var(--accent);
  color: var(--accent-active, var(--accent));
}

/* 虚拟发生：虚线左边线。它还没成为事实。 */
.item.virtual {
  background: transparent;
  border: 1px dashed hsl(var(--accent-h) 50% 45% / 40%);
  border-left: 2px dashed var(--accent);
  color: var(--accent);
  font-style: italic;
  opacity: 0.78;
}

.item.dragging {
  z-index: 5;
  box-shadow: var(--shadow-md);
  cursor: grabbing;
}

.part {
  flex: 0 0 auto;
  padding: 0 3px;
  background: hsl(0 0% 100% / 55%);
  border-radius: 2px;
  color: var(--text-faint);
  font-size: 8.5px;
  font-style: normal;
  letter-spacing: 0.06em;
}

.item-text {
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.del {
  flex: 0 0 auto;
  width: 13px;
  height: 13px;
  padding: 0;
  margin-left: auto;
  background: transparent;
  border: none;
  border-radius: 2px;
  color: var(--text-ghost);
  font-size: 11px;
  line-height: 1;
  opacity: 0;
}

.item:hover .del {
  opacity: 1;
}

.del:hover {
  background: var(--danger-soft);
  color: var(--danger);
}

/* -------------------------------- 小时轴 -------------------------------- */

.timed {
  position: relative;
  max-height: 620px;
  overflow-y: auto;
}

.hour-mark {
  position: relative;
  padding: 2px 4px 0;
  color: var(--text-ghost);
  font-size: 9.5px;
  font-variant-numeric: tabular-nums;
  text-align: right;
}

/* 刻度文字贴在格线下方一点点，而不是垂直居中：
   居中的话 9:00 会正好压在 8:00 与 9:00 之间的格线上下，读起来指代不明。 */
.hour-mark span {
  position: relative;
  top: -6px;
}

.timed-col {
  position: relative;
  border-left: 1px solid var(--hairline);
}

.hour-line {
  position: absolute;
  right: 0;
  left: 0;
  height: 1px;
  background: var(--hairline);
  pointer-events: none;
}

/* 每 6 小时加深一次，给长条一个参照系 */
.timed-col .hour-line:nth-child(6n + 1) {
  background: hsl(220 14% 13% / 9%);
}

.now-line {
  position: absolute;
  z-index: 3;
  right: 0;
  left: 0;
  height: 1.5px;
  background: var(--danger);
  pointer-events: none;
}

.now-dot {
  position: absolute;
  top: -2.5px;
  left: -3px;
  width: 6px;
  height: 6px;
  background: var(--danger);
  border-radius: var(--radius-full);
}

.event-block {
  position: absolute;
  right: 3px;
  left: 3px;
  display: flex;
  flex-direction: column;
  gap: 1px;
  padding: 3px 5px;
  overflow: hidden;
  background: var(--accent-soft);
  border: 1px solid hsl(var(--accent-h) 55% 40% / 22%);
  border-left: 2px solid var(--accent);
  border-radius: var(--radius-xs);
  color: var(--accent);
  font-size: var(--fs-2xs);
  line-height: 1.35;
  cursor: grab;
  transition:
    box-shadow var(--dur-fast) var(--ease),
    filter var(--dur-fast) var(--ease);
}

.event-block:hover {
  filter: brightness(0.98);
  box-shadow: var(--shadow-xs);
}

.event-block.dragging {
  z-index: 6;
  box-shadow: var(--shadow-md);
  cursor: grabbing;
}

.event-time {
  flex: 0 0 auto;
  font-variant-numeric: tabular-nums;
  font-size: 9.5px;
  opacity: 0.8;
}

.no-timed {
  padding: var(--sp-6) var(--sp-5);
  color: var(--text-faint);
  font-size: var(--fs-sm);
  text-align: center;
}

/* ------------------------------- 新建浮层 ------------------------------- */

.composer {
  position: sticky;
  bottom: 0;
  z-index: 20;
  display: flex;
  flex-direction: column;
  gap: var(--sp-2);
  max-width: 560px;
  padding: var(--sp-4);
  margin: var(--sp-4) auto 0;
  background: var(--bg-elevated);
  border: 1px solid var(--border);
  border-radius: var(--radius-lg);
  box-shadow: var(--shadow-lg);
}

.composer-head {
  color: var(--text-muted);
  font-size: var(--fs-sm);
}

.composer-head strong {
  color: var(--text);
  font-weight: 600;
}

.composer-row {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: var(--sp-2);
}

.kind {
  display: flex;
  gap: 4px;
}

.chip {
  padding: 4px 11px;
  background: var(--bg-elevated);
  border: 1px solid var(--border);
  border-radius: var(--radius-full);
  color: var(--text-muted);
  font-size: var(--fs-sm);
  transition:
    background-color var(--dur-fast) var(--ease),
    border-color var(--dur-fast) var(--ease),
    color var(--dur-fast) var(--ease);
}

.chip:hover {
  border-color: var(--border-strong);
  color: var(--text);
}

.chip.on {
  background: var(--accent-soft);
  border-color: var(--accent);
  color: var(--accent);
  font-weight: 550;
}

.spacer {
  flex: 1;
}

.composer-enter-active,
.composer-leave-active {
  transition:
    opacity var(--dur) var(--ease-out),
    transform var(--dur) var(--ease-out);
}

.composer-enter-from,
.composer-leave-to {
  opacity: 0;
  transform: translateY(10px);
}

/* -------------------------------- 响应式 -------------------------------- */

@media (max-width: 900px) {
  .head {
    align-items: flex-start;
  }

  /* 窄屏把时间刻度槽收窄，七列仍要有的放矢 */
  .week-head,
  .allday,
  .timed {
    grid-template-columns: 32px repeat(7, minmax(0, 1fr));
  }

  .day-head {
    gap: 3px;
    padding: 7px 3px;
  }

  .day-head .wd {
    display: none;
  }

  .allday-col {
    min-height: 44px;
    padding: 4px 2px;
  }

  .item {
    padding: 2px 3px;
    font-size: 9.5px;
  }

  .gutter-label {
    font-size: 8.5px;
  }
}

@media (max-width: 640px) {
  .composer {
    max-width: none;
  }
}
</style>