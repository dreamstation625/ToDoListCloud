/**
 * 站内通知三件事的实机验收。
 *
 * 全部基于「真实浏览器里 DOM 变成什么样」，不看日志、不推测：
 *
 *   1. 设置页渠道行在「测过一次」之后布局不能坏。
 *      这个 bug 只在 `.test-result` 被 v-if 渲染出来之后才出现，静态截图
 *      抓不到，必须真的点一次按钮。
 *   2. 点「发测试通知」之后，左下角铃铛的未读角标要立刻出现。
 *      修前需要手动进通知页才有，因为它从来不主动刷新。
 *   3. 有新通知时右下角要浮出提示卡片，且能点进通知页。
 *
 * 用法：node tools/verify-notifications-ui.mjs [BASE] [SHOTDIR]
 */
import { spawn } from 'node:child_process'
import { setTimeout as sleep } from 'node:timers/promises'
import { writeFileSync, mkdirSync } from 'node:fs'

const BASE = process.argv[2] || 'http://127.0.0.1:18160'
const SHOTDIR = process.argv[3] || 'E:/Code/git/ToDoListCloud/build/shots-nt'
mkdirSync(SHOTDIR, { recursive: true })

const PORT = 9361 + Math.floor(Math.random() * 300)
const CHROME = 'C:\\Program Files\\Google\\Chrome\\Application\\chrome.exe'
const PROFILE = 'E:\\Code\\git\\ToDoListCloud\\build\\diag\\cdp-nt'
const USER = 'admin'
const PASS = 'TestPassw0rd!'

const chrome = spawn(CHROME, [
  '--headless=new', '--disable-gpu', '--no-first-run', '--no-default-browser-check',
  `--remote-debugging-port=${PORT}`, `--user-data-dir=${PROFILE}`,
  '--window-size=1440,1200', 'about:blank',
], { stdio: 'ignore' })

let targets = null
for (let i = 0; i < 150; i++) {
  try {
    const r = await fetch(`http://127.0.0.1:${PORT}/json/list`)
    targets = await r.json()
    if (targets.some((t) => t.type === 'page')) break
  } catch { /* 等端口 */ }
  await sleep(150)
}
const page = targets?.find((t) => t.type === 'page')
if (!page) { console.error('拿不到 page target'); chrome.kill(); process.exit(1) }

const ws = new WebSocket(page.webSocketDebuggerUrl)
let seq = 0
const pending = new Map()
const netFail = []
const excs = []

ws.addEventListener('message', (e) => {
  const m = JSON.parse(e.data)
  if (m.id && pending.has(m.id)) { pending.get(m.id)(m); pending.delete(m.id); return }
  if (m.method === 'Runtime.exceptionThrown') {
    const d = m.params.exceptionDetails
    excs.push(d.exception?.description || d.text)
  }
  if (m.method === 'Runtime.consoleAPICalled' && m.params.type === 'error') {
    const txt = (m.params.args || []).map((a) => a.value ?? a.description ?? '').join(' ')
    excs.push('console.error: ' + txt)
  }
  if (m.method === 'Network.responseReceived') {
    const r = m.params.response
    // 401 是未登录探活，脚本自己制造的
    if (r.status >= 400 && r.status !== 401) netFail.push(`HTTP ${r.status} ${r.url}`)
  }
})

function send(method, params = {}) {
  const id = ++seq
  return new Promise((res, rej) => {
    pending.set(id, (m) => (m.error ? rej(new Error(method + ': ' + m.error.message)) : res(m.result)))
    ws.send(JSON.stringify({ id, method, params }))
  })
}
async function ev(expression) {
  const r = await send('Runtime.evaluate', { expression, returnByValue: true, awaitPromise: true })
  if (r.exceptionDetails) throw new Error(r.exceptionDetails.exception?.description || r.exceptionDetails.text)
  return r.result.value
}
async function shot(name) {
  const { data } = await send('Page.captureScreenshot', { format: 'png', captureBeyondViewport: true })
  writeFileSync(`${SHOTDIR}/${name}.png`, Buffer.from(data, 'base64'))
}
/** 等某个条件成立，最多等 ms 毫秒。不用固定 sleep，避免慢机器上假失败。 */
async function until(expr, ms = 8000, step = 120) {
  const end = Date.now() + ms
  while (Date.now() < end) {
    try { if (await ev(expr)) return true } catch { /* 导航中可能报错 */ }
    await sleep(step)
  }
  return false
}

