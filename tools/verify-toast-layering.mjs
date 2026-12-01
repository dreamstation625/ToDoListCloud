/**
 * toast 与详情浮层的层级关系验收。
 *
 * 为什么要单独验这个：toast 挂在 .shell 里面，而 .shell 有
 * `position: relative; z-index: 1`，这会在 CSS 里创建一个 stacking
 * context。于是 toast 的 `z-index: 60` 只在 .shell 内部有效，在根层级
 * 上它继承的是 .shell 的 1。而详情浮层是 <Teleport to="body"> 出来的，
 * z-index 60 直接作用于根层级 —— 结论是浮层打开时 toast 会被压在下面。
 *
 * 这个 bug 在「单看设置页」的截图里完全看不出来，必须两个东西同时在
 * 屏幕上才暴露，所以用 elementFromPoint 判「那个坐标上最顶层的是谁」。
 *
 * 用法：node tools/verify-toast-layering.mjs [BASE]
 */
import { spawn } from 'node:child_process'
import { setTimeout as sleep } from 'node:timers/promises'
import { writeFileSync, mkdirSync } from 'node:fs'

const BASE = process.argv[2] || 'http://127.0.0.1:18160'
const SHOTDIR = process.argv[3] || 'E:/Code/git/ToDoListCloud/build/shots-nt'
mkdirSync(SHOTDIR, { recursive: true })

const PORT = 9363 + Math.floor(Math.random() * 300)
const CHROME = 'C:\\Program Files\\Google\\Chrome\\Application\\chrome.exe'
const PROFILE = 'E:\\Code\\git\\ToDoListCloud\\build\\diag\\cdp-layer'
const USER = 'admin'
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
const excs = []
ws.addEventListener('message', (e) => {
  const m = JSON.parse(e.data)
  if (m.id && pending.has(m.id)) { pending.get(m.id)(m); pending.delete(m.id); return }
  if (m.method === 'Runtime.exceptionThrown') {
    const d = m.params.exceptionDetails
    excs.push(d.exception?.description || d.text)
  }
})
const send = (method, params = {}) => new Promise((res, rej) => {
  const id = ++seq
  pending.set(id, (m) => (m.error ? rej(new Error(method + ': ' + m.error.message)) : res(m.result)))
  ws.send(JSON.stringify({ id, method, params }))
})
async function ev(expression) {
  const r = await send('Runtime.evaluate', { expression, returnByValue: true, awaitPromise: true })
  if (r.exceptionDetails) throw new Error(r.exceptionDetails.exception?.description || r.exceptionDetails.text)
  return r.result.value
}
async function until(expr, ms = 12000, step = 150) {
  const end = Date.now() + ms
  while (Date.now() < end) {
    try { if (await ev(expr)) return true } catch { /* 导航中 */ }
    await sleep(step)
  }
  return false
}

let pass = 0, fail = 0
const fails = []
function ok(label, cond, extra = '') {
  if (cond) { pass++; console.log(`PASS  ${label}`) }
  else { fail++; fails.push(label + (extra ? ' — ' + extra : '')); console.log(`FAIL  ${label}${extra ? '  — ' + extra : ''}`) }
}

await new Promise((r) => ws.addEventListener('open', r))
await Promise.all([send('Runtime.enable'), send('Page.enable')])

