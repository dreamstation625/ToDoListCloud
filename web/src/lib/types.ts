/**
 * 与后端 JSON 一一对应的类型。
 *
 * 这里刻意手写而不是从 OpenAPI 生成：字段不多，而生成器会引入
 * 一串构建依赖；手写的好处是能就近写下「为什么该字段是这个形状」，
 * 例如 priority 用 number | null 而不是可选 number。
 */

export type TaskStatus = 'not_started' | 'in_progress' | 'completed' | 'canceled'

/** 计划时间点的精度。 */
export type PlanKind = 'date' | 'date_time'

/**
 * 计划时间点。
 *
 * 两种精度用同一结构承载，`kind` 决定读 `date` 还是 `at`：
 * 日期型按本地零点解释，分钟型是绝对时刻。混用是允许的——
 * 「11 月 27 日开始、29 日 14:30 截止」这种任务很常见。
 */
export interface PlanValue {
  kind: PlanKind
  date?: string
  at?: string
  timeZone: string
}

export interface Label {
  id: string
  name: string
  color: string
  version: number
}

export interface Task {
  id: string
  projectId: string
  parentId: string | null
  title: string
  body: string
  status: TaskStatus
  priority: number
  plannedStart: PlanValue | null
  plannedEnd: PlanValue | null
  completedAt: string | null
  completedDueAt: string | null
  canceledAt: string | null
  estimateMinutes: number | null
  version: number
  createdAt: string
  updatedAt: string
  overdue: boolean
  labels: Label[] | null
  childCount: number
  doneChildCount: number
}

export interface TrashedTask extends Omit<Task, 'labels' | 'childCount' | 'doneChildCount' | 'overdue'> {
  deletedAt: string
  /** 跟随哪条父任务一起进入回收站；主动删除的为空。 */
  deletedByTask: string | null
  projectName?: string
}

export interface Project {
  id: string
  parentId: string | null
  name: string
  /** 收件箱是系统内置项目，不可重命名、不可删除。 */
  isInbox: boolean
  sortOrder: number
  version: number
  createdAt: string
  updatedAt: string
}

export interface ProjectNode extends Project {
  children?: ProjectNode[]
}

export interface TaskListResult {
  items: Task[]
  total: number
  nextCursor?: string
}

export interface TrashListResult {
  items: TrashedTask[]
  total: number
  nextCursor?: string
}

/** 保存视图的筛选条件。字段与 GET /tasks 的查询参数一一对应。 */
export interface ViewFilter {
  projectId?: string
  includeSubprojects?: boolean
  status?: TaskStatus[]
  labels?: string[]
  /** 0 是合法条件，不能用 `priority?: number` 表达「未设置」。 */
  priority?: number | null
  search?: string
  from?: string
  to?: string
  overdue?: boolean
  sort?: string
  orderDesc?: boolean
  includeClosed?: boolean
  showInGantt?: boolean
  excludeUndated?: boolean
}

export interface SavedView {
  id: string
  name: string
  filter: ViewFilter
  position: number
  version: number
  createdAt: string
  updatedAt: string
}

/** 「我的一天」里一条命中的规则。 */
export type MyDaySource = 'scheduled' | 'overdue' | 'event' | 'picked'

export interface MyDayItem extends Task {
  sources: MyDaySource[]
  picked: boolean
}

export interface MyDay {
  date: string
  items: MyDayItem[]
  scheduledCount: number
  overdueCount: number
  overdueTotal: number
  /** 逾期列表被截断时为 true，界面据此显示「查看全部」。 */
  hasMoreOverdue: boolean
  carriedOver?: MyDayItem[]
}

export const STATUS_LABEL: Record<TaskStatus, string> = {
  not_started: '待开始',
  in_progress: '进行中',
  completed: '已完成',
  canceled: '已取消',
}

/** 排序字段，与后端 SortField 取值一致。 */
export const SORT_OPTIONS = [
  { value: '', label: '默认（未完成优先）' },
  { value: 'plannedEnd', label: '计划完成' },
  { value: 'plannedStart', label: '计划开始' },
  { value: 'priority', label: '优先级' },
  { value: 'title', label: '标题' },
  { value: 'createdAt', label: '创建时间' },
  { value: 'updatedAt', label: '更新时间' },
] as const

export function isOpen(status: TaskStatus): boolean {
  return status === 'not_started' || status === 'in_progress'
}

/**
 * 附件预览状态。
 *
 * `pending` 表示 Office 文档正在转换；`unsupported` 是「当前实例没有
 * 转换器」或「这个格式根本不支持」，两种情况界面上都给下载入口。
 * 不要把它当成错误——能下载就还有救。
 */
export type PreviewState = 'none' | 'pending' | 'ready' | 'failed' | 'unsupported'

export interface Attachment {
  id: string
  taskId: string
  name: string
  mediaType: string
  sizeBytes: number
  sha256: string
  previewState: PreviewState
  createdAt: string
  /** 下载地址（相对路径），已由后端填好。 */
  url?: string
  /** 预览地址；仅 previewState 为 ready 时才有。 */
  previewUrl?: string
}

