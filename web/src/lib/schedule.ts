/**
 * 排期相关的接口封装：甘特图、日历、依赖、重复系列。
 *
 * 单独成文件而不是继续堆进 api.ts：api.ts 只有一层极薄的 REST 封装，
 * 它不该知道「甘特图要传 projectId」这种业务语义。这里每个函数都对应
 * 一个具体视图的取数需求，参数命名跟着视图走，调用点能少一层映射。
 */

import { api, buildQuery } from './api'
import type {
  CalendarEvent,
  CalendarResult,
  ConflictResult,
  EventInput,
  GanttWindow,
  RecurrenceOccurrence,
  RecurrencePreview,
  RecurrenceSeries,
  ScheduleConflict,
  Task,
  TaskDependencies,
} from './types'

// ---- 依赖 ----

export function getDependencies(taskID: string): Promise<TaskDependencies> {
  return api.get<TaskDependencies>(`/api/v1/tasks/${taskID}/dependencies`)
}

/**
 * 建一条前置依赖。
 *
 * 只传 predecessorId，后续由路径任务担任。接口也接受显式的
 * successorId，但两边不一致时会直接拒绝而不是猜——前端不传就能
 * 避免这个歧义。
 */
export function addDependency(successorID: string, predecessorID: string): Promise<void> {
  return api.post<void>(`/api/v1/tasks/${successorID}/dependencies`, {
    predecessorId: predecessorID,
  })
}

export function removeDependency(successorID: string, predecessorID: string): Promise<void> {
  const q = buildQuery({ predecessorId: predecessorID })
  return api.del<void>(`/api/v1/tasks/${successorID}/dependencies${q}`)
}

export function getConflicts(taskID: string): Promise<ConflictResult> {
  return api.get<ConflictResult>(`/api/v1/tasks/${taskID}/conflicts`)
}

/** 开工。前置未完成时后端会拒，错误码 dependency.unscheduled。 */
export function startTask(taskID: string): Promise<unknown> {
  return api.post(`/api/v1/tasks/${taskID}/start`)
}

// ---- 甘特图 ----

export interface GanttQuery {
  projectId: string
  from?: string
  to?: string
  timeZone?: string
  includeSubprojects?: boolean
}

export function getGantt(q: GanttQuery): Promise<GanttWindow> {
  return api.get<GanttWindow>(`/api/v1/gantt${buildQuery({ ...q })}`)
}

// ---- 日历 ----

export interface CalendarQuery {
  from?: string
  to?: string
  timeZone?: string
  projectId?: string
  includeSubprojects?: boolean
}

export function getCalendar(q: CalendarQuery): Promise<CalendarResult> {
  return api.get<CalendarResult>(`/api/v1/calendar${buildQuery({ ...q })}`)
}

// ---- 日程 ----

export function createEvent(input: EventInput): Promise<CalendarEvent> {
  return api.post<CalendarEvent>('/api/v1/events', input)
}

export function updateEvent(id: string, input: EventInput): Promise<CalendarEvent> {
  return api.patch<CalendarEvent>(`/api/v1/events/${id}`, input)
}

export function deleteEvent(id: string, version: number): Promise<void> {
  return api.del<void>(`/api/v1/events/${id}${buildQuery({ version })}`)
}

// ---- 重复系列 ----

export interface SeriesQuery {
  resourceType?: 'task' | 'event'
  resourceId?: string
}

export function listSeries(q: SeriesQuery = {}): Promise<{ items: RecurrenceSeries[] }> {
  return api.get<{ items: RecurrenceSeries[] }>(
    `/api/v1/recurrence-series${buildQuery({ ...q })}`,
  )
}

export function createSeries(input: {
  resourceId: string
  projectId?: string
  rule: string
  timeZone: string
  anchorAt: string
  allDay?: boolean
}): Promise<RecurrenceSeries> {
  return api.post<RecurrenceSeries>('/api/v1/recurrence-series', {
    resourceType: 'task',
    ...input,
  })
}

/** 按规则算出窗口内的发生，不落库。界面与验收脚本共用这一个接口。 */
export function previewSeries(input: {
  rule: string
  timeZone: string
  anchorAt: string
  from?: string
  to?: string
  limit?: number
}): Promise<RecurrencePreview> {
  return api.post<RecurrencePreview>('/api/v1/recurrence-series/preview', input)
}

export function listOccurrences(
  seriesID: string,
): Promise<{ items: RecurrenceOccurrence[] }> {
  return api.get<{ items: RecurrenceOccurrence[] }>(
    `/api/v1/recurrence-series/${seriesID}/occurrences`,
  )
}

export function pauseSeries(seriesID: string, reason?: string): Promise<RecurrenceSeries> {
  return api.post<RecurrenceSeries>(`/api/v1/recurrence-series/${seriesID}/pause`, {
    reason: reason ?? '',
  })
}

export function resumeSeries(seriesID: string, nextRunAt?: string): Promise<RecurrenceSeries> {
  return api.post<RecurrenceSeries>(`/api/v1/recurrence-series/${seriesID}/resume`, {
    nextRunAt: nextRunAt ?? '',
  })
}

// ---- 拖动改期 ----

/**
 * 拖动后的落库。
 *
 * 传 version 是必须的：拖动是最容易产生并发写覆盖的动作（一边拖着，
 * 另一边手机上也改了同一条）。后端据此返回 409，界面把条退回去。
 */
export function reschedule(
  taskID: string,
  version: number,
  start: { kind: 'date'; date: string; timeZone: string } | { kind: 'date_time'; at: string; timeZone: string } | null,
  end: { kind: 'date'; date: string; timeZone: string } | { kind: 'date_time'; at: string; timeZone: string } | null,
): Promise<unknown> {
  return api.patch(`/api/v1/tasks/${taskID}`, {
    version,
    plannedStart: start,
    plannedEnd: end,
  })
}

/** 取一条任务，拖动改期需要先读到最新 version。 */
export function getTask(id: string): Promise<Task> {
  return api.get<Task>(`/api/v1/tasks/${id}`)
}

export type { ScheduleConflict }