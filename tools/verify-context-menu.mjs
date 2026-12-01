/**
 * 右键菜单的实机验收。
 *
 * 覆盖两处用户要求的能力与四类容易坏掉的地方：
 *
 *   1. 空白区右键 → 新建任务（并且焦点真的落到快速输入框）。
 *   2. 任务上右键 → 完成 / 取消 / 编辑 / 优先级 / 复制 / 删除。
 *   3. 「贴边翻转」：在视口右下角右键，菜单必须完整落在视口内。
 *      这是最典型的「静态截图永远看不出来」的 bug —— 在页面中间右键
 *      一切正常，只有靠近边缘才飞出屏幕。
 *   4. 关闭路径：点外面、Esc、滚动、点某一项。漏一条菜单就会挂住。
 *   5. 完成任务走的是真接口：断言状态真的变了，而不只是菜单消失了。
 *   6. 行上右键不能同时弹出「空白菜单」（事件冒泡）。
 *
 * 用法：node tools/verify-context-menu.mjs [BASE] [SHOTDIR]
 */
import { spawn } from 'node:child_process'
import { setTimeout as sleep } from 'node:timers/promises'
import { writeFileSync, mkdirSync } from 'node:fs'

const BASE = process.argv[2] || 'http://127.0.0.1:18180'
const SHOTDIR = process.argv[3] || 'E:/Code/git/ToDoListCloud/build/shots-ctx'
mkdirSync(SHOTDIR, { recursive: true })

const PORT = 9391 + Math.floor(Math.random() * 300)
const CHROME = 'C:\\Program Files\\Google\\Chrome\\Application\\chrome.exe'
const PROFILE = 'E:\\Code\\git\\ToDoListCloud\\build\\diag\\cdp-ctx'
const USER = 'owner'
const PASS = 'TestPassw0rd!'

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
  const { data } = await send('Page.captureScreenshot', { format: 'png', captureBeyondViewport: false })
  writeFileSync(`${SHOTDIR}/${name}.png`, Buffer.from(data, 'base64'))
}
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
const W = 1440, H = 1000
await send('Emulation.setDeviceMetricsOverride', { width: W, height: H, deviceScaleFactor: 2, mobile: false })

/* ------------------------------------------------------------------ 登录 */
await send('Page.navigate', { url: BASE + '/login' })
await until(`!!document.querySelector('input')`)
await ev(`(() => {
  const set = (el, v) => { el.value = v; el.dispatchEvent(new Event('input', { bubbles: true })) }
  const inputs = [...document.querySelectorAll('input')]
  const u = inputs.find(i => i.type === 'text' || i.type === '')
  const p = inputs.find(i => i.type === 'password')
  if (u) set(u, ${JSON.stringify(USER)})
  if (p) set(p, ${JSON.stringify(PASS)})
  document.querySelector('form')?.requestSubmit()
})()`)
const loggedIn = await until(`location.pathname !== '/login'`, 15000)
ok('登录成功', loggedIn)

/* 登录失败时立刻退出。
   不退出的话，后面每条断言都在一个未登录的页面上跑：.center 不存在、
   .row 不存在，第一处 getBoundingClientRect 就抛 TypeError，栈里
   只有一行匿名的 evaluate，看起来像「脚本坏了」而不是「密码不对」。
   这个脚本会打到别人刚改过密码的实例上，登录失败是常见情况，
   该说清楚。 */
if (!loggedIn) {
  console.log('\n登录失败，后续断言无法进行。')
  console.log('提示：这个脚本用 owner / TestPassw0rd!，如果你的实例改过密码，')
  console.log('      请换一个干净实例，或先把密码改回去。')
  ws.close()
  chrome.kill()
  process.exit(1)
}

