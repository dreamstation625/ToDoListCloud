import { defineStore } from 'pinia'
import { computed, ref } from 'vue'
import { api } from '@/lib/api'
import type {
  ChannelConfig,
  ChannelStatus,
  Notification,
  PushDevice,
  PushKeyInfo,
} from '@/lib/types'

/**
 * 通知中心、渠道配置与浏览器推送的共享状态。
 *
 * 为什么这三样放在一个 store 而不是三个：
 *   - 未读数要显示在侧边栏上，而侧边栏在每个页面都在，所以它必须是
 *     全局状态而不是某个组件内部的 ref；
 *   - 渠道的可用状态既要用在设置页的渠道卡片上，也要用在任务详情里
 *     「这条提醒会发到哪」的提示上，两处必须同源；
 *   - 浏览器推送的订阅结果会立刻改变渠道状态里的 `detail`
 *     （「尚无设备订阅」→ 空），所以订阅成功后要顺手刷新渠道状态。
 *
 * 提醒规则本身不放在这里：它天然属于「某一个任务」，跟着详情面板
 * 一起加载与销毁，放进全局 store 反而要处理「切了任务旧数据还在」。
 */
export const useRemindersStore = defineStore('reminders', () => {
  /* ---- 通知中心 ---- */

  const notifications = ref<Notification[]>([])
  const unread = ref(0)
  const notifLoading = ref(false)
  const notifError = ref('')
  /** 只显示未读。翻页游标与筛选绑定，切换时回到第一页。 */
  const unreadOnly = ref(false)
  const nextCursor = ref('')

  async function loadNotifications(opts?: { append?: boolean }): Promise<void> {
    notifLoading.value = true
    notifError.value = ''
    try {
      const q = new URLSearchParams()
      if (unreadOnly.value) q.set('unread', '1')
      q.set('limit', '50')
      if (opts?.append && nextCursor.value) q.set('cursor', nextCursor.value)
      const res = await api.get<{ items: Notification[]; unread: number }>(
        `/api/v1/notifications?${q.toString()}`,
      )
      const items = res.items ?? []
      notifications.value = opts?.append ? [...notifications.value, ...items] : items
      // 未读数与列表同源，一次返回。不靠「本地数未读条数」——
      // 列表是分页的，本地数只能数到第一页。
      unread.value = res.unread ?? 0
      nextCursor.value = items.length ? items[items.length - 1].id : ''
    } catch (err) {
      notifError.value = err instanceof Error ? err.message : '通知加载失败'
    } finally {
      notifLoading.value = false
    }
  }

  /** 只刷新红点，不换列表。轮询用它，避免列表在用户眼前跳动。 */
  async function refreshUnread(): Promise<void> {
    try {
      const res = await api.get<{ items: Notification[]; unread: number }>(
        '/api/v1/notifications?limit=1',
      )
      unread.value = res.unread ?? 0
    } catch {
      // 轮询失败保持原值：把红点清掉比留着一个旧数字更糟。
    }
  }

  async function markRead(id: string): Promise<void> {
    const res = await api.post<{ item: Notification; unread: number }>(
      `/api/v1/notifications/${id}/read`,
    )
    // 以服务端返回的未读数为准，随后同步列表里那一条的 read 状态。
    unread.value = res.unread ?? Math.max(0, unread.value - 1)
    notifications.value = notifications.value.map((n) =>
      n.id === id ? { ...n, read: true, readAt: res.item?.readAt ?? n.readAt } : n,
    )
  }

  async function markAllRead(): Promise<void> {
    await api.post('/api/v1/notifications/read-all')
    unread.value = 0
    notifications.value = notifications.value.map((n) => ({ ...n, read: true }))
  }

  /* ---- 渠道配置 ---- */

  const channels = ref<ChannelConfig[]>([])
  const statuses = ref<ChannelStatus[]>([])
  const channelsLoaded = ref(false)
  const channelsError = ref('')

  /** 按渠道标识取状态。没有对应项时返回 undefined，调用方要处理。 */
  const statusOf = computed(() => {
    const map = new Map<string, ChannelStatus>()
    for (const s of statuses.value) map.set(s.channel, s)
    return (ch: string) => map.get(ch)
  })

  async function loadChannels(force = false): Promise<void> {
    if (channelsLoaded.value && !force) return
    channelsError.value = ''
    try {
      const res = await api.get<{ items: ChannelConfig[]; statuses: ChannelStatus[] }>(
        '/api/v1/channels',
      )
      channels.value = res.items ?? []
      statuses.value = res.statuses ?? []
      channelsLoaded.value = true
    } catch (err) {
      channelsError.value = err instanceof Error ? err.message : '渠道配置加载失败'
    }
  }

  /**
   * 发一条测试通知。
   *
   * 这个接口**总是返回 200**，失败在响应体的 `ok/reason` 里。
   * 所以不能用 try/catch 判断成败——只有请求本身失败（网络、
   * 未登录）才进 catch。
   */
  async function testChannel(
    kind: string,
    targetId?: string,
  ): Promise<{ ok: boolean; reason: string }> {
    const res = await api.post<{ ok: boolean; reason: string; channel: string }>(
      '/api/v1/channels/test',
      { kind, targetId: targetId ?? '' },
    )
    // 测试结果会写回该配置的 last_test_*，刷新列表即可看到结论。
    await loadChannels(true)
    return { ok: res.ok, reason: res.reason }
  }

  async function saveChannel(
    input: { id?: string; kind: string; name: string; config: Record<string, string>; enabled: boolean },
  ): Promise<ChannelConfig> {
    let cfg: ChannelConfig
    if (input.id) {
      const cur = channels.value.find((c) => c.id === input.id)
      cfg = await api.patch<ChannelConfig>(`/api/v1/channels/${input.id}`, {
        kind: input.kind,
        name: input.name,
        config: input.config,
        enabled: input.enabled,
        version: cur?.version ?? 1,
      })
    } else {
      cfg = await api.post<ChannelConfig>('/api/v1/channels', {
        kind: input.kind,
        name: input.name,
        config: input.config,
        enabled: input.enabled,
      })
    }
    await loadChannels(true)
    return cfg
  }

  async function deleteChannel(cfg: ChannelConfig): Promise<void> {
    await api.del(`/api/v1/channels/${cfg.id}?version=${cfg.version}`)
    await loadChannels(true)
  }

  /* ---- 浏览器推送 ---- */

  const pushKey = ref<PushKeyInfo | null>(null)
  const pushDevices = ref<PushDevice[]>([])
  const pushError = ref('')

  async function loadPush(): Promise<void> {
    pushError.value = ''
    try {
      const [key, devs] = await Promise.all([
        api.get<PushKeyInfo>('/api/v1/push/public-key'),
        api.get<{ items: PushDevice[] }>('/api/v1/push/subscriptions'),
      ])
      pushKey.value = key
      pushDevices.value = devs.items ?? []
    } catch (err) {
      pushError.value = err instanceof Error ? err.message : '推送状态加载失败'
    }
  }

  /**
   * 在本机浏览器里登记推送订阅。
   *
   * 三件事都会失败，且原因完全不同，必须分开说：
   *   - 浏览器不支持 → 换浏览器，改配置没用；
   *   - 服务端没有密钥 → 找部署者，改浏览器没用；
   *   - 用户在弹窗里点了「阻止」→ 要去地址栏的站点设置里改回来，
   *     这里的 `Notification.requestPermission()` 再也不会弹第二次。
   */
  async function subscribePush(): Promise<void> {
    if (!('serviceWorker' in navigator) || !('PushManager' in window)) {
      throw new Error('这个浏览器不支持 Web Push。请用 Chrome、Edge 或 Firefox 打开。')
    }
    const info = pushKey.value ?? (await api.get<PushKeyInfo>('/api/v1/push/public-key'))
    if (!info.available || !info.publicKey) {
      throw new Error(info.reason || '服务端尚未启用浏览器推送，请先在部署侧配置推送密钥。')
    }

    const perm = await Notification.requestPermission()
    if (perm !== 'granted') {
      throw new Error(
        perm === 'denied'
          ? '浏览器已阻止本站通知。请在地址栏左侧的站点设置里把「通知」改成允许，再回来重试。'
          : '没有拿到通知权限，推送未登记。',
      )
    }

    const reg = await navigator.serviceWorker.ready
    const sub = await reg.pushManager.subscribe({
      // userVisibleOnly 必须为 true：静默推送会被 Chrome 直接拒绝。
      userVisibleOnly: true,
      applicationServerKey: urlBase64ToUint8Array(info.publicKey),
    })

    const json = sub.toJSON()
    await api.post('/api/v1/push/subscriptions', {
      endpoint: json.endpoint,
      keys: { p256dh: json.keys?.p256dh ?? '', auth: json.keys?.auth ?? '' },
    })
    // 订阅成功后渠道状态里的 detail 会变（「尚无设备订阅」消失），
    // 必须刷新一次，否则设置页还显示着旧提示。
    await Promise.all([loadPush(), loadChannels(true)])
  }

  /** 退订本机浏览器：先从服务端摘除，再取消浏览器里的订阅。 */
  async function unsubscribePush(): Promise<void> {
    if (!('serviceWorker' in navigator)) return
    const reg = await navigator.serviceWorker.ready
    const sub = await reg.pushManager.getSubscription()
    if (sub) {
      await api.del('/api/v1/push/subscriptions', { endpoint: sub.endpoint })
      await sub.unsubscribe()
    }
    await Promise.all([loadPush(), loadChannels(true)])
  }

  return {
    notifications,
    unread,
    notifLoading,
    notifError,
    unreadOnly,
    nextCursor,
    loadNotifications,
    refreshUnread,
    markRead,
    markAllRead,

    channels,
    statuses,
    statusOf,
    channelsLoaded,
    channelsError,
    loadChannels,
    testChannel,
    saveChannel,
    deleteChannel,

    pushKey,
    pushDevices,
    pushError,
    loadPush,
    subscribePush,
    unsubscribePush,
  }
})

/**
 * 把 VAPID 公钥（base64url，无填充）转成 subscribe() 要的 Uint8Array。
 *
 * 不能直接用 atob：base64url 用的是 `-` 和 `_`，且往往没有 `=` 填充，
 * 浏览器内置的 atob 两种都不吃。少了这个替换，公钥会解出一串错字节，
 * subscribe() 抛的却是 "InvalidAccessError" —— 完全看不出是编码问题。
 */
export function urlBase64ToUint8Array(base64: string): Uint8Array<ArrayBuffer> {
  const padding = '='.repeat((4 - (base64.length % 4)) % 4)
  const normalized = (base64 + padding).replace(/-/g, '+').replace(/_/g, '/')
  const raw = atob(normalized)
  /* 用显式的 ArrayBuffer 构造，而不是 new Uint8Array(length)：
     后者的 buffer 类型是 ArrayBufferLike（含 SharedArrayBuffer），
     而 subscribe() 的 applicationServerKey 要求 BufferSource<ArrayBuffer>，
     类型对不上会直接编译失败。 */
  const buf = new ArrayBuffer(raw.length)
  const out = new Uint8Array(buf)
  for (let i = 0; i < raw.length; i++) out[i] = raw.charCodeAt(i)
  return out
}