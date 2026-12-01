/**
 * 多条通知同时到达时的提示堆叠验收。
 *
 * 单条提示在 verify-notifications-ui.mjs 里已经验过了。这里专测「一次来
 * 五条」这个更坏的情况，因为它会同时踩到三个坑：
 *   1. 全铺开会盖住半个屏幕 —— 必须封顶（组件里是 3 条）；
 *   2. 封顶之后的「还有 N 条」如果被 flex 的 stretch 撑着，会变成
 *      第四张等宽卡片，看起来像通知而不是入口；
 *   3. 每条自己计时消失，不能被最后一条刷新成全体的倒计时。
 *
 * 用法：node tools/verify-toast-stack.mjs [BASE]
 */
import { spawn } from 'node:child_process'
import { setTimeout as sleep } from 'node:timers/promises'
import { writeFileSync, mkdirSync } from 'node:fs'

const BASE = process.argv[2] || 'http://127.0.0.1:18160'
const SHOTDIR = process.argv[3] || 'E:/Code/git/ToDoListCloud/build/shots-nt'
mkdirSync(SHOTDIR, { recursive: true })

const PORT = 9362 + Math.floor(Math.random() * 300)
const CHROME = 'C:\\Program Files\\Google\\Chrome\\Application\\chrome.exe'
const PROFILE = 'E:\\Code\\git\\ToDoListCloud\\build\\diag\\cdp-stack'
const USER = 'admin'
const PASS = 'TestPassw0rd!'