// 登录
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
  return 1
})()`)
ok('登录成功', await until(`location.pathname !== '/login'`, 15000))

/* ---- 造一条任务，才能打开详情浮层 ---- */
const taskId = await ev(`(async () => {
  const inbox = await fetch('/api/v1/projects', { credentials: 'include' })
    .then(r => r.json()).then(d => (d.items || []).find(p => p.isInbox) || (d.items || [])[0])
  if (!inbox) return ''
  const csrf = (document.cookie.match(/tdc_csrf=([^;]+)/) || [])[1] || ''
  const res = await fetch('/api/v1/tasks', {
    method: 'POST',
    credentials: 'include',
    headers: { 'Content-Type': 'application/json', 'X-CSRF-Token': csrf },
    body: JSON.stringify({ projectId: inbox.id, title: '层级验证任务' }),
  })
  if (res.status >= 300) return 'ERR' + res.status
  const t = await res.json()
  return t.id || ''
})()`)
ok('创建任务用于打开详情', !!taskId && !String(taskId).startsWith('ERR'), 'id=' + taskId)

// 切到浮层模式
await send('Page.navigate', { url: BASE + '/tasks' })
await until(`!!document.querySelector('.row, .task-row, [data-task-id]')`, 15000)
await ev(`localStorage.setItem('tdc.detailLayout', 'modal')`)
await send('Page.navigate', { url: BASE + '/tasks' })
await until(`!!document.querySelector('.row, .task-row, [data-task-id]')`, 15000)
await sleep(800)

// 点开第一行。注意要点的不是 .row 本身（那是容器），而是里面的
// button.body —— 只有它绑定了 @click="emit('open', ...)"。
const opened = await ev(`(() => {
  const row = document.querySelector('.row')
  if (!row) return 'no-row'
  const btn = row.querySelector('button.body')
  if (!btn) return 'no-button'
  btn.click()
  return 'clicked'
})()`)
const modalUp = await until(`!!document.querySelector('.detail-slot.modal')`, 12000)
ok('详情浮层已打开', modalUp, 'action=' + opened + ' slot=' + (await ev(
  `(() => { const s = document.querySelector('.detail-slot'); return s ? s.className : 'none' })()`,
)))

// 造一条新通知，让 toast 出现（直接调接口，避免依赖设置页）
await ev(`(async () => {
  const csrf = (document.cookie.match(/tdc_csrf=([^;]+)/) || [])[1] || ''
  await fetch('/api/v1/channels/test', {
    method: 'POST', credentials: 'include',
    headers: { 'Content-Type': 'application/json', 'X-CSRF-Token': csrf },
    body: JSON.stringify({ kind: 'inapp', targetId: '' }),
  })
  return 1
})()`)

/* 触发一次未读刷新：切到别的页再切回来不方便，直接推一下 visibility。
   实际用户场景里就是 90 秒轮询或切回页面触发的那个 pollOnce。 */
await ev(`document.dispatchEvent(new Event('visibilitychange'))`)
const toastUp = await until(`!!document.querySelector('.toasts .toast')`, 12000)
ok('浮层打开期间 toast 也能出现', toastUp)

if (toastUp) {
  const layer = JSON.parse(await ev(`(() => {
    const box = document.querySelector('.toasts')
    const toast = box.querySelector('.toast')
    const tr = toast.getBoundingClientRect()
    // 取卡片中心点，看那个坐标上最顶层的元素是谁
    const cx = Math.round(tr.left + tr.width / 2)
    const cy = Math.round(tr.top + tr.height / 2)
    const hit = document.elementFromPoint(cx, cy)
    const modal = document.querySelector('.detail-slot.modal')
    const scrim = document.querySelector('.detail-scrim')
    const mr = modal && modal.getBoundingClientRect()
    const sr = scrim && scrim.getBoundingClientRect()
    // 遍历祖先，看 toast 被包在哪个 stacking context 里
    const chain = []
    let el = box
    while (el && el !== document.documentElement) {
      const cs = getComputedStyle(el)
      if (cs.position !== 'static' && cs.zIndex !== 'auto') {
        chain.push(el.className + ':' + cs.zIndex)
      }
      el = el.parentElement
    }
    return JSON.stringify({
      cx, cy,
      hitCls: hit ? (hit.className || hit.tagName) : '',
      hitInsideToast: !!(hit && hit.closest('.toasts')),
      hitInsideModal: !!(hit && hit.closest('.detail-slot.modal')),
      toastParent: box.parentElement ? box.parentElement.className : '',
      toastParentIsBody: box.parentElement === document.body,
      // 卡片和遮罩在几何上是否重叠
      overlapScrim: !!(sr && tr) ? !(tr.right < sr.left || tr.left > sr.right || tr.bottom < sr.top || tr.top > sr.bottom) : null,
      overlapModal: !!(mr && tr) ? !(tr.right < mr.left || tr.left > mr.right || tr.bottom < mr.top || tr.top > mr.bottom) : null,
      chain,
    })
  })()`))

  console.log('   层级：', JSON.stringify(layer))
  ok('toast 挂在 body 下（不受 .shell 的 stacking context 限制）',
    layer.toastParentIsBody === true, 'parent=' + layer.toastParent)
  ok('toast 卡片的坐标点上，命中测试落在 toast 自己身上',
    layer.hitInsideToast === true, 'hit=' + layer.hitCls)
  ok('toast 没有被浮层遮罩盖住', layer.hitInsideModal === false || layer.hitInsideToast === true,
    'hitInsideModal=' + layer.hitInsideModal)

  // 点关闭按钮必须真的点得到（这是被遮罩盖住时最直观的失败）
  const closed = await ev(`(() => {
    const btn = document.querySelector('.toasts .toast .close')
    if (!btn) return 'no-btn'
    const r = btn.getBoundingClientRect()
    const hit = document.elementFromPoint(Math.round(r.left + r.width/2), Math.round(r.top + r.height/2))
    return JSON.stringify({ hittable: !!(hit && hit.closest('.toasts')), hit: hit ? (hit.className || hit.tagName) : '' })
  })()`)
  const cs = JSON.parse(closed)
  ok('toast 的关闭按钮在浮层之上仍可点击', cs.hittable === true, JSON.stringify(cs))

  const { data } = await send('Page.captureScreenshot', { format: 'png', captureBeyondViewport: true })
  writeFileSync(`${SHOTDIR}/toast-over-modal.png`, Buffer.from(data, 'base64'))
}

console.log('\n=== 运行时异常 ===')
console.log(excs.length ? excs.slice(0, 6).join('\n') : '（无）')
ok('无运行时异常', excs.length === 0, excs.slice(0, 3).join(' | '))

console.log(`\n===== 汇总：${pass} 通过 / ${fail} 失败 =====`)
if (fail) console.log('失败项：\n  - ' + fails.join('\n  - '))

ws.close()
chrome.kill()
await sleep(300)
process.exit(fail ? 1 : 0)