let pass = 0, fail = 0
const fails = []
function ok(label, cond, extra = '') {
  if (cond) { pass++; console.log(`PASS  ${label}`) }
  else { fail++; fails.push(label + (extra ? ' — ' + extra : '')); console.log(`FAIL  ${label}${extra ? '  — ' + extra : ''}`) }
  return cond
}

await new Promise((r) => ws.addEventListener('open', r))
await Promise.all([send('Runtime.enable'), send('Page.enable'), send('Network.enable')])

// ------------------------------------------------------------------ 登录
/*
 * 登录必须走真实的登录页表单，不能在这里 fetch POST /api/v1/sessions。
 * 服务端的所有写操作都要 CSRF：请求头 X-CSRF-Token 必须和 tdc_csrf
 * cookie 一致（见 internal/auth/service.go 的 CheckCSRF）。登录成功后
 * 前端会把 csrfToken 存起来并在 api 层自动带上，而手写 fetch 不带，
 * 于是后续 read-all 直接 403——脚本自己的问题，不是产品缺陷。
 */
await send('Page.navigate', { url: BASE + '/login' })
await until(`!!document.querySelector('input')`)
await ev(`(() => {
  const set = (el, v) => {
    el.value = v
    el.dispatchEvent(new Event('input', { bubbles: true }))
  }
  const inputs = [...document.querySelectorAll('input')]
  const user = inputs.find(i => i.type === 'text' || i.type === '')
  const pass = inputs.find(i => i.type === 'password')
  if (user) set(user, ${JSON.stringify(USER)})
  if (pass) set(pass, ${JSON.stringify(PASS)})
  const form = document.querySelector('form')
  if (form) form.requestSubmit()
  return 'submitted'
})()`)
const loggedIn = await until(`location.pathname !== '/login'`, 15000)
ok('登录成功', loggedIn, 'path=' + (await ev('location.pathname')))

// 登录后用页面自己的 api 层做写操作，CSRF 由它自动处理；
// 这里只是清一次历史通知，让「未读数增加」的判断有意义。
await sleep(600)
const cleared = await ev(`fetch('/api/v1/notifications/read-all', {
  method: 'POST',
  credentials: 'include',
  headers: { 'X-CSRF-Token': (document.cookie.match(/tdc_csrf=([^;]+)/) || [])[1] || '' },
}).then(r => r.status)`)
ok('清空历史通知（准备基线）', cleared === 200 || cleared === 204, 'status=' + cleared)
const baseline = await ev(`fetch('/api/v1/notifications?limit=1', { credentials: 'include' }).then(r => r.json()).then(d => d.unread)`)

// ------------------------------------------------- 问题一：渠道行布局
await send('Page.navigate', { url: BASE + '/settings' })
await until(`!!document.querySelector('.ch-row')`)
await sleep(500)

/** 量渠道行的几何：名称是否被压成一列竖排。 */
const geoProbe = `(() => {
  const rows = [...document.querySelectorAll('.ch-row')]
  const out = []
  for (const row of rows) {
    const name = row.querySelector('.ch-name')
    const hint = row.querySelector('.ch-hint')
    const main = row.querySelector('.ch-main')
    const side = row.querySelector('.ch-side')
    const res = row.querySelector('.test-result.wide')
    const nr = name && name.getBoundingClientRect()
    const mr = main && main.getBoundingClientRect()
    const sr = side && side.getBoundingClientRect()
    const rr = res && res.getBoundingClientRect()
    out.push({
      label: name ? name.textContent.trim() : '',
      // 名称的渲染高度除以字号能看出有没有折行：单行约 1.2~1.6 行高
      nameH: nr ? Math.round(nr.height) : 0,
      nameW: nr ? Math.round(nr.width) : 0,
      // main 的可用宽度：小于 200 基本等于「被压扁了」
      mainW: mr ? Math.round(mr.width) : 0,
      hintW: hint ? Math.round(hint.getBoundingClientRect().width) : 0,
      // side 与 main 是否仍然并排（y 接近）
      sameRow: !!(mr && sr) ? Math.abs(mr.top - sr.top) < 4 : null,
      // 结果条是否在 main 下方（独占一行）
      resultBelow: !!(mr && rr) ? rr.top >= mr.bottom - 2 : null,
      resultW: rr ? Math.round(rr.width) : 0,
      rowW: Math.round(row.getBoundingClientRect().width),
    })
  }
  return JSON.stringify(out)
})()`

