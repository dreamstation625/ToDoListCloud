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