/** 正文里引用的附件写法。前后端共用这一处，避免两边各写一遍。 */
export function attachmentRef(id: string): string {
  return `attachment://${id}`
}

/**
 * 正文引用的正则。带 g 标志的正则是有状态的（lastIndex），
 * 每次使用都新建一个，别放到模块级常量里共用。
 */
export const ATTACHMENT_REF_RE = /attachment:\/\/([A-Za-z0-9_-]+)/g

/**
 * 把 attachment://<id> 换成浏览器能直接访问的地址。
 *
 * 正文里为什么不直接存这个路径：
 *   - 换个部署前缀（挂在 /app/ 下）就全挂；
 *   - 存 id 才能做到「附件被删 → 正文里一眼看出碎图」；
 *   - 复制正文到别处时，attachment:// 这个标记本身是有意义的。
 *
 * 为什么指向下载接口而不是 /preview：
 *   /preview 只在 previewState=ready 时存在，它是给 Office 转 PDF 这类
 *   「需要转换才能显示」的格式准备的。而正文里的图本来就是图片，
 *   原始字节直接就能渲染，绕一圈反而多一个失败点——转换器挂了、
 *   状态还是 pending 时，正文里的图会莫名其妙裂掉。
 *   下载接口的 Content-Disposition 是 attachment，但那个头只影响
 *   顶层导航，<img>/<video> 取字节时不会触发下载。
 */
export function attachmentURL(id: string): string {
  return `/api/v1/attachments/${id}`
}

/**
 * 反向识别：把渲染用的绝对地址还原回 attachment://<id>。
 *
 * 保存时必须还原，见 MarkdownEditor.readValue 的注释。这里允许可选前
 * 缀（BASE_URL 或反代加的前缀），否则部署在子路径下时历史正文就还原
 * 不回去了。
 */
