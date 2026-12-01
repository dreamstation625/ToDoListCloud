/**
 * 「首启设置账号」的实机验收。
 *
 * 这个功能真正的风险不在「表单能不能提交」，而在**状态判断错一步就
 * 会把人锁在外面**：
 *
 *   1. 新实例必须显示「创建账号」而不是登录表单。显示错了，用户手里
 *      没有任何账号，两边都走不通。
 *   2. 创建成功后必须直接进主界面，不能又要求登录一次。
 *   3. 已有账号的实例必须只显示登录表单，设置入口不能还在。
 *   4. 密码太短要当场提示，且**不能**留下半个账号——否则实例会认为
 *      已初始化，而用户没有可用密码，只能上服务器跑命令救。
 *
 * 所以脚本按「全新实例」与「已初始化实例」两种服务端状态分别跑，
 * 而不是在同一个实例上把所有断言都塞一遍。
 *
 * 用法：
 *   node tools/verify-setup.mjs http://127.0.0.1:18201 fresh  [SHOTDIR]
 *   node tools/verify-setup.mjs http://127.0.0.1:18192 existing [SHOTDIR]
 *
 * fresh 模式会真的创建账号，所以每次要对一个空数据目录的新实例跑。
 */
import { spawn } from 'node:child_process'
import { setTimeout as sleep } from 'node:timers/promises'
import { mkdirSync, writeFileSync } from 'node:fs'

const BASE = process.argv[2] || 'http://127.0.0.1:18201'
const MODE = process.argv[3] || 'fresh'
const SHOTDIR = process.argv[4] || 'E:/Code/git/ToDoListCloud/build/shots-setup'
mkdirSync(SHOTDIR, { recursive: true })

const PORT = 9394 + Math.floor(Math.random() * 300)
const CHROME = 'C:\\Program Files\\Google\\Chrome\\Application\\chrome.exe'
const PROFILE = 'E:\\Code\\git\\ToDoListCloud\\build\\diag\\cdp-setup'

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

// ---------- 0. 接口层先确认服务端真实状态 ----------
const stateRes = await fetch(`${BASE}/api/v1/setup`)
ok('GET /api/v1/setup 返回 200', stateRes.status === 200, `实际=${stateRes.status}`)
const state = await stateRes.json()
console.log(`服务端: needsSetup=${state.needsSetup} bootstrap=${state.bootstrapConfigured}`)

if (MODE === 'fresh') {
  ok('空实例 needsSetup=true', state.needsSetup === true, `实际=${state.needsSetup}`)
} else {
  ok('已初始化实例 needsSetup=false', state.needsSetup === false, `实际=${state.needsSetup}`)
}

// ---------- 1. 启动 Chrome ----------
const chrome = spawn(CHROME, [
  '--headless=new',
  `--remote-debugging-port=${PORT}`,
  `--user-data-dir=${PROFILE}`,
  '--no-first-run',
  '--no-default-browser-check',
  '--disable-gpu',
  '--window-size=1440,900',
  'about:blank',
], { stdio: 'ignore' })

let wsUrl = ''
for (let i = 0; i < 60; i++) {
  try {
    const list = await (await fetch(`http://127.0.0.1:${PORT}/json/list`)).json()
    const page = list.find((t) => t.type === 'page')
    if (page) { wsUrl = page.webSocketDebuggerUrl; break }
  } catch { /* 还没起来 */ }
  await sleep(300)
}
if (!ok('Chrome 已就绪', !!wsUrl)) process.exit(1)

const ws = new WebSocket(wsUrl)
await new Promise((r, j) => { ws.onopen = r; ws.onerror = j })

