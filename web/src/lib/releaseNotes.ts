/**
 * 发行说明（Markdown）解析。
 *
 * 只解析、不生成 HTML。
 *
 * 为什么不用 `v-html` 直接渲染：发行说明的正文来自 GitHub API，属于
 * **外部输入**。虽然当前仓库是我们自己的，但把它当可信内容塞进
 * `v-html` 是一个坏习惯——一旦以后允许配置上游仓库（自建 fork 很常见），
 * 那句话就变成了别人仓库的 body 直接进我们的 DOM。这里把 Markdown
 * 拆成结构化块，正文全部走 Vue 的文本插值，转义交给框架，从根上不产生
 * XSS 面。
 *
 * 支持的范围刻意很窄——GitHub 发行说明里实际会出现的就是这几种：
 * `## 标题`、`- 列表`、`1. 有序列表`、``` 代码块 ```、`---` 分隔线、
 * 表格、以及普通段落。行内只认 `**粗体**` 和 `` `代码` ``。
 * 遇到认不出的语法就当普通文本原样显示，绝不猜。
 */

export type NoteInline =
  | { kind: 'text'; text: string }
  | { kind: 'strong'; text: string }
  | { kind: 'code'; text: string }

export type NoteBlock =
  | { kind: 'heading'; level: number; spans: NoteInline[] }
  | { kind: 'paragraph'; spans: NoteInline[] }
  | { kind: 'list'; ordered: boolean; items: NoteInline[][] }
  | { kind: 'code'; text: string }
  | { kind: 'divider' }
  /** 表格。`head` 是表头，`rows` 是主体；单元格用行内片段表示以保留 `` `代码` ``。 */
  | { kind: 'table'; head: NoteInline[][]; rows: NoteInline[][][] }

/**
 * 把一行拆成行内片段。
 *
 * 手写而不是上正则替换：`**a** 和 `b`` 这种一行里混排的场景，用一条
 * 正则没法同时正确处理两种标记的嵌套与逃逸。这里从左到右扫一遍，
 * 遇到闭合标记才切块，扫不到就整段当文本——**宁可少加样式，不能吃掉字符**。
 */
function parseInline(line: string): NoteInline[] {
  const out: NoteInline[] = []
  let buf = ''
  let i = 0

  const flush = (): void => {
    if (buf) {
      out.push({ kind: 'text', text: buf })
      buf = ''
    }
  }

  while (i < line.length) {
    // 行内代码：反向单引号到下一个反向单引号
    if (line[i] === '`') {
      const end = line.indexOf('`', i + 1)
      if (end > i + 1) {
        flush()
        out.push({ kind: 'code', text: line.slice(i + 1, end) })
        i = end + 1
        continue
      }
    }
    // 粗体
    if (line.startsWith('**', i)) {
      const end = line.indexOf('**', i + 2)
      if (end > i + 2) {
        flush()
        out.push({ kind: 'strong', text: line.slice(i + 2, end) })
        i = end + 2
        continue
      }
    }
    buf += line[i]
    i += 1
  }
  flush()
  return out
}

/** 去掉列表项前缀，返回剩余正文。不是列表项时返回 null。 */
function stripListMarker(line: string): { ordered: boolean; text: string } | null {
  const bullet = /^\s*[-*+]\s+(.*)$/.exec(line)
  if (bullet) return { ordered: false, text: bullet[1] }
  const num = /^\s*\d+[.)]\s+(.*)$/.exec(line)
  if (num) return { ordered: true, text: num[1] }
  return null
}

/**
 * 判断是否是表格的分隔行，例如 `| --- | :---: | ---: |`。
 *
 * 只认「每格都是若干短横线，可带对齐冒号」这一种形态。它是表格的
 * **必要条件**：没有它，`| a | b |` 那样的单行只是普通文本，
 * 不能凭「有竖线」就当成表格——那样会把正文里偶然出现的竖线吃掉。
 */
function isTableDivider(line: string): boolean {
  const t = line.trim()
  if (!t.includes('-')) return false
  // 必须以竖线开头且有至少两列，才可能是表格。
  if (!t.startsWith('|') && !t.includes('|')) return false
  const cells = splitRow(t)
  if (cells.length < 2) return false
  return cells.every((c) => /^:?-{1,}:?$/.test(c.trim()))
}

