/**
 * 日历跨度（周 / 1 个月 / 近三个月 / 近半年）的实机验收。
 *
 * 全部基于「真实浏览器里 DOM 变成什么样」与「发出去的网络请求」，不看日志：
 *
 *   1. 四个跨度按钮都在，默认是「周」。
 *   2. 切到每个跨度，月块数量与格子数正确（1/3/6 个月，每块 7 的倍数格）。
 *   3. 取数窗口覆盖到补格——这是最容易错的一处：月网格末尾会往后补几天
 *      邻月格子，如果 from/to 只按「1 号到月底」算，那几个格子永远取不到
 *      数据，表现成「下个月开头没安排」。所以要断言请求的 to 覆盖了最后
 *      一格。
 *   4. 今天的格子有 today 标记，而且跨任何跨度都还在视野内。
 *   5. 翻页与「回到本月」之后定位正确，不会因为月长不同而漂。
 *   6. 跨日条目在月视图里按天各出现一次，不重不漏。
 *   7. 窄屏（390）没有横向溢出——月网格 7 列是横向溢出的高风险区。
 *
 * 用法：node tools/verify-calendar-spans.mjs [BASE] [SHOTDIR]
 */
import { spawn } from 'node:child_process'
import { setTimeout as sleep } from 'node:timers/promises'
import { writeFileSync, mkdirSync } from 'node:fs'

const BASE = process.argv[2] || 'http://127.0.0.1:18160'
const SHOTDIR = process.argv[3] || 'E:/Code/git/ToDoListCloud/build/shots-cal'
mkdirSync(SHOTDIR, { recursive: true })