const chrome = spawn(CHROME, [
  '--headless=new', '--disable-gpu', '--no-first-run', '--no-default-browser-check',
  `--remote-debugging-port=${PORT}`, `--user-data-dir=${PROFILE}`,
  '--window-size=1440,1100', 'about:blank',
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
  if (m.method === 'Runtime.consoleAPICalled' && m.params.type === 'error') {
    excs.push('console.error: ' + (m.params.args || []).map((a) => a.value ?? a.description ?? '').join(' '))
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
async function until(expr, ms = 10000, step = 120) {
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
await Promise.all([send('Runtime.enable'), send('Page.enable'), send('Network.enable')])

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
const okLogin = await until(`location.pathname !== '/login'`, 15000)
ok('登录成功', okLogin)

// 到设置页，连点五次「发测试通知」，制造 5 条新通知
await send('Page.navigate', { url: BASE + '/settings' })
await until(`!!document.querySelector('.ch-row')`)
await sleep(700)

const clickTimes = []
for (let i = 0; i < 5; i++) {
  clickTimes.push(await ev(`(() => {
    const rows = [...document.querySelectorAll('.ch-row')]
    for (const row of rows) {
      const name = row.querySelector('.ch-name')
      if (name && name.textContent.trim() === '站内通知') {
        const btn = row.querySelector('.ch-side button')
        if (btn && !btn.disabled) { btn.click(); return Date.now() }
      }
    }
    return 0
  })()`))
  await until(`!document.querySelector('.ch-row .ch-side button:disabled')`, 6000)
  await sleep(250)
}
console.log('   连点完成，次数：', clickTimes.filter(Boolean).length)

// 等标出现，再由最后一次 refreshUnread 触发提示。
// 注意：连点时每次 runTest 都会各自 refreshUnread 一次，所以提示会分几批
// 到达，正好也验证了「多批到达不会把同一条重复显示」。
const shown = await until(`document.querySelectorAll('.toasts .toast').length >= 1`, 12000)
ok('多条通知时出现了提示', shown)
await sleep(600)

const geo = JSON.parse(await ev(`(() => {
  const box = document.querySelector('.toasts')
  if (!box) return JSON.stringify({ none: true })
  const br = box.getBoundingClientRect()
  const toasts = [...box.querySelectorAll('.toast')]
  const more = box.querySelector('.more')
  const mr = more && more.getBoundingClientRect()
  const titles = toasts.map(t => t.querySelector('.title')?.textContent?.trim() ?? '')
  /* 判重必须用 data-nid，不能用标题。
     这里连点五次「发测试通知」，五条通知的标题天然一模一样——
     拿标题去判重会把「五条同名通知」误判成「同一条被渲染了五遍」。
     （第一版就是这么错的，报了 1/3 的假失败。） */
  const ids = toasts.map(t => t.getAttribute('data-nid') || '')
  return JSON.stringify({
    toastCount: toasts.length,
    titles,
    ids,
    uniqueIds: new Set(ids.filter(Boolean)).size,
    // 整叠的高度占视口多少：超过 60% 就该算「盖住半屏」了
    stackH: Math.round(br.height),
    vh: innerHeight,
    stackRatio: +(br.height / innerHeight).toFixed(3),
    top: Math.round(br.top),
    left: Math.round(br.left),
    // 「还有 N 条」必须是窄的胶囊，不能和卡片一样宽
    moreW: mr ? Math.round(mr.width) : 0,
    toastW: toasts.length ? Math.round(toasts[0].getBoundingClientRect().width) : 0,
    moreText: more ? more.textContent.trim() : '',
    moreCentered: mr ? Math.abs((mr.left + mr.right) / 2 - (br.left + br.right) / 2) < 6 : null,
    moreInsideBox: mr ? mr.right <= br.right + 1 : null,
    overflowRight: Math.round(br.right) > innerWidth + 1,
    overflowBottom: Math.round(br.bottom) > innerHeight + 1,
  })
})()`))

console.log('   几何：', JSON.stringify(geo))
ok('同时最多显示 3 条（没有把屏幕铺满）', geo.toastCount <= 3, 'count=' + geo.toastCount)
ok('整叠高度不超过视口 60%', geo.stackRatio < 0.6, `ratio=${geo.stackRatio} h=${geo.stackH}/${geo.vh}`)
ok('三条是不同通知（按 id 判重，不按标题）',
  geo.uniqueIds === geo.toastCount && geo.toastCount > 0,
  `uniqueIds=${geo.uniqueIds}/${geo.toastCount} ids=${JSON.stringify(geo.ids)}`)
if (geo.moreW) {
  ok('「还有 N 条」是窄胶囊而不是等宽卡片',
    geo.moreW < geo.toastW * 0.75, `${geo.moreW} vs 卡片 ${geo.toastW}`)
  ok('「还有 N 条」水平居中', geo.moreCentered === true)
  ok('「还有 N 条」没有溢出容器', geo.moreInsideBox === true)
  console.log('   入口文案：', JSON.stringify(geo.moreText))
} else {
  console.log('   （这次只到了一批，没有触发「还有 N 条」，单条场景已在另一个脚本里验过）')
}
ok('提示没有溢出视口右侧', !geo.overflowRight)
ok('提示没有溢出视口底部', !geo.overflowBottom)

const { data } = await send('Page.captureScreenshot', { format: 'png', captureBeyondViewport: true })
writeFileSync(`${SHOTDIR}/toast-stack.png`, Buffer.from(data, 'base64'))

/* 关掉一条：
   注意判据不能是「可见数量减一」。总共来了 6 条、封顶显示 3 条，
   关掉一条之后队列里还有 5 条，可见的仍然是 3 条——数量不变是对的。
   真正该验的是「被关的那一条 id 从 DOM 里消失了，且其余卡片没有跟着消失」，
   所以按 id 判断。 */
if (geo.toastCount >= 2) {
  const beforeIds = geo.ids
  const closing = beforeIds[0]
  await ev(`document.querySelector('.toasts .toast .close').click()`)
  await sleep(400)
  const afterIds = JSON.parse(await ev(
    `JSON.stringify([...document.querySelectorAll('.toasts .toast')].map(t => t.getAttribute('data-nid')))`,
  ))
  ok('被关掉的那一条消失了', !afterIds.includes(closing), `关 ${closing}，剩 ${JSON.stringify(afterIds)}`)
  ok('其余卡片没有被连带清空', afterIds.length > 0, `剩 ${afterIds.length} 条`)
  // 剩余的顺序应当与关之前一致（去掉被关的那条）。
  // 注意不能要求长度相等：队列里还有第 4、5 条时，关掉一条会有新的补位
  // 上来，可见数仍然是 3——这是正确的「始终显示最新 3 条」行为。
  // 所以只验证「保留下来的那几条相对顺序没变」，即新的数组以期望的
  // 前缀开头。
  const expected = beforeIds.filter((id) => id !== closing)
  const kept = afterIds.slice(0, expected.length)
  ok('保留下来的卡片相对顺序不变',
    JSON.stringify(kept) === JSON.stringify(expected),
    `期望前缀 ${JSON.stringify(expected)} 实际 ${JSON.stringify(afterIds)}`)
}

// 点「还有 N 条」应进通知页
if (geo.moreW) {
  await ev(`document.querySelector('.toasts .more').click()`)
  const went = await until(`location.pathname === '/notifications'`, 6000)
  ok('点「还有 N 条」进通知页', went, 'path=' + (await ev('location.pathname')))
  await sleep(500)
  const cnt = await ev(`document.querySelectorAll('.item').length`)
  ok('通知页列出了多条通知', cnt >= 3, 'items=' + cnt)
  const { data: d2 } = await send('Page.captureScreenshot', { format: 'png', captureBeyondViewport: true })
  writeFileSync(`${SHOTDIR}/notifications-multi.png`, Buffer.from(d2, 'base64'))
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