/**
 * 品牌区文案与版本号的实机验收。
 *
 * 这次改动的两个点都很容易被「看起来对了」骗过去，所以断言分三层：
 *
 *   1. **文案**：侧边栏与登录页的主副标题确实是新文案。
 *   2. **版本号真的来自服务端**：先读 `GET /api/v1/meta` 拿到 version，
 *      再断言界面上显示的就是这个字符串。只断面言「有文字」是不够的
 *      ——写死一个 v1.0.0 也能通过，但那样升级后界面就不会变。
 *   3. **布局**：版本号落在账户卡下方且不出侧边栏、窄屏下隐藏。
 *
 * 特别检查「版本号会不会把侧边栏撑出滚动条」：新增一行最容易出现的
 * 副作用就是它在 flex 列里把 .foot 顶开，导致侧边栏自己滚动或溢出。
 *
 * 用法：node tools/verify-brand-version.mjs [BASE] [SHOTDIR]
 */
import { spawn } from 'node:child_process'
import { setTimeout as sleep } from 'node:timers/promises'
import { writeFileSync, mkdirSync } from 'node:fs'

const BASE = process.argv[2] || 'http://127.0.0.1:18191'
const SHOTDIR = process.argv[3] || 'E:/Code/git/ToDoListCloud/build/shots-brand'
mkdirSync(SHOTDIR, { recursive: true })

const PORT = 9391 + Math.floor(Math.random() * 300)
const CHROME = 'C:\\Program Files\\Google\\Chrome\\Application\\chrome.exe'
const PROFILE = 'E:\\Code\\git\\ToDoListCloud\\build\\diag\\cdp-brand'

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

// ---------- 直接问服务端要真实版本号 ----------
// 界面上应当显示的正是这个值。若两者不一致，说明前端没接上 meta，
// 或者显示了别的东西（比如写死的字符串）。
const metaRes = await fetch(`${BASE}/api/v1/meta`)
const meta = await metaRes.json()
const serverVersion = String(meta.version ?? '').trim()
console.log(`服务端版本: ${serverVersion || '(空)'}`)
ok('服务端 /api/v1/meta 返回了版本号', serverVersion !== '')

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
async function goto(url) {
  await send('Page.navigate', { url })
  await sleep(600)
}

await new Promise((r) => ws.addEventListener('open', r))
await send('Page.enable')
await send('Runtime.enable')
await send('Network.enable')
await send('Emulation.setDeviceMetricsOverride', {
  width: 1440, height: 1000, deviceScaleFactor: 1, mobile: false,
})

// ---------- 1. 登录页：文案 + 版本号 ----------
await goto(`${BASE}/login`)
await until(`!!document.querySelector('.login .aside')`)

// 浏览器标签页标题也属于「左上角见到的名字」的一种：
// 用户切到别的标签再切回来，看到的就是它。
const docTitle = await ev(`document.title`)
ok('页面标题是「云端待办」', docTitle === '云端待办', `实际=${docTitle}`)

const loginBrand = await ev(`(() => {
  const w = document.querySelector('.login .aside .wordmark')
  const v = document.querySelector('.login .aside .version')
  return { wordmark: w ? w.textContent.trim() : null, version: v ? v.textContent.trim() : null }
})()`)
ok('登录页主标题是「云端待办」', loginBrand.wordmark === '云端待办', `实际=${loginBrand.wordmark}`)
ok('登录页显示了版本号', !!loginBrand.version, `实际=${loginBrand.version}`)
ok('登录页版本号与服务端一致', loginBrand.version === serverVersion,
  `界面=${loginBrand.version} 服务端=${serverVersion}`)
await shot('login-1440')

// ---------- 2. 登录进工作台 ----------
await ev(`(() => {
  const u = document.querySelector('#username')
  const p = document.querySelector('#password')
  if (!u || !p) return false
  u.value = ${JSON.stringify(USER)}
  p.value = ${JSON.stringify(PWD)}
  u.dispatchEvent(new Event('input', { bubbles: true }))
  p.dispatchEvent(new Event('input', { bubbles: true }))
  const f = document.querySelector('.login form')
  f.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }))
  return true
})()`)

const loggedIn = await until(`!!document.querySelector('.sidebar')`, 15000)
if (!ok('登录成功，进入工作台', loggedIn)) {
  console.log('登录失败，后续断言无意义。请确认服务在跑且密码是 ' + PWD)
  await shot('login-failed')
  ws.close(); chrome.kill(); process.exit(1)
}
await sleep(800)

// ---------- 3. 侧边栏文案 ----------
const brand = await ev(`(() => {
  const w = document.querySelector('.sidebar .wordmark')
  const t = document.querySelector('.sidebar .tagline')
  return { wordmark: w ? w.textContent.trim() : null, tagline: t ? t.textContent.trim() : null }
})()`)
ok('侧边栏主标题是「云端待办」', brand.wordmark === '云端待办', `实际=${brand.wordmark}`)
ok('侧边栏副标题是「待办 · 日程」', brand.tagline === '待办 · 日程', `实际=${brand.tagline}`)
ok('侧边栏不再出现旧副标题「自托管任务台」', brand.tagline !== '自托管任务台')