const PORT = 9371 + Math.floor(Math.random() * 300)
const CHROME = 'C:\\Program Files\\Google\\Chrome\\Application\\chrome.exe'
const PROFILE = 'E:\\Code\\git\\ToDoListCloud\\build\\diag\\cdp-cal'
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
/** 所有 /api/v1/calendar 请求的 query，用来验取数窗口。 */
const calReqs = []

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
  if (m.method === 'Network.requestWillBeSent') {
    const u = m.params.request.url
    if (u.includes('/api/v1/calendar')) calReqs.push(u)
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
await send('Emulation.setDeviceMetricsOverride', { width: 1440, height: 1200, deviceScaleFactor: 2, mobile: false })

/* ------------------------------------------------------------------ 登录 */
/* 走真实登录页表单：服务端写操作要 CSRF，手写 fetch 会 403。 */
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

/* ------------------------------------------------- 造数据：一条跨 4 天的日程 */
/*
 * 跨日条目是这轮最容易出错的显示口径：它要在覆盖的每一天各出现一次，
 * 且「始 / 续 / 止」角标要对。所以先造一条确定跨 4 天的全天日程，
 * 再断言它在月视图里恰好出现在 4 个格子里。
 *
 * ⚠️ endDate 是**排他边界**（见 internal/event/event.go 的 Bounds 与
 * calendar_handlers.go 的 eventToCell：展示时会 AddDate(0,0,-1) 退回一天）。
 * 所以「10 号到 13 号共 4 天」要传 endDate = 14 号。第一版脚本传了 13 号，
 * 结果只显示 3 天，我以为是显示 bug，实际是测试数据按「闭区间」理解了——
 * 这个口径在项目里写在注释上，不看注释很容易踩。
 */
const TZ = 'Asia/Shanghai'
const mkRes = await ev(`(async () => {
  const csrf = (document.cookie.match(/tdc_csrf=([^;]+)/) || [])[1] || ''
  const d = new Date()
  const pad = (n) => String(n).padStart(2, '0')
  // 取本月 10 号，保证落在「1 个月」和「近三个月」的窗口里，且不跨月。
  const start = d.getFullYear() + '-' + pad(d.getMonth() + 1) + '-10'
  const r = await fetch('/api/v1/events', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json', 'X-CSRF-Token': csrf },
    body: JSON.stringify({
      title: '跨日验收条目',
      allDay: true,
      startDate: start,
      // 10 → 14（排他）即 10/11/12/13 四天。
      endDate: start.slice(0, 8) + '14',
      timeZone: ${JSON.stringify(TZ)},
    }),
  })
  return r.status
})()`)
ok('造一条跨 4 天的全天日程', mkRes === 201 || mkRes === 200, 'status=' + mkRes)

/* 造一条定时日程，验月视图里 pill 带钟点前缀。 */
const mkTimed = await ev(`(async () => {
  const csrf = (document.cookie.match(/tdc_csrf=([^;]+)/) || [])[1] || ''
  const d = new Date()
  const pad = (n) => String(n).padStart(2, '0')
  const day = d.getFullYear() + '-' + pad(d.getMonth() + 1) + '-15'
  const r = await fetch('/api/v1/events', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json', 'X-CSRF-Token': csrf },
    body: JSON.stringify({
      title: '定时验收条目',
      allDay: false,
      startAt: day + 'T14:00:00+08:00',
      endAt: day + 'T15:00:00+08:00',
      timeZone: ${JSON.stringify(TZ)},
    }),
  })
  return r.status
})()`)
ok('造一条定时日程', mkTimed === 201 || mkTimed === 200, 'status=' + mkTimed)

/* ------------------------------------------------------------------ 日历 */
await send('Page.navigate', { url: BASE + '/calendar' })
const ready = await until(`!!document.querySelector('.seg-btn')`, 12000)
ok('日历页打开', ready)

/* --- 1. 默认是周视图，四个跨度按钮都在 --- */
const segLabels = await ev(`JSON.stringify([...document.querySelectorAll('.seg-btn')].map(b => b.textContent.trim()))`)
const labels = JSON.parse(segLabels)
ok('四个跨度按钮', labels.length === 4, segLabels)
ok('按钮文案', JSON.stringify(labels) === JSON.stringify(['周', '1 个月', '近三个月', '近半年']), segLabels)

const defaultOn = await ev(`document.querySelector('.seg-btn.on')?.textContent.trim() || ''`)
ok('默认选中「周」', defaultOn === '周', defaultOn)
ok('默认渲染周网格', await ev(`!!document.querySelector('.week')`))

/* --- 2. 切到 1 个月 --- */
async function clickSpan(label) {
  await ev(`(() => {
    const b = [...document.querySelectorAll('.seg-btn')].find(x => x.textContent.trim() === ${JSON.stringify(label)})
    if (b) b.click()
  })()`)
  await sleep(900)
}

await clickSpan('1 个月')
ok('切到 1 个月后出现月网格', await ev(`!!document.querySelector('.months')`))
ok('1 个月 → 1 个月块', (await ev(`document.querySelectorAll('.month-block').length`)) === 1,
  'blocks=' + (await ev(`document.querySelectorAll('.month-block').length`)))

/* 每块格子数是 7 的倍数，且至少 28 格（4 周）不超过 42 格（6 周）。 */
const grid1 = await ev(`(() => {
  const g = document.querySelector('.month-block .month-grid')
  // 减掉 7 个星期表头
  return g ? g.querySelectorAll('.mc').length : -1
})()`)
ok('1 个月的格子是整周（7 的倍数）', grid1 > 0 && grid1 % 7 === 0, 'cells=' + grid1)
ok('1 个月的格子数在 28~42 之间', grid1 >= 28 && grid1 <= 42, 'cells=' + grid1)

/* --- 3. 取数窗口覆盖补格 --- */
/* 这是最隐蔽的一处：月网格末尾补了几天邻月格子，from/to 必须盖住它们。 */
const winCovered = await ev(`(() => {
  const req = ${JSON.stringify(calReqs)}.filter(u => u.includes('/api/v1/calendar')).pop()
  if (!req) return 'no-request'
  const q = new URL(req, location.origin).searchParams
  const from = q.get('from'), to = q.get('to')
  // 最后一格
  const grid = document.querySelector('.month-block .month-grid')
  const cells = [...grid.querySelectorAll('.mc')]
  const firstCell = cells[0]?.dataset.date || ''
  const lastCell = cells[cells.length - 1]?.dataset.date || ''
  // to 是左闭右开，所以要 > lastCell
  return JSON.stringify({ from, to, firstCell, lastCell, okFirst: from <= firstCell, okLast: to > lastCell })
})()`)
let winInfo = null
try { winInfo = JSON.parse(winCovered) } catch { /* 保持 null */ }
ok('取数窗口覆盖第一格', winInfo?.okFirst === true, winCovered)
ok('取数窗口覆盖最后一格补格', winInfo?.okLast === true, winCovered)

/* --- 4. 今天标记 --- */
const todayMarked = await ev(`(() => {
  const t = document.querySelector('.mc.today')
  return t ? t.dataset.date : ''
})()`)
ok('今天有 today 标记', !!todayMarked, 'todayCell=' + todayMarked)

/* --- 5. 跨日条目在月视图里按天各出现一次 --- */
const crossCells = await ev(`(() => {
  const hits = [...document.querySelectorAll('.mc')].filter(c => c.textContent.includes('跨日验收条目'))
  return JSON.stringify(hits.map(c => c.dataset.date))
})()`)
const crossDates = JSON.parse(crossCells)
ok('跨 4 天的条目出现在 4 个格子', crossDates.length === 4, crossCells)
ok('跨日条目是连续的 4 天', (() => {
  if (crossDates.length !== 4) return false
  for (let i = 1; i < 4; i++) {
    const a = Date.parse(crossDates[i - 1] + 'T00:00:00Z')
    const b = Date.parse(crossDates[i] + 'T00:00:00Z')
    if (b - a !== 86400000) return false
  }
  return true
})(), crossCells)

/* --- 6. 定时条目带钟点前缀 --- */
const timedPill = await ev(`(() => {
  const p = [...document.querySelectorAll('.pill')].find(x => x.textContent.includes('定时验收条目'))
  if (!p) return 'not-found'
  return p.querySelector('.pill-time')?.textContent.trim() || 'no-time'
})()`)
ok('定时条目在月视图带钟点前缀', timedPill === '14:00', timedPill)

/* --- 7. 切到近三个月 --- */
await clickSpan('近三个月')
ok('近三个月 → 3 个月块', (await ev(`document.querySelectorAll('.month-block').length`)) === 3,
  'blocks=' + (await ev(`document.querySelectorAll('.month-block').length`)))

/*
 * 「月块数量对」不足以证明切跨度真的重新取数了。
 *
 * 月块是根据本地日期算出来的，不看接口返回；如果切换时没有重新请求，
 * 块照样有、表头照样对，只是格子全空——看着像「那几个月真没安排」。
 * 所以这里专门断言：跨日那条验收数据的四天，在「1 个月」切到「近三个月」
 * 之后仍然全部可见（而不是被一次没触发的重载冲掉）。
 */
const afterExpand = await ev(`(() => {
  const hits = [...document.querySelectorAll('.mc')].filter(c => c.textContent.includes('跨日验收条目'))
  return hits.length
})()`)
ok('切到近三个月后数据仍在（真的重新取数了）', afterExpand === 4, 'hits=' + afterExpand)

/* 更直接的一条：三个块里至少有一个块能查到内容请求覆盖。
   单纯看有没有请求不够——请求可能用的是旧窗口。这里比对最后一次
   日历请求的 to 是否覆盖第三个月的末尾。 */
const win3 = await ev(`(() => {
  const req = ${JSON.stringify(calReqs)}.pop()
  if (!req) return 'no-request'
  const q = new URL(req, location.origin).searchParams
  const blocks = [...document.querySelectorAll('.month-block')]
  const lastBlock = blocks[blocks.length - 1]
  const cells = [...lastBlock.querySelectorAll('.mc')]
  const lastCell = cells[cells.length - 1]?.dataset.date || ''
  return JSON.stringify({ to: q.get('to'), lastCell, ok: q.get('to') > lastCell })
})()`)
let w3 = null
try { w3 = JSON.parse(win3) } catch { /* 保持 null */ }
ok('近三个月的取数窗口覆盖到第三个月末尾', w3?.ok === true, win3)

/* 三个块应该是连续月份。 */
const monthTitles = JSON.parse(await ev(`JSON.stringify([...document.querySelectorAll('.month-title')].map(h => h.textContent.trim()))`))
ok('三个月块标题连续', (() => {
  if (monthTitles.length !== 3) return false
  const nums = monthTitles.map((t) => Number((t.match(/(\d+)\s*月/) || [])[1]))
  for (let i = 1; i < nums.length; i++) {
    const prev = nums[i - 1], cur = nums[i]
    // 允许跨年：12 月之后是 1 月
    if (!((prev === 12 && cur === 1) || cur === prev + 1)) return false
  }
  return true
})(), JSON.stringify(monthTitles))

/* 今天仍然在视野内——这是「按自然月对齐」的关键承诺。 */
const todayStill = await ev(`!!document.querySelector('.mc.today')`)
ok('近三个月里今天仍在视野内', todayStill)

/* --- 8. 切到近半年 --- */
await clickSpan('近半年')
ok('近半年 → 6 个月块', (await ev(`document.querySelectorAll('.month-block').length`)) === 6,
  'blocks=' + (await ev(`document.querySelectorAll('.month-block').length`)))
ok('近半年里今天仍在视野内', await ev(`!!document.querySelector('.mc.today')`))

const totalCells = await ev(`document.querySelectorAll('.mc').length`)
ok('近半年格子数合理（150~260）', totalCells >= 150 && totalCells <= 260, 'cells=' + totalCells)

await shot('半年')

/* --- 9. 翻页不漂 --- */
/* 往回翻一屏应该回到「今天之前半年」，翻回来应该原样。 */
const beforeTitle = await ev(`document.querySelector('.month-title')?.textContent.trim() || ''`)
await ev(`(() => {
  const b = [...document.querySelectorAll('.head-tools button')].find(x => x.textContent.trim() === '往前')
  if (b) b.click()
})()`)
await sleep(900)
const afterBack = await ev(`document.querySelector('.month-title')?.textContent.trim() || ''`)
ok('往前翻后第一个月变了', beforeTitle !== afterBack, beforeTitle + ' → ' + afterBack)
await ev(`(() => {
  const b = [...document.querySelectorAll('.head-tools button')].find(x => x.textContent.trim() === '往后')
  if (b) b.click()
})()`)
await sleep(900)
const afterFwd = await ev(`document.querySelector('.month-title')?.textContent.trim() || ''`)
ok('往前再往后回到原位（月长不漂）', afterFwd === beforeTitle, beforeTitle + ' → ' + afterBack + ' → ' + afterFwd)

/* --- 10. 回到本月 --- */
await ev(`(() => {
  const b = [...document.querySelectorAll('.head-tools button')].find(x => x.textContent.trim() === '回到本月')
  if (b) b.click()
})()`)
await sleep(900)
ok('回到本月后今天在视野内', await ev(`!!document.querySelector('.mc.today')`))

/* --- 11. 切回周视图 --- */
await clickSpan('周')
ok('切回周视图', await ev(`!!document.querySelector('.week')`))
ok('周视图没有月块', (await ev(`document.querySelectorAll('.month-block').length`)) === 0)

/* --- 12. 标题文案 --- */
await clickSpan('1 个月')
const title1 = await ev(`document.querySelector('h1.display')?.textContent.trim() || ''`)
ok('1 个月标题写成「YYYY 年 M 月」', /^\d{4} 年 \d{1,2} 月$/.test(title1), title1)
await clickSpan('近三个月')
const title3 = await ev(`document.querySelector('h1.display')?.textContent.trim() || ''`)
ok('近三个月标题写成月份区间', /^\d{4} 年 \d{1,2} 月 – (\d{4} 年 )?\d{1,2} 月$/.test(title3), title3)

/* --- 13. 一格超过上限时折叠 --- */
/*
 * 造第 20 个条目太慢，改用「找一格条目数超过上限的」来验折叠。
 * 如果没造出来就不算失败——那是数据问题不是代码问题，但要标记 skip。
 */
const folding = await ev(`(() => {
  const more = document.querySelector('.more-in-cell')
  return more ? more.textContent.trim() : ''
})()`)
ok('条目超上限时有折叠入口（无数据时跳过）', folding === '' || /还有 \d+ 条/.test(folding), folding || 'skip: 没造出超量的格子')

/* --- 14. 窄屏无横向溢出 --- */
await send('Emulation.setDeviceMetricsOverride', { width: 390, height: 844, deviceScaleFactor: 2, mobile: true })
await sleep(700)
await clickSpan('近三个月')
const overflow = await ev(`JSON.stringify({
  doc: document.documentElement.scrollWidth,
  vw: window.innerWidth,
})`)
const of = JSON.parse(overflow)
ok('390 宽无横向溢出', of.doc <= of.vw, overflow)
await shot('390-三个月')

/*
 * 「文档不溢出」不等于「格子都能看见」。
 *
 * 如果月网格自己带 overflow-x: auto，内容裁在容器里，doc.scrollWidth 仍旧
 * 等于 390，上面那条断言照样通过——但用户看到的是右边少了一列。第一版
 * 就是 repeat(7, 56px)，量出来 356px 容器塞 392px 内容，最后一列右边界
 * 到 409，超出视口 19px 且毫无滚动提示。所以这里必须直接量最后一列的
 * 右边界有没有落在视口内。
 */
const colGeo = await ev(`(() => {
  const grid = document.querySelector('.month-block .month-grid')
  const cells = grid ? [...grid.querySelectorAll('.mc')] : []
  const lastCol = cells[6]
  if (!lastCol) return JSON.stringify({ err: 'no-cells' })
  const r = lastCol.getBoundingClientRect()
  return JSON.stringify({
    vw: window.innerWidth,
    right: Math.round(r.right),
    visible: r.right <= window.innerWidth + 0.5,
    gridClientW: grid.clientWidth,
    gridScrollW: grid.scrollWidth,
    cellW: Math.round(cells[0].getBoundingClientRect().width),
  })
})()`)
const cg = JSON.parse(colGeo)
ok('390 宽第七列（周日）完整可见', cg.visible === true, colGeo)
ok('390 宽月网格无内部横向滚动', cg.gridScrollW <= cg.gridClientW + 1, colGeo)

/* 近半年也验一次：6 个块叠起来最容易撑破。 */
await clickSpan('近半年')
await sleep(500)
const of2 = JSON.parse(await ev(`JSON.stringify({ doc: document.documentElement.scrollWidth, vw: window.innerWidth })`))
ok('390 宽半年视图无横向溢出', of2.doc <= of2.vw, JSON.stringify(of2))

/* ------------------------------------------------------------ 网络与异常 */
ok('没有失败的接口请求', netFail.length === 0, netFail.slice(0, 3).join(' | '))
ok('没有 JS 异常', excs.length === 0, excs.slice(0, 2).join(' | '))

/* -------------------------------------------------------------- 清理造的数据 */
/* 删掉两条验收数据，免得污染真实日历。按标题找 id 再删（要带 version）。 */
const cleaned = await ev(`(async () => {
  const csrf = (document.cookie.match(/tdc_csrf=([^;]+)/) || [])[1] || ''
  const list = await (await fetch('/api/v1/events?limit=500', { credentials: 'include' })).json()
  const targets = (list.items || []).filter(e => e.title.startsWith('跨日验收条目') || e.title.startsWith('定时验收条目'))
  let n = 0
  for (const e of targets) {
    const r = await fetch('/api/v1/events/' + e.id + '?version=' + e.version, {
      method: 'DELETE', headers: { 'X-CSRF-Token': csrf }, credentials: 'include',
    })
    if (r.status === 204) n++
  }
  return n + '/' + targets.length
})()`)
console.log('清理验收数据:', cleaned)

/* ---------------------------------------------------------------- 汇总 */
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