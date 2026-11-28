import { defineStore } from 'pinia'
import { computed, ref } from 'vue'
import { api, buildQuery } from '@/lib/api'
import type {
  StatsCompletion,
  StatsSummary,
  StatsTrend,
  StatsWorkload,
  WorkLog,
} from '@/lib/types'
import { useWorkbenchStore } from './workbench'

/**
 * 工时与统计的状态。
 *
 * 四个统计端点各有自己的 loading 与「上次错误」，不合并成一个
 * `loading`：它们分别对应页面上四块各自刷新的区域，共用一个标志
 * 会让「改了工时重新拉负载」把完成率那块也闪一下骨架屏。
 *
 * 窗口（from/to）集中在这里而不是每个视图各存一份：四个指标必须
 * 看同一个时间段，否则用户会在同一屏上看到「本月完成 12 项」和
 * 「本周投入 30 小时」两个不同窗口的数字，却以为它们是同一回事。
 */
export const useStatsStore = defineStore('stats', () => {
  const wb = useWorkbenchStore()

  /** 对外的窗口用**含首含尾**的本地日期，与后端 /stats 的入参一致。 */
  const from = ref('')
  const to = ref('')

  const summary = ref<StatsSummary | null>(null)
  const trend = ref<StatsTrend | null>(null)
  const completion = ref<StatsCompletion | null>(null)
  const workload = ref<StatsWorkload | null>(null)

  const unit = ref<'day' | 'week'>('day')

  const loading = ref(false)
  const error = ref('')

  /** 实例时区。日期格式化必须用它，不能用浏览器时区。 */
  const timeZone = computed(() => wb.timeZone)

  /** 窗口跨度（天）。后端上限 366，超了会 400。 */
  const spanDays = computed(() => {
    if (!from.value || !to.value) return 0
    const a = Date.parse(from.value + 'T00:00:00Z')
    const b = Date.parse(to.value + 'T00:00:00Z')
    if (Number.isNaN(a) || Number.isNaN(b)) return 0
    return Math.round((b - a) / 86_400_000) + 1
  })

  /** 预设窗口。零点是「今天」。 */
  function preset(days: number): void {
    const now = new Date()
    const end = localDate(now)
    const start = localDate(new Date(now.getTime() - (days - 1) * 86_400_000))
    from.value = start
    to.value = end
  }

  /**
   * 本地日期字符串。
   *
   * 不能用 toISOString().slice(0,10)：那按 UTC 切，东八区在早上 8 点
   * 之前会得到昨天的日期，于是「今天」这个预设在清晨是错的。
   */
  function localDate(d: Date): string {
    const y = d.getFullYear()
    const m = String(d.getMonth() + 1).padStart(2, '0')
    const day = String(d.getDate()).padStart(2, '0')
    return `${y}-${m}-${day}`
  }

  /** 一次拉全部四个指标。首屏打开统计页走这条。 */
  async function loadAll(): Promise<void> {
    loading.value = true
    error.value = ''
    try {
      // 并发而不是串行：四个端点互不依赖，串行会让首屏等四倍时间。
      // allSettled 而不是 all：其中一块失败时，另外三块仍应显示出来，
      // 否则一个指标的问题会让整页空白。
      const [s, t, c, w] = await Promise.allSettled([
        api.get<StatsSummary>(`/api/v1/stats/summary${windowQuery()}`),
        api.get<StatsTrend>(`/api/v1/stats/trend${windowQuery({ unit: unit.value })}`),
        api.get<StatsCompletion>(`/api/v1/stats/completion${windowQuery()}`),
        api.get<StatsWorkload>(`/api/v1/stats/workload${windowQuery()}`),
      ])
      summary.value = s.status === 'fulfilled' ? s.value : null
      trend.value = t.status === 'fulfilled' ? t.value : null
      completion.value = c.status === 'fulfilled' ? c.value : null
      workload.value = w.status === 'fulfilled' ? w.value : null

      const failed = [s, t, c, w].find((r) => r.status === 'rejected')
      if (failed && failed.status === 'rejected') {
        error.value = describe(failed.reason)
      }
    } finally {
      loading.value = false
    }
  }

  /** 只重拉负载。登记/删除工时后调用——其余三个指标与工时无关。 */
  async function loadWorkload(): Promise<void> {
    try {
      workload.value = await api.get<StatsWorkload>(
        `/api/v1/stats/workload${windowQuery()}`,
      )
    } catch (e) {
      error.value = describe(e)
    }
  }

  /** 只重拉趋势。切换按日/按周后调用。 */
  async function loadTrend(): Promise<void> {
    try {
      trend.value = await api.get<StatsTrend>(
        `/api/v1/stats/trend${windowQuery({ unit: unit.value })}`,
      )
    } catch (e) {
      error.value = describe(e)
    }
  }

  function windowQuery(extra?: Record<string, unknown>): string {
    return buildQuery({ from: from.value, to: to.value, ...extra })
  }

  return {
    from,
    to,
    unit,
    summary,
    trend,
    completion,
    workload,
    loading,
    error,
    timeZone,
    spanDays,
    preset,
    loadAll,
    loadWorkload,
    loadTrend,
  }
})

