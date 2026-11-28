/**
 * 日期与时区展示。
 *
 * 分两套语义，不能混：
 *   - 「日期型」计划（kind=date）的 date 字段是**本地日历日**，不是时刻。
 *     它必须原样展示，绝不能先转成 Date 再按浏览器时区格式化——
 *     那样 UTC+8 的用户看「2026-12-02」会变成 12-01，因为
 *     `new Date('2026-12-02')` 按 UTC 零点解析。
 *   - 「分钟型」计划（kind=date_time）的 at 是绝对时刻，必须按
 *     实例时区渲染，否则跨时区协作时会看到错的时间。
 */

import type { PlanValue, Task } from './types'

/** 把日期串（YYYY-MM-DD）原样解析成当月日的展示文本，不做时区换算。 */
export function formatLocalDate(date: string, withYear = false): string {
  const m = /^(\d{4})-(\d{2})-(\d{2})$/.exec(date)
  if (!m) return date
  const [, y, mo, d] = m
  return withYear ? `${y} 年 ${Number(mo)} 月 ${Number(d)} 日` : `${Number(mo)} 月 ${Number(d)} 日`
}

/** 把绝对时刻按指定时区渲染成「月 日 时:分」。 */
export function formatInstant(iso: string, timeZone: string): string {
  const t = new Date(iso)
  if (Number.isNaN(t.getTime())) return iso
  try {
    // zh-CN 默认会渲染成「11/28 15:00」这种斜杠格式，和项目里其他日期
    // （「11 月 24 日」）撞在一起就很乱。formatToParts 手工拼，
    // 保证全站日期长得一样。
    const parts = new Intl.DateTimeFormat('zh-CN', {
      timeZone,
      month: 'numeric',
      day: 'numeric',
      hour: '2-digit',
      minute: '2-digit',
      hour12: false,
    }).formatToParts(t)
    const get = (type: string) => parts.find((p) => p.type === type)?.value ?? ''
    return `${get('month')} 月 ${get('day')} 日 ${get('hour')}:${get('minute')}`
  } catch {
    // 时区名无效时退回浏览器本地时区，总比显示原始 ISO 好。
    return t.toLocaleString('zh-CN', { hour12: false })
  }
}

/** 整条计划时间点的展示文本。 */
export function formatPlan(v: PlanValue | null, timeZone: string): string {
  if (!v) return ''
  if (v.kind === 'date') return formatLocalDate(v.date ?? '')
  return formatInstant(v.at ?? '', v.timeZone || timeZone)
}

/** 计划时间区间，缺一端时写成「起」或「止」。 */
export function formatRange(t: Task, timeZone: string): string {
  const s = formatPlan(t.plannedStart, timeZone)
  const e = formatPlan(t.plannedEnd, timeZone)
  if (s && e) return s === e ? s : `${s} → ${e}`
  if (s) return `${s} 起`
  if (e) return `至 ${e}`
  return ''
}

/** 当前时刻在指定时区的本地日期，YYYY-MM-DD。 */
export function todayIn(timeZone: string): string {
  const now = new Date()
  try {
    // en-CA 的日期格式恰好是 YYYY-MM-DD，省掉手工拼接。
    return new Intl.DateTimeFormat('en-CA', {
      timeZone,
      year: 'numeric',
      month: '2-digit',
      day: '2-digit',
    }).format(now)
  } catch {
    return now.toISOString().slice(0, 10)
  }
}

/** 相对今天的自然语言描述，用于「逾期 3 天」这类提示。 */
export function relativeDays(iso: string, timeZone: string): string {
  const target = new Date(iso)
  if (Number.isNaN(target.getTime())) return ''
  const today = todayIn(timeZone)
  const targetDay = new Intl.DateTimeFormat('en-CA', {
    timeZone,
    year: 'numeric',
    month: '2-digit',
    day: '2-digit',
  }).format(target)

  // 按日历日相减，而不是按毫秒数除以 86400000：
  // 后者在夏令时切换日会算成 0 天或 2 天。
  const diff = dayNumber(targetDay) - dayNumber(today)
  if (diff === 0) return '今天'
  if (diff === 1) return '明天'
  if (diff === -1) return '昨天'
  return diff > 0 ? `${diff} 天后` : `逾期 ${-diff} 天`
}

function dayNumber(date: string): number {
  const m = /^(\d{4})-(\d{2})-(\d{2})$/.exec(date)
  if (!m) return NaN
  return Date.UTC(Number(m[1]), Number(m[2]) - 1, Number(m[3])) / 86400000
}

/**
 * 相对今天的描述，用于「日期型」计划（kind=date）。
 *
 * 与 relativeDays 的区别：这里接受的是纯日历日字符串，全程按日历日算，
 * 不经过 Date 的时区换算。date 型计划本来就没有时刻语义，
 * 一旦把它当绝对时刻处理，UTC 以西的用户会看到整体偏移一天。
 */
export function relativeDate(date: string, timeZone: string): string {
  const today = todayIn(timeZone)
  const diff = dayNumber(date) - dayNumber(today)
  if (Number.isNaN(diff)) return ''
  if (diff === 0) return '今天'
  if (diff === 1) return '明天'
  if (diff === 2) return '后天'
  if (diff === -1) return '昨天'
  return diff > 0 ? `${diff} 天后` : `逾期 ${-diff} 天`
}