let msgId = 0
const pending = new Map()
const excs = []
const netFail = []
ws.onmessage = (e) => {
  const m = JSON.parse(e.data)
  if (m.id && pending.has(m.id)) {
    const { resolve, reject } = pending.get(m.id)
    pending.delete(m.id)
    m.error ? reject(new Error(JSON.stringify(m.error))) : resolve(m.result)
    return
  }
  if (m.method === 'Runtime.exceptionThrown') {
    excs.push(m.params.exceptionDetails?.text || 'exception')
  }
  if (m.method === 'Network.responseReceived') {
    const s = m.params.response.status
    if (s >= 500) netFail.push(`${m.params.response.url} → ${s}`)
  }
}
function send(method, params = {}) {
  const id = ++msgId
  ws.send(JSON.stringify({ id, method, params }))
  return new Promise((resolve, reject) => pending.set(id, { resolve, reject }))
}
async function ev(expr) {
  const r = await send('Runtime.evaluate', {
    expression: expr, returnByValue: true, awaitPromise: true,
  })
  if (r.exceptionDetails) throw new Error(r.exceptionDetails.text)
  return r.result.value
}
async function until(expr, ms = 8000) {
  const t0 = Date.now()
  while (Date.now() - t0 < ms) {
    if (await ev(expr)) return true
    await sleep(150)
  }
  return false
}
async function shot(name) {
  const r = await send('Page.captureScreenshot', { format: 'png' })
  writeFileSync(`${SHOTDIR}/${name}.png`, Buffer.from(r.data, 'base64'))
}

await send('Runtime.enable')
await send('Page.enable')
await send('Network.enable')

// ---------- 2. 打开首页 ----------
await send('Page.navigate', { url: BASE + '/' })
await sleep(1200)

const formMode = await ev(`(() => {
  const f = document.querySelector('.form[data-mode]')
  return {
    mode: f ? f.getAttribute('data-mode') : null,
    title: document.querySelector('.form-title')?.textContent.trim() || '',
    eyebrow: document.querySelector('.eyebrow')?.textContent.trim() || '',
    hasTimezone: !!document.querySelector('#timezone'),
    submit: document.querySelector('.submit')?.textContent.trim() || '',
    url: location.pathname,
    // 表单是否误用了登录态的文案
    hasPasswordHint: !!document.querySelector('.hint'),
    // 用户名输入框的实际值与 placeholder
    usernameValue: document.querySelector('#username')?.value || '',
    usernamePlaceholder: document.querySelector('#username')?.getAttribute('placeholder') || '',
    usernameHint: [...document.querySelectorAll('.hint')].map((n) => n.textContent.trim()).join(' | '),
  }
})()`)