/* ----------------------------------------------------------- 造 3 条任务 */
/* 两条不同状态的任务，验菜单在不同状态下的项目集合。
   走页面自己的 fetch（cookie 已就绪），CSRF 从 tdc_csrf 取。

   标题带时间戳：这个脚本会往同一个数据目录里连续跑，固定标题会累积出
   一堆同名的行。累积的直接后果是很难受的——`document.querySelector('.row')`
   拿到的是**旧的、残留的**那一行，而断言按标题去找任务时找到的可能是
   另一条。第一版就是这么挂的：右键点了第一行（哪一条完全看运气），
   却固定去查「右键验收 A」的状态，报「not_started → not_started」。
   看着像功能没生效，实际上是脚本点错了对象。 */
const STAMP = Date.now().toString(36)
const TITLE_A = `右键验收 A ${STAMP}`
const TITLE_B = `右键验收 B ${STAMP}`

const made = await ev(`(async () => {
  const csrf = (document.cookie.match(/tdc_csrf=([^;]+)/) || [])[1] || ''
  const out = []
  for (const title of [${JSON.stringify(TITLE_A)}, ${JSON.stringify(TITLE_B)}]) {
    const r = await fetch('/api/v1/tasks', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json', 'X-CSRF-Token': csrf },
      body: JSON.stringify({ title }),
    })
    out.push(r.status)
  }
  return out.join(',')
})()`)
ok('造两条任务', made === '201,201', 'status=' + made)

await send('Page.navigate', { url: BASE + '/tasks' })
await until(`document.querySelectorAll('.row').length >= 2`, 12000)
ok('任务列表已渲染', await ev(`document.querySelectorAll('.row').length >= 2`))

/** 按标题找一行，返回它中心的坐标。找不到返回 null。 */
async function rowXYByTitle(title) {
  const r = JSON.parse(await ev(`(() => {
    const row = [...document.querySelectorAll('.row')].find(r => r.textContent.includes(${JSON.stringify(title)}))
    if (!row) return JSON.stringify({ err: 'not-found' })
    const b = row.getBoundingClientRect()
    if (b.width === 0 || b.height === 0) return JSON.stringify({ err: 'not-visible' })
    return JSON.stringify({ x: Math.round(b.left + b.width * 0.45), y: Math.round(b.top + b.height / 2) })
  })()`))
  return r.err ? null : r
}

/* ---- 工具：在某个坐标右键 ---- */
async function rightClickAt(x, y) {
  // CDP 的鼠标事件需要完整按下+抬起，且 button 必须是 right。
  await send('Input.dispatchMouseEvent', {
    type: 'mousePressed', x, y, button: 'right', buttons: 2, clickCount: 1,
  })
  await send('Input.dispatchMouseEvent', {
    type: 'mouseReleased', x, y, button: 'right', buttons: 0, clickCount: 1,
  })
  await sleep(280)
}

/** 读当前菜单的几何与项目。 */
async function menuInfo() {
  return JSON.parse(await ev(`(() => {
    const m = document.querySelector('.ctx-menu')
    if (!m) return JSON.stringify({ open: false })
    const r = m.getBoundingClientRect()
    const items = [...m.querySelectorAll('.ctx-item')].map(b => ({
      key: b.getAttribute('data-key'),
      text: b.textContent.trim().replace(/\\s+/g, ' '),
      disabled: b.classList.contains('disabled'),
      danger: b.classList.contains('danger'),
    }))
    return JSON.stringify({
      open: true,
      left: Math.round(r.left), top: Math.round(r.top),
      right: Math.round(r.right), bottom: Math.round(r.bottom),
      w: Math.round(r.width), h: Math.round(r.height),
      vw: window.innerWidth, vh: window.innerHeight,
      inside: r.left >= 0 && r.top >= 0 && r.right <= window.innerWidth && r.bottom <= window.innerHeight,
      items,
    })
  })()`))
}

