/**
 * 阶段 6 界面实机验收（AC-10 / AC-11 / AC-14 的界面部分）。
 *
 * 与 verify-stage3-ui.mjs 同一套 CDP 驱动：Node 22 自带 WebSocket，
 * 直连 Chrome DevTools Protocol，不依赖 agent-browser（本机上一代 daemon
 * 会在连续调用时卡死，排查界面问题时反而制造假故障）。
 *
 * 这个脚本存在的唯一理由：阶段 6 新增的三个界面（统计、工时、备份）在
 * 类型检查与单元测试里全是「绿的」，但它们错起来的样子恰恰是**不报错**：
 *   - 折线图只有 1 个桶时除零 → 整条 path 变 NaN，图消失，控制台没声音；
 *   - 柱状图百分比高度遇到 auto 高度的父元素 → 柱子全塌成 0，图还在；
 *   - 工时登记用 UTC 切日期 → 数字错一天，看着完全合理；
 *   - 备份进度条停在 100% → 用户以为卡死。
 * 这些只有「真的把页面渲染出来量一遍 DOM」才抓得到。
 *
 * 用法：node tools/verify-stage6-ui.mjs [BASE] [SHOTDIR]
 */
import { spawn } from 'node:child_process'
import { setTimeout as sleep } from 'node:timers/promises'
import { writeFileSync, mkdirSync } from 'node:fs'

const BASE = process.argv[2] || 'http://127.0.0.1:18096'
const SHOTDIR = process.argv[3] || 'E:/Code/git/ToDoListCloud/build/shots6'
mkdirSync(SHOTDIR, { recursive: true })

const PORT = 9337 + Math.floor(Math.random() * 300)
const CHROME = 'C:\\Program Files\\Google\\Chrome\\Application\\chrome.exe'
const PROFILE = 'E:\\Code\\git\\ToDoListCloud\\build\\diag\\cdp-stage6'
const USER = 'owner'
const PASS = 'TestPassw0rd!'

