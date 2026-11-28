/**
 * UI 视觉快照：登录后把各页面截成图片，用于设计审查。
 *
 * 复用 verify-stage3-ui.mjs 的 CDP 直连方式（本机 agent-browser 的 daemon
 * 会卡死，见该文件开头的说明）。
 *
 * 用法：
 *   node tools/ui-shots.mjs <baseUrl> <outDir> [--width=1440] [--height=1000]
 *
 * 产物：<outDir>/<页面名>.png，并打印每张图的最终路径与页面标题。
 */
import { spawn } from 'node:child_process'
import { setTimeout as sleep } from 'node:timers/promises'
import { mkdirSync } from 'node:fs'

const BASE = process.argv[2] || 'http://127.0.0.1:5180'
const OUT = process.argv[3] || 'build/ui-shots'
const arg = (k, d) => {
  const hit = process.argv.find((a) => a.startsWith(`--${k}=`))
  return hit ? hit.split('=')[1] : d
}
const W = Number(arg('width', '1440'))
const H = Number(arg('height', '1000'))
const THEME = arg('theme', '')
const USER = arg('user', 'owner')
const PASS = arg('pass', 'DevPassw0rd!')

mkdirSync(OUT, { recursive: true })

const PORT = 9340 + Math.floor(Math.random() * 40)
const CHROME = 'C:\\Program Files\\Google\\Chrome\\Application\\chrome.exe'
const PROFILE = `E:\\Code\\git\\ToDoListCloud\\build\\diag\\ui-shots-${PORT}`

const chrome = spawn(CHROME, [
  '--headless=new', '--disable-gpu', '--no-first-run', '--no-default-browser-check',
  '--hide-scrollbars', '--force-device-scale-factor=2',
  `--remote-debugging-port=${PORT}`, `--user-data-dir=${PROFILE}`,
  `--window-size=${W},${H}`, 'about:blank',
], { stdio: 'ignore' })

let targets = null
for (let i = 0; i < 200; i++) {
  try {
    const r = await fetch(`http://127.0.0.1:${PORT}/json/list`)
    targets = await r.json()
    if (targets.some((t) => t.type === 'page')) break
  } catch { /* 等端口 */ }
  await sleep(120)
}
const page = targets?.find((t) => t.type === 'page')
if (!page) { console.error('拿不到 page target'); chrome.kill(); process.exit(1) }

const ws = new WebSocket(page.webSocketDebuggerUrl)
let seq = 0
const pending = new Map()
const errors = []

ws.addEventListener('message', (e) => {
  const m = JSON.parse(e.data)
  if (m.id && pending.has(m.id)) { pending.get(m.id)(m); pending.delete(m.id); return }
  if (m.method === 'Runtime.exceptionThrown') {
    const d = m.params.exceptionDetails
    errors.push(d.exception?.description || d.text)
  }
})
await new Promise((res, rej) => {
  ws.addEventListener('open', res, { once: true })
  ws.addEventListener('error', rej, { once: true })
})
const send = (method, params = {}) => new Promise((res) => {
  const id = ++seq
  pending.set(id, res)
  ws.send(JSON.stringify({ id, method, params }))
})

await send('Page.enable')
await send('Runtime.enable')
await send('Emulation.setDeviceMetricsOverride', {
  width: W, height: H, deviceScaleFactor: 2, mobile: W < 700,
})

const nav = async (url) => {
  await send('Page.navigate', { url })
  await sleep(1400)
}
const shot = async (name) => {
  const r = await send('Page.captureScreenshot', { format: 'png', captureBeyondViewport: true })
  // CDP 的回包是 { id, result: { data } }，send 返回的是整包，要取两层。
  const data = r?.result?.data ?? r?.data
  if (!data) {
    console.log('  截图失败：', JSON.stringify(r).slice(0, 200))
    return
  }
  const p = `${OUT}/${name}.png`
  const { writeFileSync } = await import('node:fs')
  writeFileSync(p, Buffer.from(data, 'base64'))
  console.log(p)
}
const evalJs = async (expr) => {
  const r = await send('Runtime.evaluate', { expression: expr, awaitPromise: true, returnByValue: true })
  return r?.result?.result?.value
}

// 主题：在 localStorage 里预置，页面加载后应用
if (THEME) {
  await nav(`${BASE}/login`)
  await evalJs(`localStorage.setItem('tdc-theme', ${JSON.stringify(THEME)})`)
}

// 登录
await nav(`${BASE}/login`)
await sleep(600)
await evalJs(`(() => {
  const inputs = [...document.querySelectorAll('input')]
  const u = inputs[0], p = inputs[1]
  if (!u || !p) return 'no-inputs'
  const set = (el, v) => {
    const d = Object.getOwnPropertyDescriptor(el.constructor.prototype, 'value')
    d.set.call(el, v)
    el.dispatchEvent(new Event('input', { bubbles: true }))
  }
  set(u, ${JSON.stringify(USER)})
  set(p, ${JSON.stringify(PASS)})
  const btn = [...document.querySelectorAll('button')].find(b => /登录|登入|Sign/.test(b.textContent))
  if (btn) btn.click()
  return 'clicked'
})()`)
await sleep(2500)

// 路径对应 web/src/router.ts：'/' 是「我的一天」，工作台在 '/tasks'。
const pages = [
  ['my-day', '/'],
  ['workbench', '/tasks'],
  ['trash', '/trash'],
  ['settings', '/settings'],
]
for (const [name, path] of pages) {
  await nav(`${BASE}${path}`)
  await sleep(900)
  await shot(name)
  const info = await evalJs(`JSON.stringify({
    path: location.pathname,
    title: document.title,
    h: document.documentElement.scrollHeight,
    w: document.documentElement.scrollWidth,
    bodyText: (document.body.innerText || '').slice(0, 120).replace(/\\s+/g, ' ')
  })`)
  console.log('  ', name, info)
}

/* 详情面板：点第一条任务行，等编辑器起来再截。
   这一步单独做，因为详情面板只有选中任务后才存在。 */
await nav(`${BASE}/tasks`)
await sleep(1000)
const opened = await evalJs(`(() => {
  const row = document.querySelector('.row .body')
  if (!row) return 'no-row'
  row.click()
  return 'clicked'
})()`)
if (opened === 'clicked') {
  // Vditor 要加载 lute 渲染器，给它足够时间，否则截到的是空容器
  await sleep(2600)
  await shot('task-detail')
} else {
  console.log('  跳过详情截图：', opened)
}

if (errors.length) {
  console.log('页面异常：')
  for (const e of errors.slice(0, 5)) console.log('  !', e.split('\n')[0])
}

ws.close()
chrome.kill()
await sleep(300)