/* ============================ 1. 空白处右键 ============================ */
/*
 * 找一块真正不在任何 .row / .left / .detail-slot 里的空白。
 *
 * 这里不能靠「大概取中间或底部」——实测两次都点中了任务行（第一条
 * 报 inRow=true、hitCls=title-line），于是拿到的其实是任务菜单，
 * 断言全部对不上。改成用 elementFromPoint 逐点扫描：先取 .center 宽度
 * 的中点，从视口底部往上找第一个跳过命中三块的 y。扫不到就沿着 x 左右
 * 挪。这样无论列表长短都能找到一块真空白，而且顺带验证了
 * 「那片空白确实响应右键」。
 */
const blankXY = JSON.parse(await ev(`(() => {
  /* 注意这里的命名：blocked 表示「落在不该右键新建的区域里」。
     第一版把这个函数叫 inside，写的是「在排除范围内」，却在下面
     当成「是空白」来用——语义正好反了，于是第一个点（任务行）
     就被当成合格点选中，后面所有断言都拿的是任务菜单。
     这类「函数名和用法对不上」的错编译器管不到，只能靠命名说清。 */
  const blocked = (el) => !!el && !!el.closest('.row, .left, .detail-slot, .ctx-menu')
  const c = document.querySelector('.center')
  const cr = c.getBoundingClientRect()
  const xs = [
    Math.round(cr.left + cr.width / 2),
    Math.round(cr.left + cr.width * 0.3),
    Math.round(cr.left + cr.width * 0.75),
  ]
  for (const x of xs) {
    for (let y = window.innerHeight - 12; y > 40; y -= 6) {
      const hit = document.elementFromPoint(x, y)
      if (!blocked(hit)) {
        return JSON.stringify({ x, y, inRow: false, hitCls: (hit && hit.className) || '' })
      }
    }
  }
  return JSON.stringify({ err: 'no-blank' })
})()`))

ok('找到一块不在任务行里的空白点', blankXY.err === undefined, JSON.stringify(blankXY))

await rightClickAt(blankXY.x, blankXY.y)
const blankMenu = await menuInfo()
ok('空白处右键弹出菜单', blankMenu.open === true)
ok('空白菜单有「新建任务」', blankMenu.open && blankMenu.items.some((i) => i.key === 'new-task'),
  JSON.stringify(blankMenu.items?.map((i) => i.key)))
ok('空白菜单没有任务类操作', blankMenu.open && !blankMenu.items.some((i) => i.key === 'complete'))
await shot('blank-menu')

/* 点「新建任务」应该聚焦快速输入框，而不是开一个对话框。 */
await ev(`document.querySelector('.ctx-menu .ctx-item[data-key="new-task"]').click()`)
await sleep(400)
const focusedQuick = await ev(`document.activeElement?.id === 'quick-add'`)
ok('「新建任务」后焦点落在快速输入框', focusedQuick, 'active=' + (await ev(`document.activeElement?.tagName + '#' + (document.activeElement?.id || '')`)))
ok('点选后菜单关闭', (await menuInfo()).open === false)

/* ============================ 2. 任务上右键 ============================ */
/* 精确点到 A 这一行。不能图省事点 `.row` 的第一条——列表里还有别的
   任务（别的用例留下的、以及脚本上一轮跑剩的），第一条未必是 A，
   而下面要断言的是 A 的状态变化。 */
const rowXY = await rowXYByTitle(TITLE_A)
ok('找得到任务 A 的那一行', rowXY !== null, 'title=' + TITLE_A)
if (!rowXY) {
  console.log('\n无法定位任务行，后续断言跳过')
  ws.close()
  chrome.kill()
  process.exit(1)
}

await rightClickAt(rowXY.x, rowXY.y)
const taskMenu = await menuInfo()
ok('任务上右键弹出菜单', taskMenu.open === true)
ok('任务菜单有「编辑详情」', taskMenu.open && taskMenu.items.some((i) => i.key === 'edit'))
ok('未完成任务菜单有「标记完成」', taskMenu.open && taskMenu.items.some((i) => i.key === 'complete'))
ok('未完成任务菜单有「取消任务」', taskMenu.open && taskMenu.items.some((i) => i.key === 'cancel'))
ok('任务菜单有优先级三项', taskMenu.open &&
  ['priority-2', 'priority-1', 'priority-0'].every((k) => taskMenu.items.some((i) => i.key === k)))
