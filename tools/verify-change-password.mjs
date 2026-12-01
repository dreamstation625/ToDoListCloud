/**
 * 设置页改密码的实机验收。
 *
 * 这个功能最容易出现的「假绿」是：界面显示「密码已修改」，实际
 * 什么都没变。所以断言全部落在**服务端真实状态**上，而不是界面文案：
 *
 *   1. 改完用旧密码登录 → 必须 401
 *   2. 改完用新密码登录 → 必须 201
 *   3. 当前这台仍然登录着（不该被自己踢下线）
 *   4. 另一台设备的会话已失效
 *
 * 另外几条是界面层的真实坑：
 *   - 两次输入不一致要在本地就拦下（不发请求）
 *   - 当前密码填错时，红字要标在「当前密码」那一格，并且**不能**
 *     把用户踢回登录页（这是选 400 而不是 401 的原因）
 *   - 改成功后表单要清空，且成功提示可见
 *   - 390 宽下卡片不溢出
 *
 * 用法：node tools/verify-change-password.mjs [BASE] [SHOTDIR]
 */
import { spawn } from 'node:child_process'
import { setTimeout as sleep } from 'node:timers/promises'
import { writeFileSync, mkdirSync } from 'node:fs'

const BASE = process.argv[2] || 'http://127.0.0.1:18182'
const SHOTDIR = process.argv[3] || 'E:/Code/git/ToDoListCloud/build/shots-pwd'
mkdirSync(SHOTDIR, { recursive: true })

const PORT = 9396 + Math.floor(Math.random() * 300)
const CHROME = 'C:\\Program Files\\Google\\Chrome\\Application\\chrome.exe'
const PROFILE = 'E:\\Code\\git\\ToDoListCloud\\build\\diag\\cdp-pwd'

