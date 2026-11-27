import { defineStore } from 'pinia'
import { ref } from 'vue'
import { api } from '@/lib/api'
import type { SavedView, ViewFilter } from '@/lib/types'

/**
 * 保存视图。
 *
 * 视图只存条件，不存结果——打开时用当前数据重新查，所以
 * 「保存的视图重新打开能看到最新结果」是天然成立的。
 */
export const useViewsStore = defineStore('views', () => {
  const items = ref<SavedView[]>([])
  const loaded = ref(false)
  const error = ref('')

  async function load(force = false): Promise<void> {
    if (loaded.value && !force) return
    try {
      const res = await api.get<{ items: SavedView[] }>('/api/v1/saved-views')
      items.value = res.items ?? []
      loaded.value = true
    } catch (e) {
      error.value = e instanceof Error ? e.message : '加载视图失败'
    }
  }

  async function create(name: string, filter: ViewFilter): Promise<SavedView> {
    const v = await api.post<SavedView>('/api/v1/saved-views', { name, filter })
    items.value = [...items.value, v]
    return v
  }

  async function rename(v: SavedView, name: string): Promise<void> {
    const updated = await api.patch<SavedView>(`/api/v1/saved-views/${v.id}`, {
      name,
      version: v.version,
    })
    items.value = items.value.map((x) => (x.id === v.id ? updated : x))
  }

  async function remove(id: string): Promise<void> {
    await api.del(`/api/v1/saved-views/${id}`)
    items.value = items.value.filter((x) => x.id !== id)
  }

  /**
   * 重排。后端要求 ids 是全部视图的一个排列，
   * 所以这里总是提交完整列表，不做增量。
   */
  async function reorder(ids: string[]): Promise<void> {
    const res = await api.post<{ items: SavedView[] }>('/api/v1/saved-views/reorder', { ids })
    items.value = res.items ?? items.value
  }

  /** 把视图顺序里的某一项上移或下移一位。 */
  async function move(id: string, delta: -1 | 1): Promise<void> {
    const idx = items.value.findIndex((x) => x.id === id)
    if (idx < 0) return
    const target = idx + delta
    if (target < 0 || target >= items.value.length) return
    const ids = items.value.map((x) => x.id)
    ;[ids[idx], ids[target]] = [ids[target], ids[idx]]
    await reorder(ids)
  }

  return { items, loaded, error, load, create, rename, remove, reorder, move }
})