ok('任务菜单有「删除任务」且是危险色', taskMenu.open &&
  taskMenu.items.some((i) => i.key === 'delete' && i.danger))
ok('任务菜单没有「新建任务」', taskMenu.open && !taskMenu.items.some((i) => i.key === 'new-task'))
/* 冒泡检查：这一条最关键，行上右键如果同时冒出空白菜单就是两套逻辑打架。 */
ok('行上右键不会弹出空白菜单（无冒泡冲突）', taskMenu.open && !taskMenu.items.some((i) => i.key === 'refresh'))
await shot('task-menu')

/** 按标题查服务端状态。 */
async function statusOf(title) {
  return await ev(`(async () => {
    const r = await fetch('/api/v1/tasks?limit=200', { credentials: 'include' })
    const j = await r.json()
    const t = (j.items || []).find(x => x.title === ${JSON.stringify(title)})
    return t ? t.status : 'missing'
  })()`)
}

/* 「标记完成」要真的改状态，不只是关菜单。 */
const beforeStatus = await statusOf(TITLE_A)
await ev(`document.querySelector('.ctx-menu .ctx-item[data-key="complete"]').click()`)
await sleep(900)
const afterStatus = await statusOf(TITLE_A)
ok('「标记完成」真的改到了服务端', beforeStatus !== afterStatus && afterStatus === 'completed',
  `${beforeStatus} → ${afterStatus}`)

/* 完成之后，那条任务的菜单应该变成「重新打开」，不再有「标记完成」。 */
await sleep(500)
/* 已完成的会落到「已完成与已取消」分组。按标题重新定位那一行。 */
const reopenedRowXY = await rowXYByTitle(TITLE_A)
if (!reopenedRowXY) {
  ok('已完成任务的菜单改为「重新打开」', false, 'row not found')
} else {
  await rightClickAt(reopenedRowXY.x, reopenedRowXY.y)
  const doneMenu = await menuInfo()
  ok('已完成任务的菜单有「重新打开」', doneMenu.open && doneMenu.items.some((i) => i.key === 'reopen'),
    JSON.stringify(doneMenu.items?.map((i) => i.key)))
  ok('已完成任务的菜单没有「标记完成」', doneMenu.open && !doneMenu.items.some((i) => i.key === 'complete'))
  /* 关掉，别影响后续断言 */
  await ev(`document.querySelector('.ctx-menu .ctx-item[data-key="reopen"]').click()`)
  await sleep(700)
  const backToOpen = await statusOf(TITLE_A)
  ok('「重新打开」真的改到了服务端', backToOpen === 'not_started' || backToOpen === 'in_progress', 'status=' + backToOpen)
}

/* ========================= 3. 贴边翻转（关键） ========================= */
/*
 * 在视口右下角 2px 处右键。菜单若仍按右下展开，会整块飞出屏幕。
 * 断言：菜单四边都在视口内。
 */
await rightClickAt(W - 2, H - 2)
const cornerMenu = await menuInfo()
ok('右下角右键菜单仍打开', cornerMenu.open === true)
ok('右下角菜单完整落在视口内', cornerMenu.open && cornerMenu.inside === true,
  `box=[${cornerMenu.left},${cornerMenu.top},${cornerMenu.right},${cornerMenu.bottom}] vp=${cornerMenu.vw}x${cornerMenu.vh}`)
ok('右下角菜单翻到了点击点左上方', cornerMenu.open && cornerMenu.right <= W - 1 && cornerMenu.bottom <= H - 1,
  `right=${cornerMenu.right} bottom=${cornerMenu.bottom}`)
await shot('corner-flip')

