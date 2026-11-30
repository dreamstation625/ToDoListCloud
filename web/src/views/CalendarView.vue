<script setup lang="ts">
/**
 * 日历。
 *
 * 三种跨度：周（7 天连续网格）、1 个月、近三个月、近半年。
 *
 * 为什么周视图和月视图是两套渲染而不是「同一套网格换个长度」：
 *   周视图的核心是小时轴——会议有具体钟点，要能看出「周三下午三点有个会」，
 *   这需要一列 24 小时、可滚动的时间尺。月视图的核心是「这个月大致什么
 *   节奏」，一格只有一百多像素宽，画不下 24 小时刻度，只能把定时条目缩成
 *   一条带钟点的小字。两者信息形态不同，硬用一套代码必然有一边将就。
 *   分开之后各自都能把注释和取舍写清楚，代价是两段模板，可接受。
 *
 * 跨度口径（用户确认过的两条）：
 *   1. 「1 个月 / 近三个月 / 近半年」= 连续的月格子，7 列一周纵向排开。
 *   2. 起点按自然月对齐：从「窗口最后一该包含的月份」的 1 号起算。
 *      「近三个月」= 本月 + 前两个月，「近半年」= 本月 + 前五个月。
 *      这样切换跨度时今天始终在视野内，跨月滚动也切在月边界上。
 *
 * 周视图保留而不是被月视图取代：需求文档第 198 行写的是「月视图、周视图」
 * 两者都要，而代码里一直只有周视图。这次是把缺的那一半补上，不是替换。
 */
