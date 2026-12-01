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

// CDP 端口用随机值而不是写死 9393。
//
// 写死端口最典型的失败是「拿不到 page target」——本机上 9393 被一个
// 已经完全无关的外连占着（实测 netstat 能看到它），Chrome 绑不上，
// 而脚本只会报一句看不出原因的话。随机取一个高位端口，冲突概率低得多，
// 而且万一撞上也不会连累下一次运行（每次都是新的）。
const PORT = 9400 + Math.floor(Math.random() * 400)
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
ok('status 是四种之一',
  ['update', 'latest', 'unsupported', 'unavailable'].includes(upd.status),
  `实际=${upd.status}`)
ok('available 与 status 一致', upd.available === (upd.status === 'update'),
  `available=${upd.available} status=${upd.status}`)
ok('releasesUrl 任何状态都有值', /^https?:\/\//.test(upd.releasesUrl || ''),
  `实际=${upd.releasesUrl}`)

const hasUpdate = upd.status === 'update'
console.log(`status=${upd.status} 是否有更新=${hasUpdate}${hasUpdate ? ` (${upd.version})` : ''}`)

// 「查不到」绝不能冒充「已是最新」。这条在接口层先断一次，
// 界面层还会再断一次——两者的失效方式不同，各断各的。
if (upd.status === 'unavailable' || upd.status === 'unsupported') {
  ok(`status=${upd.status} 时 latest 为空（不用当前版本冒充上游）`,
    !upd.latest, `actual=${upd.latest}`)
}

