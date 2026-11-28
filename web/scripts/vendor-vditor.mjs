/**
 * 把 Vditor 的运行时资源从 node_modules 复制进 public/vditor/。
 *
 * 为什么必须这么做：Vditor 的 `cdn` 选项默认是
 *   https://unpkg.com/vditor@<version>
 * 它会用 <script> 去拉 lute.min.js（Markdown 渲染器，3.7MB）和
 * i18n/<lang>.js。这一步失败**不会报错**——Vditor 的加载链直接
 * 中断，容器留空，页面上什么都看不到，控制台也没有异常。
 * 本应用是自托管、要能在内网和离线环境跑的，不能依赖公网 CDN。
 *
 * 只复制真正会用到的子集：
 *   - lute      渲染器，必需
 *   - i18n      界面文案，必需（只留中文）
 *   - icons     工具栏图标，必需（只留 ant 一套）
 *   - css/content-theme  正文排版主题，必需（只留 light）
 *   - js/katex  代码里开了公式支持，必需
 *   - js/highlight.js/styles/github.min.css  代码块配色
 * 其余的 mermaid/graphviz/mathjax/echarts 等图表引擎加起来有 20MB，
 * 本应用的正文是任务备注，用不上，一律不复制。
 */
import { cpSync, mkdirSync, rmSync, existsSync, statSync } from 'node:fs'
import { dirname, join } from 'node:path'
import { fileURLToPath } from 'node:url'

const here = dirname(fileURLToPath(import.meta.url))
const srcDist = join(here, '..', 'node_modules', 'vditor', 'dist')
/**
 * 输出到 public/vditor/dist/ 而不是 public/vditor/。
 *
 * Vditor 内部所有资源路径都是 `cdn + "/dist/js/..."` 这样拼的
 *（等价于它默认值 https://unpkg.com/vditor@3.11.3 + /dist/js/...）。
 * 所以 cdn 必须指向「包根」而不是「dist 目录」，否则请求会变成
 * /vditor/js/i18n/zh_CN.js 这种缺了 dist 一层的 404。
 */
const outDir = join(here, '..', 'public', 'vditor', 'dist')

if (!existsSync(srcDist)) {
  console.error('[vendor-vditor] 找不到 node_modules/vditor/dist，先跑 npm install')
  process.exit(1)
}

// 每次全量重建，避免升级 Vditor 后残留旧版本的资源。
rmSync(join(here, '..', 'public', 'vditor'), { recursive: true, force: true })

const files = [
  // 渲染器与文案
  'js/lute/lute.min.js',
  'js/i18n/zh_CN.js',
  // 工具栏图标（ant 一套就够）
  'js/icons/ant.js',
  // 正文排版主题。light / dark 两套都要：深色界面下用 light.css
  // 会在正文区留下一大块白底，比周围任何元素都亮。
  'css/content-theme/light.css',
  'css/content-theme/dark.css',
  // 公式支持
  'js/katex/katex.min.js',
  'js/katex/katex.min.css',
  'js/katex/mhchem.min.js',
  // 代码块配色，与正文明暗主题配对
  'js/highlight.js/styles/github.min.css',
  'js/highlight.js/styles/github-dark.min.css',
]

let total = 0
for (const rel of files) {
  const from = join(srcDist, rel)
  const to = join(outDir, rel)
  if (!existsSync(from)) {
    console.error(`[vendor-vditor] 缺少 ${rel}`)
    process.exit(1)
  }
  mkdirSync(dirname(to), { recursive: true })
  cpSync(from, to)
  total += statSync(to).size
}

// KaTeX 的字体是 katex.min.css 用 url() 相对引用的，少了字体会回退成
// 系统字体，公式里的数学符号会显示成方框。
// 只留 woff2（296K）与 woff（336K），丢掉 ttf（540K）：
// css 里 @font-face 的 src 是 woff2 → woff → ttf 顺序，
// 浏览器取第一个支持的格式，所以 ttf 只有在 IE 那一代才用得上，
// 本应用明确不支持。
cpSync(join(srcDist, 'js', 'katex', 'fonts'), join(outDir, 'js', 'katex', 'fonts'), {
  recursive: true,
  // 复制目录时按后缀过滤，只留两档。
  filter: (src) => !src.endsWith('.ttf'),
})

console.log(`[vendor-vditor] 已复制 ${files.length} 个文件 + katex 字体`)
console.log(`[vendor-vditor] 输出目录 public/vditor（脚本与样式 ${(total / 1024 / 1024).toFixed(2)} MB）`)