import { computed, onMounted, ref, watch } from 'vue'
import AppShell from '@/components/AppShell.vue'
import { ApiError } from '@/lib/api'
import {
  addDays,
  dateRange,
  daysBetween,
  formatCompact,
  formatLocalDate,
  localDateOf,
  shiftInstant,
  todayIn,
  weekdayLabel,
  weekdayOf,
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

/* --------------------------------- 跨度 --------------------------------- */

/**
 * 视图跨度。
 *
 * 用「月数」而不是「天数」作为单位，因为起点口径是自然月对齐：
 * 0 表示周视图，1/3/6 表示含本月在内的连续几个月。月长不同（28~31 天）
 * 由 calendarMonths 自己按真实月份算，不在这里折成天数。
 */
type Span = 0 | 1 | 3 | 6

const SPANS: { value: Span; label: string }[] = [
  { value: 0, label: '周' },
  { value: 1, label: '1 个月' },
  { value: 3, label: '近三个月' },
  { value: 6, label: '近半年' },
]

const span = ref<Span>(0)

/** 周视图：任意一天，用来定位「这一周」。存的是周一。 */
const weekStart = ref(mondayOf(todayIn(wb.timeZone)))

/**
 * 月视图：窗口第一个月的 1 号（YYYY-MM-01）。
 *
 * 存月份第一天而不是「某个月份序号」，是为了让取数区间、格子生成、
 * 标题格式化三处都用同一个字符串，省掉处处拼接月号。
 */
const anchorMonth = ref(monthStartOf(todayIn(wb.timeZone)))

const loading = ref(false)
const err = ref('')
const data = ref<CalendarResult | null>(null)

/** 一小时在轴上占多少像素。48 让 9:00–18:00 正好落在一屏里。 */
const HOUR_H = 48
const DAY_START = 0
const DAY_END = 24

/**
 * 月视图每个月的格子。
 *
 * 补格是月视图必须的：2026 年 11 月 1 号是周日，不补的话第一行只有一格，
 * 星期几和列就对不上了。补齐到整周（周一起）之后，任何时候看「第三列」
 * 都知道是星期三。
 */
interface MonthBlock {
  key: string
  /** 「2026 年 11 月」 */
  label: string
  /** 这个月的 1 号，用来判断一格属于本月还是补出来的邻月。 */
  first: string
  /** 这个月最后一天。 */
  last: string
  /** 整周对齐后的格子，长度是 7 的倍数，可能跨到前后月。 */
  cells: string[]
}

const monthBlocks = computed<MonthBlock[]>(() => {
  if (span.value === 0) return []
  const out: MonthBlock[] = []
  let first = anchorMonth.value
  for (let i = 0; i < span.value; i++) {
    const last = monthEndOf(first)
    /* 往前补到周一、往后补到周日。
       往后补的天数是 (7 - weekdayOf(last)) % 7：last 是周日时补 0 天，
       是周一时补 6 天。不写成「6 - weekdayOf」是因为周日要为 0 而不是 6。 */
    const gridStart = mondayOf(first)
    const tail = (7 - weekdayOf(last)) % 7
    out.push({
      key: first,
      label: `${first.slice(0, 4)} 年 ${Number(first.slice(5, 7))} 月`,
      first,
      last,
      cells: dateRange(gridStart, daysBetween(gridStart, last) + 1 + tail),
    })
    first = addDays(last, 1)
  }
  return out
})

/**
 * 取数窗口的起止。左闭右开。
 *
 * 月视图的边界必须跟着**格子**走，不能按「月的 1 号到月底」算：
 * 末尾那个月往后补了几天邻月格子，那些格子如果在取数窗口之外，
 * 就会显示成空白——看着像「下个月开头没安排」，其实是没取到。
 */
const windowStart = computed(() =>
  span.value === 0 ? weekStart.value : (monthBlocks.value[0]?.cells[0] ?? anchorMonth.value),
)

const windowEnd = computed(() => {
  if (span.value === 0) return addDays(weekStart.value, 7)
  const blocks = monthBlocks.value
  const lastBlock = blocks[blocks.length - 1]
  if (!lastBlock) return addDays(anchorMonth.value, 1)
  return addDays(lastBlock.cells[lastBlock.cells.length - 1], 1)
})

/** 窗口内逐日的日历日列表。取数与判定都以它为准。 */
const days = computed(() =>
  dateRange(windowStart.value, daysBetween(windowStart.value, windowEnd.value)),
)

const today = computed(() => todayIn(wb.timeZone))
const nowY = ref(0)

/* --------------------------------- 取数 --------------------------------- */

async function load() {
  loading.value = true
  err.value = ''
  try {
    data.value = await getCalendar({
      from: windowStart.value,
      to: windowEnd.value,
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

/*
 * 必须同时监听 windowEnd。
 *
 * 只监听 windowStart 会漏掉一种切跨度：从「1 个月」切到「近三个月」时，
 * 两者第一个月是同一个月，windowStart 一点没变，而 windowEnd 往后延了
 * 两个月。只盯起点的话不会重新取数，后面几个月渲染出来就是空的——
 * 而且格子在、表头也在，看着像「那几个月真没安排」，不是像报错。
 *
 * 这个坑第一版就踩了，是验收脚本里「切到近三个月 → 3 个月块」这条断言
 * 通过才暴露出来的：断言查的是月块数量，而月块是本地算的、不看数据，
 * 于是它通过了。所以后来补了「切跨度后新月份里有数据」的断言。
 */
watch([windowStart, windowEnd, () => wb.filter.projectId], () => void load())

/* ------------------------------- 跨度切换 ------------------------------- */

/**
 * 切跨度时保持「定位点」不动。
 *
 * 周视图之间切要保住周一，周视图和月视图之间切要保住月份。两者是两套
 * 坐标，所以按目标跨度分别换算，不能只清空其一——用户从「2026 年 3 月」
 * 切到周视图，落回今天那一周会让人彻底失去方位。
 *
 * 进月视图时锚点要用「含本月的窗口起点」而不是「本月」：
 * 窗口口径是「本月往前 n-1 个月」，这样才能保证切过去的当下今天在视野里。
 * 直接用本月当锚点，切到「近半年」就变成「本月起往后半年」，今天挤在最
 * 顶上，和「近」的意思正好相反。
 */
function setSpan(next: Span): void {
  if (span.value === next) return
  if (next === 0) {
    // 从月视图进周视图：跳到「窗口第一天所在的那一周」。
    weekStart.value = mondayOf(windowStart.value)
  } else {
    // 从周视图进月视图：以当前周所在月为「含今天的那一月」，往前铺开。
    anchorMonth.value = addMonths(monthStartOf(weekStart.value), -(next - 1))
  }
  span.value = next
}

/** 往前/后翻一屏。周视图翻 7 天，月视图翻对应月数。 */
function shift(n: number): void {
  if (span.value === 0) {
    weekStart.value = addDays(weekStart.value, n * 7)
    return
  }
  /* 月视图按「整月」平移，不是按天数。
     月长 28~31 天不等，用「减 n*30 天」去翻会让锚点逐月漂，
     翻个十几屏之后月份就对不上了。 */
  anchorMonth.value = addMonths(anchorMonth.value, n * span.value)
}

function gotoNow(): void {
  if (span.value === 0) {
    weekStart.value = mondayOf(todayIn(wb.timeZone))
  } else {
    /* 月视图回到「含今天的那个窗口」。
       窗口是「本月往前 n 个月」，所以锚点应该是今天再往前 n-1 个月，
       这样今天正好落在窗口最后一个月里，而不是第一个月。 */
    anchorMonth.value = addMonths(monthStartOf(todayIn(wb.timeZone)), -(span.value - 1))
  }
}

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

/** 该日期所在周的周一。 */
function mondayOf(date: string): string {
  // weekdayOf 返回 0=周日 … 6=周六。周一要回退 6 天，其余回退 n-1 天。
  const n = weekdayOf(date)
  return addDays(date, n === 0 ? -6 : 1 - n)
}

/** 该日期所在月的 1 号。 */
function monthStartOf(date: string): string {
  return `${date.slice(0, 7)}-01`
}

/** 该日期所在月的最后一天。 */
function monthEndOf(date: string): string {
  const y = Number(date.slice(0, 4))
  const m = Number(date.slice(5, 7))
  // 下个月 1 号减一天，靠 Date 自己处理 28/29/30/31 与闰年。
  // 用 Date.UTC 而不是本地构造：这里只做日历日算术，不该受浏览器时区影响。
  const nextMonth = new Date(Date.UTC(y, m, 1))
  const pad = (v: number) => String(v).padStart(2, '0')
  const last = new Date(nextMonth.getTime() - 86400000)
  return `${last.getUTCFullYear()}-${pad(last.getUTCMonth() + 1)}-${pad(last.getUTCDate())}`
}

/** 月份平移 n 个月，返回那个月的 1 号。n 可为负。 */
function addMonths(monthFirst: string, n: number): string {
  const y = Number(monthFirst.slice(0, 4))
  const m = Number(monthFirst.slice(5, 7)) - 1
  // Date.UTC 的月份溢出会自动进位，不必自己算进位与借位。
  const d = new Date(Date.UTC(y, m + n, 1))
  const pad = (v: number) => String(v).padStart(2, '0')
  return `${d.getUTCFullYear()}-${pad(d.getUTCMonth() + 1)}-01`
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

/**
 * 标题。
 *
 * 周视图写完整区间（「2026 年 11 月 24 日 – 11 月 30 日」），让用户一眼知道
 * 边界；月视图只写到月（「2026 年 9 月 – 11 月」）——半年的跨度把六个日期
 * 列在标题里没有信息量，反而把真正该突出的「哪几个月」淹掉了。
 */
const rangeLabel = computed(() => {
  if (span.value === 0) {
    const d = days.value
    if (!d.length) return ''
    return `${formatLocalDate(d[0], true)} – ${formatLocalDate(d[d.length - 1])}`
  }
  const blocks = monthBlocks.value
  if (!blocks.length) return ''
  const head = blocks[0]
  const tail = blocks[blocks.length - 1]
  const headYear = head.first.slice(0, 4)
  const headMonth = Number(head.first.slice(5, 7))
  if (blocks.length === 1) return `${headYear} 年 ${headMonth} 月`
  const tailYear = tail.first.slice(0, 4)
  const tailMonth = Number(tail.first.slice(5, 7))
  // 跨年时两端都带年份，否则「12 月 – 2 月」会让人以为中间跳过了 1 月。
  if (headYear !== tailYear) {
    return `${headYear} 年 ${headMonth} 月 – ${tailYear} 年 ${tailMonth} 月`
  }
  return `${headYear} 年 ${headMonth} 月 – ${tailMonth} 月`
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

/* ------------------------------- 月视图辅助 ------------------------------ */

/** 月网格的星期表头。周一起。 */
const WEEKDAYS = ['一', '二', '三', '四', '五', '六', '日']

/**
 * 月视图一格最多显示几条。
 *
 * 定 3 而不是按格子高度算：格子在 1280 宽下约 150px，一条 pill 约 18px，
 * 加上顶部日期与内边距正好放三条。放四条会把格子撑得比同行其他格高，
 * 一行里出现高低不齐的格子。宁可挤成「还有 N 条」。
 */
const MAX_CELL_ITEMS = 3

/**
 * 哪一格被展开了。只记一个日期，不维护 Set：
 * 展开是「我要看清楚这一天」的一次性动作，同时展开多格回到原来那团
 * 挤在一起的观感，没有意义。
 */
const expandedDate = ref('')

function toggleExpand(date: string): void {
  expandedDate.value = expandedDate.value === date ? '' : date
}

/** 这一格要显示的条目，已按展开状态与上限裁剪。 */
function cellSlots(date: string): Slot[] {
  const all = slotsFor(date)
  if (expandedDate.value === date) return all
  return all.slice(0, MAX_CELL_ITEMS)
}

/** 这一格被折起来了多少条。 */
function hiddenCount(date: string): number {
  if (expandedDate.value === date) return 0
  return Math.max(0, slotsFor(date).length - MAX_CELL_ITEMS)
}

/** 定时条目的 `HH:MM` 前缀。全天条目没有钟点。 */
function timeLabel(slot: Slot): string {
  const h = slot.startHour
  if (h === null) return ''
  const hour = Math.floor(h)
  const minute = Math.round((h % 1) * 60)
  return `${String(hour).padStart(2, '0')}:${String(minute).padStart(2, '0')}`
}

/** pill 的 title 提示：带上钟点区间，格子里的信息不够时靠它补。 */
function pillTitle(slot: Slot): string {
  const t = timeLabel(slot)
  if (!t) return slot.title
  return `${slot.title}（${t}–${timeLabel({ ...slot, startHour: slot.endHour })}）`
}
</script>

<template>
  <AppShell>
    <div class="page">
      <header class="head">
        <div>
          <p class="eyebrow">日历{{ projectName ? ` · ${projectName}` : '' }}</p>
          <h1 class="display">{{ rangeLabel }}</h1>
        </div>
        <div class="head-tools">
          <!-- 跨度切换。放在翻页按钮左边：先决定「看多长」，再决定「翻到哪」，
               这个是用户实际的思考顺序。 -->
          <div class="seg" role="group" aria-label="时间跨度">
            <button
              v-for="s in SPANS"
              :key="s.value"
              type="button"
              class="seg-btn"
              :class="{ on: span === s.value }"
              @click="setSpan(s.value)"
            >
              {{ s.label }}
            </button>
          </div>
          <button class="btn btn-ghost sm" type="button" @click="shift(-1)">
            {{ span === 0 ? '上一周' : '往前' }}
          </button>
          <button class="btn btn-ghost sm" type="button" @click="gotoNow">
            {{ span === 0 ? '本周' : '回到本月' }}
          </button>
          <button class="btn btn-ghost sm" type="button" @click="shift(1)">
            {{ span === 0 ? '下一周' : '往后' }}
          </button>
        </div>
      </header>

      <p v-if="err" class="alert alert-error">{{ err }}</p>

      <!-- 条目撞上查询上限时的提示。见 CalendarResult.truncated 的说明：
           不说的话表现就是「某几个月的格子空着」，会被误读成没安排。 -->
      <p v-if="data?.truncated" class="alert alert-warn">
        这段时间的条目太多，只显示了前面一部分。缩小跨度或按项目筛选可以看到全部。
      </p>

      <div v-if="loading && !data" class="week-skeleton skeleton" aria-hidden="true" />

      <!-- ============================ 周视图 ============================ -->
      <div v-else-if="data && span === 0" class="week">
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
          本周没有日程。双击格子新建。
        </p>
      </div>

      <!-- ============================ 月视图 ============================ -->
      <!--
        每个月一块，块内 7 列。为什么按「月」分块而不是把所有格子连成一片：
        三个月的连续网格会变成 13 行没有分隔的格子，滚动时完全失去「现在是
        哪个月」的方位感。按月断开、每月重复一次星期表头，代价是几十像素的
        表头，换来的是随时知道自己在看哪个月。
      -->
      <div v-else-if="data" class="months">
        <section v-for="block in monthBlocks" :key="block.key" class="month-block">
          <header class="month-head">
            <h2 class="month-title">{{ block.label }}</h2>
            <button
              class="mon-add"
              type="button"
              :title="`在 ${block.label} 加一条日程`"
              @click="openComposer(block.first, true)"
            >
              + 新建
            </button>
          </header>

          <div class="month-grid">
            <div v-for="w in WEEKDAYS" :key="`${block.key}-w-${w}`" class="wd-cell">{{ w }}</div>

            <div
              v-for="d in block.cells"
              :key="`${block.key}-${d}`"
              class="mc"
              :class="{
                today: d === today,
                dim: d < block.first || d > block.last,
              }"
              :data-date="d"
              @dblclick="openComposer(d, true)"
            >
              <div class="mc-top">
                <span class="mc-num">{{ Number(d.slice(8, 10)) }}</span>
                <button
                  class="mc-add"
                  type="button"
                  title="在这天加一条日程"
                  @click.stop="openComposer(d, true)"
                >
                  +
                </button>
              </div>

              <!--
                一格最多显示 MAX_CELL_ITEMS 条，多出来的折成「还有 N 条」。
                不做逐条滚动：一百多像素宽的格子里嵌一个滚动区，滚轮会先被
                格子吃掉，整页就滚不动了。点「还有 N 条」把这一格展开。
              -->
              <div class="mc-items">
                <div
                  v-for="slot in cellSlots(d)"
                  :key="slot.key"
                  class="pill"
                  :class="[cellClass(slot.cell), { dragging: drag && drag.id === slot.cell.id }]"
                  :title="pillTitle(slot)"
                  @pointerdown="onEventDown($event, slot, d)"
                >
                  <span v-if="slot.startHour !== null" class="pill-time">{{ timeLabel(slot) }}</span>
                  <span class="item-text">{{ slot.title }}</span>
                </div>
                <button
                  v-if="hiddenCount(d) > 0"
                  class="more-in-cell"
                  type="button"
                  @click.stop="toggleExpand(d)"
                >
                  还有 {{ hiddenCount(d) }} 条
                </button>
                <button
                  v-else-if="expandedDate === d && cellSlots(d).length > MAX_CELL_ITEMS"
                  class="more-in-cell"
                  type="button"
                  @click.stop="toggleExpand(d)"
                >
                  收起
                </button>
              </div>
            </div>
          </div>
        </section>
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
  flex-wrap: wrap;
  align-items: center;
  gap: var(--sp-2);
}

/* 跨度切换与甘特图里的一致，同一套控件在不同页面不该长得不一样。 */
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

/* -------------------------------- 月视图 -------------------------------- */

/*
 * 月视图与周视图共用 .item / .event 那套配色（见「条目」一节），
 * 因为一条日程在两种视图里应该是同一种颜色，否则用户要重新学一遍。
 * 这里的 .pill 只改尺寸，不改色系。
 */

.months {
  display: flex;
  flex-direction: column;
  gap: var(--sp-5);
}

.month-block {
  background: var(--bg-elevated);
  border: 1px solid var(--border);
  border-radius: var(--radius-lg);
  box-shadow: var(--shadow-xs);
  overflow: hidden;
}

.month-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: var(--sp-3);
  padding: 10px var(--sp-4);
  background: var(--bg-subtle);
  border-bottom: 1px solid var(--border);
}

.month-title {
  margin: 0;
  color: var(--text);
  font-size: var(--fs-md);
  font-weight: 600;
  letter-spacing: 0.01em;
}

/* 新建按钮常驻但很轻：月视图里没有周视图那种「悬停某列才出加号」的
   精确目标，一整月只有一个入口更合理。 */
.mon-add {
  padding: 3px 10px;
  background: var(--bg-elevated);
  border: 1px solid var(--border);
  border-radius: var(--radius-full);
  color: var(--text-muted);
  font-size: var(--fs-xs);
  transition:
    border-color var(--dur-fast) var(--ease),
    color var(--dur-fast) var(--ease);
}

.mon-add:hover {
  border-color: var(--accent);
  color: var(--accent);
}

/* 7 列等宽，表头一行 + 若干周。gap 用 0、靠边框画网格：
   用 gap 分隔的话格子的背景色块之间会有缝隙，看起来像一排独立的卡片，
   而不是一个连续的月历。 */
.month-grid {
  display: grid;
  grid-template-columns: repeat(7, minmax(0, 1fr));
}

.wd-cell {
  padding: 6px 8px;
  background: var(--bg-subtle);
  border-left: 1px solid var(--hairline);
  color: var(--text-faint);
  font-size: var(--fs-2xs);
  letter-spacing: 0.06em;
  text-align: center;
}

.wd-cell:first-child {
  border-left: none;
}

.mc {
  display: flex;
  flex-direction: column;
  gap: 2px;
  /* 最小高度保证空白格也是一块可点区域，否则「双击新建」在没任务的
     那几天点不到。120px 在 1280 宽下约能放三条 pill。 */
  min-height: 120px;
  padding: 4px 4px 6px;
  border-top: 1px solid var(--hairline);
  border-left: 1px solid var(--hairline);
  transition: background-color var(--dur-fast) var(--ease);
}

/* 每行第一格去掉左边框：否则整块左边会多出一条悬空的线，
   与 .month-block 的边框叠在一起变成双线。 */
.mc:nth-child(7n + 8) {
  border-left: none;
}

.mc:hover {
  background: hsl(220 14% 13% / 1.6%);
}

/* 补出来的邻月格子：日期数字淡化、背景略沉。
   不能直接隐藏——留白会让那一格变成「点不到的空洞」，
   而用户其实可以在这天排日程。 */
.mc.dim {
  background: hsl(220 14% 13% / 1.2%);
}

.mc.dim .mc-num {
  color: var(--text-ghost);
}

.mc.dim .pill {
  opacity: 0.62;
}

/* 今天：整格淡玉底 + 日期数字用玉色。不加粗边框——一屏几十个格子里
   出现一个粗框会非常跳，而这里要的只是「一眼能找到我在这」。 */
.mc.today {
  background: var(--accent-softer);
}

.mc.today .mc-num {
  color: var(--accent);
  font-weight: 700;
}

.mc-top {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 2px;
  min-height: 18px;
}

.mc-num {
  padding-left: 2px;
  color: var(--text-muted);
  font-size: var(--fs-xs);
  font-variant-numeric: tabular-nums;
}

.mc-add {
  width: 16px;
  height: 16px;
  padding: 0;
  background: transparent;
  border: none;
  border-radius: var(--radius-xs);
  color: var(--text-ghost);
  font-size: 13px;
  line-height: 1;
  opacity: 0;
}

.mc:hover .mc-add {
  opacity: 1;
}

.mc-add:hover {
  background: var(--accent-soft);
  color: var(--accent);
}

.mc-items {
  display: flex;
  flex-direction: column;
  gap: 2px;
  min-width: 0;
}

/* 月视图里的一条。比周视图的 .item 更紧凑：一格里要放三条，
   每条只能是「色条 + 文字」的密度，去掉内边距与圆角的大弧度。 */
.pill {
  display: flex;
  align-items: center;
  gap: 3px;
  min-width: 0;
  padding: 1px 4px;
  overflow: hidden;
  background: hsl(220 14% 13% / 3.5%);
  border-left: 2px solid var(--text-ghost);
  border-radius: 2px;
  color: var(--text-muted);
  font-size: 10.5px;
  line-height: 1.5;
  cursor: pointer;
  transition:
    background-color var(--dur-fast) var(--ease),
    filter var(--dur-fast) var(--ease);
}

.pill:hover {
  background: hsl(220 14% 13% / 7%);
}

.pill.task.done,
.pill.task.canceled {
  opacity: 0.5;
  text-decoration: line-through;
}

.pill.task.conflict {
  border-left-color: var(--danger);
  color: var(--danger);
}

.pill.event {
  background: var(--accent-soft);
  border-left-color: var(--accent);
  color: var(--accent);
}

.pill.virtual {
  background: transparent;
  border-left: 2px dashed var(--accent);
  color: var(--accent);
  font-style: italic;
  opacity: 0.78;
}

.pill.dragging {
  z-index: 5;
  box-shadow: var(--shadow-md);
  cursor: grabbing;
}

.pill-time {
  flex: 0 0 auto;
  color: var(--text-faint);
  font-size: 9.5px;
  font-variant-numeric: tabular-nums;
}

.pill.event .pill-time {
  color: inherit;
  opacity: 0.75;
}

/* 折起来的入口。做成一个小按钮而不是一行文字：它在格子里是唯一的
   可点击目标，得看得出能点。 */
.more-in-cell {
  padding: 0 4px;
  background: transparent;
  border: none;
  border-radius: 2px;
  color: var(--text-faint);
  font-size: 10px;
  line-height: 1.5;
  text-align: left;
}

.more-in-cell:hover {
  background: var(--bg-sunken);
  color: var(--accent);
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

  .mc {
    min-height: 96px;
    padding: 3px 2px 4px;
  }

  .pill {
    padding: 1px 2px;
    font-size: 9.5px;
  }

  /* 窄屏不显示钟点前缀：一格里连「14:00 + 标题」都放不下，
     挤出来的是两个都被截断的碎片。钟点保留在 title 提示里。 */
  .pill-time {
    display: none;
  }
}

@media (max-width: 640px) {
  .composer {
    max-width: none;
  }

  /*
   * 手机上仍然要 7 列铺满，不能给固定列宽 + 横向滚动。
   *
   * 第一版写的是 `repeat(7, 56px)` + overflow-x: auto，量出来 356px 的容器里
   * 要放 392px 的内容，最后一列右边界到 409——超出 390 的视口。它确实能滚，
   * 但没有任何滚动提示，用户看到的是一张「右边少了一列」的月历，而不是
   * 「可以往右滑」的月历。而且 doc.scrollWidth 仍然等于 390（内容裁在容器
   * 里），所以「无横向溢出」的断言照样通过，抓不到这个。
   *
   * 月历的价值就在「一眼看完整月」，少一列等于废掉这个价值。
   * 铺满之后每格约 50px，日期数字放得下，条目文字会截断——
   * 完整标题在 title 提示里，这个取舍比「看不见周日」划算。
   */
  .month-grid {
    grid-template-columns: repeat(7, minmax(0, 1fr));
    overflow-x: visible;
  }

  .mc {
    min-height: 78px;
    padding: 3px 1px 4px;
  }

  .wd-cell {
    padding: 5px 1px;
  }

  .mc-num {
    padding-left: 1px;
    font-size: 10px;
  }

  .mc-add {
    width: 14px;
    height: 14px;
    font-size: 11px;
  }

  .pill {
    gap: 2px;
    padding: 1px 2px;
    font-size: 9px;
  }

  .more-in-cell {
    padding: 0 1px;
    font-size: 9px;
  }

  .month-head {
    padding: 8px var(--sp-3);
  }
}
</style>