const before = JSON.parse(await ev(geoProbe))
const inappBefore = before.find((r) => r.label === '站内通知')
ok(
  '测试前：站内通知的名称是横排单行',
  !!inappBefore && inappBefore.nameH > 10 && inappBefore.nameH < 32,
  inappBefore ? `h=${inappBefore.nameH} w=${inappBefore.nameW}` : '找不到这一行',
)
ok(
  '测试前：站内通知的说明栏有合理宽度',
  !!inappBefore && inappBefore.mainW > 400,
  inappBefore ? 'mainW=' + inappBefore.mainW : '',
)

// 点「发测试通知」——这是让 .test-result 出现的唯一途径
const clicked = await ev(`(() => {
  const rows = [...document.querySelectorAll('.ch-row')]
  for (const row of rows) {
    const name = row.querySelector('.ch-name')
    if (name && name.textContent.trim() === '站内通知') {
      const btn = row.querySelector('.ch-side button')
      if (btn) { btn.click(); return btn.textContent.trim() }
    }
  }
  return 'no-button'
})()`)
ok('站内通知行有「发测试通知」按钮', clicked !== 'no-button', 'btn=' + clicked)

await until(`!!document.querySelector('.ch-row .test-result.wide')`, 10000)
await sleep(400)
await shot('settings-after-inapp-test')

const after = JSON.parse(await ev(geoProbe))
const inappAfter = after.find((r) => r.label === '站内通知')

ok('测试结果条已出现', !!inappAfter && inappAfter.resultW > 0, inappAfter ? 'w=' + inappAfter.resultW : '')
ok(
  '测试后：名称仍是横排单行，没有被压成竖排',
  !!inappAfter && inappAfter.nameH > 10 && inappAfter.nameH < 32,
  inappAfter ? `h=${inappAfter.nameH} w=${inappAfter.nameW}` : '',
)
ok(
  '测试后：说明栏没有被挤扁',
  !!inappAfter && inappAfter.mainW > 400,
  inappAfter ? 'mainW=' + inappAfter.mainW : '',
)
ok(
  '测试后：按钮仍在名称右侧同一行（未被结果条挤走）',
  !!inappAfter && inappAfter.sameRow === true,
  inappAfter ? 'sameRow=' + inappAfter.sameRow : '',
)
ok(
  '测试后：结果条折到下方独占一行',
  !!inappAfter && inappAfter.resultBelow === true,
  inappAfter ? 'resultBelow=' + inappAfter.resultBelow : '',
)
ok(
  '测试后：结果条宽度接近整行（不是挤在角落）',
  !!inappAfter && inappAfter.resultW > inappAfter.rowW * 0.8,
  inappAfter ? `${inappAfter.resultW}/${inappAfter.rowW}` : '',
)
// 其它没测过的行不能被连带影响
const others = after.filter((r) => r.label !== '站内通知')
ok(
  '其它渠道行不受影响（名称仍是横排）',
  others.every((r) => r.nameH > 10 && r.nameH < 32),
  others.map((r) => `${r.label}:h=${r.nameH}`).join(' '),
)

// ------------------------------------- 问题二：左下角铃铛角标要立刻变
const badge = await ev(`(() => {
  const b = document.querySelector('.sidebar .badge')
  return b ? b.textContent.trim() : ''
})()`)
ok('点完测试后，左下角铃铛立刻出现未读角标', badge !== '', 'badge=' + JSON.stringify(badge))
ok(
  '角标数量与服务端未读数一致',
  String(Number(badge) || 0) === String(baseline + 1),
  `badge=${badge} 期望=${baseline + 1}（基线 ${baseline}）`,
)

