/**
 * 工作台 390 宽的布局体检 + 右键在小屏上的行为。
 *
 * 本轮改动动了 .work 的高度策略（把曾经的 min-height 撑满撤掉了），
 * 这类改动最典型的副作用是窄屏出现横向溢出：容器不再是「撑满后由
 * 内容决定」，而是退回 auto，栅格列的计算基准随之变化。
 * 而 1440 宽下永远看不出来。
 *
 * 用法：node tools/verify-workbench-narrow.mjs [BASE]
 */
import { spawn } from 'node:child_process'
import { setTimeout as sleep } from 'node:timers/promises'

const BASE = process.argv[2] || 'http://127.0.0.1:18180'
const PORT = 9395 + Math.floor(Math.random() * 300)
const CHROME = 'C:\\Program Files\\Google\\Chrome\\Application\\chrome.exe'
const PROFILE = 'E:\\Code\\git\\ToDoListCloud\\build\\diag\\cdp-narrow'
const USER = 'owner'
const PASS = 'TestPassw0rd!'

const chrome = spawn(CHROME, [
  '--headless=new', '--disable-gpu', '--no-first-run', '--no-default-browser-check',
  `--remote-debugging-port=${PORT}`, `--user-data-dir=${PROFILE}`,
  '--window-size=390,844', 'about:blank',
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
const page = targets.find((t) => t.type === 'page')
const ws = new WebSocket(page.webSocketDebuggerUrl)
let seq = 0
const pending = new Map()
const excs = []
ws.addEventListener('message', (e) => {
  const m = JSON.parse(e.data)
  if (m.id && pending.has(m.id)) { pending.get(m.id)(m); pending.delete(m.id); return }
  if (m.method === 'Runtime.exceptionThrown') {
    excs.push(m.params.exceptionDetails.exception?.description || m.params.exceptionDetails.text)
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
async function until(expr, ms = 10000) {
  const end = Date.now() + ms
  while (Date.now() < end) {
    try { if (await ev(expr) === true) return true } catch { }
    await sleep(120)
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
await Promise.all([send('Runtime.enable'), send('Page.enable')])
const W = 390, H = 844
await send('Emulation.setDeviceMetricsOverride', { width: W, height: H, deviceScaleFactor: 2, mobile: true })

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
ok('登录成功', await until(`location.pathname !== '/login'`, 15000))

await send('Page.navigate', { url: BASE + '/tasks' })
await until(`!!document.querySelector('.work')`, 12000)
await sleep(600)

/* ---- 1. 无横向溢出 ---- */
const geo = JSON.parse(await ev(`(() => {
  const doc = document.documentElement
  const work = document.querySelector('.work')
  const wr = work.getBoundingClientRect()
  const rows = document.querySelector('.rows')
  const rr = rows ? rows.getBoundingClientRect() : null
  return JSON.stringify({
    docScroll: doc.scrollWidth,
    bodyScroll: document.body.scrollWidth,
    vw: window.innerWidth,
    workRight: Math.round(wr.right),
    workLeft: Math.round(wr.left),
    rowsRight: rr ? Math.round(rr.right) : null,
    rowsLeft: rr ? Math.round(rr.left) : null,
  })
})()`))
ok('390 宽文档无横向溢出', geo.docScroll <= W, `doc=${geo.docScroll} vw=${geo.vw}`)
ok('.work 右边界不超出视口', geo.workRight <= W, `right=${geo.workRight}`)
ok('任务列表不超出视口', geo.rowsRight === null || geo.rowsRight <= W, `rowsRight=${geo.rowsRight}`)

/* ---- 2. 关键元素仍可见/可点 ---- */
const quick = await ev(`(() => {
  const q = document.querySelector('#quick-add')
  if (!q) return JSON.stringify({ err: 'no-quick-add' })
  const r = q.getBoundingClientRect()
  return JSON.stringify({ w: Math.round(r.width), h: Math.round(r.height), left: Math.round(r.left), right: Math.round(r.right) })
})()`)
const q = JSON.parse(quick)
ok('快速输入框存在且有宽度', q.err === undefined && q.w > 100, quick)
ok('快速输入框在视口内', q.err === undefined && q.left >= 0 && q.right <= W, quick)

/* ---- 3. 竖排没被截断：卡片高度与内容匹配 ---- */
const noClip = await ev(`(() => {
  const work = document.querySelector('.work')
  const wr = work.getBoundingClientRect()
  const docH = document.documentElement.scrollHeight
  /* 内容比视口高是正常的（要滚），但不该出现「.work 比内容还矮、
     内容被裁掉」的情况——那说明高度策略写错了方向。 */
  return JSON.stringify({ workH: Math.round(wr.height), docH, clipped: wr.height + 1 < work.scrollHeight })
})()`)
const nc = JSON.parse(noClip)
ok('.work 高度能容纳自己的内容', nc.clipped === false, JSON.stringify(nc))

/* ---- 4. 窄屏右键仍可用（不报错就好，主要防 JS 异常） ---- */
await send('Input.dispatchMouseEvent', { type: 'mousePressed', x: 200, y: 700, button: 'right', buttons: 2, clickCount: 1 })
await send('Input.dispatchMouseEvent', { type: 'mouseReleased', x: 200, y: 700, button: 'right', buttons: 0, clickCount: 1 })
await sleep(400)
ok('窄屏右键不抛异常', excs.length === 0, excs.slice(0, 1).join(''))

console.log('\n==============================')
console.log(`通过 ${pass} / 失败 ${fail}`)
if (fails.length) { console.log('失败项:'); for (const f of fails) console.log('  -', f) }
ws.close()
chrome.kill()
process.exit(fail ? 1 : 0)