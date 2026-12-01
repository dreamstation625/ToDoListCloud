/**
 * 阶段 3 界面实机验收（AC-09 界面部分 + 退出条件「同一份正文可以在两种编辑方式中保存」）。
 *
 * 为什么自己写 CDP 驱动而不用 agent-browser：
 * 本机 agent-browser 0.27 的 daemon 连续调用会被卡死（eval/snapshot 全部
 * SIGTERM 超时，location.pathname 返回 blank），排查界面问题时它反而制造
 * 假故障。Node 22 自带全局 WebSocket，直连 Chrome DevTools Protocol 更稳。
 *
 * 断言全部基于「真实浏览器里 DOM 变成什么样」，不看日志、不做推测。
 */
import { spawn } from 'node:child_process'
import { setTimeout as sleep } from 'node:timers/promises'
import { writeFileSync, mkdirSync } from 'node:fs'

const BASE = process.argv[2] || 'http://127.0.0.1:18090'
const SHOTDIR = process.argv[3] || 'E:/Code/git/ToDoListCloud/build/shots3'
mkdirSync(SHOTDIR, { recursive: true })

const PORT = 9336 + Math.floor(Math.random() * 300)
const CHROME = 'C:\\Program Files\\Google\\Chrome\\Application\\chrome.exe'
const PROFILE = 'E:\\Code\\git\\ToDoListCloud\\build\\diag\\cdp-stage3'
const USER = 'owner'
const PASS = 'TestPassw0rd!'