/* 左上角：不该被夹到偏移位置。 */
await ev(`document.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true }))`)
await sleep(200)
/* 左上角是侧边栏，右键那里没有 handler，用靠近左上的空白处（列表顶部左侧）。 */
const tl = JSON.parse(await ev(`(() => {
  const q = document.querySelector('.quick')
  const r = q.getBoundingClientRect()
  return JSON.stringify({ x: Math.round(r.left + 10), y: Math.round(r.bottom + 4) })
})()`))
await rightClickAt(tl.x, tl.y)
const tlMenu = await menuInfo()
ok('左上区域右键菜单在视口内', tlMenu.open && tlMenu.inside === true,
  `box=[${tlMenu.left},${tlMenu.top},${tlMenu.right},${tlMenu.bottom}]`)

/* ============================ 4. 关闭路径 ============================ */
/* 4a. Esc */
await ev(`window.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape' }))`)
await sleep(250)
ok('Esc 关闭菜单', (await menuInfo()).open === false)

/* 4b. 点外面。用 CDP 真点，因为全局监听挂在 pointerdown 的捕获阶段。 */
await rightClickAt(rowXY.x, rowXY.y)
ok('再次右键能打开', (await menuInfo()).open === true)
await send('Input.dispatchMouseEvent', { type: 'mousePressed', x: 8, y: 8, button: 'left', buttons: 1, clickCount: 1 })
await send('Input.dispatchMouseEvent', { type: 'mouseReleased', x: 8, y: 8, button: 'left', buttons: 0, clickCount: 1 })
await sleep(300)
ok('点菜单外面关闭菜单', (await menuInfo()).open === false)

/* 4c. 滚动关闭 */
await rightClickAt(rowXY.x, rowXY.y)
ok('再次右键能打开（滚动前）', (await menuInfo()).open === true)
await ev(`(() => {
  const c = document.querySelector('.content') || document.scrollingElement
  c.scrollTop = c.scrollTop + 40
  c.dispatchEvent(new Event('scroll', { bubbles: true }))
})()`)
await sleep(320)
ok('滚动后菜单自动关闭', (await menuInfo()).open === false)

/* 4d. 再次右键别处，菜单跟着换位置而不是叠两个 */
await rightClickAt(blankXY.x, blankXY.y)
const m1 = await menuInfo()
await rightClickAt(rowXY.x, rowXY.y)
const m2 = await menuInfo()
const count = await ev(`document.querySelectorAll('.ctx-menu').length`)
ok('同一时刻只有一个菜单实例', count === 1, 'count=' + count)
ok('第二次右键把菜单换到了新位置', m1.open && m2.open && (m1.left !== m2.left || m1.top !== m2.top),
  `[${m1.left},${m1.top}] → [${m2.left},${m2.top}]`)

/* ============================ 5. 键盘可达 ============================ */
/* 菜单打开时按 ArrowDown，第一项应高亮；回车应触发它。 */
await ev(`window.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape' }))`)
await sleep(200)
await rightClickAt(rowXY.x, rowXY.y)
await ev(`window.dispatchEvent(new KeyboardEvent('keydown', { key: 'ArrowDown' }))`)
await sleep(150)
const activeKey = await ev(`document.querySelector('.ctx-menu .ctx-item.active')?.getAttribute('data-key') || ''`)
ok('ArrowDown 高亮第一项', activeKey === 'edit', 'active=' + activeKey)
await ev(`window.dispatchEvent(new KeyboardEvent('keydown', { key: 'ArrowDown' }))`)
await sleep(150)
const activeKey2 = await ev(`document.querySelector('.ctx-menu .ctx-item.active')?.getAttribute('data-key') || ''`)
ok('再按 ArrowDown 高亮下一项', activeKey2 === 'complete', 'active=' + activeKey2)
/* 回车触发「标记完成」不是我们想在这里做的（会改数据），先 Esc 掉。 */
await ev(`window.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape' }))`)
await sleep(200)
ok('Esc 后菜单关闭', (await menuInfo()).open === false)

