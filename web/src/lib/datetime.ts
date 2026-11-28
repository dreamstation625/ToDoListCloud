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