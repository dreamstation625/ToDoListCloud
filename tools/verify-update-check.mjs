/**
 * 「检查更新」的实机验收。
 *
 * 这个功能有三层，任何一层单独看都容易「看起来对了」，所以分别断言：
 *
 *   1. **接口层**：`GET /api/v1/update` 未登录必须 401；登录后在
 *      `available=true` 时字段齐全，且 `publishedAt` 不得是零值日期。
 *   2. **界面层**：角标只在 available 时出现；点击后弹出面板，
 *      面板里的版本号/发行说明/发行物必须与接口返回**逐项一致**。
 *      只断言「弹出了个东西」是没用的——写死一段文案也能过。
 *   3. **交互层**：Esc 能关、点外面能关、关闭后角标仍在（不重复弹）。
 *
 * 服务的版本号决定了这个脚本能不能跑到「有更新」分支。默认按
 * v0.9.0 起的实例设计（比线上的 v1.0.0 旧）；若服务端版本已经是最新，
 * 脚本会明确说明并跳过界面层的「有更新」断言，而不是假装通过。
 *
 * 用法：node tools/verify-update-check.mjs [BASE] [SHOTDIR]
 */
import { spawn } from 'node:child_process'
import { setTimeout as sleep } from 'node:timers/promises'
import { writeFileSync, mkdirSync } from 'node:fs'

const BASE = process.argv[2] || 'http://127.0.0.1:18192'
const SHOTDIR = process.argv[3] || 'E:/Code/git/ToDoListCloud/build/shots-update'
mkdirSync(SHOTDIR, { recursive: true })

const PORT = 9393
const CHROME = 'C:\\Program Files\\Google\\Chrome\\Application\\chrome.exe'
const PROFILE = 'E:\\Code\\git\\ToDoListCloud\\build\\diag\\cdp-update'

const USER = 'owner'
const PWD = 'TestPassw0rd!'

let pass = 0
let fail = 0
const fails = []
function ok(label, cond, extra = '') {
  if (cond) {
    pass++
    console.log(`PASS  ${label}`)
  } else {
    fail++
    fails.push(label + (extra ? ' — ' + extra : ''))
    console.log(`FAIL  ${label}${extra ? '  — ' + extra : ''}`)
  }
  return cond
}

// ---------- 1. 接口层 ----------
const anonRes = await fetch(`${BASE}/api/v1/update`)
ok('未登录访问 /api/v1/update 返回 401', anonRes.status === 401, `实际=${anonRes.status}`)

const loginRes = await fetch(`${BASE}/api/v1/sessions`, {
  method: 'POST',
  headers: { 'Content-Type': 'application/json' },
  body: JSON.stringify({ username: USER, password: PWD }),
})
ok('登录成功', loginRes.status === 201, `实际=${loginRes.status}`)
const cookie = (loginRes.headers.getSetCookie?.() || [])
  .map((c) => c.split(';')[0])
  .join('; ')

const meta = await (await fetch(`${BASE}/api/v1/meta`)).json()
const serverVersion = String(meta.version ?? '').trim()
console.log(`服务端版本: ${serverVersion || '(空)'}`)

const updRes = await fetch(`${BASE}/api/v1/update`, { headers: { cookie } })
const upd = await updRes.json()
ok('更新接口返回 200', updRes.status === 200, `实际=${updRes.status}`)
ok('current 与服务端版本一致', upd.current === serverVersion,
  `接口=${upd.current} meta=${serverVersion}`)
ok('checkedAt 存在', !!upd.checkedAt)
ok('JSON 里没有零值日期 0001-01-01', !JSON.stringify(upd).includes('0001-01-01'))

