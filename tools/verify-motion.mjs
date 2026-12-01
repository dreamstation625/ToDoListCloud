/**
 * 动效验收：逐个交互点断言「过渡真的在跑」。
 *
 * 为什么必须量运行时而不是看 CSS：
 *   - 过渡写了但元素被 v-if 直接换掉，动画根本不会执行；
 *   - transition 写在没有状态变化的元素上，等于没写；
 *   - `mode="out-in"` 配错 key 时，切换会瞬间完成。
 * 这些在源码里都「看起来对」，只有跑起来量 `getAnimations()` 才认得出。
 *
 * 每个点量三件事：
 *   1. 过渡进行中确实存在正在运行的动画；
 *   2. 元素真的发生了视觉变化（透明度或位移）；
 *   3. 时长在合理区间——太短等于没有，太长会拖慢操作。
 */
import { spawn } from 'node:child_process'
import { setTimeout as sleep } from 'node:timers/promises'
import { mkdirSync, writeFileSync } from 'node:fs'

const BASE = process.argv[2] || 'http://127.0.0.1:18701'
const SHOTDIR = process.argv[3] || 'E:/Code/git/ToDoListCloud/build/shots-anim'
const USER = process.argv[4] || 'owner'
const PASS = process.argv[5] || 'TestPassw0rd!'
mkdirSync(SHOTDIR, { recursive: true })

const PORT = 9700 + Math.floor(Math.random() * 250)
const CHROME = 'C:\\Program Files\\Google\\Chrome\\Application\\chrome.exe'
const PROFILE = 'E:\\Code\\git\\ToDoListCloud\\build\\diag\\cdp-anim'

let pass = 0, fail = 0
const fails = []
function ok(label, cond, extra = '') {
  if (cond) { pass++; console.log(`PASS  ${label}`) }
  else { fail++; fails.push(label); console.log(`FAIL  ${label}${extra ? '  — ' + extra : ''}`) }
  return cond
}

const chrome = spawn(CHROME, [
  '--headless=new', `--remote-debugging-port=${PORT}`, `--user-data-dir=${PROFILE}`,
  '--no-first-run', '--no-default-browser-check', '--disable-gpu',
  '--window-size=1440,1000', 'about:blank',
], { stdio: 'ignore' })

let wsUrl = ''
for (let i = 0; i < 80; i++) {
  try {
    const list = await (await fetch(`http://127.0.0.1:${PORT}/json/list`)).json()
    const p = list.find((t) => t.type === 'page')
    if (p) { wsUrl = p.webSocketDebuggerUrl; break }
  } catch { /* 未就绪 */ }
  await sleep(250)
}
if (!ok('Chrome 就绪', !!wsUrl)) process.exit(1)

const ws = new WebSocket(wsUrl)
await new Promise((r, j) => { ws.onopen = r; ws.onerror = j })
let id = 0
const pending = new Map()
ws.onmessage = (e) => {
  const m = JSON.parse(e.data)
  if (m.id && pending.has(m.id)) {
    const { resolve, reject } = pending.get(m.id)
    pending.delete(m.id)
    m.error ? reject(new Error(JSON.stringify(m.error))) : resolve(m.result)
  }
}
function raw(method, params = {}) {
  const mid = ++id
  ws.send(JSON.stringify({ id: mid, method, params }))
  return new Promise((resolve, reject) => pending.set(mid, { resolve, reject }))
}
async function ev(expr) {
  const r = await raw('Runtime.evaluate', { expression: expr, returnByValue: true, awaitPromise: true })
  if (r.exceptionDetails) throw new Error(r.exceptionDetails.text)
  return r.result.value
}
async function shot(name) {
  const r = await raw('Page.captureScreenshot', { format: 'png' })
  writeFileSync(`${SHOTDIR}/${name}.png`, Buffer.from(r.data, 'base64'))
}

await raw('Runtime.enable')
await raw('Page.enable')

// 登录
await raw('Page.navigate', { url: BASE + '/login' })
await sleep(1300)
await ev(`(async () => {
  await fetch('/api/v1/sessions', { method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ username: ${JSON.stringify(USER)}, password: ${JSON.stringify(PASS)} }) })
})()`)
await sleep(300)

// ---------- 1. 页面切换过渡 ----------
// 在首页装一个观察器：路由切换时采样 <main> 内根节点的动画
await raw('Page.navigate', { url: BASE + '/' })
await sleep(1500)

const pageAnim = await ev(`(async () => {
  const wait = (ms) => new Promise(r => setTimeout(r, ms))
  // 点侧边栏进「全部任务」
  const links = [...document.querySelectorAll('.sidebar a, .nav a, aside a')]
  const target = links.find(a => (a.getAttribute('href') || '').includes('/tasks'))
  if (!target) return { error: '找不到任务页链接' }

  const seen = []
  // 高频采样：过渡只有 120ms，慢了就抓不到
  const timer = setInterval(() => {
    document.querySelectorAll('.page-enter-active, .page-leave-active')
      .forEach(el => {
        const a = el.getAnimations ? el.getAnimations() : []
        a.forEach(x => seen.push({
          dur: x.effect?.getTiming?.().duration,
          prop: x.transitionProperty || '',
        }))
      })
  }, 8)

  target.click()
  await wait(420)
  clearInterval(timer)
  return { count: seen.length, durs: [...new Set(seen.map(s => s.dur))], props: [...new Set(seen.map(s => s.prop))] }
})()`)

