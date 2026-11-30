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
  const p = `--${k}=`
  const hit = process.argv.find((a) => a.startsWith(p))
  // 不能用 split('=')[1]：--probe 的值里经常有 '='（`bg=`、`cls=`），
  // 那样会被截在第一个等号处，得到的是一段语法错误的残片。
  return hit ? hit.slice(p.length) : d
}
const W = Number(arg('width', '1440'))
const H = Number(arg('height', '1000'))
const THEME = arg('theme', '')
/** --probe=<js 表达式>：在各页面截完后执行一次，打印结果。用于查计算样式。 */
const PROBE = arg('probe', '')
/**
 * --detail=modal：把任务详情的呈现方式切成浮层再截详情图。
 *
 * 这个偏好存在 localStorage（见 web/src/lib/detailLayout.ts），所以可以
 * 在导航前直接写入；页面加载时 detailLayout.ts 的初始化就会读到它。
 */
const DETAIL = arg('detail', '')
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
  // 表达式自身报错时 value 是 undefined，错误在 exceptionDetails 里，
  // 不打出来就只能看到「probe = undefined」，白等一轮。
  const ex = r?.result?.exceptionDetails
  if (ex) console.log('  eval 异常：', ex.exception?.description || ex.text)
  return r?.result?.result?.value
}

/* 主题由服务端偏好决定（auth store 在 App.vue 挂载时用 user.preferences.theme
   覆盖 DOM），所以不能靠 localStorage 预置——那一步会被后到的 applyTheme
   冲掉。必须登录之后再调偏好接口，见下面切换的那段。 */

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

/* 登录完成后再切主题：此时才有会话与 CSRF cookie。
   改完必须重新导航，否则 DOM 上的 data-theme 还是旧值。 */
if (THEME) {
  const status = await evalJs(`(async () => {
    const csrf = (document.cookie.match(/tdc_csrf=([^;]+)/) || [])[1] || ''
    const r = await fetch('/api/v1/preferences', {
      method: 'PATCH',
      headers: { 'Content-Type': 'application/json', 'X-CSRF-Token': csrf },
      body: JSON.stringify({ theme: ${JSON.stringify(THEME)} }),
    })
    return r.status
  })()`)
  console.log('  主题切换为', THEME, '→', status)
  await nav(`${BASE}/tasks`)
  await sleep(1000)
  const applied = await evalJs(`document.documentElement.getAttribute('data-theme') || 'system'`)
  console.log('  data-theme =', applied)
}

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
if (DETAIL === 'modal' || DETAIL === 'side') {
  /* localStorage 是**同源**的，必须先在这个源下写过一次才能生效。
     现在停在 /tasks，正好满足。写完要重新导航一次让模块重新初始化。 */
  await evalJs(`localStorage.setItem('tdc.detailLayout', ${JSON.stringify(DETAIL)})`)
  console.log('  详情呈现方式 =', DETAIL)
}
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
  // 顺手把关键布局量出来，截图看不出的东西（谁在 flex 居中、宽度多少）
  // 只能靠这些数字判断，光看图容易把「贴边」看成「居中」。
  const geo = await evalJs(`(() => {
    const slot = document.querySelector('.detail-slot')
    if (!slot) return 'no-slot'
    const panel = slot.querySelector('.panel')
    const r = panel?.getBoundingClientRect()
    return JSON.stringify({
      mode: slot.className,
      role: slot.getAttribute('role'),
      ariaModal: slot.getAttribute('aria-modal'),
      panel: r ? { x: Math.round(r.x), y: Math.round(r.y), w: Math.round(r.width), h: Math.round(r.height) } : null,
      bodyLocked: document.body.classList.contains('detail-modal-open'),
      scrim: !!slot.querySelector('.detail-scrim'),
      workCols: getComputedStyle(document.querySelector('.work')).gridTemplateColumns,
      toggleText: document.querySelector('.layout-toggle')?.textContent?.trim(),
    })
  })()`)
  console.log('  详情几何：', geo)
} else {
  console.log('  跳过详情截图：', opened)
}

if (PROBE) {
  const raw = await send('Runtime.evaluate', {
    expression: `(async () => { ${PROBE} })()`,
    awaitPromise: true,
    returnByValue: true,
  })
  const out = raw?.result?.result?.value
  if (out === undefined) {
    console.log('  probe 原始回包：', JSON.stringify(raw).slice(0, 600))
  } else {
    console.log('  probe =', typeof out === 'string' ? out : JSON.stringify(out, null, 2))
  }
}

if (errors.length) {
  console.log('页面异常：')
  for (const e of errors.slice(0, 5)) console.log('  !', e.split('\n')[0])
}

ws.close()
chrome.kill()
await sleep(300)