/**
 * 单个任务的工时。
 *
 * 与统计 store 分开：任务详情里要的是「这条任务记了哪几笔」，
 * 统计页要的是「这段时间一共多少」，两者的生命周期完全不同
 * ——关掉详情面板就该丢掉工时列表，但不能把统计也丢了。
 */
export const useWorkLogStore = defineStore('worklog', () => {
  /** 当前展开的任务 id。列表只保留这一份，避免多任务间串数据。 */
  const taskID = ref('')
  const items = ref<WorkLog[]>([])
  const totalMinutes = ref(0)
  const loading = ref(false)
  const error = ref('')

  async function load(id: string): Promise<void> {
    taskID.value = id
    loading.value = true
    error.value = ''
    try {
      const res = await api.get<{ items: WorkLog[]; totalMinutes: number }>(
        `/api/v1/tasks/${id}/work-logs`,
      )
      items.value = res.items ?? []
      totalMinutes.value = res.totalMinutes ?? 0
    } catch (e) {
      error.value = describe(e)
      items.value = []
      totalMinutes.value = 0
    } finally {
      loading.value = false
    }
  }

  async function create(
    id: string,
    input: { date: string; minutes: number; note?: string },
  ): Promise<void> {
    error.value = ''
    try {
      await api.post<WorkLog>(`/api/v1/tasks/${id}/work-logs`, input)
      await load(id)
    } catch (e) {
      error.value = describe(e)
      throw e
    }
  }

  async function update(
    id: string,
    logID: string,
    input: { date?: string; minutes?: number; note?: string; version: number },
  ): Promise<void> {
    error.value = ''
    try {
      await api.patch<WorkLog>(`/api/v1/work-logs/${logID}`, input)
      await load(id)
    } catch (e) {
      error.value = describe(e)
      throw e
    }
  }

  async function remove(id: string, logID: string, version: number): Promise<void> {
    error.value = ''
    try {
      await api.del(`/api/v1/work-logs/${logID}${buildQuery({ version })}`)
      await load(id)
    } catch (e) {
      error.value = describe(e)
      throw e
    }
  }

  return { taskID, items, totalMinutes, loading, error, load, create, update, remove }
})

/**
 * 把异常说成一句能显示的话。
 *
 * 顺序是先看是不是 ApiError（能拿到服务端的中文 message），
 * 再看是不是 Error，最后兜底。反过来写会让所有业务错误都显示成
 * 「请求失败」——因为 ApiError 也是 Error，被前面的分支吃掉了。
 */
export function describe(e: unknown): string {
  if (e && typeof e === 'object' && 'message' in e) {
    const m = (e as { message?: unknown }).message
    if (typeof m === 'string' && m) return m
  }
  return '请求失败，请稍后重试'
}