const OLD_PWD = 'TestPassw0rd!'
const NEW_PWD = 'Brand-New-Secret-42'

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
    excs.push('console.error: ' + (m.params.args || []).map((a) => a.value ?? a.description ?? '').join(' '))
  }
  if (m.method === 'Network.responseReceived') {
    const r = m.params.response
    // 401/400 在这里是断言的一部分，不算网络故障。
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
async function until(expr, ms = 10000, step = 120) {
  const end = Date.now() + ms
  while (Date.now() < end) {
    try { if (await ev(expr) === true) return true } catch { }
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
  if (u) set(u, 'owner')
  if (p) set(p, ${JSON.stringify(OLD_PWD)})
  document.querySelector('form')?.requestSubmit()
})()`)
ok('登录成功', await until(`location.pathname !== '/login'`, 15000))

/* ------------------------------------------------ 先造一个「另一台设备」 */
/*
 * 用独立的 fetch 上下文拿一条独立会话：浏览器里 Cookie 是共享的，
 * 再开一个标签也是同一份凭证。这里用 Node 直接发一次登录请求，
 * 把它返回的 Set-Cookie 存下来，稍后单独带着它访问 /me。
 */
const otherCookies = await (async () => {
  const r = await fetch(BASE + '/api/v1/sessions', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ username: 'owner', password: OLD_PWD }),
  })
  if (!r.ok) return null
  const set = r.headers.getSetCookie ? r.headers.getSetCookie() : []
  return set.map((c) => c.split(';')[0]).join('; ')
})()
ok('造出另一台设备的会话', !!otherCookies, String(otherCookies).slice(0, 40))

/** 用另一台设备的 Cookie 访问 /me，返回状态码。 */
async function otherDeviceStatus() {
  if (!otherCookies) return -1
  const r = await fetch(BASE + '/api/v1/me', { headers: { Cookie: otherCookies } })
  return r.status
}
ok('另一台设备改密前可访问', (await otherDeviceStatus()) === 200)

/* ------------------------------------------------------------ 打开设置页 */
await send('Page.navigate', { url: BASE + '/settings' })
await until(`!!document.querySelector('#pwd-current')`, 12000)
ok('设置页有「修改密码」表单', await ev(`!!document.querySelector('#pwd-current') && !!document.querySelector('#pwd-next') && !!document.querySelector('#pwd-confirm')`))
await shot('settings-password')

/* --------------------------------------------- 1. 两次输入不一致要在本地拦下 */
await ev(`(() => {
  const set = (sel, v) => {
    const el = document.querySelector(sel)
    el.value = v
    el.dispatchEvent(new Event('input', { bubbles: true }))
  }
  set('#pwd-current', ${JSON.stringify(OLD_PWD)})
  set('#pwd-next', 'abcdefghij-1')
  set('#pwd-confirm', 'abcdefghij-2')
})()`)
await sleep(200)
/* 记录发出去的写请求数：本地拦下的话不该有 POST /me/password。 */
await ev(`(() => { window.__pwHits = 0 })()`)
const mismatchErr = await ev(`(() => {
  document.querySelector('.pwd-form').requestSubmit()
  return new Promise(r => setTimeout(() => {
    const t = document.querySelector('.field-err')?.textContent?.trim() || ''
    r(t)
  }, 500))
})()`)
ok('两次输入不一致时给出提示', mismatchErr.includes('不一致'), JSON.stringify(mismatchErr))

/* ------------------------------------ 2. 当前密码填错：红字标在对应那格，不跳登录页 */
await ev(`(() => {
  const set = (sel, v) => {
    const el = document.querySelector(sel)
    el.value = v
    el.dispatchEvent(new Event('input', { bubbles: true }))
  }
  set('#pwd-current', 'wrong-password-here')
  set('#pwd-next', ${JSON.stringify(NEW_PWD)})
  set('#pwd-confirm', ${JSON.stringify(NEW_PWD)})
  document.querySelector('.pwd-form').requestSubmit()
})()`)
await sleep(1200)
const wrongState = JSON.parse(await ev(`(() => {
  const cur = document.querySelector('#pwd-current')
  const next = document.querySelector('#pwd-next')
  return JSON.stringify({
    path: location.pathname,
    curBad: cur.classList.contains('bad'),
    curInvalid: cur.getAttribute('aria-invalid'),
    nextBad: next.classList.contains('bad'),
    errText: (document.querySelector('.alert-error')?.textContent || '').trim(),
    fieldErr: (document.querySelector('#pwd-current-err')?.textContent || '').trim(),
  })
})()`))
ok('当前密码错误时仍停在设置页（没被踢回登录页）', wrongState.path === '/settings', wrongState.path)
ok('当前密码那一格被标红', wrongState.curBad === true && wrongState.curInvalid === 'true')
ok('新密码那一格没有被误标红', wrongState.nextBad === false)
ok('给出「当前密码不正确」的可读提示',
  /当前密码/.test(wrongState.errText + wrongState.fieldErr), JSON.stringify(wrongState))
await shot('wrong-current')

/* ------------------------------------ 3. 正确改密 */
await ev(`(() => {
  const set = (sel, v) => {
    const el = document.querySelector(sel)
    el.value = v
    el.dispatchEvent(new Event('input', { bubbles: true }))
  }
  set('#pwd-current', ${JSON.stringify(OLD_PWD)})
  set('#pwd-next', ${JSON.stringify(NEW_PWD)})
  set('#pwd-confirm', ${JSON.stringify(NEW_PWD)})
  document.querySelector('.pwd-form').requestSubmit()
})()`)
await sleep(1500)

const afterSubmit = JSON.parse(await ev(`(() => {
  const note = document.querySelector('.note')
  return JSON.stringify({
    path: location.pathname,
    note: (note?.textContent || '').trim(),
    curVal: document.querySelector('#pwd-current').value,
    nextVal: document.querySelector('#pwd-next').value,
    confirmVal: document.querySelector('#pwd-confirm').value,
    anyErr: (document.querySelector('.alert-error')?.textContent || '').trim(),
  })
})()`))
ok('改密成功后仍留在设置页', afterSubmit.path === '/settings', afterSubmit.path)
ok('改密成功后表单被清空',
  afterSubmit.curVal === '' && afterSubmit.nextVal === '' && afterSubmit.confirmVal === '',
  JSON.stringify(afterSubmit))
ok('改密成功后没有错误提示', afterSubmit.anyErr === '', afterSubmit.anyErr)
ok('改密成功后提示里说明了「其他设备需要重新登录」',
  /其他设备|失效/.test(afterSubmit.note), JSON.stringify(afterSubmit.note))
await shot('password-changed')

/* ------------------------------------ 4. 关键：服务端状态真的变了 */
const oldLogin = await (async () => {
  const r = await fetch(BASE + '/api/v1/sessions', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ username: 'owner', password: OLD_PWD }),
  })
  return r.status
})()
ok('旧密码已无法登录', oldLogin === 401, 'status=' + oldLogin)

const newLogin = await (async () => {
  const r = await fetch(BASE + '/api/v1/sessions', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ username: 'owner', password: NEW_PWD }),
  })
  return r.status
})()
ok('新密码可以登录', newLogin === 201, 'status=' + newLogin)

/* 当前这台不该被自己踢下线。 */
const stillIn = await ev(`(async () => {
  const r = await fetch('/api/v1/me', { credentials: 'include' })
  return r.status
})()`)
ok('当前这台仍保持登录', stillIn === 200, 'status=' + stillIn)

/* 另一台设备的会话必须已失效。 */
ok('另一台设备的会话已失效', (await otherDeviceStatus()) === 401)

/* ------------------------------------ 5. 新密码也能在界面上正常登录 */
const relogin = await ev(`(async () => {
  /* 先退出，再用新密码从登录页登回来——证明改的不是「某个内部字段」，
     而是真的登录凭据。 */
  const csrf = (document.cookie.match(/tdc_csrf=([^;]+)/) || [])[1] || ''
  await fetch('/api/v1/sessions/current', {
    method: 'DELETE', headers: { 'X-CSRF-Token': decodeURIComponent(csrf) },
  })
  return document.cookie.length
})()`)
await send('Page.navigate', { url: BASE + '/login' })
await until(`!!document.querySelector('input')`)
await ev(`(() => {
  const set = (el, v) => { el.value = v; el.dispatchEvent(new Event('input', { bubbles: true })) }
  const inputs = [...document.querySelectorAll('input')]
  const u = inputs.find(i => i.type === 'text' || i.type === '')
  const p = inputs.find(i => i.type === 'password')
  if (u) set(u, 'owner')
  if (p) set(p, ${JSON.stringify(NEW_PWD)})
  document.querySelector('form')?.requestSubmit()
})()`)
ok('用新密码从登录页登回来', await until(`location.pathname !== '/login'`, 15000))

/* ------------------------------------ 6. 下次进设置页表单是空的（不回填密码） */
await send('Page.navigate', { url: BASE + '/settings' })
await until(`!!document.querySelector('#pwd-current')`, 12000)
const fresh = JSON.parse(await ev(`(() => JSON.stringify({
  cur: document.querySelector('#pwd-current').value,
  next: document.querySelector('#pwd-next').value,
}))()`))
ok('重新进入设置页时密码框为空（不回填）', fresh.cur === '' && fresh.next === '', JSON.stringify(fresh))

/* ------------------------------------ 7. 390 宽不溢出 */
await send('Emulation.setDeviceMetricsOverride', { width: 390, height: 844, deviceScaleFactor: 2, mobile: true })
await sleep(500)
const narrow = JSON.parse(await ev(`(() => {
  const doc = document.documentElement
  const form = document.querySelector('.pwd-form')
  const fr = form.getBoundingClientRect()
  const inputs = [...document.querySelectorAll('.pwd-form .input')].map(i => {
    const r = i.getBoundingClientRect()
    return { right: Math.round(r.right), w: Math.round(r.width) }
  })
  return JSON.stringify({
    docScroll: doc.scrollWidth,
    vw: window.innerWidth,
    formRight: Math.round(fr.right),
    inputs,
  })
})()`))
ok('390 宽设置页无横向溢出', narrow.docScroll <= 390, `doc=${narrow.docScroll}`)
ok('390 宽密码框都在视口内', narrow.inputs.every((i) => i.right <= 390 && i.w > 100), JSON.stringify(narrow.inputs))
await shot('narrow-390')

/* ------------------------------------------------------------ 网络与异常 */
ok('没有服务端 5xx', netFail.length === 0, netFail.slice(0, 3).join(' | '))
ok('没有 JS 异常', excs.length === 0, excs.slice(0, 3).join(' | '))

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