import { defineStore } from 'pinia'
import { computed, ref } from 'vue'
import { api, buildQuery } from '@/lib/api'
import type { Project, ProjectNode, Task, TaskListResult, ViewFilter } from '@/lib/types'
import { useAuthStore } from './auth'

/**
 * 工作台的状态。
 *
 * 任务列表的筛选条件集中放在这里，而不是散落在各个视图的局部状态：
 * 「保存视图」需要把当前条件整体取走存下来，条件若分散就无法一次取全。
 */
export const useWorkbenchStore = defineStore('workbench', () => {
  const auth = useAuthStore()

  const projects = ref<ProjectNode[]>([])
  const projectsLoaded = ref(false)

  const tasks = ref<Task[]>([])
  const total = ref(0)
  const nextCursor = ref('')
  const loading = ref(false)
  const error = ref('')

  /** 当前生效的筛选条件。空对象表示「全部任务」。 */
  const filter = ref<ViewFilter>({})

  /** 实例时区。展示分钟型计划时间时必须用它，不能用浏览器时区。 */
  const timeZone = computed(() => auth.user?.preferences.timeZone ?? 'Asia/Shanghai')

  /** 逾期条数上限，来自偏好设置。 */
  const overdueLimit = computed(() => auth.user?.preferences.overdueLimit ?? 10)

  /** 扁平化的项目列表，便于按 id 查名字。 */
  const projectIndex = computed(() => {
    const out = new Map<string, Project>()
    const walk = (nodes: ProjectNode[]) => {
      for (const n of nodes) {
        out.set(n.id, n)
        if (n.children?.length) walk(n.children)
      }
    }
    walk(projects.value)
    return out
  })

  const inboxID = computed(() => {
    for (const [id, p] of projectIndex.value) {
      if (p.isInbox) return id
    }
    return ''
  })

  async function loadProjects(force = false): Promise<void> {
    if (projectsLoaded.value && !force) return
    const res = await api.get<{ items: ProjectNode[] }>('/api/v1/projects')
    projects.value = res.items ?? []
    projectsLoaded.value = true
  }

  /**
   * 按当前筛选条件加载第一页。
   *
   * 每次换条件都整体替换列表而不是追加：游标是绑定在
   * (排序键, id) 上的，条件变了旧游标就失效了，沿用会翻出
   * 逻辑上不属于当前结果集的记录。
   */
  async function loadTasks(override?: ViewFilter): Promise<void> {
    const f = override ?? filter.value
    loading.value = true
    error.value = ''
    try {
      const q = buildQuery({
        projectId: f.projectId,
        includeSubprojects: f.includeSubprojects,
        status: f.status,
        labels: f.labels,
        priority: f.priority ?? undefined,
        search: f.search,
        from: f.from,
        to: f.to,
        overdue: f.overdue,
        sort: f.sort,
        order: f.orderDesc ? 'desc' : undefined,
        limit: 100,
      })
      const res = await api.get<TaskListResult>(`/api/v1/tasks${q}`)
      tasks.value = res.items ?? []
      total.value = res.total ?? 0
      nextCursor.value = res.nextCursor ?? ''
    } catch (err) {
      error.value = err instanceof Error ? err.message : '加载任务失败'
      tasks.value = []
      total.value = 0
    } finally {
      loading.value = false
    }
  }

  /** 加载下一页，追加到现有列表。 */
  async function loadMore(): Promise<void> {
    if (!nextCursor.value || loading.value) return
    loading.value = true
    try {
      const q = buildQuery({
        projectId: filter.value.projectId,
        includeSubprojects: filter.value.includeSubprojects,
        status: filter.value.status,
        labels: filter.value.labels,
        priority: filter.value.priority ?? undefined,
        search: filter.value.search,
        from: filter.value.from,
        to: filter.value.to,
        overdue: filter.value.overdue,
        sort: filter.value.sort,
        order: filter.value.orderDesc ? 'desc' : undefined,
        limit: 100,
        cursor: nextCursor.value,
      })
      const res = await api.get<TaskListResult>(`/api/v1/tasks${q}`)
      tasks.value = [...tasks.value, ...(res.items ?? [])]
      nextCursor.value = res.nextCursor ?? ''
    } finally {
      loading.value = false
    }
  }

  function setFilter(next: ViewFilter): void {
    filter.value = { ...next }
  }

  function patchFilter(patch: ViewFilter): void {
    filter.value = { ...filter.value, ...patch }
  }

  function resetFilter(): void {
    filter.value = {}
  }

  /**
   * 标题快速创建。
   *
   * 只收一个标题，其余交给服务端默认值（归入收件箱、未开始、无计划）。
   * 这是最高频的动作，接口少传一个字段就快一点，也不会因为
   * 前端猜错默认值而产生「建出来的任务和预想不一样」。
   */
  async function quickCreate(title: string, projectId?: string): Promise<Task> {
    const body: Record<string, unknown> = { title }
    if (projectId) body.projectId = projectId
    const t = await api.post<Task>('/api/v1/tasks', body)
    // 只有当前视图可能包含新任务时才插入，否则会凭空多出一条不符合条件的结果。
    if (!filter.value.projectId || filter.value.projectId === t.projectId) {
      tasks.value = [t, ...tasks.value]
      total.value += 1
    }
    return t
  }

  /** 用服务端返回的最新任务替换列表里的同 id 项。 */
  function replaceTask(updated: Task): void {
    tasks.value = tasks.value.map((t) => (t.id === updated.id ? updated : t))
  }

  function removeTask(id: string): void {
    tasks.value = tasks.value.filter((t) => t.id !== id)
    total.value = Math.max(0, total.value - 1)
  }

  return {
    projects,
    projectsLoaded,
    projectIndex,
    inboxID,
    tasks,
    total,
    nextCursor,
    loading,
    error,
    filter,
    timeZone,
    overdueLimit,
    loadProjects,
    loadTasks,
    loadMore,
    setFilter,
    patchFilter,
    resetFilter,
    quickCreate,
    replaceTask,
    removeTask,
  }
})