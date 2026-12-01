/**
 * 版本信息弹窗的验收：宽度 + 发行说明表格渲染。
 *
 * 起这个脚本的直接原因：用户在截图里看到 440px 的弹窗把
 * 「| 文件 | 说明 | --- |」压成了一团流水字。这里要证明两件事：
 *
 *   1. 弹窗真的变宽了（量实际像素，不看 CSS 写了什么）；
 *   2. 表格真的渲染成 <table>，而不是把竖线原样拼进段落。
 *
 * 第 2 点尤其需要量 DOM：解析器改了但模板没接，界面看起来
 * 「有点变化」却仍然不是表格，只看截图容易骗过自己。
 *
 * 上游检查没法在本地造，原因值得记一笔：**检查是服务端发起的**
 * （`internal/update` 自己抓 GitHub），不是浏览器发出的。所以用
 * CDP 的 Fetch 域拦截 `api.github.com` 完全没用——那条请求根本不
 * 经过浏览器。正确做法是拦前端自己的 `/api/v1/update`，直接喂一份
 * 「有新版本」的响应。
 */
import { spawn } from 'node:child_process'
import { setTimeout as sleep } from 'node:timers/promises'
import { mkdirSync, writeFileSync } from 'node:fs'

const BASE = process.argv[2] || 'http://127.0.0.1:18501'
const SHOTDIR = process.argv[3] || 'E:/Code/git/ToDoListCloud/build/shots-panel'
// 账号可传，默认 admin（产品默认值）。写死过一次，结果拿 owner 实例
// 跑时全项失败，只看输出很难想到是账号对不上。
const USER = process.argv[4] || 'admin'
const PASS = process.argv[5] || 'TestPassw0rd!'
mkdirSync(SHOTDIR, { recursive: true })

const PORT = 9500 + Math.floor(Math.random() * 400)
const CHROME = 'C:\\Program Files\\Google\\Chrome\\Application\\chrome.exe'
const PROFILE = 'E:\\Code\\git\\ToDoListCloud\\build\\diag\\cdp-panel'

let pass = 0, fail = 0
const fails = []
function ok(label, cond, extra = '') {
  if (cond) { pass++; console.log(`PASS  ${label}`) }
  else { fail++; fails.push(label); console.log(`FAIL  ${label}${extra ? '  — ' + extra : ''}`) }
  return cond
}

// 与真实 v1.1.1 同构的发行说明（含表格），用来驱动「有新版本」状态
const NOTES = `自 \`v1.1.0\` 以来的变更：

- docs: README 补配置说明，讲清 config.env.example 怎么用 (\`b5e2453\`)
- feat: 用户名默认 admin，三个建号入口统一 (\`00d57c4\`)
- feat: 账号可在首次启动时于页面设置，或由环境变量创建 (\`fefae6f\`)

## 交付物

| 文件 | 说明 |
| --- | --- |
| \`todolistcloud-v1.1.1-windows-amd64.zip\` | Windows x64 发行包 |
| \`todolistcloud-v1.1.1-linux-amd64.tar.gz\` | Linux x64 发行包 |
| \`SHA256SUMS.txt\` | 两个压缩包的校验值 |

每个压缩包里都有：服务二进制（前端已嵌入，单文件即可运行）、
\`config.env.example\`（全部配置项与说明）、\`openapi.yaml\`（API 规范）。`