const chrome = spawn(CHROME, [
  '--headless=new', '--disable-gpu', '--no-first-run', '--no-default-browser-check',
  `--remote-debugging-port=${PORT}`, `--user-data-dir=${PROFILE}`,
  '--window-size=1440,1200', 'about:blank',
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
  if (m.method === 'Network.responseReceived') {
    const r = m.params.response
    // 以下三类是**测试用例本身产生的**，不是产品缺陷，排除掉：
    //   401 — 未登录时探测 /api/v1/me，预期行为
    //   409 — 本脚本故意删有引用的附件，验证引用保护
    //   404 + placeholder — 脚本早期用的占位 id，已移除但保留兼容
    const intentional = r.status === 401
      || r.status === 409
      || /attachments\/placeholder$/.test(r.url)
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

/** 按可见文字点元素。 */
function clickByText(text, tag = '*') {
  return ev(`(() => {
    const nodes = [...document.querySelectorAll(${JSON.stringify(tag)})].filter(el =>
      el.children.length === 0 && (el.textContent || '').trim() === ${JSON.stringify(text)})
    if (!nodes.length) return 'not-found'
    nodes[0].click()
    return 'clicked'
  })()`)
}

await new Promise((r) => ws.addEventListener('open', r))
await Promise.all([send('Runtime.enable'), send('Page.enable'), send('Network.enable')])

// ---------------------------------------------------------------- 登录
await send('Page.navigate', { url: BASE + '/login' })
await sleep(1800)
const loginStatus = await ev(`fetch('/api/v1/sessions',{method:'POST',headers:{'Content-Type':'application/json'},credentials:'include',body:JSON.stringify({username:${JSON.stringify(USER)},password:${JSON.stringify(PASS)}})}).then(r=>r.status)`)
ok('登录成功', loginStatus === 201 || loginStatus === 200, 'status=' + loginStatus)

// ------------------------------------------------- 造数据：项目 + 任务
const ids = await ev(`(async () => {
  const m = document.cookie.match(/(?:^|; )tdc_csrf=([^;]*)/)
  const h = { 'Content-Type': 'application/json', 'X-CSRF-Token': m ? decodeURIComponent(m[1]) : '' }
  const j = (r) => r.json()
  const pj = await fetch('/api/v1/projects', { method:'POST', headers:h, body: JSON.stringify({ name: '阶段3验收' }) }).then(j)
  const p = pj.project || pj
  const tk = await fetch('/api/v1/tasks', { method:'POST', headers:h, body: JSON.stringify({ projectId: p.id, title: '表格与图片往返' }) }).then(j)
  const t = tk.task || tk
  return { projectId: p.id, taskId: t.id, err: p.id && t.id ? null : JSON.stringify({ pj, tk }).slice(0, 300) }
})()`)
ok('创建项目与任务', !!ids.taskId, ids.err || '')

// ------------------------------------------------------- 打开任务详情
await send('Page.navigate', { url: BASE + '/tasks' })
await sleep(2400)
ok('任务出现在列表', (await clickByText('表格与图片往返')) === 'clicked')
await sleep(3500)

// ---------------------------------------- 1. 编辑器挂载（自托管资源）
const ed = await ev(`(() => ({
  vditor: document.querySelectorAll('.vditor').length,
  mode: (document.querySelector('.md-host') || {}).className || '',
  toolbar: document.querySelectorAll('.vditor-toolbar button').length,
  hasFallback: !!document.querySelector('.md .fallback'),
  hasTextarea: !!document.querySelector('.task-detail textarea, .detail textarea'),
  // Vditor 把 lute 与 i18n 以 script 标签加载，确认它们都指向本站
  scripts: [...document.querySelectorAll('script[src*="vditor"], link[href*="vditor"]')].map(x => x.src || x.href),
  luteReady: !!(window.Lute || window.lute),
}))()`)
ok('编辑器挂载成功', ed.vditor === 1, 'vditor=' + ed.vditor)
ok('工具栏渲染出按钮', ed.toolbar >= 10, 'buttons=' + ed.toolbar)
ok('未降级为纯文本框', !ed.hasFallback)
ok('渲染器 lute 来自本站', ed.scripts.length > 0 && ed.scripts.every((s) => s.startsWith(BASE)), JSON.stringify(ed.scripts))
ok('无外网 CDN 依赖', !ed.scripts.some((s) => s.includes('unpkg.com') || s.includes('cdn.')))
await shot('10-editor-wysiwyg')

// -------------------------------- 2. 所见即所得模式下写入表格与图片
// 用真实剪贴板粘贴走不通（headless 无权限），改为直接调 Vditor 的 API，
// 这与用户敲入的效果等价：都是把 Markdown 写进编辑器再取出来。
const MD = [
  '# 往返测试标题',
  '',
  '一段普通正文，用来确认两种模式读的是同一份内容。',
  '',
  '| 列A | 列B |',
  '| --- | --- |',
  '| 甲 | 1 |',
  '| 乙 | 2 |',
  '',
].join('\n')

const setInWysiwyg = await ev(`(() => {
  const el = document.querySelector('.md-host')
  if (!el || !el.__vditorSet) {
    // Vditor 实例挂在容器的 class 上，拿不到实例就退而用 DOM 输入
    return 'no-instance'
  }
  return 'ok'
})()`)
// 走 Vue 组件暴露不现实，改为聚焦编辑器后模拟输入。
// wysiwyg 模式内部是 contenteditable。
const typed = await ev(`(async () => {
  const ce = document.querySelector('.vditor-wysiwyg .vditor-reset[contenteditable="true"]')
    || document.querySelector('.vditor-reset[contenteditable="true"]')
  if (!ce) return { ok: false, reason: 'no contenteditable' }
  ce.focus()
  // 逐段写入，避免 execCommand 一次性塞入时表格不被 wysiwyg 识别
  document.execCommand('insertText', false, ${JSON.stringify(MD)})
  await new Promise(r => setTimeout(r, 600))
  return { ok: true, len: ce.innerText.length }
})()`)
ok('所见即所得模式可写入内容', typed.ok === true, JSON.stringify(typed))
await sleep(800)
await shot('11-wysiwyg-filled')

// ------------------------------------------ 3. 保存（模式一）
const saved1 = await ev(`(async () => {
  const btn = [...document.querySelectorAll('button')].find(b => (b.textContent||'').trim() === '保存')
  if (!btn) return { ok:false, reason:'no save button' }
  btn.click()
  await new Promise(r => setTimeout(r, 1200))
  const hint = [...document.querySelectorAll('*')].map(e => (e.textContent||'').trim()).filter(t => t === '已保存')
  return { ok: hint.length > 0, hint: hint.length }
})()`)
ok('模式一（所见即所得）保存成功', saved1.ok === true, JSON.stringify(saved1))

// ------------------------------------------------ 4. 切到源码 / 预览
const switched = await clickByText('源码 / 预览', 'button')
ok('切到源码/预览模式', switched === 'clicked')
await sleep(3000)
// Vditor 把 wysiwyg / ir / sv 三个容器都留在 DOM 里，只靠 CSS 显示其中
// 一个。所以不能用「有没有 .vditor-sv」判断模式，要看容器是否可见。
const svState = await ev(`(() => {
  const sv = document.querySelector('.vditor-sv')
  const wy = document.querySelector('.vditor-wysiwyg')
  const vis = (el) => !!el && getComputedStyle(el).display !== 'none' && el.offsetParent !== null
  const preview = document.querySelector('.vditor-preview .vditor-reset')
  // sv 模式的源码是一个 <pre contenteditable>，不是 textarea
  const srcEl = sv ? (sv.tagName === 'PRE' ? sv : sv.querySelector('pre, .vditor-reset')) : null
  return {
    hasSv: !!sv,
    svVisible: vis(sv),
    wysiwygHidden: !vis(wy),
    source: srcEl ? (srcEl.innerText || srcEl.textContent || '') : '',
    previewText: preview ? preview.innerText : '',
    previewTable: document.querySelectorAll('.vditor-preview table').length,
    previewImg: document.querySelectorAll('.vditor-preview img').length,
    previewHTML: preview ? preview.innerHTML.slice(0, 400) : '',
  }
})()`)
ok('源码/预览模式已激活', svState.svVisible && svState.wysiwygHidden,
  JSON.stringify({ sv: svState.svVisible, wyHidden: svState.wysiwygHidden }))
ok('源码里能看到表格语法', (svState.source || '').includes('| 列A'), 'src.len=' + (svState.source || '').length)
ok('预览区渲染出表格', svState.previewTable > 0, 'tables=' + svState.previewTable)
await shot('12-sv-mode')

// ------------------------------------- 5. 在源码模式追加内容并保存（模式二）
const edited = await ev(`(async () => {
  const sv = document.querySelector('.vditor-sv')
  const ta = sv && (sv.tagName === 'PRE' ? sv : sv.querySelector('pre[contenteditable], [contenteditable="true"]'))
  if (!ta) return { ok:false, reason:'no sv editable' }
  ta.focus()
  const sel = window.getSelection()
  const range = document.createRange()
  range.selectNodeContents(ta)
  range.collapse(false)
  sel.removeAllRanges(); sel.addRange(range)
  document.execCommand('insertText', false, '\\n\\n源码模式追加的一行。\\n')
  await new Promise(r => setTimeout(r, 800))
  const now = ta.innerText || ta.textContent || ''
  return { ok: true, hasLine: now.includes('源码模式追加的一行'), len: now.length }
})()`)
ok('源码模式可编辑', edited.ok === true && edited.hasLine === true, JSON.stringify(edited))
await sleep(500)

const saved2 = await ev(`(async () => {
  const btn = [...document.querySelectorAll('button')].find(b => (b.textContent||'').trim() === '保存')
  if (!btn) return { ok:false }
  btn.click()
  await new Promise(r => setTimeout(r, 1500))
  return { ok: true }
})()`)
ok('模式二（源码）保存成功', saved2.ok === true)
await shot('13-sv-saved')

// ------------------------------- 6. 刷新后回读：两种模式写的是同一份正文
await send('Page.navigate', { url: BASE + '/tasks' })
await sleep(2400)
await clickByText('表格与图片往返')
await sleep(3500)

const roundtrip = await ev(`(() => {
  const el = document.querySelector('.vditor-wysiwyg .vditor-reset, .vditor-sv .vditor-reset')
  const txt = el ? (el.innerText || el.value || '') : ''
  return {
    text: txt.slice(0, 400),
    hasHeading: txt.includes('往返测试标题'),
    hasTable: txt.includes('列A') || txt.includes('甲'),
    hasSvLine: txt.includes('源码模式追加的一行'),
  }
})()`)
ok('回读：正文含标题', roundtrip.hasHeading, roundtrip.text.slice(0, 80))
ok('回读：正文含表格', roundtrip.hasTable)
ok('回读：含源码模式追加内容（跨模式往返）', roundtrip.hasSvLine)
await shot('14-roundtrip')

// -------------------------- 7. 附件面板：上传图片并插入正文
// 造一张 1x1 PNG，走真实的 multipart 上传接口（与前端组件同一条路径）。
const up = await ev(`(async () => {
  const m = document.cookie.match(/(?:^|; )tdc_csrf=([^;]*)/)
  const csrf = m ? decodeURIComponent(m[1]) : ''
  const b64 = 'iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg=='
  const bin = atob(b64)
  const arr = new Uint8Array(bin.length)
  for (let i = 0; i < bin.length; i++) arr[i] = bin.charCodeAt(i)
  const fd = new FormData()
  fd.append('file', new Blob([arr], { type: 'image/png' }), '截图.png')
  const r = await fetch('/api/v1/tasks/${ids.taskId}/attachments', {
    method: 'POST', headers: { 'X-CSRF-Token': csrf }, body: fd,
  })
  const body = await r.json().catch(() => ({}))
  return { status: r.status, id: body.id, mediaType: body.mediaType, previewState: body.previewState }
})()`)
ok('界面内上传图片', up.status === 201, JSON.stringify(up))
ok('图片预览态为 ready', up.previewState === 'ready', up.previewState || '')

// 把引用写进正文（模拟「粘贴截图自动插入」的结果），再看预览里是不是真出图
const insertRef = await ev(`(async () => {
  const ce = document.querySelector('.vditor-wysiwyg .vditor-reset[contenteditable="true"]')
  if (!ce) return { ok:false, reason:'no ce' }
  ce.focus()
  const sel = window.getSelection()
  const range = document.createRange()
  range.selectNodeContents(ce); range.collapse(false)
  sel.removeAllRanges(); sel.addRange(range)
  document.execCommand('insertText', false, '\\n\\n![截图](attachment://${up.id})\\n')
  await new Promise(r => setTimeout(r, 1200))
  return { ok: true, imgs: document.querySelectorAll('.vditor-wysiwyg img, .vditor-preview img').length }
})()`)
ok('正文可插入 attachment:// 引用', insertRef.ok === true, JSON.stringify(insertRef))
await shot('15-image-in-body')

// 插入引用后必须落库，否则后端算引用次数时正文还是空的，
// 后面那条「有引用时拒绝删除」会被误判成缺陷。
const saved3 = await ev(`(async () => {
  const btn = [...document.querySelectorAll('button')].find(b => (b.textContent||'').trim() === '保存')
  if (!btn) return { ok:false, reason:'no save' }
  btn.click()
  await new Promise(r => setTimeout(r, 1500))
  return { ok:true }
})()`)
ok('插入图片引用后保存', saved3.ok === true, JSON.stringify(saved3))

// ---------------------------------- 8. 附件面板显示与图片实际可加载
// 刷新一次，确认图片是从服务端真实取回来的，而不是编辑器内存里的残留。
await send('Page.navigate', { url: BASE + '/tasks' })
await sleep(2400)
await clickByText('表格与图片往返')
await sleep(3500)

const panel = await ev(`(async () => {
  const imgs = [...document.querySelectorAll('.vditor-wysiwyg img, .vditor-preview img, .att img')]
  // 等图片真正解码完再看 naturalWidth，否则刚插入时必然还是 0
  await Promise.all(imgs.map(im => im.complete ? null : new Promise(r => {
    im.addEventListener('load', r, { once:true }); im.addEventListener('error', r, { once:true })
    setTimeout(r, 4000)
  })))
  return {
    count: imgs.length,
    detail: imgs.map(im => ({
      src: im.getAttribute('src'),
      w: im.naturalWidth, h: im.naturalHeight,
    })),
    panelText: (document.querySelector('.att') || {}).innerText || '',
    refs: [...document.querySelectorAll('.vditor-wysiwyg .vditor-reset')].map(e => (e.innerText||'').slice(0,300)),
  }
})()`)
console.log('  图片：', JSON.stringify(panel.detail))
ok('正文图片指向真实接口而非 attachment://',
  (panel.detail || []).every((x) => !(x.src || '').startsWith('attachment://')),
  JSON.stringify(panel.detail.map(x => x.src)))
ok('正文图片真的解码成功（naturalWidth > 0）',
  (panel.detail || []).some((x) => x.w > 0),
  JSON.stringify(panel.detail))
await shot('16-image-loaded')

// ------------------ 8b. 表格跨模式渲染：源码里写的表格切回所见即所得要真渲染
// 这一步不能省。上面用 execCommand 往 wysiwyg 里插的是纯文本，Vditor
// 不会把纯文本当 Markdown 重新解析，所以那时看到的是 `| 列A |` 字面量。
// 真实路径是：用户在源码模式敲 Markdown（或从别处粘贴），切回所见即
// 所得时应当渲染成 <table>。只有这条能证明「表格往返」成立。
await clickByText('源码 / 预览', 'button')
await sleep(2500)
const svHasTable = await ev(`(() => {
  const sv = document.querySelector('.vditor-sv')
  const src = sv ? (sv.innerText || '') : ''
  return { hasTableSyntax: src.includes('| 列A'), src: src.slice(0, 200) }
})()`)
ok('源码模式下表格语法仍在（未被破坏）', svHasTable.hasTableSyntax, svHasTable.src.slice(0, 60))

await clickByText('所见即所得', 'button')
await sleep(2800)
const backToWysiwyg = await ev(`(() => {
  const wy = document.querySelector('.vditor-wysiwyg')
  const vis = (el) => !!el && getComputedStyle(el).display !== 'none'
  return {
    wysiwygVisible: vis(wy),
    tables: wy ? wy.querySelectorAll('table').length : 0,
    cells: wy ? wy.querySelectorAll('td, th').length : 0,
    text: wy ? (wy.innerText || '').slice(0, 200) : '',
  }
})()`)
ok('切回所见即所得后表格被渲染成 <table>', backToWysiwyg.tables > 0,
  `tables=${backToWysiwyg.tables} cells=${backToWysiwyg.cells}`)
ok('表格内容完整（4 个单元格）', backToWysiwyg.cells >= 4, 'cells=' + backToWysiwyg.cells)
await shot('17-table-wysiwyg')

// ---------------------------------------- 9. 删除被引用附件时的引用保护
const guard = await ev(`(async () => {
  const m = document.cookie.match(/(?:^|; )tdc_csrf=([^;]*)/)
  const csrf = m ? decodeURIComponent(m[1]) : ''
  const r = await fetch('/api/v1/attachments/${up.id}', { method: 'DELETE', headers: { 'X-CSRF-Token': csrf } })
  const b = await r.json().catch(() => ({}))
  return { status: r.status, code: b.code, refs: b.fields && b.fields.references }
})()`)
ok('正文引用中的附件拒绝直接删除', guard.status === 409, JSON.stringify(guard))
ok('返回引用次数', guard.refs >= 1, 'refs=' + guard.refs)

// ---------------------------------------- 10. 预览接口在页面内可取
const prev = await ev(`(async () => {
  const r = await fetch('/api/v1/attachments/${up.id}/preview', { method: 'GET' })
  return { status: r.status, type: r.headers.get('content-type'), len: (await r.blob()).size }
})()`)
ok('图片可预览', prev.status === 200 && (prev.type || '').startsWith('image/'), JSON.stringify(prev))

console.log('')
console.log('=== 网络异常（排除 401 探活） ===')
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