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
 *
 * 注意 `ready` 有两种来源，前端靠 mediaType 区分，不要只凭状态判断
 * 该用哪个标签渲染：
 *   1. 服务端已转出 PDF（有 preview_key）→ mediaType 变成 application/pdf
 *   2. 没有转换器、但格式能前端解析（docx）→ mediaType 仍是原 docx 类型
 * 预览接口对第二种会回原始文件流（handlePreviewAttachment 的兜底分支）。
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

/**
 * docx 的 media type。
 *
 * 后端 internal/attachment 里的 initialPreviewState 用的是同一个字符串，
 * 两边必须一致，否则会走到 'none' 分支显示「不支持预览」。
 *
 * 声明放在 previewKind 之前：虽然 const 在模块顶层、调用时早已初始化，
 * 但阅读顺序上先有常量再有引用更清楚。
 */
export const DOCX_MEDIA_TYPE =
  'application/vnd.openxmlformats-officedocument.wordprocessingml.document'

/** 按扩展名判断能否用 <img> / <video> 等原生标签渲染。 */
export function previewKind(mediaType: string): 'image' | 'video' | 'audio' | 'pdf' | 'text' | 'docx' | 'none' {
  if (mediaType.startsWith('image/')) return 'image'
  if (mediaType.startsWith('video/')) return 'video'
  if (mediaType.startsWith('audio/')) return 'audio'
  if (mediaType === 'application/pdf') return 'pdf'
  if (mediaType === 'text/plain' || mediaType === 'text/markdown') return 'text'
  // docx 走前端渲染（见 lib/docx.ts）。后端在没有 LibreOffice 时会把
  // 它的 previewState 落成 ready 且不带 preview_key，预览接口因此回
  // 原始文件流——这里据此交给 docx-preview 解析，而不是指望浏览器
  // 能直接显示 OOXML。
  if (mediaType === DOCX_MEDIA_TYPE) return 'docx'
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
  /**
   * 窗口内条目多到撞上查询上限，items 只是一部分。
   *
   * 只在撞上限时出现（服务端 optempty）。日历扩到半年后，窗口里的条目
   * 比一周时多两个数量级，撞上限却不出声的表现是「某几个月的格子空着」，
   * 看着像那段时间真没安排——必须让界面明说。
   */
  truncated?: boolean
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

/* ==========================================================================
   提醒、通知与渠道
   --------------------------------------------------------------------------
   这一组的关键不是字段，而是几个「看起来像错误、其实不是」的状态：
     - 规则算不出触发时刻（任务没排期）→ 有提醒但不会响；
     - 作业 state=canceled（改期/完成作废）→ 已失效，不是失败；
     - 渠道 detail 非空（例如尚无设备订阅）→ 已就绪，但还差一步。
   界面必须把三者分别说出来，否则用户的感受统一是「提醒没用」。
   ========================================================================== */

/** 提醒的触发方式。`before_*` 按排期提前，`at_time` 是绝对时刻。 */
export type TriggerKind = 'before_start' | 'before_end' | 'at_time'

/**
 * 渠道标识。
 *
 * 顺序就是界面上的排列顺序，也是用户勾选时的默认优先顺序：
 * 站内最先（永远可用、零配置），浏览器推送次之（同样不需要服务端凭据），
 * 后面四个都要先去设置里配。
 */
export type Channel = 'inapp' | 'webpush' | 'email' | 'dingtalk' | 'feishu' | 'webhook'

export const CHANNELS: readonly Channel[] = [
  'inapp',
  'webpush',
  'email',
  'dingtalk',
  'feishu',
  'webhook',
] as const

export const CHANNEL_LABEL: Record<Channel, string> = {
  inapp: '站内通知',
  webpush: '浏览器推送',
  email: '邮件',
  dingtalk: '钉钉',
  feishu: '飞书',
  webhook: 'Webhook',
}

/** 渠道的一句话说明，用在设置页的渠道卡片上。 */
export const CHANNEL_HINT: Record<Channel, string> = {
  inapp: '在应用内提醒，无需配置',
  webpush: '推送到本机浏览器，需要授权',
  email: '通过部署者配置的 SMTP 发信',
  dingtalk: '钉钉群机器人，支持加签',
  feishu: '飞书群机器人',
  webhook: 'POST 一个 JSON 到你自己的地址',
}

/** 需要服务端凭据、可以在设置页新建的渠道。站内与浏览器推送不在其中。 */
export const CONFIGURABLE_CHANNELS: readonly Channel[] = ['email', 'dingtalk', 'feishu', 'webhook'] as const

export interface Reminder {
  id: string
  resourceType: 'task' | 'event'
  resourceId: string
  projectId?: string
  triggerKind: TriggerKind
  /** 提前量，仅 `before_*` 使用。0 是合法值（正好在那一刻）。 */
  offsetMinutes?: number | null
  /** 一列两种含义，由 triggerKind 决定：绝对时刻，或日期精度下的本地提醒时刻 HH:MM。 */
  atLocal?: string
  channels: Channel[]
  enabled: boolean
  snoozedUntil?: string | null
  version: number
  createdAt: string
  updatedAt: string
}

/**
 * 一条规则「会不会响」。
 *
 * 两个字段互斥，且**都可能为空**：`at_time` 的提醒发过之后，
 * 服务端仍能算出那个过去时刻，但它不会再响。所以「没有任何字段」
 * 也要能显示成一句话，见 `describeFire`。
 */
export interface ReminderFire {
  /** 下一次触发的绝对时刻（UTC）。可能是过去时——那说明它已经发过或错过。 */
  nextFireAt?: string
  /** 非空表示这条规则算不出触发时刻，提醒不会响。 */
  skipReason?: string
}

export interface ReminderView {
  rule: Reminder
  fire: ReminderFire
}

export type ReminderJobState = 'pending' | 'sending' | 'sent' | 'failed' | 'canceled'

export interface ReminderJob {
  id: string
  /** 空表示这是逾期催办作业（催办没有对应的提醒规则）。 */
  reminderId?: string
  resourceType: string
  resourceId: string
  fireAt: string
  channel: string
  state: ReminderJobState
  attempts: number
  lastError?: string
  nextAttemptAt?: string
  updatedAt: string
}

export interface Notification {
  id: string
  title: string
  body: string
  resourceType?: string
  resourceId?: string
  channel?: string
  jobId?: string
  read: boolean
  readAt?: string
  createdAt: string
}

export interface ChannelStatus {
  channel: Channel
  configured: boolean
  /** 不可用时的可读解释。 */
  reason?: string
  /** 可用时仍需注意的补充说明，例如「尚无设备订阅」。 */
  detail?: string
}

export interface ChannelConfig {
  id: string
  kind: Channel
  name: string
  config: Record<string, string>
  savedSecrets?: string[]
  enabled: boolean
  version: number
  lastTestedAt?: string
  lastTestOk?: boolean
  lastTestError?: string
  createdAt: string
  updatedAt: string
}

export interface PushKeyInfo {
  available: boolean
  publicKey?: string
  subject?: string
  /** 可用的设备订阅数。为 0 且 available 时，缺的那一步在浏览器里。 */
  subscriptions: number
  /** available 为 false 时的原因，通常是密钥文件权限。 */
  reason?: string
}

export interface PushDevice {
  id: string
  /** 只有主机名，例如 `fcm.googleapis.com/…`。 */
  endpoint: string
  userAgent?: string
  createdAt: string
  lastOkAt?: string
  failCount: number
}

export interface NudgeSetting {
  taskId?: string
  enabled: boolean
  /** 每天在这个本地时刻之后催一次。 */
  local: string
  projectId?: string
  /** 项目上配置的催办渠道，可能为空。 */
  channels: Channel[]
  /** 实际会发到的渠道。项目未配置时是 `['inapp']`，不是「不发」。 */
  effectiveChannels: Channel[]
}

/** 触发方式的中文说明，用在规则列表里。 */
export function triggerLabel(r: Reminder): string {
  switch (r.triggerKind) {
    case 'before_start':
      return r.offsetMinutes ? `开始前 ${offsetLabel(r.offsetMinutes)}` : '开始时'
    case 'before_end':
      return r.offsetMinutes ? `截止前 ${offsetLabel(r.offsetMinutes)}` : '到截止时'
    case 'at_time':
      return '在指定时刻'
  }
}

/** 把分钟数说成人话。一年 525600 分钟这种量级直接写「365 天」没人读得出来。 */
export function offsetLabel(minutes: number): string {
  if (minutes <= 0) return '0 分钟'
  if (minutes % 1440 === 0) return `${minutes / 1440} 天`
  if (minutes % 60 === 0) return `${minutes / 60} 小时`
  return `${minutes} 分钟`
}

/** 反向：把用户选的「数量 + 单位」折成分钟。 */
export function toMinutes(amount: number, unit: '分钟' | '小时' | '天'): number {
  if (unit === '天') return amount * 1440
  if (unit === '小时') return amount * 60
  return amount
}

/**
 * 把 `fire` 摊成一句能直接显示的话。
 *
 * 三种情况必须分开：
 *   - skipReason 有值 → 不会响，说原因；
 *   - nextFireAt 在将来 → 会响，说时刻；
 *   - nextFireAt 在过去 → 已经响过或错过了。**不能说成「已就绪」**，
 *     那会让一次性的 at_time 提醒看起来永远待发。
 */
export function describeFire(
  fire: ReminderFire,
  tz: string,
  formatInstant: (iso: string, tz: string) => string,
): { text: string; level: 'ok' | 'warn' | 'muted' } {
  if (fire.skipReason) return { text: fire.skipReason, level: 'warn' }
  if (!fire.nextFireAt) return { text: '尚未算出触发时刻', level: 'muted' }
  const at = new Date(fire.nextFireAt)
  if (Number.isNaN(at.getTime())) return { text: fire.nextFireAt, level: 'muted' }
  if (at.getTime() <= Date.now()) {
    return { text: `${formatInstant(fire.nextFireAt, tz)} · 已过`, level: 'muted' }
  }
  return { text: formatInstant(fire.nextFireAt, tz), level: 'ok' }
}

/** 人类可读的文件大小。 */
export function formatBytes(n: number): string {
  if (n < 1024) return `${n} B`
  if (n < 1024 * 1024) return `${(n / 1024).toFixed(1)} KB`
  if (n < 1024 * 1024 * 1024) return `${(n / 1024 / 1024).toFixed(1)} MB`
  return `${(n / 1024 / 1024 / 1024).toFixed(2)} GB`
}
/* ---------------------------------------------------------------------------
   阶段 6：工时、统计、备份与恢复
   --------------------------------------------------------------------------- */

export interface WorkLog {
  id: string
  taskId: string
  projectId: string
  /**
   * 本地日历日（YYYY-MM-DD）。
   *
   * 不是时间戳。存时间戳会让「23:00 加班」在东八区被算成前一天，
   * 用户的日汇总就此错一天且没有任何报错。
   */
  logDate: string
  minutes: number
  note: string
  version: number
  createdAt: string
  updatedAt: string
}

/** 服务端实际采用的统计窗口。`to` 是**不含**的上界。 */
export interface StatsRange {
  from: string
  to: string
}

export interface StatsSummary {
  range: StatsRange
  total: number
  open: number
  completed: number
  canceled: number
  overdue: number
  /** 有截止时间的任务数，是 overdue 的分母。 */
  withDue: number
  onTime: number
  late: number
  workMinutes: number
  estimateMinutes: number
}

export interface StatsBucket {
  /** 桶的起始本地日期；按周聚合时是那周的周一。 */
  date: string
  created: number
  completed: number
  workMinutes: number
}

export interface StatsTrend {
  range: StatsRange
  unit: 'day' | 'week'
  /** 铺满整个窗口，缺失的桶补 0 而不是省略。 */
  buckets: StatsBucket[]
}

export interface StatsProjectBreakdown {
  projectId: string
  projectName: string
  total: number
  completed: number
  canceled: number
  /** 完成率（0~1），分母是 total - canceled。 */
  rate: number
}

export interface StatsCompletion {
  range: StatsRange
  overall: number
  onTimeRate: number
  projects: StatsProjectBreakdown[]
}

export interface StatsWorkloadCell {
  date: string
  projectId: string
  projectName: string
  minutes: number
}

export interface StatsProjectWorkload {
  projectId: string
  projectName: string
  minutes: number
}

export interface StatsWorkload {
  range: StatsRange
  total: number
  byProject: StatsProjectWorkload[]
  cells: StatsWorkloadCell[]
}

export type BackupKind = 'manual' | 'scheduled'

/**
 * 备份记录的状态。
 *
 * `pending` 同时表示「正在打包」与「打包途中进程被杀」——后者会一直
 * 停在这里，正是用来回答「定时备份到底跑过没有」。
 */
export type BackupState = 'pending' | 'published' | 'failed'

export interface BackupRun {
  id: string
  kind: BackupKind
  state: BackupState
  fileName?: string
  sizeBytes: number
  sha256?: string
  appVersion?: string
  formatVersion: number
  attachmentCount: number
  taskCount: number
  /** state=failed 时的可读原因。 */
  error?: string
  createdAt: string
  publishedAt?: string
}

export interface BackupSettings {
  enabled: boolean
  dailyAt: string
  keep: number
  updatedAt?: string
}

export interface RestoreSummary {
  fileName: string
  formatVersion: number
  appVersion: string
  createdAt: string
  kind: BackupKind
  packageBytes: number
  counts: Record<string, number>
  attachmentFiles: number
  verifiedFiles: number
  missingAttachments?: string[]
  /** 能恢复但必须让用户知道的事项。不阻断，但要在确认页说出来。 */
  warnings: string[]
  expiresAt: string
}

export interface PendingRestore {
  restoreId: string
  summary: RestoreSummary
  uploadedAt: string
}

/** 备份状态的中文说明。 */
export const BACKUP_STATE_LABEL: Record<BackupState, string> = {
  pending: '进行中',
  published: '已就绪',
  failed: '失败',
}

/** 备份触发方式的中文说明。 */
export const BACKUP_KIND_LABEL: Record<BackupKind, string> = {
  manual: '手动',
  scheduled: '定时',
}

/**
 * 把分钟数说成「2 小时 15 分」。
 *
 * 单独写一个而不是复用 offsetLabel：那个函数把整天折成「1 天」，
 * 而工时统计里「1 天」是 1440 分钟、一眼看不出是多少小时，反而更绕。
 */
export function formatMinutes(minutes: number): string {
  const n = Math.max(0, Math.round(minutes))
  const h = Math.floor(n / 60)
  const m = n % 60
  if (h === 0) return `${m} 分钟`
  if (m === 0) return `${h} 小时`
  return `${h} 小时 ${m} 分`
}

/** 工时输入用的紧凑写法，例如 90 → "1.5h"。 */
export function compactMinutes(minutes: number): string {
  const n = Math.max(0, Math.round(minutes))
  if (n < 60) return `${n}m`
  const h = n / 60
  return Number.isInteger(h) ? `${h}h` : `${h.toFixed(1)}h`
}
