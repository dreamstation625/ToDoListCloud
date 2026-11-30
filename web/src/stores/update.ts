import { defineStore } from 'pinia'
import { ref } from 'vue'
import { api } from '@/lib/api'

/** 发行物里的一个文件。 */
export interface ReleaseAsset {
  name: string
  size: number
  url: string
}

/** `GET /api/v1/update` 的响应体。 */
export interface UpdateInfo {
  available: boolean
  current: string
  version?: string
  notes?: string
  url?: string
  publishedAt?: string
  assets?: ReleaseAsset[]
  checkedAt: string
}

/**
 * 检查更新。
 *
 * 与 meta store 的关系：两者都从服务端取版本信息，但**职责不同**。
 * meta 是「我现在跑的是哪一版」（装饰性、必然成功），这里是「上游
 * 有没有更新的」（可能查不到、可能失败）。分开挂的理由是后者要
 * 自己决定「什么时候查」——它涉及外部网络，不该跟着界面渲染就跑。
 *
 * 三条刻意的做法：
 *
 * 1. **失败什么都不说。** 服务端已经把失败压成 available=false，前端
 *    这边连 catch 里也不弹提示。绝大多数自托管实例没有外网出口，
 *    「检查更新失败」这种提示对它们来说只是噪音。
 *
 * 2. **一个会话只查一次。** 服务端有缓存（成功 1 小时、失败 60 秒），
 *    前端再挡一层可以避免路由切换、组件重挂时反复打请求。
 *
 * 3. **不自动重试。** 查不到就是查不到。加个退避重试只会让没外网的
 *    实例在后台持续发请求，日志跟着变脏。
 */
export const useUpdateStore = defineStore('update', () => {
  /** 有没有新版本。整个 UI 只看这一个字段。 */
  const available = ref(false)
  const current = ref('')
  const version = ref('')
  const notes = ref('')
  const url = ref('')
  const publishedAt = ref('')
  const assets = ref<ReleaseAsset[]>([])
  const checkedAt = ref('')

  /** 是否已经查过一次（无论成功失败）。防止重复请求。 */
  const loaded = ref(false)
  /** 正在请求中。手动刷新时用来禁用按钮，加载态不该出现两遍。 */
  const checking = ref(false)

  /** 面板是否展开。由角标点击控制。 */
  const open = ref(false)

  function apply(data: UpdateInfo): void {
    available.value = data.available === true
    current.value = (data.current ?? '').trim()
    version.value = (data.version ?? '').trim()
    notes.value = (data.notes ?? '').trim()
    url.value = (data.url ?? '').trim()
    publishedAt.value = (data.publishedAt ?? '').trim()
    assets.value = Array.isArray(data.assets) ? data.assets : []
    checkedAt.value = (data.checkedAt ?? '').trim()
  }

  function reset(): void {
    available.value = false
    version.value = ''
    notes.value = ''
    url.value = ''
    publishedAt.value = ''
    assets.value = []
    open.value = false
  }

  /**
   * 查询更新。
   *
   * `force` 为 true 时跳过一次性的判断（面板里的「重新检查」用）。
   * 注意即使 force 也拿不到「绕过服务端缓存」的效果——服务端有自己的
   * TTL，这是对的：匿名 API 配额只有 60 次/小时/IP，不能由客户端
   * 随意打穿。
   */
  async function check(force = false): Promise<void> {
    if (checking.value) return
    if (loaded.value && !force) return

    checking.value = true
    try {
      const data = await api.get<UpdateInfo>('/api/v1/update')
      apply(data)
      loaded.value = true
    } catch {
      /* 见上方注释 1：静默降级。401 由统一的请求拦截处理，
         其余（网络错误、5xx）在这里就该到此为止。 */
      loaded.value = true
    } finally {
      checking.value = false
    }
  }

  function toggle(): void {
    open.value = !open.value
  }

  function close(): void {
    open.value = false
  }

  return {
    available,
    current,
    version,
    notes,
    url,
    publishedAt,
    assets,
    checkedAt,
    loaded,
    checking,
    open,
    check,
    toggle,
    close,
    reset,
  }
})