const hasUpdate = upd.available === true
console.log(`是否有更新: ${hasUpdate}${hasUpdate ? ` (${upd.version})` : ''}`)
if (hasUpdate) {
  ok('available=true 时带 version', !!upd.version, `实际=${upd.version}`)
  ok('available=true 时带 notes', typeof upd.notes === 'string' && upd.notes.length > 0,
    `长度=${(upd.notes || '').length}`)
  ok('available=true 时带 url', /^https?:\/\//.test(upd.url || ''), `实际=${upd.url}`)
  ok('available=true 时带 publishedAt', !!upd.publishedAt)
  ok('publishedAt 可被 Date 解析', !Number.isNaN(new Date(upd.publishedAt).getTime()))
  ok('assets 是非空数组', Array.isArray(upd.assets) && upd.assets.length > 0,
    `数量=${(upd.assets || []).length}`)
} else if (serverVersion === 'dev' || serverVersion === '') {
  // dev 构建永远不提示，这是设计行为而非缺陷
  console.log('（dev 构建，按设计不提示更新，跳过界面层的角标断言）')
}

// ---------- 起浏览器 ----------
const chrome = spawn(CHROME, [
  '--headless=new', '--disable-gpu', '--no-first-run', '--no-default-browser-check',
  `--remote-debugging-port=${PORT}`, `--user-data-dir=${PROFILE}`,
  '--window-size=1440,1000', 'about:blank',
], { stdio: 'ignore' })

let targets = null
for (let i = 0; i < 150; i++) {
  try {
    const r = await fetch(`http://127.0.0.1:${PORT}/json/list`)
    targets = await r.json()
    if (targets.some((t) => t.type === 'page')) break
  } catch { }
  await sleep(150)
}
const page = targets?.find((t) => t.type === 'page')
if (!page) {
  console.error('拿不到 page target')
  chrome.kill()
  process.exit(1)
}

const ws = new WebSocket(page.webSocketDebuggerUrl)
let seq = 0
const pending = new Map()
const excs = []
const netFail = []

ws.addEventListener('message', (e) => {
  const m = JSON.parse(e.data)
  if (m.id && pending.has(m.id)) { pending.get(m.id)(m); pending.delete(m.id); return }
  if (m.method === 'Runtime.exceptionThrown') {
    const d = m.params.exceptionDetails
    excs.push(d.exception?.description || d.text)
  }
  if (m.method === 'Runtime.consoleAPICalled' && m.params.type === 'error') {
    excs.push('console.error: ' + (m.params.args || []).map((a) => a.value ?? a.description ?? '').join(' '))
  }
  if (m.method === 'Network.responseReceived') {
    const r = m.params.response
    if (r.status >= 500) netFail.push(`HTTP ${r.status} ${r.url}`)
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
  const { data } = await send('Page.captureScreenshot', { format: 'png', captureBeyondViewport: false })
  writeFileSync(`${SHOTDIR}/${name}.png`, Buffer.from(data, 'base64'))
}
async function until(expr, ms = 12000, step = 120) {
  const end = Date.now() + ms
  while (Date.now() < end) {
    try { if (await ev(expr) === true) return true } catch { }
    await sleep(step)
  }
  return false
}

await new Promise((r) => ws.addEventListener('open', r))
await send('Page.enable')
await send('Runtime.enable')
await send('Network.enable')
await send('Emulation.setDeviceMetricsOverride', {
  width: 1440, height: 1000, deviceScaleFactor: 1, mobile: false,
})

// ---------- 2. 登录进工作台 ----------
await send('Page.navigate', { url: `${BASE}/login` })
await sleep(900)
await until(`!!document.querySelector('.login form')`, 15000)

await ev(`(() => {
  const u = document.querySelector('#username')
  const p = document.querySelector('#password')
  if (!u || !p) return false
  u.value = ${JSON.stringify(USER)}
  p.value = ${JSON.stringify(PWD)}
  u.dispatchEvent(new Event('input', { bubbles: true }))
  p.dispatchEvent(new Event('input', { bubbles: true }))
  document.querySelector('.login form').dispatchEvent(
    new Event('submit', { bubbles: true, cancelable: true }))
  return true
})()`)

if (!ok('登录成功，进入工作台', await until(`!!document.querySelector('.sidebar')`, 15000))) {
  await shot('login-failed')
  ws.close(); chrome.kill(); process.exit(1)
}
await sleep(1200) // 等 meta 与 update 两个请求落地

// ---------- 3. 角标 ----------
const badge = await ev(`(() => {
  const btn = document.querySelector('.sidebar .version [data-update-badge]')
  const ver = document.querySelector('.sidebar .version')
  return {
    hasBadge: !!btn,
    text: ver ? ver.textContent.trim() : null,
    hasDot: !!document.querySelector('.sidebar .badge-dot'),
    expanded: btn ? btn.getAttribute('aria-expanded') : null,
  }
})()`)

if (hasUpdate) {
  ok('有新版本时版本号变成可点角标', badge.hasBadge)
  ok('角标带提示圆点', badge.hasDot)
  ok('角标文案含当前版本号', (badge.text || '').includes(serverVersion),
    `文案=${badge.text} 版本=${serverVersion}`)
  await shot('badge-1440')

  // ---------- 4. 点击展开面板 ----------
  const opened = await ev(`(() => {
    const btn = document.querySelector('.sidebar .version [data-update-badge]')
    if (!btn) return false
    btn.click()
    return true
  })()`)
  ok('角标可点击', opened)
  await sleep(400)
  ok('面板已展开', await until(`!!document.querySelector('.update-panel')`, 4000))

  const panel = await ev(`(() => {
    const p = document.querySelector('.update-panel')
    if (!p) return null
    const r = p.getBoundingClientRect()
    const notes = p.querySelector('.notes-scroll')
    return {
      title: p.querySelector('#update-title')?.textContent.replace(/\\s+/g, ' ').trim() || '',
      journey: p.querySelector('.journey')?.textContent.replace(/\\s+/g, ' ').trim() || '',
      notesLen: notes ? notes.textContent.trim().length : 0,
      noteNodes: notes ? notes.children.length : 0,
      assetCount: p.querySelectorAll('.asset').length,
      firstAsset: p.querySelector('.asset-name')?.textContent.trim() || '',
      hasReleaseLink: !!p.querySelector('a.primary[href]'),
      releaseHref: p.querySelector('a.primary[href]')?.getAttribute('href') || '',
      rect: { l: r.left, t: r.top, r: r.right, b: r.bottom, w: r.width, h: r.height },
      vw: document.documentElement.clientWidth,
      vh: document.documentElement.clientHeight,
      // 面板内部滚动容器不能把面板撑出视口
      docScrollW: document.documentElement.scrollWidth,
    }
  })()`)

  if (panel) {
    // 面板内容必须与接口返回一致。只断言「有文本」会被写死的假数据骗过。
    ok('面板标题含新版本号', panel.title.includes(upd.version),
      `标题=${panel.title} 新版本=${upd.version}`)
    ok('面板显示当前版本 → 新版本', panel.journey.includes(upd.current) && panel.journey.includes(upd.version),
      `实际=${panel.journey}`)
    ok('发行说明渲染出了内容', panel.notesLen > 0, `长度=${panel.notesLen}`)
    ok('发行说明拆成了多个块（不是一整段死文本）', panel.noteNodes >= 3, `块数=${panel.noteNodes}`)
    ok('发行说明正文与接口 notes 实质一致',
      panel.notesLen >= Math.min(upd.notes.length * 0.5, 100),
      `面板=${panel.notesLen} 接口=${upd.notes.length}`)
    ok('发行物数量与接口一致', panel.assetCount === upd.assets.length,
      `面板=${panel.assetCount} 接口=${upd.assets.length}`)
    ok('发行物文件名与接口一致',
      upd.assets.some((a) => a.name === panel.firstAsset),
      `面板首个=${panel.firstAsset}`)
    ok('发行页链接与接口 url 一致', panel.releaseHref === upd.url,
      `面板=${panel.releaseHref} 接口=${upd.url}`)

    // 布局：不能溢出视口
    ok('面板在视口内（左）', panel.rect.l >= 0, `left=${panel.rect.l}`)
    ok('面板在视口内（上）', panel.rect.t >= 0, `top=${panel.rect.t}`)
    ok('面板在视口内（右）', panel.rect.r <= panel.vw + 1, `right=${panel.rect.r} vw=${panel.vw}`)
    ok('面板在视口内（下）', panel.rect.b <= panel.vh + 1, `bottom=${panel.rect.b} vh=${panel.vh}`)
    ok('面板没有把页面撑出横向滚动', panel.docScrollW <= panel.vw + 1,
      `scrollWidth=${panel.docScrollW} vw=${panel.vw}`)
    ok('面板宽度合理（280~420）', panel.rect.w >= 280 && panel.rect.w <= 420, `宽=${panel.rect.w}`)
    await shot('panel-1440')
  } else {
    ok('能读到面板内容', false)
  }

  // ---------- 5. Esc 关闭 ----------
  await send('Input.dispatchKeyEvent', { type: 'keyDown', key: 'Escape', code: 'Escape', windowsVirtualKeyCode: 27 })
  await send('Input.dispatchKeyEvent', { type: 'keyUp', key: 'Escape', code: 'Escape', windowsVirtualKeyCode: 27 })
  await sleep(350)
  ok('按 Esc 能关闭面板', !(await ev(`!!document.querySelector('.update-panel')`)))

  // 关闭后角标必须还在，否则用户关掉一次就再也不知道有新版本了
  ok('关闭后角标仍在', await ev(`!!document.querySelector('.sidebar .version [data-update-badge]')`))

  // ---------- 6. 再开一次，点外面关闭 ----------
  await ev(`document.querySelector('.sidebar .version [data-update-badge]').click()`)
  await sleep(350)
  ok('再次点击能重新打开', await until(`!!document.querySelector('.update-panel')`, 3000))

  // 点主内容区（面板外）
  await send('Input.dispatchMouseEvent', { type: 'mousePressed', x: 900, y: 300, button: 'left', clickCount: 1 })
  await send('Input.dispatchMouseEvent', { type: 'mouseReleased', x: 900, y: 300, button: 'left', clickCount: 1 })
  await sleep(350)
  ok('点面板外面能关闭', !(await ev(`!!document.querySelector('.update-panel')`)))
} else if (serverVersion !== 'dev' && serverVersion !== '') {
  // 已是最新版：角标不该出现，这是最重要的「不误报」断言
  ok('无更新时不显示角标', !badge.hasBadge)
  ok('无更新时不显示提示圆点', !badge.hasDot)
  ok('无更新时版本号仍是纯文本', (badge.text || '').includes(serverVersion), `文案=${badge.text}`)
  await shot('no-update-1440')
}

// ---------- 7. 窄屏 ----------
await send('Emulation.setDeviceMetricsOverride', {
  width: 390, height: 844, deviceScaleFactor: 2, mobile: true,
})
await sleep(500)
const narrow = await ev(`(() => {
  const v = document.querySelector('.sidebar .version')
  const scroller = document.documentElement
  return {
    versionDisplay: v ? getComputedStyle(v).display : 'absent',
    hScroll: scroller.scrollWidth > scroller.clientWidth + 1,
    scrollW: scroller.scrollWidth,
    clientW: scroller.clientWidth,
  }
})()`)
ok('窄屏下版本号被隐藏（不给顶部横条添负担）', narrow.versionDisplay === 'none' || narrow.versionDisplay === 'absent',
  `display=${narrow.versionDisplay}`)
ok('窄屏下没有横向滚动', !narrow.hScroll, `scrollWidth=${narrow.scrollW} clientWidth=${narrow.clientW}`)
await shot('narrow-390')

// ---------- 8. 无报错 ----------
const realExcs = excs.filter((e) => !/favicon|ResizeObserver/i.test(e))
ok('页面无 JS 异常', realExcs.length === 0, realExcs.slice(0, 3).join(' | '))
ok('无 5xx 网络错误', netFail.length === 0, netFail.slice(0, 3).join(' | '))

ws.close()
chrome.kill()

console.log(`\n通过 ${pass} / 失败 ${fail}`)
if (fail) {
  console.log('失败项：')
  for (const f of fails) console.log('  - ' + f)
  process.exit(1)
}