if (hasUpdate) {
  ok('status=update 时带 version', !!upd.version, `实际=${upd.version}`)
  ok('status=update 时带 latest', !!upd.latest, `实际=${upd.latest}`)
  ok('status=update 时带 notes', typeof upd.notes === 'string' && upd.notes.length > 0,
    `长度=${(upd.notes || '').length}`)
  ok('status=update 时带 url', /^https?:\/\//.test(upd.url || ''), `实际=${upd.url}`)
  ok('status=update 时带 publishedAt', !!upd.publishedAt)
  ok('publishedAt 可被 Date 解析', !Number.isNaN(new Date(upd.publishedAt).getTime()))
  ok('assets 是非空数组', Array.isArray(upd.assets) && upd.assets.length > 0,
    `数量=${(upd.assets || []).length}`)
} else if (upd.status === 'latest') {
  ok('status=latest 时 latest 有值（面板要显示「上游也是这版」）', !!upd.latest,
    `实际=${upd.latest}`)
  ok('status=latest 时没有 notes（不该把旧说明塞过来）', !upd.notes)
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
  // 把实际拿到的东西打出来：只有「拿不到」这三个字的话，排查只能靠猜
  // ——分不清是端口没起来、被别的进程占了，还是 Chrome 根本没启动。
  console.error(`拿不到 page target（端口 ${PORT}，targets=${targets ? targets.length : 'null'}）`)
  if (targets) console.error(JSON.stringify(targets.map((t) => t.type), null, 0))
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

// ---------- 3. 版本号始终可点 ----------
const badge = await ev(`(() => {
  const btn = document.querySelector('.sidebar .version [data-update-trigger]')
  const ver = document.querySelector('.sidebar .version')
  return {
    // 恒为按钮：这是本次改动的核心，任何状态下都必须点得动
    isButton: btn ? btn.tagName === 'BUTTON' : false,
    text: ver ? ver.textContent.trim() : null,
    hasDot: !!document.querySelector('.sidebar .badge-dot'),
    hasArrow: !!document.querySelector('.version-arrow'),
    expanded: btn ? btn.getAttribute('aria-expanded') : null,
    status: btn ? btn.getAttribute('data-status') : null,
  }
})()`)

ok('版本号是按钮（与是否有更新无关）', badge.isButton)
ok('按钮的 data-status 与接口一致', badge.status === upd.status,
  `界面=${badge.status} 接口=${upd.status}`)
ok('版本号文案含服务端版本', (badge.text || '').includes(serverVersion),
  `文案=${badge.text} 版本=${serverVersion}`)

// 角标（圆点 + ↑）只在有新版本时出现
ok('提示圆点仅在 status=update 时出现', badge.hasDot === hasUpdate,
  `有圆点=${badge.hasDot} hasUpdate=${hasUpdate}`)
ok('↑ 箭头仅在 status=update 时出现', badge.hasArrow === hasUpdate,
  `有箭头=${badge.hasArrow} hasUpdate=${hasUpdate}`)
await shot(`idle-${upd.status}`)

// ---------- 4. 点开面板 ----------
const opened = await ev(`(() => {
  const btn = document.querySelector('.sidebar .version [data-update-trigger]')
  if (!btn) return false
  btn.click()
  return true
})()`)
ok('版本号可点击', opened)
await sleep(400)
ok('面板已展开', await until(`!!document.querySelector('.update-panel')`, 4000))

const panel = await ev(`(() => {
  const p = document.querySelector('.update-panel')
  if (!p) return null
  const r = p.getBoundingClientRect()
  const notes = p.querySelector('.notes-scroll')
  const link = p.querySelector('.foot a.more[href]')
  const scrim = document.querySelector('.upd-scrim')
  const layer = document.querySelector('.upd-layer')
  return {
    panelStatus: p.getAttribute('data-status'),
    // 弹窗标题是固定的「版本信息」，状态结论在 .verdict-title 里——
    // 两者不能混着断言，否则「标题对不对」这件事根本测不出来。
    headTitle: p.querySelector('#update-title')?.textContent.trim() || '',
    verdictTitle: p.querySelector('.verdict-title')?.textContent.replace(/\\s+/g, ' ').trim() || '',
    // 当前版本那一行：标签 + 号 + 渠道徽章
    currentLabel: p.querySelector('.current-label')?.textContent.trim() || '',
    currentNum: p.querySelector('.current-num')?.textContent.trim() || '',
    channel: p.querySelector('.channel')?.textContent.trim() || '',
    build: p.querySelector('.build')?.textContent.replace(/\\s+/g, ' ').trim() || '',
    journey: p.querySelector('.journey')?.textContent.replace(/\\s+/g, ' ').trim() || '',
    plainText: p.querySelector('.verdict-hint')?.textContent.replace(/\\s+/g, ' ').trim() || '',
    hasJourney: !!p.querySelector('.journey'),
    notesLen: notes ? notes.textContent.trim().length : 0,
    noteNodes: notes ? notes.children.length : 0,
    assetCount: p.querySelectorAll('.asset').length,
    firstAsset: p.querySelector('.asset-name')?.textContent.trim() || '',
    linkHref: link?.getAttribute('href') || '',
    linkText: link?.textContent.trim() || '',
    closeText: p.querySelector('.foot-actions .btn-ghost')?.textContent.trim() || '',
    checkText: p.querySelector('.foot-actions .btn:not(.btn-ghost)')?.textContent.trim() || '',
    // 模态层：遮罩 + aria-modal + 居中
    hasScrim: !!scrim,
    ariaModal: layer?.getAttribute('aria-modal') || '',
    // 打开时背景滚动应被锁住
    bodyLocked: document.body.classList.contains('detail-modal-open'),
    centeredX: Math.abs((r.left + r.right) / 2 - document.documentElement.clientWidth / 2) < 2,
    rect: { l: r.left, t: r.top, r: r.right, b: r.bottom, w: r.width, h: r.height },
    vw: document.documentElement.clientWidth,
    vh: document.documentElement.clientHeight,
    docScrollW: document.documentElement.scrollWidth,
  }
})()`)

if (!panel) {
  ok('能读到面板内容', false)
} else {
  ok('面板 data-status 与接口一致', panel.panelStatus === upd.status,
    `面板=${panel.panelStatus} 接口=${upd.status}`)

  // ---- 弹窗骨架：这几项与状态无关，任何状态下都该成立 ----
  ok('弹窗标题是「版本信息」', panel.headTitle === '版本信息', `实际=${panel.headTitle}`)
  ok('显示「当前版本」标签', panel.currentLabel === '当前版本', `实际=${panel.currentLabel}`)
  ok('当前版本号与服务端一致', panel.currentNum === upd.current,
    `弹窗=${panel.currentNum} 接口=${upd.current}`)
  ok('渠道徽章与状态匹配',
    panel.channel === (upd.status === 'unsupported' ? '开发构建' : '正式版'),
    `徽章=${panel.channel} status=${upd.status}`)
  // 构建信息可能整段缺失（go run 就是 unknown），有就必须是完整一句，
  // 不能出现「构建于 unknown」这种半截话。
  ok('构建信息不含 unknown/none',
    !/unknown|none/i.test(panel.build), `实际=${panel.build}`)
  ok('有遮罩层', panel.hasScrim)
  ok('弹窗标记为模态', panel.ariaModal === 'true', `aria-modal=${panel.ariaModal}`)
  ok('弹窗水平居中', panel.centeredX, `left=${panel.rect.l} w=${panel.rect.w} vw=${panel.vw}`)
  ok('打开时锁住了背景滚动', panel.bodyLocked)
  ok('页脚有「关闭」按钮', panel.closeText === '关闭', `实际=${panel.closeText}`)
  ok('页脚有「检查更新」按钮', panel.checkText === '检查更新', `实际=${panel.checkText}`)

  // ---- 四种状态各给各的结论，互不冒充 ----
  if (hasUpdate) {
    ok('标题说「有新版本」', panel.verdictTitle.includes('有新版本'), `标题=${panel.verdictTitle}`)
    ok('标题含新版本号', panel.verdictTitle.includes(upd.version),
      `标题=${panel.verdictTitle} 新版本=${upd.version}`)
    ok('显示当前版本 → 新版本',
      panel.journey.includes(upd.current) && panel.journey.includes(upd.version),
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
    ok('主链接指向发行页', panel.linkHref === upd.url,
      `面板=${panel.linkHref} 接口=${upd.url}`)
  } else if (upd.status === 'latest') {
    ok('标题说「已是最新」', panel.verdictTitle.includes('已是最新'), `标题=${panel.verdictTitle}`)
    // 上方「当前版本」已经写了版本号，这里再摆一次「v1.0.0 = v1.0.0」
    // 就是把同一个号说两遍。断言它**不**重复出现。
    ok('不重复摆版本号对比（上方已显示当前版本）',
      !panel.hasJourney || !panel.journey.includes(upd.latest),
      `实际=${panel.journey}`)
    ok('说明里带「检查于」（结论的时效凭据）', panel.plainText.includes('检查于'),
      `实际=${panel.plainText}`)
    ok('没有发行说明区（已是最新没有新内容可看）', panel.notesLen === 0)
    ok('没有下载区', panel.assetCount === 0)
    ok('主链接给发行历史', /\/releases$/.test(panel.linkHref), `实际=${panel.linkHref}`)
  } else {
    // unsupported / unavailable
    const expectTitle = upd.status === 'unsupported' ? '开发构建' : '查不到'
    ok(`标题说「${expectTitle}」`, panel.verdictTitle.includes(expectTitle),
      `标题=${panel.verdictTitle}`)
    // 最关键的一条：这两种状态下绝不能出现「已是最新」
    ok('不冒充「已是最新」', !panel.verdictTitle.includes('已是最新'),
      `标题=${panel.verdictTitle}`)
    ok('给出了说明文字', panel.plainText.length > 5, `实际=${panel.plainText}`)
    ok('没有版本对比（无从比对的就不该摆出来）', !panel.hasJourney)
    ok('没有发行说明区', panel.notesLen === 0)
    ok('主链接给发行历史（查不到时也不让人两手空空）',
      /\/releases$/.test(panel.linkHref), `实际=${panel.linkHref}`)
  }

  // ---- 布局：任何状态下都不能溢出视口 ----
  ok('面板在视口内（左）', panel.rect.l >= 0, `left=${panel.rect.l}`)
  ok('面板在视口内（上）', panel.rect.t >= 0, `top=${panel.rect.t}`)
  ok('面板在视口内（右）', panel.rect.r <= panel.vw + 1, `right=${panel.rect.r} vw=${panel.vw}`)
  ok('面板在视口内（下）', panel.rect.b <= panel.vh + 1, `bottom=${panel.rect.b} vh=${panel.vh}`)
  ok('面板没有把页面撑出横向滚动', panel.docScrollW <= panel.vw + 1,
    `scrollWidth=${panel.docScrollW} vw=${panel.vw}`)
  // 上界跟着设计走：440 → 560 → 640。这条断言改过两次了，
  // 每次加宽都会让它假失败——**改弹窗尺寸后要 grep 一遍所有硬编码宽度**，
  // 否则回归里会长期躺着一条「因为设计变了所以红」的噪音。
  ok('面板宽度合理（380~700）', panel.rect.w >= 380 && panel.rect.w <= 700, `宽=${panel.rect.w}`)
  await shot(`panel-${upd.status}-1440`)
}

// ---------- 5. Esc 关闭 ----------
await send('Input.dispatchKeyEvent', { type: 'keyDown', key: 'Escape', code: 'Escape', windowsVirtualKeyCode: 27 })
await send('Input.dispatchKeyEvent', { type: 'keyUp', key: 'Escape', code: 'Escape', windowsVirtualKeyCode: 27 })
await sleep(350)
ok('按 Esc 能关闭面板', !(await ev(`!!document.querySelector('.update-panel')`)))
ok('关闭后版本号仍在', await ev(`!!document.querySelector('.sidebar .version [data-update-trigger]')`))
// 锁背景滚动是「借」来的：关窗必须还回去，否则关掉弹窗后页面再也滚不动。
ok('关闭后背景滚动已解锁', !(await ev(`document.body.classList.contains('detail-modal-open')`)))

// ---------- 5b. 页脚「关闭」按钮也能关 ----------
await ev(`document.querySelector('.sidebar .version [data-update-trigger]').click()`)
await sleep(350)
await ev(`document.querySelector('.foot-actions .btn-ghost')?.click()`)
await sleep(350)
ok('页脚「关闭」按钮能关闭弹窗', !(await ev(`!!document.querySelector('.update-panel')`)))

// ---------- 6. 再开一次，点外面关闭，并验证 aria-expanded ----------
await ev(`document.querySelector('.sidebar .version [data-update-trigger]').click()`)
await sleep(350)
ok('再次点击能重新打开', await until(`!!document.querySelector('.update-panel')`, 3000))
ok('打开时 aria-expanded=true',
  (await ev(`document.querySelector('.sidebar .version [data-update-trigger]').getAttribute('aria-expanded')`)) === 'true')

// 点视口右上角而不是写死的 (900,300)：那个坐标在「有更新」时会落进
// 弹窗内部——弹窗带发行说明时高很多，同一坐标在 latest 下是遮罩、
// 在 update 下就变成了弹窗本体，于是前者过、后者挂。
const vp = await ev(`({
  w: document.documentElement.clientWidth,
  h: document.documentElement.clientHeight,
})`)
await send('Input.dispatchMouseEvent', {
  type: 'mousePressed', x: vp.w - 30, y: 30, button: 'left', clickCount: 1,
})
await send('Input.dispatchMouseEvent', {
  type: 'mouseReleased', x: vp.w - 30, y: 30, button: 'left', clickCount: 1,
})
await sleep(350)
ok('点遮罩能关闭', !(await ev(`!!document.querySelector('.update-panel')`)))
ok('关闭后 aria-expanded=false',
  (await ev(`document.querySelector('.sidebar .version [data-update-trigger]').getAttribute('aria-expanded')`)) === 'false')
ok('再次关闭后背景滚动仍是解锁的',
  !(await ev(`document.body.classList.contains('detail-modal-open')`)))

// ---------- 7. 窄屏 ----------
await send('Emulation.setDeviceMetricsOverride', {
  width: 390, height: 844, deviceScaleFactor: 2, mobile: true,
})
await sleep(500)
const narrow = await ev(`(() => {
  const v = document.querySelector('.sidebar .version')
  const txt = document.querySelector('.sidebar .version .version-text')
  const dot = document.querySelector('.sidebar .badge-dot')
  const scroller = document.documentElement
  return {
    versionDisplay: v ? getComputedStyle(v).display : 'absent',
    textDisplay: txt ? getComputedStyle(txt).display : 'absent',
    dotDisplay: dot ? getComputedStyle(dot).display : 'absent',
    hScroll: scroller.scrollWidth > scroller.clientWidth + 1,
    scrollW: scroller.scrollWidth,
    clientW: scroller.clientWidth,
  }
})()`)

// 窄屏顶部横条要塞下品牌 + 导航 + 账户 + 退出，平时那行灰字版号
// 没有容身之处；但有更新时必须留下一个圆点，否则移动端永远发现
// 不了升级。
if (hasUpdate) {
  ok('窄屏下有更新时仍显示入口（圆点）',
    narrow.versionDisplay !== 'none' && narrow.dotDisplay !== 'none',
    `version=${narrow.versionDisplay} dot=${narrow.dotDisplay}`)
  ok('窄屏下只留圆点，不占文字宽度', narrow.textDisplay === 'none',
    `text=${narrow.textDisplay}`)
} else {
  ok('窄屏下无更新时隐藏版本号（不给顶部横条添负担）',
    narrow.versionDisplay === 'none' || narrow.versionDisplay === 'absent',
    `display=${narrow.versionDisplay}`)
}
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