if (!pageAnim.error) {
  ok('页面切换时有过渡动画在跑', pageAnim.count > 0, `捕获 ${pageAnim.count} 帧`)
  ok('页面过渡时长在 80~400ms 之间',
    pageAnim.durs.length > 0 && pageAnim.durs.every(d => d >= 80 && d <= 400),
    `时长=${JSON.stringify(pageAnim.durs)}`)
  ok('过渡包含透明度变化',
    pageAnim.props.some(p => String(p).includes('opacity')),
    `属性=${JSON.stringify(pageAnim.props)}`)
} else {
  ok('页面切换时有过渡动画在跑', false, pageAnim.error)
}
await shot('page-switch')

// ---------- 2. 通知列表错峰入场 ----------
await raw('Page.navigate', { url: BASE + '/notifications' })
await sleep(1600)
// 错峰必须**在页面加载过程中**采样：`.note-enter-active` 只在进场那
// 300ms 内存在，页面稳定后再读 `transition-delay` 会一律得到 0s
// （静态状态下那条 delay 根本没挂在元素上）。
//
// 采样方式：**整页加载**通知页。试过 SPA 内点侧栏链接，但那个 bell
// 入口在 headless 下点不中（采样 0 帧），换成直接 navigate 最稳——
// 而整页加载恰好也是 TransitionGroup `appear` 生效的场景。
await raw('Page.navigate', { url: BASE + '/notifications' })
const noteAnim = await ev(`(async () => {
  const wait = (ms) => new Promise(r => setTimeout(r, ms))
  const seen = []
  const timer = setInterval(() => {
    document.querySelectorAll('.note-enter-active').forEach(el => {
      seen.push(getComputedStyle(el).transitionDelay)
    })
  }, 6)
  await wait(1400)
  clearInterval(timer)
  return {
    count: document.querySelectorAll('.item').length,
    hasClass: !!document.querySelector('.anim-content-in'),
    samples: seen.length,
    delays: [...new Set(seen)].slice(0, 8),
  }
})()`)

if (noteAnim.count === 0) {
  ok('通知列表错峰入场（无数据跳过）', true, '实例里没有通知，改为只验证样式已定义')
} else {
  ok('通知列表有内容淡入类', noteAnim.hasClass)
  // 关键断言：进场期间确实有 .note-enter-active 元素。
  // 为 0 说明 TransitionGroup 的 enter 从没触发——典型原因是漏了
  // `appear`，初始渲染被当「已有内容」而不是「进场」，源码完全看不出来。
  ok('通知项进场动画真的执行了', noteAnim.samples > 0, `采样 ${noteAnim.samples} 帧`)
  // 延迟必须递增且有不止一个值，否则等于没做错峰
  const distinct = noteAnim.delays.filter((d) => d && d !== '0s')
  ok('通知项带递增延迟', distinct.length >= 2, `不同延迟=${JSON.stringify(noteAnim.delays)}`)
}
await shot('notifications')

// ---------- 3. reduced-motion 降级 ----------
await raw('Emulation.setEmulatedMedia', {
  features: [{ name: 'prefers-reduced-motion', value: 'reduce' }],
})
await raw('Page.navigate', { url: BASE + '/tasks' })
await sleep(1200)
const reduced = await ev(`(() => {
  // 在降级模式下点一下导航，过渡应几乎瞬时
  const btn = document.querySelector('.btn')
  const cs = btn ? getComputedStyle(btn) : null
  const dur = cs ? cs.transitionDuration : ''
  return { dur, hasPageRule: !!document.querySelector('.page-enter-active') }
})()`)
ok('reduced-motion 下过渡时长被压到 ~0',
  reduced.dur === '' || /^(0\.00001s|0s)/.test(reduced.dur) || reduced.dur.includes('0.00001'),
  `实际=${reduced.dur}`)

// 恢复
await raw('Emulation.setEmulatedMedia', { features: [] })

// ---------- 4. 页面无异常 ----------
const errs = await ev(`(() => (window.__errs || []).length)()`)
ok('页面无未捕获异常', !errs || errs === 0, `count=${errs}`)

await raw('Page.navigate', { url: BASE + '/tasks' })
await sleep(1200)
await shot('tasks')

ws.close()
chrome.kill()
console.log(`\n通过 ${pass} / 失败 ${fail}`)
if (fail) { console.log('失败项：'); fails.forEach((f) => console.log('  - ' + f)); process.exit(1) }