/** 按竖线切一行表格，去掉首尾的空格与竖线产生的空单元。 */
function splitRow(line: string): string[] {
  let t = line.trim()
  if (t.startsWith('|')) t = t.slice(1)
  if (t.endsWith('|')) t = t.slice(0, -1)
  return t.split('|')
}

/**
 * 解析整段发行说明。
 *
 * 空行只用来切块，不产生任何输出——保留它会得到一堆无意义的空段落。
 */
export function parseReleaseNotes(markdown: string): NoteBlock[] {
  const lines = String(markdown ?? '').replace(/\r\n?/g, '\n').split('\n')
  const blocks: NoteBlock[] = []

  /** 正在累积的列表。连续的多行列表项合成一个块。 */
  let list: { ordered: boolean; items: NoteInline[][] } | null = null
  /** 正在累积的段落。连续的普通行合成一段。 */
  let para: string[] = []

  const endList = (): void => {
    if (list && list.items.length) blocks.push({ kind: 'list', ...list })
    list = null
  }
  const endPara = (): void => {
    if (para.length) {
      blocks.push({ kind: 'paragraph', spans: parseInline(para.join(' ')) })
      para = []
    }
  }
  const endAll = (): void => {
    endPara()
    endList()
  }

  for (let i = 0; i < lines.length; i += 1) {
    const raw = lines[i]
    const line = raw.trimEnd()

    // 代码围栏。整块原样收进来，里面的 `#` `-` 都不能当语法。
    if (/^\s*(```|~~~)/.test(line)) {
      endAll()
      const body: string[] = []
      i += 1
      while (i < lines.length && !/^\s*(```|~~~)/.test(lines[i])) {
        body.push(lines[i])
        i += 1
      }
      blocks.push({ kind: 'code', text: body.join('\n') })
      continue
    }

    // 空行：切段与切列表
    if (!line.trim()) {
      endAll()
      continue
    }

    // 分隔线
    if (/^\s*([-*_])\1{2,}\s*$/.test(line)) {
      endAll()
      blocks.push({ kind: 'divider' })
      continue
    }

    // 标题
    const h = /^\s*(#{1,6})\s+(.*)$/.exec(line)
    if (h) {
      endAll()
      blocks.push({ kind: 'heading', level: h[1].length, spans: parseInline(h[2]) })
      continue
    }

    // 表格。
    //
    // 判定条件是「当前行是表头，且下一行是分隔行」。只看当前行有没有
    // 竖线是不够的：正文里写 `a | b` 这种事很正常，把它当表格会吃掉
    // 内容。分隔行是 Markdown 表格的语法锚点，缺它就不成立。
    if (line.includes('|') && i + 1 < lines.length && isTableDivider(lines[i + 1])) {
      endAll()
      const head = splitRow(line).map((c) => parseInline(c.trim()))
      const rows: NoteInline[][][] = []
      i += 2 // 跳过表头与分隔行
      // 连续的非空行且含竖线，都算表格主体。遇到空行或不再含竖线即结束。
      while (i < lines.length) {
        const row = lines[i].trimEnd()
        if (!row.trim() || !row.includes('|')) break
        rows.push(splitRow(row).map((c) => parseInline(c.trim())))
        i += 1
      }
      i -= 1 // 外层 for 还会 +1
      blocks.push({ kind: 'table', head, rows })
      continue
    }

    // 列表项
    const item = stripListMarker(line)
    if (item) {
      endPara()
      if (list && list.ordered !== item.ordered) endList()
      if (!list) list = { ordered: item.ordered, items: [] }
      list.items.push(parseInline(item.text))
      continue
    }

    // 普通文本
    endList()
    para.push(line.trim())
  }
  endAll()
  return blocks
}

/**
 * 文件大小的可读形式。
 *
 * 发行物普遍在 7 MB 上下，显示成 7610185 字节没人愿意读。
 * 保留一位小数就够，多一位会让两个相近的文件看起来不一样大。
 */
export function formatBytes(n: number): string {
  if (!Number.isFinite(n) || n <= 0) return ''
  const units = ['B', 'KB', 'MB', 'GB']
  let v = n
  let u = 0
  while (v >= 1024 && u < units.length - 1) {
    v /= 1024
    u += 1
  }
  return u === 0 ? `${Math.round(v)} B` : `${v.toFixed(1)} ${units[u]}`
}