export const ATTACHMENT_URL_RE = /(?:^|["'(])(?:[\w-]+\/)*?api\/v1\/attachments\/([A-Za-z0-9_-]+)(?=[)"']|$)/g

/**
 * 把渲染出的 HTML / Markdown 里的附件绝对地址还原成 attachment://<id>。
 * 单独导出是因为测试需要直接验证这个转换，不必挂个 DOM 跑。
 */
export function restoreAttachmentRefs(text: string): string {
  if (!text) return ''
  return text.replace(ATTACHMENT_URL_RE, (m, id) => {
    // 保留原始的前缀引号，只替换地址本体。
    const quote = m.slice(0, m.length - m.replace(/^["'(]/, '').length)
    return `${quote}attachment://${id}`
  })
}

/** 正文里引用到的附件 id 列表，用于「删除前提示引用影响」。 */
export function referencedAttachmentIds(body: string): string[] {
  const out = new Set<string>()
  for (const m of (body || '').matchAll(ATTACHMENT_REF_RE)) out.add(m[1])
  return [...out]
}

/** 按扩展名判断能否用 <img> / <video> 等原生标签渲染。 */
export function previewKind(mediaType: string): 'image' | 'video' | 'audio' | 'pdf' | 'text' | 'none' {
  if (mediaType.startsWith('image/')) return 'image'
  if (mediaType.startsWith('video/')) return 'video'
  if (mediaType.startsWith('audio/')) return 'audio'
  if (mediaType === 'application/pdf') return 'pdf'
  if (mediaType === 'text/plain' || mediaType === 'text/markdown') return 'text'
  return 'none'
}

/* ==========================================================================
   排期视图：甘特图、日历、依赖、重复
   --------------------------------------------------------------------------
   这一组类型的共同点是「时间边界只有一个口径」：日期窗口 [from, to)、
   全天条目 [startDate, endDate)。前端拿到的是服务端已经按窗口时区
   换算好的本地日期（*DateLocal），不要自己再转一次——浏览器时区与
   实例时区不一致时，多转一次就整体偏移一天。
   ========================================================================== */

/** 甘特图上的一条任务条。 */
export interface GanttBar {
  id: string
  projectId: string
  parentId: string | null
  title: string
  status: TaskStatus
  priority: number

  /** 日期精度时的本地日期；分钟精度时为 null。 */
  startDate: string | null
  endDate: string | null
  /** 绝对时刻；无排期的一端为 null。 */
  startAt: string | null
  endAt: string | null
  /** 排期是日期精度（而不是分钟精度）。 */
  allDay: boolean

  /** 开始或完成缺一端，画不成一条完整的条。 */
  unplanned: boolean
  /** 与同项目其它任务排期重叠。 */
  conflict?: boolean
}

/**
 * 尚未物化的重复发生。
 *
 * 这里的 `id` 是空串而不是不存在的字段：Go 的内嵌结构会把 ganttBar
 * 的 id 一并序列化出去。前端一律用 `virtual` 判断它是预览而不是事实，
 * 不要靠 `id` 是否存在来区分——那正是这类字段最容易被写错的地方。
 */
export interface GanttVirtualBar extends Omit<GanttBar, 'id'> {
  id: string
  virtual: true
  occurrenceKey: string
  seriesId: string
}

export interface GanttEdge {
  predecessorId: string
  successorId: string
}

export interface GanttWarning {
  predecessorId: string
  successorId: string
  reason: string
  /** 两端有一端没排期，因此无法比较。 */
  missing?: boolean
}

export interface GanttWindow {
  projectId: string
  from: string
  to: string
  bars: GanttBar[]
  edges: GanttEdge[]
  /** 窗口外的未排期任务，界面上放在底部待排区。 */
  unplanned: GanttBar[]
  virtual: GanttVirtualBar[]
  /** 依赖排期告警。关闭提示开关时**数据仍然返回**，只是不显示。 */
  warnings: GanttWarning[]
  warnEnabled: boolean
}

/** 日历上的一条内容：任务或日程。 */
export interface CalendarCell {
  type: 'task' | 'event'
  /** 虚拟发生没有这个值（空串）。 */
  id?: string
  title: string
  status?: TaskStatus

  allDay: boolean
  startDate?: string | null
  endDate?: string | null
  startAt?: string | null
  endAt?: string | null

  /** 服务端按窗口时区换算好的开始/结束日期，直接用来决定落哪一格。 */
  startDateLocal: string
  endDateLocal: string

  /** 只排了一端的任务按那一端展示。 */
  unplanned?: boolean
  conflict?: boolean
  projectId?: string

  virtual?: boolean
  occurrenceKey?: string
  seriesId?: string
}

export interface CalendarResult {
  from: string
  to: string
  items: CalendarCell[]
  /** 窗口时区下的今天，用于高亮。 */
  today: string
}

/** 日程。全天用 date 字段，定时用 at 字段，两组互斥。 */
export interface CalendarEvent {
  id: string
  title: string
  note: string
  allDay: boolean
  startDate: string | null
  endDate: string | null
  startAt: string | null
  endAt: string | null
  timeZone: string
  version: number
  createdAt: string
  updatedAt: string
}

/** 新建/更新日程的请求体。更新是整体替换，必须给全。 */
export interface EventInput {
  title: string
  note?: string
  allDay: boolean
  startDate?: string | null
  endDate?: string | null
  startAt?: string | null
  endAt?: string | null
  timeZone?: string
  version?: number
}

/** 依赖关系里的一侧任务。 */
export interface DependencyNode {
  id: string
  title: string
  status: TaskStatus
  projectId: string
  plannedStart: string | null
  plannedEnd: string | null
}

export interface TaskDependencies {
  predecessors: DependencyNode[]
  successors: DependencyNode[]
  /** 有未完成的前置，现在不能开工。 */
  blocked: boolean
  /** 自己是别人未完成的前置。 */
  blocking: boolean
}

export interface ScheduleConflict {
  taskId: string
  title: string
  projectId: string
  start: string
  end: string
  reason: string
}

/**
 * 单条任务的冲突检查结果。
 *
 * `unscheduled` 为真时不能读成「没有冲突」——那是「判断不了」。
 * 两者在界面上必须是两句不同的话。
 */
export interface ConflictResult {
  conflicts: ScheduleConflict[]
  unscheduled: boolean
  warnEnabled: boolean
  conflictReason?: string
}

export type RecurrenceKind =
  | 'daily'
  | 'weekly'
  | 'monthly'
  | 'yearly'
  | 'monthly_last_weekday'
  | 'after_completion'

/** 重复规则。字段按 kind 取用，其余留空。 */
export interface RecurrenceRule {
  kind: RecurrenceKind
  interval?: number
  /** ISO 编号，1=周一 … 7=周日。 */
  weekdays?: number[]
  dayOfMonth?: number
  month?: number
  /** 结束日期，含当天。 */
  until?: string
  count?: number
  unit?: 'day' | 'hour'
}

export interface RecurrenceSeries {
  id: string
  resourceType: 'task' | 'event'
  resourceId: string
  projectId: string
  rule: RecurrenceRule
  timeZone: string
  anchorAt: string
  untilAt: string | null
  state: 'active' | 'paused' | 'ended'
  nextRunAt: string | null
  generation: number
  pausedReason: string | null
  /** 实例的精度：真为日期型，假为分钟型。 */
  allDay: boolean
  version: number
  createdAt: string
  updatedAt: string
}

/** 一次已落库的发生。 */
export interface RecurrenceOccurrence {
  seriesId: string
  occurrenceKey: string
  plannedAt: string
  /** 按系列时区算出的本地日期——不要用 plannedAt 的前 10 位。 */
  plannedDate: string
  resourceId: string | null
  state: string
  prevOccurrenceKey: string | null
}

export interface RecurrencePreview {
  occurrences: RecurrenceOccurrence[]
  /** 完成后重复没有可预览的未来，此标记为真时不要画时间轴。 */
  completionBased: boolean
}

/** 人类可读的文件大小。 */
export function formatBytes(n: number): string {
  if (n < 1024) return `${n} B`
  if (n < 1024 * 1024) return `${(n / 1024).toFixed(1)} KB`
  if (n < 1024 * 1024 * 1024) return `${(n / 1024 / 1024).toFixed(1)} MB`
  return `${(n / 1024 / 1024 / 1024).toFixed(2)} GB`
}