// ---------- 4. 侧边栏版本号 ----------
const vinfo = await until(`!!document.querySelector('.sidebar .version')`, 8000)
if (ok('侧边栏出现了版本号元素', vinfo)) {
  const v = await ev(`(() => {
    const el = document.querySelector('.sidebar .version')
    const acc = document.querySelector('.sidebar .account')
    const sb = document.querySelector('.sidebar')
    const er = el.getBoundingClientRect()
    const ar = acc.getBoundingClientRect()
    const sr = sb.getBoundingClientRect()
    const cs = getComputedStyle(el)
    // 版本号改成按钮之后，title 挂在 button 上而不是 .version 这一行。
    // 两者都查，避免将来换了承载元素又要改脚本。
    const btn = el.querySelector('button.version-btn')
    const titleEl = btn || el
    return {
      text: el.textContent.trim(),
      title: titleEl.getAttribute('title') || '',
      // 在账户卡下方
      belowAccount: er.top >= ar.bottom - 1,
      // 完整落在侧边栏内
      inside: er.left >= sr.left - 0.5 && er.right <= sr.right + 0.5,
      insideV: er.bottom <= sr.bottom + 0.5,
      visible: cs.display !== 'none' && cs.visibility !== 'hidden' && er.width > 0,
      // 侧边栏自身不该因为多一行而出现纵向滚动
      sidebarScrolls: sb.scrollHeight > sb.clientHeight + 1,
      fontSize: cs.fontSize,
      color: cs.color,
    }
  })()`)
  ok('侧边栏版本号与服务端一致', v.text === serverVersion, `界面=${v.text} 服务端=${serverVersion}`)
  ok('版本号在账户卡下方', v.belowAccount)
  ok('版本号水平方向未溢出侧边栏', v.inside)
  ok('版本号纵向未溢出侧边栏', v.insideV)
  ok('版本号可见', v.visible)
  ok('侧边栏没有因新增一行而出现纵向滚动', !v.sidebarScrolls)
  ok('版本号有 title 提示（含提交或构建时间）', v.title.includes('版本'),
    `title=${JSON.stringify(v.title)}`)
  console.log(`      字号=${v.fontSize} 颜色=${v.color}`)
}
await shot('workbench-1440')

// ---------- 5. 窄屏：版本号的显示取决于有没有新版本 ----------
//
// 恒可点之后，这行的窄屏规则分成两种情形：
//   - 有新版本：保留，但只留一个圆点（它是这屏上唯一「有事可做」的标记，
//     藏掉等于让移动端永远发现不了升级）；
//   - 没有新版本：整行隐藏，不给顶部横条添负担。
// 所以这里不能只断言 display === 'none'，得按 status 分支断言。
await send('Emulation.setDeviceMetricsOverride', {
  width: 390, height: 844, deviceScaleFactor: 1, mobile: true,
})
await sleep(600)
const narrow = await ev(`(() => {
  const el = document.querySelector('.sidebar .version')
  const sb = document.querySelector('.sidebar')
  const cs = el ? getComputedStyle(el) : null
  const btn = el ? el.querySelector('button.version-btn') : null
  const txt = el ? el.querySelector('.version-text') : null
  const dot = el ? el.querySelector('.badge-dot') : null
  const vis = (n) => {
    if (!n) return false
    const s = getComputedStyle(n)
    return s.display !== 'none' && s.visibility !== 'hidden' && n.getBoundingClientRect().width > 0
  }
  return {
    exists: !!el,
    display: cs ? cs.display : null,
    fresh: el ? el.classList.contains('fresh') : false,
    status: btn ? btn.getAttribute('data-status') : null,
    textVisible: vis(txt),
    dotVisible: vis(dot),
    // 390 宽下整页不该横向滚出空白
    pageOverflow: document.documentElement.scrollWidth > document.documentElement.clientWidth + 1,
    scrollWidth: document.documentElement.scrollWidth,
    clientWidth: document.documentElement.clientWidth,
  }
})()`)
if (narrow.fresh) {
  ok('窄屏下有新版本时保留入口', narrow.display !== 'none', `display=${narrow.display}`)
  ok('窄屏下有新版本时只留圆点，不占文字宽度', !narrow.textVisible && narrow.dotVisible,
    `text=${narrow.textVisible} dot=${narrow.dotVisible}`)
} else {
  ok('窄屏下无更新时隐藏版本号', narrow.display === 'none', `display=${narrow.display}`)
}
ok('窄屏下页面没有横向溢出', !narrow.pageOverflow,
  `scrollWidth=${narrow.scrollWidth} clientWidth=${narrow.clientWidth}`)
await shot('workbench-390')

// ---------- 6. 运行时无异常 ----------
ok('没有未捕获的前端异常', excs.length === 0, excs.slice(0, 3).join(' | '))
ok('没有 5xx 响应', netFail.length === 0, netFail.slice(0, 3).join(' | '))

console.log(`\n${pass} 通过 / ${fail} 失败`)
if (fail) {
  console.log('\n失败项：')
  for (const f of fails) console.log('  - ' + f)
}
ws.close()
chrome.kill()
process.exit(fail ? 1 : 0)