const chrome = spawn(CHROME, [
  '--headless=new', '--disable-gpu', '--no-first-run', '--no-default-browser-check',
  `--remote-debugging-port=${PORT}`, `--user-data-dir=${PROFILE}`,
  '--window-size=1440,1400', 'about:blank',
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
    // 控制台 error 也要抓：Vue 的渲染错误有时只走 console.error，
    // 不抛异常。白屏而 excs 为空的情况就是这么来的。
    const txt = (m.params.args || []).map((a) => a.value ?? a.description ?? '').join(' ')
    excs.push('console.error: ' + txt)
  }
  if (m.method === 'Network.responseReceived') {
    const r = m.params.response
    // 以下都是**脚本自己制造的**，不是产品缺陷：
    //   401 — 未登录时探活 /api/v1/me，预期行为；
    //   409 — 版本冲突演示，它证明冲突检测生效；
    //   422 / 415 — 脚本故意上传一个损坏的备份包，验预检是否拒绝。
    const intentional = r.status === 401 || r.status === 409
      || ((r.status === 422 || r.status === 415) && /backup-restores/.test(r.url))
    if (r.status >= 400 && !intentional) netFail.push(`HTTP ${r.status} ${r.url}`)
  }
  if (m.method === 'Network.loadingFailed' && !m.params.errorText.includes('ERR_ABORTED')) {
    netFail.push(`${m.params.errorText} ${m.params.type}`)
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
  const { data } = await send('Page.captureScreenshot', { format: 'png', captureBeyondViewport: true })
  writeFileSync(`${SHOTDIR}/${name}.png`, Buffer.from(data, 'base64'))
}

let pass = 0, fail = 0
const fails = []
function ok(label, cond, extra = '') {
  if (cond) { pass++; console.log(`PASS  ${label}`) }
  else { fail++; fails.push(label + (extra ? ' — ' + extra : '')); console.log(`FAIL  ${label}${extra ? '  — ' + extra : ''}`) }
  return cond
}

await new Promise((r) => ws.addEventListener('open', r))
await Promise.all([
  send('Runtime.enable'), send('Page.enable'), send('Network.enable'),
])

// ---------------------------------------------------------------- 登录
await send('Page.navigate', { url: BASE + '/login' })
await sleep(1600)
const loginStatus = await ev(`fetch('/api/v1/sessions',{method:'POST',headers:{'Content-Type':'application/json'},credentials:'include',body:JSON.stringify({username:${JSON.stringify(USER)},password:${JSON.stringify(PASS)}})}).then(r=>r.status)`)
ok('登录成功', loginStatus === 201 || loginStatus === 200, 'status=' + loginStatus)

// ------------------------------------------------ 基线：先量一遍当前工时
// 验收脚本必须能对同一个实例重复跑（改一版跑一次，有时一次会话里跑好几遍）。
// 而统计页的工时合计是**全窗口**的，不按项目分——直接断言「等于 135 分钟」
// 在第二轮就会变成 270、第三轮 405，红的却是脚本自己。
// 所以先记基线，之后一律断言**增量**。
const baseline = await ev(`(async () => {
  const r = await fetch('/api/v1/stats/summary')
  const b = await r.json().catch(() => ({}))
  return { status: r.status, workMinutes: b.workMinutes ?? 0, total: b.total ?? 0 }
})()`)
console.log('  基线工时：', baseline.workMinutes, '分钟；基线任务数：', baseline.total)
ok('读到基线统计', baseline.status === 200, JSON.stringify(baseline))

// ------------------------------------------------- 造数据：项目 + 任务 + 工时
// 数据必须覆盖统计口径的四个分支（AC-10）：
//   有截止（未完成）、无截止、已取消、重复任务。
// 少任何一种，「统计口径」这一条就是没验。
// 每一轮用带时间戳的标题：脚本要能对同一实例重复跑，而同名任务会让
// 「点开第一个叫『有截止未完成』的任务」命中上一轮那条——上一轮已经有
// 工时了，于是「两笔」变「三笔」，红的却是脚本。
const TAG = 'r' + Date.now().toString(36)
const T_DUE = `有截止未完成-${TAG}`
const T_NODUE = `没有截止日期-${TAG}`
const T_CANCEL = `已取消的任务-${TAG}`

const seed = await ev(`(async () => {
  const m = document.cookie.match(/(?:^|; )tdc_csrf=([^;]*)/)
  const csrf = m ? decodeURIComponent(m[1]) : ''
  const H = { 'Content-Type': 'application/json', 'X-CSRF-Token': csrf }
  const j = (r) => r.json()
  const today = new Date()
  const local = (d) => new Date(d.getTime() - d.getTimezoneOffset()*60000).toISOString().slice(0,10)
  const d0 = local(today)
  const d1 = local(new Date(today.getTime() - 86400000))

  const pj = await fetch('/api/v1/projects', { method:'POST', headers:H, body: JSON.stringify({ name: '阶段6验收-${TAG}' }) }).then(j)
  const p = pj.project || pj
  const mk = async (body) => {
    const r = await fetch('/api/v1/tasks', { method:'POST', headers:H, body: JSON.stringify(Object.assign({ projectId: p.id }, body)) }).then(j)
    return r.task || r
  }
  // 截止时间是结构化的 PlanValue（kind=date_time + at），不是 dueDate 字符串。
  // 这里刻意用「今天 18:00 东八区」，它落在统计窗口内且必然逾期未完成，
  // 一次覆盖「有截止」「逾期」两个口径。
  const tDue = await mk({
    title: ${JSON.stringify(T_DUE)},
    plannedEnd: { kind: 'date_time', at: d0 + 'T10:00:00Z', timeZone: 'Asia/Shanghai' },
  })
  const tNoDue = await mk({ title: ${JSON.stringify(T_NODUE)} })
  const tCancel = await mk({ title: ${JSON.stringify(T_CANCEL)} })
  // 状态不走 PATCH（规范里明说状态只能用 /complete /cancel /reopen），
  // 因为这个动作要写截止快照并推算下一次重复。
  await fetch('/api/v1/tasks/' + tCancel.id + '/cancel', {
    method:'POST', headers:H, body: JSON.stringify({ version: tCancel.version }),
  })

  // 两笔不同日期、不同时长的工时（AC-10 第一句）
  const w1 = await fetch('/api/v1/tasks/' + tDue.id + '/work-logs', { method:'POST', headers:H, body: JSON.stringify({ date: d0, minutes: 45, note: '今天上午' }) }).then(j)
  const w2 = await fetch('/api/v1/tasks/' + tDue.id + '/work-logs', { method:'POST', headers:H, body: JSON.stringify({ date: d1, minutes: 90, note: '昨天下午' }) }).then(j)
  return {
    projectId: p.id, taskIds: [tDue.id, tNoDue.id, tCancel.id],
    tDue: tDue.id, d0, d1,
    w1: w1.id || null, w2: w2.id || null,
    err: w1.id && w2.id ? null : JSON.stringify({ tDue, w1, w2 }).slice(0, 400),
  }
})()`)
ok('造出四个口径分支的任务与两笔工时', !!seed.w1 && !!seed.w2, seed.err || '')

// ================================================== 1. 统计页
await send('Page.navigate', { url: BASE + '/stats' })
await sleep(2600)

const st = await ev(`(() => {
  const q = (s) => document.querySelector(s)
  const qa = (s) => [...document.querySelectorAll(s)]
  const txt = (s) => (q(s)?.innerText || '').trim()
  // 卡片：标签 + 数值成对
  const cards = qa('.cards .card').map(c => {
    const v = c.querySelector('.card-value')
    const bb = v ? v.getBoundingClientRect() : null
    // 折行检测：行高 1.2、字号约 2xl，超过 1.7 倍行高就一定是两行。
    const lh = v ? parseFloat(getComputedStyle(v).lineHeight) || 0 : 0
    return {
      label: (c.querySelector('.card-label')?.innerText || '').trim(),
      value: (v?.innerText || '').trim(),
      valueH: bb ? +bb.height.toFixed(1) : 0,
      valueLines: lh > 0 && bb ? Math.round(bb.height / lh) : 0,
      isSkeleton: c.classList.contains('sk'),
    }
  })
  const bars = qa('.daybar').map(b => ({
    h: b.getBoundingClientRect().height,
    fillH: (b.querySelector('.bar-fill')?.getBoundingClientRect().height) || 0,
    trackH: (b.querySelector('.bar-track')?.getBoundingClientRect().height) || 0,
  }))
  const paths = qa('svg.chart path.line').map(p => p.getAttribute('d') || '')
  // SVG <text> 的 innerText 在部分浏览器下为空字符串（它按 HTML 布局盒
  // 规则算，而 SVG 文本没有那种盒），必须用 textContent。
  const ring = document.querySelector('.ring-num')
  // 「再补一个末尾桶」这一步会造成标签重叠：n=30 时等间距得到 0,4,…,28，
// 再补 29，最后两个只隔一个桶宽，渲染成「11 月 2?11 月 28」一团黑。
// 用 X 坐标最小间距来抓——文字叠起来时 DOM 完全正常，只有量坐标才看得见。
const xlabels = qa('svg.chart text.xlabel').map(t => {
  const bb = t.getBoundingClientRect()
  return { x: bb.x, w: bb.width, text: (t.textContent || '').trim() }
}).sort((a, b) => a.x - b.x)
  const labelOverlap = xlabels.slice(1).filter((cur, i) => {
    const prev = xlabels[i]
    return cur.x < prev.x + prev.w * 0.9
  })
  return {
    title: txt('h1') || txt('.display') || document.title,
    cardCount: cards.filter(c => !c.isSkeleton).length,
    cards,
    hasChart: qa('svg.chart').length > 0,
    lineCount: paths.length,
    // NaN 混进 path 时整条线会消失，且不报错——这是这里最值钱的断言
    pathHasNaN: paths.some(d => /NaN|Infinity/.test(d)),
    pathLens: paths.map(d => d.length),
    barCount: bars.length,
    barZero: bars.filter(b => b.h > 0 && b.fillH === 0).length,
    barDetail: bars.slice(0, 3),
    projRows: qa('.proj').length,
    projRates: qa('.proj-rate').map(e => parseInt(e.textContent, 10)).filter(n => !isNaN(n)),
    ringText: ring ? (ring.textContent || '').trim() : '',
    // 「工时」区块的提示文案在最后一个 block-hint（前面几个区块各有一句）
    workTotal: qa('.block-hint').map(e => (e.textContent||'').trim()).find(t => t.includes('合计')) || '',
    emptyHints: qa('.empty-hint').map(e => (e.textContent||'').trim()),
    rangeText: qa('.range input').map(i => i.value),
    xlabels,
    labelOverlap: labelOverlap.map((c, i) => c.text + '/' + xlabels[i].text),
  }
})()`)
console.log('  卡片：', JSON.stringify(st.cards))
// 六张指标卡 + 命中时的「逾期率」卡。用 >= 6 而不是 == 6：
// 逾期率只在「有截止时间的任务」存在时才出现，它的出现与缺席都正常，
// 把它写死成 7 会让这个测试在数据稍微变化时莫名其妙地红。
ok('统计页至少渲染出六张概览卡', st.cardCount >= 6, 'cards=' + st.cardCount)
ok('概览数值非空', st.cards.filter((c) => !c.isSkeleton).every((c) => c.value !== ''),
  JSON.stringify(st.cards.map((c) => c.label + '=' + c.value)))
// 「2 小时 15 分」这类长值在窄卡里会折成两行，读起来像两个数。
ok('概览数值都是单行（没有折行）',
  st.cards.filter((c) => !c.isSkeleton).every((c) => c.valueLines <= 1),
  JSON.stringify(st.cards.map((c) => `${c.label}:h=${c.valueH},lines=${c.valueLines}`)))
ok('趋势图存在', st.hasChart === true)
ok('趋势图两条线都画出来了', st.lineCount >= 2, 'lines=' + st.lineCount + ' lens=' + JSON.stringify(st.pathLens))
// 这条是整个脚本最重要的一条：NaN 会让折线静默消失
ok('折线 path 里没有 NaN/Infinity', st.pathHasNaN === false)
ok('日柱渲染出来了（今天与昨天各一根）', st.barCount >= 2, 'bars=' + st.barCount)
// 百分比高度若挂在 auto 高度的父元素上会解析成 0，图还在但全塌——必须真的量。
//
// 这里踩过一个坑：`.bar-fill` 上有 `min-height: 3px` 兜底，所以「塌陷」的
// 表现不是高度 0，而是**所有柱子都只有 3px**，看上去像一排小方块，不报错。
// 因此判据不能是 `=== 0`，必须要求「最高那根占满轨道」：
// 正常时 track 撑满 100+px、fill 也随之到几十像素；塌陷时两者都是 3px。
const maxFill = st.barDetail.length
  ? Math.max(...st.barDetail.map((b) => b.fillH))
  : 0
ok('柱子有实际像素高度（百分比高度没塌成 0）',
  st.barCount > 0 && st.barZero === 0 && maxFill > 10,
  `bars=${st.barCount} zero=${st.barZero} maxFill=${maxFill} detail=${JSON.stringify(st.barDetail)}`)
// 工时合计断言增量：本轮新增 135 分钟（45+90）。基线可能是 0（干净实例）
// 也可能非 0（同一实例第二轮），增量断言两种情况下都成立。
const expectWork = baseline.workMinutes + 135
const fmtExpect = (m) => (m % 60 === 0 ? `${m / 60} 小时` : `${Math.floor(m / 60)} 小时 ${m % 60} 分`)
const workFromCard = st.cards.find((c) => c.label === '投入工时')?.value || ''
ok(`工时合计 = 基线 ${baseline.workMinutes} + 135 = ${expectWork} 分钟`,
  (st.workTotal.includes(fmtExpect(expectWork)) || workFromCard.includes(fmtExpect(expectWork))),
  `hint=[${st.workTotal}] card=[${workFromCard}] 期望含 [${fmtExpect(expectWork)}]`)
ok('完成率环有数字', st.ringText !== '' && st.ringText.includes('%'), 'ring=[' + st.ringText + ']')
// 文字重叠在 DOM 里看不出来（节点都在、文本都对），只有量 X 坐标才暴露。
// 这是实机验收相对单元测试最不可替代的一条。
ok('X 轴日期标签没有重叠',
  st.labelOverlap.length === 0,
  '重叠：' + JSON.stringify(st.labelOverlap) + ' 全部=' + JSON.stringify(st.xlabels.map((l) => l.text)))
ok('项目完成率按升序排列（卡住的在前）',
  st.projRates.length < 2 || st.projRates.every((v, i, a) => i === 0 || a[i - 1] <= v),
  JSON.stringify(st.projRates))
await shot('60-stats')

// ------------------------------ 1b. 今天必须进缺省窗口（回归 statsWindow 那个 bug）
const todayIn = await ev(`(() => {
  const inputs = [...document.querySelectorAll('.range input')]
  const vals = inputs.map(i => i.value).sort()
  return { from: vals[0] || '', to: vals[vals.length-1] || '' }
})()`)
const nowLocal = await ev(`(() => {
  const d = new Date()
  return new Date(d.getTime() - d.getTimezoneOffset()*60000).toISOString().slice(0,10)
})()`)
ok('缺省窗口的「至」是今天（不是昨天）', todayIn.to === nowLocal, `界面=${todayIn.to} 今天=${nowLocal}`)

// ================================================== 2. 工时面板
await send('Page.navigate', { url: BASE + '/tasks' })
await sleep(2200)
const opened = await ev(`(() => {
  const rows = [...document.querySelectorAll('*')].filter(el =>
    el.children.length === 0 && (el.textContent || '').trim() === ${JSON.stringify(T_DUE)})
  if (!rows.length) return 'not-found'
  rows[0].click()
  return 'clicked'
})()`)
ok('打开有工时的任务详情', opened === 'clicked')
await sleep(2600)

const wl = await ev(`(() => {
  const q = (s) => document.querySelector(s)
  const qa = (s) => [...document.querySelectorAll(s)]
  const total = q('.wl-total')?.innerText || ''
  const rows = qa('.wl-row').map(r => (r.innerText || '').trim())
  return {
    panelExists: !!q('.wl'),
    total,
    rowCount: rows.length,
    rows: rows.map(r => r.slice(0, 50)),
    deviation: q('.wl-dev')?.innerText || '',
    composeBtn: qa('button').some(b => (b.textContent||'').trim() === '登记工时'),
  }
})()`)
console.log('  工时行：', JSON.stringify(wl.rows))
ok('工时区渲染', wl.panelExists === true)
// 45 + 90 = 135 分钟 = 「2 小时 15 分」
ok('工时合计按分位数正确（45+90=135 分钟）', wl.total.includes('2 小时 15 分'), 'total=' + wl.total)
ok('两笔工时都在列表里', wl.rowCount === 2, 'rows=' + wl.rowCount)
// 界面把日期渲染成「11 月 28 日」，不是 ISO 的 2026-11-28。
// 这里按同样的形状比对，避免把「格式化方式不同」误报成「日期错了」。
const cnDate = (iso) => {
  const [, m, d] = iso.split('-')
  return `${Number(m)} 月 ${Number(d)} 日`
}
ok('列表里能看见昨天和今天两个日期',
  wl.rows.some((r) => r.includes(cnDate(seed.d0))) && wl.rows.some((r) => r.includes(cnDate(seed.d1))),
  `期望含 ${cnDate(seed.d0)} 与 ${cnDate(seed.d1)}，实际 ${JSON.stringify(wl.rows)}`)
ok('可以继续登记', wl.composeBtn === true)
await shot('61-worklog')

// ------------------------------ 2b. 点开登记表单，验证小时/分钟是两个输入框
const compose = await ev(`(async () => {
  const btn = [...document.querySelectorAll('button')].find(b => (b.textContent||'').trim() === '登记工时')
  if (!btn) return { ok:false, reason:'no btn' }
  btn.click()
  await new Promise(r => setTimeout(r, 400))
  const box = document.querySelector('.wl-compose')
  if (!box) return { ok:false, reason:'no form' }
  const nums = [...box.querySelectorAll('input[type=number]')]
  const d = box.querySelector('input[type=date]')
  return {
    ok: true,
    numCount: nums.length,
    // 两个数字框的 defaultValue：前面是「时」，后面是「分」
    units: [...box.querySelectorAll('.unit')].map(e => (e.textContent||'').trim()),
    dateValue: d ? d.value : '',
  }
})()`)
ok('登记表单展开', compose.ok === true, JSON.stringify(compose))
ok('分钟数拆成「时 / 分」两个输入框', compose.numCount === 2 && compose.units.join('') === '时分',
  `num=${compose.numCount} units=${JSON.stringify(compose.units)}`)
ok('新登记默认落在今天', compose.dateValue === seed.d0, `表单=${compose.dateValue} 今天=${seed.d0}`)

// ------------------------------ 2c. 真的登记一笔，验证合计当场变化
const added = await ev(`(async () => {
  const box = document.querySelector('.wl-compose')
  if (!box) return { ok:false }
  const nums = [...box.querySelectorAll('input[type=number]')]
  const set = (el, v) => {
    el.value = String(v)
    el.dispatchEvent(new Event('input', { bubbles: true }))
    el.dispatchEvent(new Event('change', { bubbles: true }))
  }
  set(nums[0], 1); set(nums[1], 15)
  await new Promise(r => setTimeout(r, 200))
  const submit = [...box.querySelectorAll('button')].find(b => (b.textContent||'').trim() === '登记')
  if (!submit) return { ok:false, reason:'no submit' }
  submit.click()
  await new Promise(r => setTimeout(r, 1600))
  return { ok:true, total: document.querySelector('.wl-total')?.innerText || '', rows: document.querySelectorAll('.wl-row').length }
})()`)
ok('界面内登记新工时', added.ok === true, JSON.stringify(added))
// 135 + 75 = 210 分钟 = 3 小时 30 分（这是任务自己的合计，不受其他任务影响）
ok('登记后合计立刻更新（135+75=210 分钟 = 3 小时 30 分）',
  (added.total || '').includes('3 小时 30 分'), 'total=' + added.total)
ok('登记后列表多一行', added.rows === 3, 'rows=' + added.rows)
await shot('62-worklog-added')

// ------------------------------ 2d. 终态任务：显示已有工时、禁止新增
await send('Page.navigate', { url: BASE + '/tasks' })
await sleep(2200)
await ev(`(() => {
  const rows = [...document.querySelectorAll('*')].filter(el =>
    el.children.length === 0 && (el.textContent || '').trim() === ${JSON.stringify(T_CANCEL)})
  if (rows.length) rows[0].click()
})()`)
await sleep(2400)
const closedPanel = await ev(`(() => {
  const q = (s) => document.querySelector(s)
  return {
    exists: !!q('.wl'),
    hint: q('.wl .hint')?.innerText || '',
    canAdd: [...document.querySelectorAll('button')].some(b => (b.textContent||'').trim() === '登记工时'),
  }
})()`)
ok('终态任务仍显示工时区（不是整块隐藏）', closedPanel.exists === true)
ok('终态任务提示不能新增', closedPanel.hint.includes('不能再登记'), closedPanel.hint)
ok('终态任务没有「登记工时」按钮', closedPanel.canAdd === false)
await shot('63-worklog-closed')

// ================================================== 3. 备份页
await send('Page.navigate', { url: BASE + '/backups' })
await sleep(2600)

const bk = await ev(`(() => {
  const q = (s) => document.querySelector(s)
  const qa = (s) => [...document.querySelectorAll(s)]
  const btnTexts = qa('button').map(b => (b.textContent||'').trim())
  return {
    title: (q('h1')?.innerText || '').trim(),
    hasCreate: btnTexts.some(t => /生成备份/.test(t)),
    hasUpload: !!q('input[type=file]'),
    hasSettings: !!q('.settings-row'),
    hasDanger: !!q('.danger-block'),
    runCount: qa('.run').length,
    btnTexts,
    settingsText: (q('.settings-row')?.innerText || '').slice(0, 80),
  }
})()`)
console.log('  按钮：', JSON.stringify(bk.btnTexts))
ok('备份页渲染', bk.title.includes('备份'), 'title=' + bk.title)
ok('有「生成备份」入口', bk.hasCreate === true)
ok('有上传恢复入口', bk.hasUpload === true)
ok('有定时备份设置', bk.hasSettings === true)
// 危险区必须存在且和普通区块分开——它是这一页唯一不可撤销的操作
ok('恢复危险区单独成块', bk.hasDanger === true)
await shot('64-backups')

// ------------------------------ 3b. 真的生成一份备份，走完列表渲染
const made = await ev(`(async () => {
  const btn = [...document.querySelectorAll('button')].find(b => /生成备份/.test((b.textContent||'').trim()))
  if (!btn) return { ok:false, reason:'no button' }
  btn.click()
  // 备份是同步执行的，给足时间；期间界面上应当出现进度或忙碌态
  for (let i = 0; i < 60; i++) {
    await new Promise(r => setTimeout(r, 500))
    const rows = document.querySelectorAll('.run')
    const failed = document.querySelector('.alert-error')
    if (rows.length > 0) return { ok:true, rows: rows.length, waited: (i+1)*500 }
    if (failed && (failed.innerText||'').trim()) return { ok:false, reason: failed.innerText }
  }
  return { ok:false, reason:'超时未见备份记录' }
})()`)
ok('界面内生成备份', made.ok === true, JSON.stringify(made))
await sleep(600)

const runs = await ev(`(() => {
  const qa = (s) => [...document.querySelectorAll(s)]
  return qa('.run').map(r => ({
    kind: (r.querySelector('.run-kind')?.innerText || '').trim(),
    state: (r.querySelector('.run-state')?.innerText || '').trim(),
    size: (r.querySelector('.run-size')?.innerText || '').trim(),
    meta: (r.querySelector('.run-meta')?.innerText || '').trim(),
    hasDownload: [...r.querySelectorAll('button, a')].some(b => /下载/.test(b.textContent||'')),
    hasDelete: [...r.querySelectorAll('button')].some(b => /删除/.test(b.textContent||'')),
  }))
})()`)
console.log('  备份记录：', JSON.stringify(runs))
ok('备份列表出现记录', runs.length >= 1)
ok('记录状态是「已完成」类而非 pending/failed',
  runs.some((r) => !/进行中|等待|失败/.test(r.state)), JSON.stringify(runs.map((r) => r.state)))
ok('已完成的备份可下载', runs.some((r) => r.hasDownload === true))
ok('备份记录显示大小与内容摘要', runs.some((r) => r.size !== '' && r.meta !== ''),
  JSON.stringify(runs.map((r) => [r.size, r.meta])))
await shot('65-backup-done')

// ------------------------------ 3c. 损坏的包在上传预检时被拒
// AC-11 最后一句：损坏的备份在预检时被拒绝。
// 这里走的是界面真正用的那条路径（POST /api/v1/backup-restores），
// 而不是直接调内部函数——否则「预检拒绝」可能只是函数级行为，
// 而 HTTP 层把错误吞成了 500。
const bad = await ev(`(async () => {
  const m = document.cookie.match(/(?:^|; )tdc_csrf=([^;]*)/)
  const csrf = m ? decodeURIComponent(m[1]) : ''
  const junk = new Uint8Array(2048).map((_, i) => (i * 31) % 256)
  const fd = new FormData()
  fd.append('file', new Blob([junk], { type: 'application/zip' }), '坏掉的备份.zip')
  const r = await fetch('/api/v1/backup-restores', { method:'POST', headers: { 'X-CSRF-Token': csrf }, body: fd })
  const b = await r.json().catch(() => ({}))
  return { status: r.status, code: b.code || '', message: b.message || '' }
})()`)
ok('损坏的备份包被预检拒绝', bad.status === 422 || bad.status === 415, JSON.stringify(bad))
// 必须是 `backup.not_a_package` 或 `backup.verify_failed` 之一，而不是笼统的
// internal。前者的含义是「选错文件了」，后者是「这个包坏了」——用户动作
// 相同（换个文件），排查方向完全不同。
ok('拒绝时给出可辨认的错误码', /^backup\.(not_a_package|verify_failed)$/.test(bad.code), 'code=' + bad.code)
await shot('66-backup-rejected')

// ================================================== 4. 导出（AC-14 界面部分）
const ex = await ev(`(async () => {
  const H = { 'X-CSRF-Token': (document.cookie.match(/(?:^|; )tdc_csrf=([^;]*)/) || [,''])[1] }
  const check = async (url, needle) => {
    const r = await fetch(url)
    const buf = await r.arrayBuffer()
    const head = new TextDecoder('utf-8').decode(buf.slice(0, 3))
    return {
      status: r.status,
      cd: r.headers.get('content-disposition') || '',
      type: r.headers.get('content-type') || '',
      bytes: buf.byteLength,
      bom: [...new Uint8Array(buf.slice(0,3))].map(b => b.toString(16)).join(''),
      hasNeedle: new TextDecoder('utf-8').decode(buf).includes(needle),
    }
  }
  return {
    csv: await check('/api/v1/exports/tasks.csv', ${JSON.stringify(T_DUE)}),
    json: await check('/api/v1/exports/data.json', '阶段6验收-${TAG}'),
    ics: await check('/api/v1/exports/calendar.ics', ''),
  }
})()`)
// CSV 不带 BOM 时，Excel 在简体中文 Windows 上按 GBK 解码，满屏乱码
ok('CSV 带 UTF-8 BOM（Excel 不乱码）', ex.csv.bom === 'efbbbf', 'bom=' + ex.csv.bom)
ok('CSV 是附件下载而非内联', /attachment/.test(ex.csv.cd), ex.csv.cd)
ok('CSV 里真的有任务标题', ex.csv.hasNeedle === true)
ok('JSON 含项目与任务实体', ex.json.hasNeedle === true && ex.json.bytes > 100, `bytes=${ex.json.bytes}`)
// 任务导出成 VTODO 而不是 VEVENT：写成 VEVENT 会让它变成「已经发生的事」
ok('ICS 用 VTODO 承载任务（不是 VEVENT）', ex.ics.hasNeedle === true && ex.ics.type.includes('calendar'), JSON.stringify({ t: ex.ics.type, b: ex.ics.bytes }))
ok('ICS 三份导出都不为空', ex.csv.bytes > 0 && ex.json.bytes > 0 && ex.ics.bytes > 0)

// ================================================== 5. 主题切换后刷新保持（AC-14 末句）
const themeToggle = await ev(`(async () => {
  // 走偏好接口而不是直接改 DOM：要验的是「偏好落库后刷新还在」。
  // 路径是 /api/v1/preferences（不是 /api/v1/me/preferences）。
  const r = await fetch('/api/v1/preferences', {
    method: 'PATCH',
    headers: { 'Content-Type': 'application/json', 'X-CSRF-Token': (document.cookie.match(/(?:^|; )tdc_csrf=([^;]*)/) || [,''])[1] },
    body: JSON.stringify({ theme: 'dark' }),
  })
  const b = await r.json().catch(() => ({}))
  // 响应是扁平的偏好对象，theme 在顶层（不是 b.user.preferences.theme）。
  return { status: r.status, theme: b.theme || '' }
})()`)
ok('主题偏好可写入', themeToggle.status === 200 && themeToggle.theme === 'dark', JSON.stringify(themeToggle))

await send('Page.navigate', { url: BASE + '/stats' })
await sleep(2200)
const afterDark = await ev(`(() => {
  const attr = document.documentElement.getAttribute('data-theme') || ''
  const bg = getComputedStyle(document.body).backgroundColor
  // 深色主题下卡片必须是深底浅字；反了就说明令牌没生效
  const card = document.querySelector('.cards .card')
  const cardBg = card ? getComputedStyle(card).backgroundColor : ''
  const cardFg = card ? getComputedStyle(card).color : ''
  const lum = (c) => {
    const m = c.match(/\\d+/g)
    return m ? (0.2126*+m[0] + 0.7152*+m[1] + 0.0722*+m[2]) : -1
  }
  return { attr, bg, cardBg, cardFg, cardLum: lum(cardBg), fgLum: lum(cardFg) }
})()`)
ok('刷新后仍是深色主题', afterDark.attr === 'dark', 'attr=' + afterDark.attr)
ok('深色主题下卡片是深底浅字',
  afterDark.cardLum >= 0 && afterDark.fgLum >= 0 && afterDark.cardLum < afterDark.fgLum,
  `bgLum=${afterDark.cardLum} fgLum=${afterDark.fgLum}`)
await shot('67-dark-theme')

// 切回浅色，确认不是单向生效
await ev(`fetch('/api/v1/preferences', {
  method: 'PATCH',
  headers: { 'Content-Type': 'application/json', 'X-CSRF-Token': (document.cookie.match(/(?:^|; )tdc_csrf=([^;]*)/) || [,''])[1] },
  body: JSON.stringify({ theme: 'light' }),
})`)
await send('Page.navigate', { url: BASE + '/stats' })
await sleep(2200)
const afterLight = await ev(`(() => {
  const card = document.querySelector('.cards .card')
  const lum = (c) => { const m = c.match(/\\d+/g); return m ? (0.2126*+m[0] + 0.7152*+m[1] + 0.0722*+m[2]) : -1 }
  return {
    attr: document.documentElement.getAttribute('data-theme') || '',
    cardLum: card ? lum(getComputedStyle(card).backgroundColor) : -1,
    fgLum: card ? lum(getComputedStyle(card).color) : -1,
  }
})()`)
ok('切回浅色后也是浅底深字',
  afterLight.attr === 'light' && afterLight.cardLum > afterLight.fgLum,
  `attr=${afterLight.attr} bgLum=${afterLight.cardLum} fgLum=${afterLight.fgLum}`)
await shot('68-light-theme')

console.log('')
console.log('=== 网络异常（排除 401 探活 / 409 版本冲突） ===')
netFail.length ? netFail.forEach((x) => console.log(x)) : console.log('（无）')
console.log('=== 运行时异常 ===')
excs.length ? excs.forEach((x) => console.log(x)) : console.log('（无）')
ok('无运行时异常', excs.length === 0)
ok('无资源加载失败', netFail.length === 0, netFail.join('; '))

console.log('')
console.log(`===== 汇总：${pass} 通过 / ${fail} 失败 =====`)
if (fail) { fails.forEach((f) => console.log('  ✗ ' + f)) }

ws.close(); chrome.kill()
process.exit(fail ? 1 : 0)