if (MODE === 'fresh') {
  ok('新实例进入后停在设置形态', formMode.mode === 'setup', `实际=${formMode.mode}`)
  ok('标题是「创建你的账号」', formMode.title === '创建你的账号', `实际=${formMode.title}`)
  ok('有密码长度提示', formMode.hasPasswordHint)
  ok('有时区输入框', formMode.hasTimezone)
  ok('按钮是「创建并进入」', formMode.submit.includes('创建'), `实际=${formMode.submit}`)
  // 默认用户名：预填 admin 且可改。
  // 断言「输入框里真的有值」而不是只看 placeholder——预填是异步的
  // （要等 setup.load 回来），只看 placeholder 的话就算 JS 没接上也会过。
  ok('用户名预填 admin', formMode.usernameValue === 'admin',
    `实际=${JSON.stringify(formMode.usernameValue)}`)
  ok('用户名提示说明了默认值', /admin/.test(formMode.usernameHint),
    `实际=${formMode.usernameHint}`)
  await shot('fresh-setup-1440')

  // ---- 密码太短：必须当场提示，且不能建出账号 ----
  // 这里刻意**不**改用户名，直接用预填的 admin 提交：预填值如果只是
  // 视觉上有、绑定的 ref 没更新，提交时就会是空的。用预填值跑一遍
  // 才能同时验证「看得见」和「真的带上了」。
  await ev(`(() => {
    const p = document.querySelector('#password')
    p.value = 'short'
    p.dispatchEvent(new Event('input', { bubbles: true }))
    document.querySelector('.submit').click()
  })()`)
  await sleep(900)
  const shortErr = await ev(`document.querySelector('.alert-error')?.textContent.trim() || ''`)
  ok('密码太短时给出错误提示', shortErr.length > 0, `实际=${JSON.stringify(shortErr)}`)
  ok('提示里说了长度要求', /10|位/.test(shortErr), `实际=${shortErr}`)

  const stillFresh = await (await fetch(`${BASE}/api/v1/setup`)).json()
  ok('密码太短时没有留下账号', stillFresh.needsSetup === true,
    `needsSetup=${stillFresh.needsSetup}`)

  // ---- 正常创建 ----
  await ev(`(() => {
    const p = document.querySelector('#password')
    p.value = 'TestPassw0rd!'
    p.dispatchEvent(new Event('input', { bubbles: true }))
    document.querySelector('.submit').click()
  })()`)

  const entered = await until(`location.pathname === '/' && !!document.querySelector('.shell')`, 10000)
  ok('创建成功后直接进入主界面', entered,
    `当前=${await ev('location.pathname')}`)

  // 建出来的账号是不是 admin——上面预填断言只证明「输入框里有值」，
  // 这条证明「提交时真的带上了」。两者缺一，预填就是摆设。
  const whoami = await ev(`fetch('/api/v1/me').then(r => r.json()).then(d => d.username).catch(() => '')`)
  ok('建出的账号名是预填的 admin', whoami === 'admin', `实际=${whoami}`)
  await shot('fresh-workbench-1440')

  // 服务端状态必须翻转
  const after = await (await fetch(`${BASE}/api/v1/setup`)).json()
  ok('创建后 needsSetup 变为 false', after.needsSetup === false,
    `实际=${after.needsSetup}`)

  // ---- 退出后再访问，必须变成登录形态 ----
  await ev(`fetch('/api/v1/sessions/current', {
    method: 'DELETE',
    headers: {'X-CSRF-Token': (document.cookie.match(/tdc_csrf=([^;]*)/)||[])[1] || ''},
  })`)
  await sleep(500)
  await send('Page.navigate', { url: BASE + '/' })
  await sleep(1200)
  const afterLogout = await ev(`(() => {
    const f = document.querySelector('.form[data-mode]')
    return {
      mode: f ? f.getAttribute('data-mode') : null,
      title: document.querySelector('.form-title')?.textContent.trim() || '',
      hasTimezone: !!document.querySelector('#timezone'),
    }
  })()`)
  ok('退出后变成登录形态', afterLogout.mode === 'login', `实际=${afterLogout.mode}`)
  ok('登录形态标题是「输入账号密码」', afterLogout.title === '输入账号密码',
    `实际=${afterLogout.title}`)
  ok('登录形态没有时区框', !afterLogout.hasTimezone)
  await shot('fresh-login-after-1440')

  // ---- 设置入口不能再用：直接 POST 必须 409 ----
  const direct = await fetch(`${BASE}/api/v1/setup`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ username: 'hacker', password: 'AnotherPassw0rd!' }),
  })
  ok('已初始化后 POST /api/v1/setup 返回 409', direct.status === 409, `实际=${direct.status}`)
} else {
  ok('已初始化实例停在登录形态', formMode.mode === 'login', `实际=${formMode.mode}`)
  ok('标题是「输入账号密码」', formMode.title === '输入账号密码', `实际=${formMode.title}`)
  ok('登录形态没有时区框', !formMode.hasTimezone)
  ok('按钮是「登录」', formMode.submit === '登录', `实际=${formMode.submit}`)
  await shot('existing-login-1440')
}

// ---------- 3. 窄屏 ----------
await send('Emulation.setDeviceMetricsOverride', {
  width: 390, height: 844, deviceScaleFactor: 2, mobile: true,
})
await sleep(500)
const narrow = await ev(`({
  hScroll: document.documentElement.scrollWidth > document.documentElement.clientWidth + 1,
  formVisible: !!document.querySelector('.form'),
})`)
ok('窄屏下表单可见', narrow.formVisible)
ok('窄屏下没有横向滚动', !narrow.hScroll)
await shot('narrow-390')

// ---------- 4. 无报错 ----------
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