/* ============================ 6. 复制标题 ============================ */
/* headless 下 clipboard 可能不可用，只验「点了不报错且菜单关闭」。 */
await rightClickAt(rowXY.x, rowXY.y)
await ev(`document.querySelector('.ctx-menu .ctx-item[data-key="copy"]')?.click()`)
await sleep(400)
ok('点「复制标题」后菜单关闭且无异常', (await menuInfo()).open === false && excs.length === 0,
  excs.slice(0, 1).join(''))

/* ============================ 7. 删除任务 ============================ */
/* 删任务 B。confirm 在 CDP 下默认会阻塞，需要先接管对话框。 */
const rowB = await rowXYByTitle(TITLE_B)
if (!rowB) {
  ok('删除任务', false, 'row B not found')
} else {
  /* 自动接受 confirm：覆盖 window.confirm，避免 CDP 对话框卡住流程。
     这是在页面上下文里做的，只影响这一次断言，不改产品代码。 */
  await ev(`window.__origConfirm = window.confirm; window.confirm = () => true`)
  await rightClickAt(rowB.x, rowB.y)
  await ev(`document.querySelector('.ctx-menu .ctx-item[data-key="delete"]')?.click()`)
  await sleep(1000)
  const gone = await ev(`(async () => {
    const r = await fetch('/api/v1/tasks?limit=200', { credentials: 'include' })
    const j = await r.json()
    return (j.items || []).some(x => x.title === ${JSON.stringify(TITLE_B)}) ? 'still-there' : 'gone'
  })()`)
  ok('「删除任务」真的删掉了（进回收站）', gone === 'gone', gone)
  await ev(`window.confirm = window.__origConfirm`)
}

/* ------------------------------------------------------------ 网络与异常 */
ok('没有失败的接口请求', netFail.length === 0, netFail.slice(0, 3).join(' | '))
ok('没有 JS 异常', excs.length === 0, excs.slice(0, 3).join(' | '))

/* --------------------------------------------------- 清理：彻底删掉本次数据 */
/* 从回收站里清掉，别污染后续验收。
   前缀统一用「右键验收」（不含时间戳），这样历次跑剩的残留也会一起被清掉——
   固定标题那版会越跑越多同名行，正是前面定位错行的根源。 */
const cleaned = await ev(`(async () => {
  const csrf = (document.cookie.match(/tdc_csrf=([^;]+)/) || [])[1] || ''
  let n = 0
  const PREFIX = '右键验收'
  // 回收站列表
  const tr = await fetch('/api/v1/trash?limit=100', { credentials: 'include' })
  if (tr.ok) {
    const j = await tr.json()
    for (const t of (j.items || [])) {
      if (String(t.title).startsWith(PREFIX)) {
        const r = await fetch('/api/v1/trash/' + t.id, {
          method: 'DELETE', headers: { 'X-CSRF-Token': csrf }, credentials: 'include',
        })
        if (r.status === 204 || r.ok) n++
      }
    }
  }
  // 活动任务
  const ls = await fetch('/api/v1/tasks?limit=200', { credentials: 'include' })
  const lj = await ls.json()
  for (const t of (lj.items || [])) {
    if (String(t.title).startsWith(PREFIX)) {
      const r = await fetch('/api/v1/tasks/' + t.id + '?version=' + t.version, {
        method: 'DELETE', headers: { 'X-CSRF-Token': csrf }, credentials: 'include',
      })
      if (r.status === 204 || r.ok) n++
    }
  }
  return n
})()`)
console.log('清理验收数据:', cleaned)

console.log('\n==============================')
console.log(`通过 ${pass} / 失败 ${fail}`)
if (fails.length) {
  console.log('失败项:')
  for (const f of fails) console.log('  -', f)
}
console.log('截图:', SHOTDIR)
ws.close()
chrome.kill()
process.exit(fail ? 1 : 0)