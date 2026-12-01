import { defineStore } from 'pinia'
import { computed, ref } from 'vue'
import { api } from '@/lib/api'

/** 发行物里的一个文件。 */
export interface ReleaseAsset {
  name: string
  size: number
  url: string
}

/**
 * 检查结果的状态。与服务端 `internal/update` 的同名常量一一对应。
 *
 * 分成四态而不是一个布尔位，是因为「没有新版本」底下藏着两件性质完全
 * 不同的情况：查过了确实是最新，和根本没查通。界面上版本号是常驻
 * 可点的，点开第一句话就是结论——把后者说成前者，等于告诉用户
 * 「你的升级检查工作正常」，而实际是这台机器连不上外网。
 */
export type UpdateStatus = 'update' | 'latest' | 'unsupported' | 'unavailable'

/** `GET /api/v1/update` 的响应体。 */
export interface UpdateInfo {
  status: UpdateStatus
  available: boolean
  current: string
  latest?: string
  releasesUrl?: string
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
 * 1. **失败什么都不说。** 服务端已经把失败压成 status=unavailable，
 *    前端这边连 catch 里也不弹提示。绝大多数自托管实例没有外网出口，
 *    「检查更新失败」这种提示对它们来说只是噪音。但注意：**面板里
 *    仍然如实说是「查不到」**，那不是噪音，是用户主动点开想知道的
 *    答案——这两件事不矛盾。
 *
 * 2. **一个会话只查一次。** 服务端有缓存（成功 1 小时、失败 5 分钟），
 *    前端再挡一层可以避免路由切换、组件重挂时反复打请求。
 *
 * 3. **不自动重试。** 查不到就是查不到。加个退避重试只会让没外网的
 *    实例在后台持续发请求，日志跟着变脏。
 */
export const useUpdateStore = defineStore('update', () => {
  /** 检查结果状态。面板据此显示不同的结论。 */
  const status = ref<UpdateStatus>('unavailable')
  /** 等价于 status==='update'。角标只看这一个字段。 */
  const available = ref(false)
  const current = ref('')
  /** 上游最新的正式版号。仅 latest / update 时有值。 */
  const latest = ref('')
  /** 发行历史页。任何状态下都有，用于「查不到」时给一个可点的出口。 */
  const releasesUrl = ref('')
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

  /** 面板是否展开。由版本号点击控制。 */
  const open = ref(false)

  /**
   * 面板标题。四种状态四种说法，**互不冒充**。
   *
   * 「已是最新」这句话只在真的查通且上游没有更新时才说得出口。
   */
  const headline = computed(() => {
    switch (status.value) {
      case 'update':
        return '有新版本'
      case 'latest':
        return '已是最新版本'
      case 'unsupported':
        return '当前是开发构建'
      default:
        return '暂时查不到更新'
    }
  })

  function apply(data: UpdateInfo): void {
    const s = data.status
    status.value =
      s === 'update' || s === 'latest' || s === 'unsupported' ? s : 'unavailable'
    available.value = status.value === 'update'
    current.value = (data.current ?? '').trim()
    latest.value = (data.latest ?? '').trim()
    releasesUrl.value = (data.releasesUrl ?? '').trim()
    version.value = (data.version ?? '').trim()
    notes.value = (data.notes ?? '').trim()
    url.value = (data.url ?? '').trim()
    publishedAt.value = (data.publishedAt ?? '').trim()
    assets.value = Array.isArray(data.assets) ? data.assets : []
    checkedAt.value = (data.checkedAt ?? '').trim()
  }

  function reset(): void {
    status.value = 'unavailable'
    available.value = false
    version.value = ''
    latest.value = ''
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
      status.value = 'unavailable'
      available.value = false
      latest.value = ''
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
    status,
    available,
    current,
    latest,
    releasesUrl,
    version,
    notes,
    url,
    publishedAt,
    assets,
    checkedAt,
    loaded,
    checking,
    open,
    headline,
    check,
    toggle,
    close,
    reset,
  }
})