/** 计划时间 + 相对说明的组合文本，例如「11 月 24 日 · 逾期 4 天」。 */
export function formatPlanWithHint(v: PlanValue | null, timeZone: string): string {
  const base = formatPlan(v, timeZone)
  if (!v || !base) return ''
  const rel =
    v.kind === 'date'
      ? relativeDate(v.date ?? '', timeZone)
      : relativeDays(v.at ?? '', v.timeZone || timeZone)
  return rel ? `${base} · ${rel}` : base
}

/* ==========================================================================
   排期视图用的日期算术
   --------------------------------------------------------------------------
   两类值必须分开处理，混用就会在时区边界上错一天：
     - 日历日串（YYYY-MM-DD）：用它自己算，全程走 Date.UTC 的日序号，
       不经过任何本地时区换算。
     - 绝对时刻（RFC 3339）：按记录自己的时区做「本地日历日 + n 天」，
       而不是简单加 24 小时——夏令时切换日一天只有 23 小时。
   ========================================================================== */

/** 把 YYYY-MM-DD 解析成 UTC 毫秒（仅用于日序号计算，不代表真实时刻）。 */
function dateToUTC(date: string): number {
  const m = /^(\d{4})-(\d{2})-(\d{2})$/.exec(date)
  if (!m) return NaN
  return Date.UTC(Number(m[1]), Number(m[2]) - 1, Number(m[3]))
}

function utcToDate(ms: number): string {
  const d = new Date(ms)
  const pad = (n: number) => String(n).padStart(2, '0')
  return `${d.getUTCFullYear()}-${pad(d.getUTCMonth() + 1)}-${pad(d.getUTCDate())}`
}

/** 日历日加 n 天。month 溢出不需特殊处理：Date.UTC 会自动进位。 */
export function addDays(date: string, n: number): string {
  const t = dateToUTC(date)
  if (Number.isNaN(t)) return date
  return utcToDate(t + n * 86400000)
}

/** b - a 的天数差。两端都是日历日串。 */
export function daysBetween(a: string, b: string): number {
  return (dateToUTC(b) - dateToUTC(a)) / 86400000
}

/** 日历日的星期，0=周日 … 6=周六。 */
export function weekdayOf(date: string): number {
  const t = dateToUTC(date)
  if (Number.isNaN(t)) return 0
  return new Date(t).getUTCDay()
}

const WEEKDAY_SHORT = ['日', '一', '二', '三', '四', '五', '六']

export function weekdayLabel(date: string): string {
  return WEEKDAY_SHORT[weekdayOf(date)] ?? ''
}

/** 把绝对时刻按指定时区拆成日历日与钟点。 */
function localParts(iso: string, timeZone: string): { date: string; hour: number; minute: number; second: number } | null {
  const t = new Date(iso)
  if (Number.isNaN(t.getTime())) return null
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
    const parts = fmt.formatToParts(t)
    const get = (type: string) => parts.find((p) => p.type === type)?.value ?? ''
    return {
      date: `${get('year')}-${get('month')}-${get('day')}`,
      hour: Number(get('hour')) % 24,
      minute: Number(get('minute')),
      second: Number(get('second')),
    }
  } catch {
    return null
  }
}

/** 绝对时刻在指定时区下的日历日。 */
export function localDateOf(iso: string, timeZone: string): string {
  return localParts(iso, timeZone)?.date ?? iso.slice(0, 10)
}

/**
 * 把一个绝对时刻按「它自己时区下的日历日」平移 n 天，返回新的绝对时刻。
 *
 * 为什么不能直接 Add(n*24h)：
 *   夏令时切换日一天只有 23 小时，加 24 小时会把「周三 09:00 的会」
 *   漂成 10:00，而且不报错——只会在几个月后表现为「时间不对」。
 *
 * 做法是标准的两趟求偏移：先把墙钟时间当作 UTC 造一个假时刻，用它
 * 与真实时刻的差得到当时的偏移，再用这个偏移把目标墙钟换回真时刻。
 * 换完用新时刻重算一次偏移，覆盖「跨过切换点后偏移变了」的情况。
 */
export function shiftInstant(iso: string, timeZone: string, days: number): string {
  const p = localParts(iso, timeZone)
  if (!p) return iso
  const wall = Date.UTC(
    Number(p.date.slice(0, 4)),
    Number(p.date.slice(5, 7)) - 1,
    Number(p.date.slice(8, 10)),
    p.hour,
    p.minute,
    p.second,
  )
  const actual = new Date(iso).getTime()
  const target = wall + days * 86400000

  let offset = wall - actual
  let guess = target - offset
  // 第二趟：用猜出来的时刻重新求偏移。跨 DST 切换时两趟就够。
  const p2 = localParts(new Date(guess).toISOString(), timeZone)
  if (p2) {
    const wall2 = Date.UTC(
      Number(p2.date.slice(0, 4)),
      Number(p2.date.slice(5, 7)) - 1,
      Number(p2.date.slice(8, 10)),
      p2.hour,
      p2.minute,
      p2.second,
    )
    offset = wall2 - guess
    guess = target - offset
  }
  return new Date(guess).toISOString().replace(/\.\d{3}Z$/, 'Z')
}

/** 生成从 start 起连续 n 天的日历日列表。窗口是左闭右开的。 */
export function dateRange(start: string, n: number): string[] {
  const out: string[] = []
  for (let i = 0; i < n; i++) out.push(addDays(start, i))
  return out
}

/** 「11/27」这种紧凑日期，用于甘特图与日历的表头。 */
export function formatCompact(date: string): string {
  const m = /^(\d{4})-(\d{2})-(\d{2})$/.exec(date)
  if (!m) return date
  return `${Number(m[2])}/${Number(m[3])}`
}