// ---------------------------------------- 问题三：右下角浮出提示卡片
const toastShown = await until(`!!document.querySelector('.toasts .toast')`, 10000)
await shot('toast-visible')
const toastInfo = JSON.parse(await ev(`(() => {
  const box = document.querySelector('.toasts')
  if (!box) return JSON.stringify({ none: true })
  const r = box.getBoundingClientRect()
  const t = box.querySelector('.toast')
  const tr = t && t.getBoundingClientRect()
  return JSON.stringify({
    count: box.querySelectorAll('.toast').length,
    // 位置：右下角意味着 left 大于视口中线、top 大于中线
    left: Math.round(r.left), top: Math.round(r.top),
    right: Math.round(r.right), bottom: Math.round(r.bottom),
    vw: innerWidth, vh: innerHeight,
    title: t ? t.querySelector('.title')?.textContent?.trim() : '',
    body: t ? t.querySelector('.body')?.textContent?.trim() : '',
    hasClose: !!box.querySelector('.close'),
    position: getComputedStyle(box).position,
    zIndex: getComputedStyle(box).zIndex,
    toastW: tr ? Math.round(tr.width) : 0,
    toastH: tr ? Math.round(tr.height) : 0,
  })
})()`))

ok('右下角出现了新通知提示', toastShown && !toastInfo.none, JSON.stringify(toastInfo))
if (!toastInfo.none) {
  ok('提示固定在右下角', toastInfo.position === 'fixed'
    && toastInfo.left > toastInfo.vw * 0.5
    && toastInfo.top > toastInfo.vh * 0.5,
    `pos=${toastInfo.position} box=${toastInfo.left},${toastInfo.top} vp=${toastInfo.vw}x${toastInfo.vh}`)
  ok('提示压得上页面内容（z-index 足够）', Number(toastInfo.zIndex) >= 60, 'z=' + toastInfo.zIndex)
  ok('提示卡片有实际尺寸', toastInfo.toastW > 200 && toastInfo.toastH > 40,
    `${toastInfo.toastW}x${toastInfo.toastH}`)
  ok('提示里有通知标题', !!toastInfo.title, 'title=' + JSON.stringify(toastInfo.title))
  ok('提示可手动关闭', toastInfo.hasClose)
  ok('提示没有溢出视口', toastInfo.right <= toastInfo.vw + 1 && toastInfo.bottom <= toastInfo.vh + 1,
    `right=${toastInfo.right}/${toastInfo.vw} bottom=${toastInfo.bottom}/${toastInfo.vh}`)
}

// 点提示能进通知页
if (toastShown) {
  await ev(`document.querySelector('.toasts .toast-main').click()`)
  const went = await until(`location.pathname === '/notifications'`, 6000)
  ok('点提示能进通知页', went, 'path=' + (await ev('location.pathname')))
  await sleep(600)
  const hasItem = await ev(`!!document.querySelector('.item')`)
  ok('通知页里能看到这条通知', hasItem)
  await shot('notifications-after-test')
}

// 角标与未读数：进通知页读一遍应立即清掉（点击条目才算已读，
// 所以这里只验证数字一致）
const listUnread = await ev(`document.querySelector('.head .count')?.textContent?.trim() ?? ''`)
console.log('   通知页显示：', JSON.stringify(listUnread))

// --------------------------------------------------------------- 汇总
console.log('\n=== 网络异常 ===')
console.log(netFail.length ? netFail.slice(0, 8).join('\n') : '（无）')
console.log('=== 运行时异常 ===')
console.log(excs.length ? excs.slice(0, 8).join('\n') : '（无）')
ok('无运行时异常', excs.length === 0, excs.slice(0, 3).join(' | '))
ok('无资源加载失败', netFail.length === 0, netFail.slice(0, 3).join(' | '))

console.log(`\n===== 汇总：${pass} 通过 / ${fail} 失败 =====`)
if (fail) console.log('失败项：\n  - ' + fails.join('\n  - '))

ws.close()
chrome.kill()
await sleep(300)
process.exit(fail ? 1 : 0)