// 前端 `/api/v1/update` 的响应。字段名对齐 stores/update.ts 里的 UpdateInfo。
const UPDATE_RESPONSE = {
  status: 'update',
  available: true,
  current: 'v0.9.9',
  latest: 'v1.1.1',
  releasesUrl: 'https://github.com/dreamstation625/ToDoListCloud/releases/tag/v1.1.1',
  checkedAt: '2026-12-01T04:46:00Z',
  publishedAt: '2026-12-01T04:46:00Z',
  notes: NOTES,
  assets: [
    { name: 'SHA256SUMS.txt', size: 215, url: 'https://example.com/a' },
    { name: 'todolistcloud-v1.1.1-linux-amd64.tar.gz', size: 7610185, url: 'https://example.com/b' },
    { name: 'todolistcloud-v1.1.1-windows-amd64.zip', size: 7710000, url: 'https://example.com/c' },
  ],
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
async function until(expr, ms = 10000) {
  const t0 = Date.now()
  while (Date.now() - t0 < ms) {
    if (await ev(expr)) return true
    await sleep(150)
  }
  return false
}
async function shot(name) {
  const r = await raw('Page.captureScreenshot', { format: 'png' })
  writeFileSync(`${SHOTDIR}/${name}.png`, Buffer.from(r.data, 'base64'))
}

await raw('Runtime.enable')
await raw('Page.enable')

// 登录
await raw('Page.navigate', { url: BASE + '/login' })
await sleep(1200)
await ev(`(async () => {
  const r = await fetch('/api/v1/sessions', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ username: ${JSON.stringify(USER)}, password: ${JSON.stringify(PASS)} }),
  })
  return r.status
})()`)
await sleep(400)

// 注册一段「新文档创建时立刻执行」的脚本：把这个页面对
// /api/v1/update 的请求换成构造的响应。
//
// 三个必须踩准的点：
//
// 1. **更新检查由服务端发起**，本机没外网出口时它直接返回 unavailable，
//    浏览器拦不到那条出站请求。所以要从前端这一跳接管。
//
// 2. **必须在文档创建时就装上**，不能在导航后 evaluate。store 里
//    `loaded` 一旦置真就不再查（一个会话只查一次），等页面加载完再
//    改 fetch 已经晚了——那次请求早就拿到 unavailable 了。
//
// 3. 用 addScriptToEvaluateOnNewDocument 而不是 evaluate，前者在
//    每次导航的新文档里都生效。
await raw('Page.addScriptToEvaluateOnNewDocument', {
  source: `
    (() => {
      const payload = ${JSON.stringify(UPDATE_RESPONSE)};
      const orig = window.fetch;
      window.fetch = function (input, init) {
        const url = typeof input === 'string' ? input : (input && input.url) || '';
        if (url.indexOf('/api/v1/update') !== -1) {
          return Promise.resolve(new Response(JSON.stringify(payload), {
            status: 200,
            headers: { 'Content-Type': 'application/json' },
          }));
        }
        return orig.apply(this, arguments);
      };
    })();
  `,
})

// 打开首页（此后 store 的第一次检查就会拿到注入的响应）
await raw('Page.navigate', { url: BASE + '/' })
await sleep(1600)

const opened = await until(`!!document.querySelector('.version-btn, .version, [title*="版本"]')`, 8000)
ok('找到版本号入口', opened)

await ev(`(() => {
  const b = document.querySelector('.version-btn') || document.querySelector('.version')
  if (b) b.click()
})()`)
await sleep(2000)

const state = await ev(`(() => {
  const panel = document.querySelector('.update-panel')
  if (!panel) return { found: false }
  const r = panel.getBoundingClientRect()
  const wrap = document.querySelector('.md-table-wrap')
  const table = document.querySelector('.md-table')
  return {
    found: true,
    width: Math.round(r.width),
    height: Math.round(r.height),
    vw: window.innerWidth,
    vh: window.innerHeight,
    hasTableWrap: !!wrap,
    hasTable: !!table,
    thCount: document.querySelectorAll('.md-table th').length,
    tdCount: document.querySelectorAll('.md-table td').length,
    // 流水字判据：段落里若出现连续的 "| xxx | yyy |" 说明没被解析成表格
    pipeInPara: [...document.querySelectorAll('.md-p')].some((p) => /\\|.*\\|/.test(p.textContent || '')),
    notesText: (document.querySelector('.notes-scroll')?.textContent || '').slice(0, 120),
  }
})()`)

ok('弹窗出现', state.found)
// 宽度 640：为的是让「长文件名 + 说明」这类两列表格不频繁折行。
  // 上界放到 700 仍留一道闸——防的是「某个改动把弹窗拉成满屏」，
  // 不是钉死一个具体像素（这条断言已经跟着 440→560→640 改过两次）。
  ok('弹窗宽度已加宽到 ≥ 620', state.width >= 620, `实际 ${state.width}px`)
  ok('弹窗宽度未超过 700（不失控）', state.width <= 700, `实际 ${state.width}px`)
  // 高度方向：速览窗不该占掉大半个屏幕。这个断言是新加的——
  // 之前只量宽不量高，弹窗长到 85% 屏高也没人拦。
  ok('弹窗高度不超过视口的 78%', state.height / state.vh <= 0.78,
    `高=${state.height} 视口=${state.vh} 占比=${Math.round(state.height / state.vh * 100)}%`)
// 先确认发行说明区域真的有内容。没有的话，下面几条表格断言失败的原因
// 是「拦截没生效」而不是「表格没渲染」——两者修法完全不同。
ok('发行说明区域有内容', (state.notesText || '').length > 20,
  `notes 前 120 字=「${state.notesText}」`)
ok('表格容器存在', state.hasTableWrap)
ok('渲染成真正的 <table>', state.hasTable)
ok('表头 2 列', state.thCount === 2, `实际 ${state.thCount}`)
ok('表格主体 6 个单元格（3 行 x 2 列）', state.tdCount === 6, `实际 ${state.tdCount}`)
ok('段落里没有残留竖线流水字', !state.pipeInPara)

await shot('panel-1440')

// 窄屏：弹窗不能溢出
await raw('Emulation.setDeviceMetricsOverride', { width: 390, height: 844, deviceScaleFactor: 2, mobile: true })
await sleep(600)
const narrow = await ev(`(() => {
  const p = document.querySelector('.update-panel')
  const r = p ? p.getBoundingClientRect() : null
  return {
    hScroll: document.documentElement.scrollWidth > document.documentElement.clientWidth + 1,
    width: r ? Math.round(r.width) : 0,
    vw: window.innerWidth,
  }
})()`)
ok('窄屏无横向溢出', !narrow.hScroll)
ok('窄屏弹窗不超出视口', narrow.width <= narrow.vw, `${narrow.width} vs ${narrow.vw}`)
await shot('panel-390')

ws.close()
chrome.kill()
console.log(`\n通过 ${pass} / 失败 ${fail}`)
if (fail) { console.log('失败项：'); fails.forEach((f) => console.log('  - ' + f)); process.exit(1) }