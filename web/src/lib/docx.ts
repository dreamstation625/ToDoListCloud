/**
 * 在浏览器里渲染 docx 附件。
 *
 * ── 为什么走前端而不是服务端转 PDF ────────────────────────────────────
 *
 * 服务端用 LibreOffice 转 PDF 保真度最高，但代价是镜像要背 1.7 GB
 * （LibreOffice 378 MB + CJK 字体 72 MB + 300 个依赖包）。对「看一眼
 * 附件里写了什么」这个需求，那个代价明显不划算。
 *
 * docx 是 OOXML（本质是 zip + XML），浏览器完全可以自己解析排版。
 * 这条路径服务端零依赖，镜像仍是 11 MB。
 *
 * ── 代价（明确写出来，不要让人以为是等价替换）────────────────────────
 *
 * 只保内容，不保版式：
 *   - 分栏、文本框、艺术字、SmartArt 会走样或丢失
 *   - 图表（DrawingML chart）不渲染
 *   - 嵌入的 OLE 对象（如内嵌 Excel）只剩占位
 *   - 页眉页脚的定位可能偏移
 *
 * 段落、字号、粗斜体、颜色、列表、表格、图片这些日常内容还原得不错。
 *
 * ── 安全 ──────────────────────────────────────────────────────────────
 *
 * docx-preview 产出的都是 DOM 节点（不是 innerHTML 字符串拼接），
 * 且它对文档内的链接、图片做了处理。但我们仍把它渲染进一个独立的
 * 容器，样式作用域也限制在其中，避免文档里的样式污染应用界面
 * ——一份 docx 可以带任意的 w:styles，不隔离会让整个面板错乱。
 */
import { renderAsync } from 'docx-preview'

/** 渲染结果里我们能识别的失败原因，供界面给出不同提示。 */
export type DocxRenderError = 'network' | 'corrupt' | 'empty'

export class DocxError extends Error {
  constructor(
    readonly kind: DocxRenderError,
    message: string,
  ) {
    super(message)
    this.name = 'DocxError'
  }
}

/**
 * 拉取并渲染一个 docx 到指定容器。
 *
 * 调用方负责容器的生命周期（清空、销毁）。这里只负责「把内容画进去」，
 * 因为同一个容器会被不同附件复用。
 *
 * abort：面板收起或切换附件时取消，避免慢网络下把上一个文件画进新容器。
 */
export async function renderDocxInto(
  el: HTMLElement,
  url: string,
  opts: { signal?: AbortSignal } = {},
): Promise<void> {
  let buf: ArrayBuffer
  try {
    const resp = await fetch(url, {
      credentials: 'same-origin',
      signal: opts.signal,
    })
    if (!resp.ok) {
      // 401/404/5xx 都归到 network：对用户来说都是「拿不到文件」，
      // 而且预览是可选能力，不值得为状态码差异再做一套文案。
      throw new DocxError('network', `读取文档失败（${resp.status}）`)
    }
    buf = await resp.arrayBuffer()
  } catch (e) {
    if (e instanceof DocxError) throw e
    // AbortError 要原样抛出去，让调用方区分「取消」与「失败」。
    if (e instanceof DOMException && e.name === 'AbortError') throw e
    throw new DocxError('network', '读取文档失败')
  }

  if (buf.byteLength === 0) {
    throw new DocxError('empty', '文档是空的')
  }

  // 第三个参数 styleContainer 是文档样式的注入目标。
  // 必须给它一个独立容器：传 undefined 会让 docx-preview 把 w:styles
  // 生成的 <style> 注入 body 层，作用域是全局的——一份 docx 可以带任意
  // 样式规则，那会污染整个应用界面（实测正文样式会让面板按钮变形）。
  const styleHost = document.createElement('div')
  styleHost.className = 'docx-styles'

  try {
    await renderAsync(buf, el, styleHost, {
      // 用 inWrapper 生成一个带分页边框的外层，阅读体验接近 Word。
      inWrapper: true,
      // 忽略软分页符，改由 breakPages 按容器宽度重排，
      // 否则窄面板里会出现大量半空页。
      ignoreLastRenderedPageBreak: true,
      // 不按文档里钉死的页面宽度渲染——很多 docx 是 A4 纵向，
      // 在侧栏里会横向溢出。高度保留，让长文档能正常滚。
      ignoreWidth: true,
      ignoreHeight: true,
      breakPages: true,
      // 页眉页脚里常有绝对定位元素，在浏览器里定位常跑飞；
      // 与其画歪不如不画，反正正文才是要「看个大概」的部分。
      renderHeaders: false,
      renderFooters: false,
      renderFootnotes: false,
      experimental: true,
      // 图片转 base64 内联，避免它去解析文档内部相对路径而断图。
      useBase64URL: true,
    })
  } catch (e) {
    // docx-preview 对损坏的 zip/OOXML 会抛各种底层错误，
    // 统一归成 corrupt，界面提示「文件可能已损坏」。
    throw new DocxError('corrupt', e instanceof Error ? e.message : '文档解析失败')
  } finally {
    // 样式容器用完就丢。renderAsync 已经把 <style> 同步进 DOM，
    // 留着一个游离节点只会让内存里多份无主引用。
    // 注意：不能 remove() 它——里面的 <style> 若已在 el 的子树里，
    // 移走会导致样式失效。这里只断开我们自己的引用。
    styleHost.replaceChildren()
  }
}
