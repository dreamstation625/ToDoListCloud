/* eslint-disable no-undef */
/**
 * 推送接收端 Service Worker。
 *
 * 它只做一件事：把服务端发来的推送变成一条系统通知，并在点击时
 * 回到对应任务上。**不缓存资源、不拦截 fetch**——这个应用是自托管
 * 单机工具，离线缓存会让「改了排版却看不到新版」变成日常困惑，
 * 而可离线使用的收益几乎为零（本来就要连自己的服务器）。
 *
 * 文件必须放在站点的根路径 `/sw.js`：Service Worker 的作用域默认
 * 就是它所在的目录，放在 `/assets/sw.js` 下只能接管 `/assets/`，
 * 拿不到页面级别的推送权限。
 */

self.addEventListener('install', (event) => {
  // 新版立刻接管，不等旧页签全部关掉。这个应用同时只开一两个页签，
  // skipWaiting 造成的「新旧版本混用」风险远小于「发了新版却要等一天」。
  event.waitUntil(self.skipWaiting())
})

self.addEventListener('activate', (event) => {
  event.waitUntil(self.clients.claim())
})

self.addEventListener('push', (event) => {
  /** @type {{title?: string, body?: string, url?: string, tag?: string}} */
  let payload = {}
  try {
    payload = event.data ? event.data.json() : {}
  } catch {
    // 对端可能发来纯文本。宁可显示原文，也不要吞掉整条通知——
    // 用户看到的空白通知比一条丑的通知更让人怀疑系统坏了。
    payload = { body: event.data ? event.data.text() : '' }
  }

  const title = payload.title || 'ToDoListCloud'
  const options = {
    body: payload.body || '',
    icon: '/icon-192.png',
    badge: '/badge-72.png',
    // tag 相同的通知会互相替换，而不是堆成一列。服务端按作业去重键
    // 生成 tag，因此同一任务的同一时刻只会留下一条。
    tag: payload.tag || undefined,
    data: { url: payload.url || '/' },
    requireInteraction: false,
  }
  event.waitUntil(self.registration.showNotification(title, options))
})

self.addEventListener('notificationclick', (event) => {
  event.notification.close()
  const target = (event.notification.data && event.notification.data.url) || '/'

  event.waitUntil(
    (async () => {
      const all = await self.clients.matchAll({ type: 'window', includeUncontrolled: true })
      // 已经开着本站的窗口就直接导航过去，不新开一个——
      // 任务工具被点开时，用户期待的是「回到我正在看的那一页」。
      for (const client of all) {
        if ('focus' in client) {
          await client.focus()
          if ('navigate' in client) {
            try {
              await client.navigate(target)
            } catch {
              // 跨作用域导航会被拒绝，忽略即可，窗口已经聚焦了。
            }
          }
          return
        }
      }
      await self.clients.openWindow(target)
    })(),
  )
})