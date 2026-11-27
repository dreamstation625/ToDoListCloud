import { defineStore } from 'pinia'
import { ref } from 'vue'
import { api } from '@/lib/api'
import type { MyDay, Task } from '@/lib/types'

/**
 * 「我的一天」。
 *
 * 每个变更接口都回整份首页：本地只做替换、不做推测性更新。
 * 首页的组成依赖服务端的时区判断与压制规则，前端自己推算
 * 一定会和下一次刷新不一致，那种闪一下的错位比慢一点更难接受。
 */
export const useMyDayStore = defineStore('myday', () => {
  const data = ref<MyDay | null>(null)
  const loading = ref(false)
  const error = ref('')
  /** 跨日提示是否已经被用户处理过。关掉后本次会话不再弹。 */
  const carryOverDismissed = ref(false)

  async function load(date?: string): Promise<void> {
    loading.value = true
    error.value = ''
    try {
      const q = date ? `?date=${encodeURIComponent(date)}` : ''
      data.value = await api.get<MyDay>(`/api/v1/my-day${q}`)
    } catch (e) {
      error.value = e instanceof Error ? e.message : '加载首页失败'
    } finally {
      loading.value = false
    }
  }

  async function pick(task: Task, date?: string): Promise<void> {
    data.value = await api.post<MyDay>('/api/v1/my-day/pick', { taskId: task.id, date })
  }

  async function unpick(task: Task, date?: string): Promise<void> {
    const q = date ? `?date=${encodeURIComponent(date)}` : ''
    data.value = await api.del<MyDay>(`/api/v1/my-day/${task.id}${q}`)
  }

  /**
   * 「今天不做」。
   *
   * 只压制当天的自动出现，不删任务、不改进度——第二天若仍在
   * 计划区间内会自然重新出现。界面上必须把这层语义说清楚，
   * 否则用户会以为任务被删了。
   */
  async function dismiss(task: Task, date?: string): Promise<void> {
    data.value = await api.post<MyDay>('/api/v1/my-day/dismiss', { taskId: task.id, date })
  }

  async function undismiss(task: Task, date?: string): Promise<void> {
    const q = date ? `?date=${encodeURIComponent(date)}` : ''
    data.value = await api.del<MyDay>(`/api/v1/my-day/${task.id}/dismiss${q}`)
  }

  /**
   * 把昨天没做完的手动任务搬过来。
   *
   * 只搬传进去的那些：忽略的留在原项目，不会丢失。
   */
  async function carryOver(from: string, to: string, taskIDs: string[]): Promise<number> {
    const res = await api.post<{ carried: number; myDay: MyDay }>('/api/v1/my-day/carry-over', {
      from,
      to,
      taskIds: taskIDs,
    })
    data.value = res.myDay
    carryOverDismissed.value = true
    return res.carried
  }

  /** 完成任务后刷新首页：完成后它会从「今日任务」里消失。 */
  async function complete(task: Task): Promise<void> {
    await api.post(`/api/v1/tasks/${task.id}/complete`)
    await load()
  }

  return {
    data,
    loading,
    error,
    carryOverDismissed,
    load,
    pick,
    unpick,
    dismiss,
    undismiss,
    carryOver,
    complete,
  }
})