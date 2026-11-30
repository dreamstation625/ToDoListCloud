<script setup lang="ts">
/**
 * Markdown 编辑器：所见即所得与源码/分屏双模式。
 *
 * 三件事决定了这里的实现方式：
 *
 * 1. **同一份 Markdown 进出**。两种模式编辑的是同一个字符串，切换模式
 *    不做有损转换：Vditor 的 wysiwyg 与 sv 模式内部都以 Markdown 为准，
 *    从 getValue() 取到的始终是 Markdown 源码。
 *
 * 2. **正文里的图片用 attachment://<id>**，不是 blob: 也不是 base64。
 *    后者会把几 MB 的图片塞进正文，既撑大数据库又让搜索变慢，而且
 *    刷新页面就失效。用 id 引用则附件区一移除、正文里就能看出碎图。
 *
 * 3. **渲染结果过滤危险内容**。Vditor 自身有 XSS 过滤，但正文来自
 *    持久化数据、且可能被历史版本写入过，不能只依赖一次过滤。
 *
 * 粘贴截图走 beforeUpload → 自己的上传接口，而不是 Vditor 默认的
 * 内置上传（那个会把图片转成 base64 塞进正文）。
 *
 * 4. **运行时资源必须自托管**。Vditor 的 cdn 选项默认指向
 *    https://unpkg.com/vditor@<version>，它会用 <script> 去拉
 *    lute.min.js（3.7MB 渲染器）和 i18n/zh_CN.js。这一步失败
 *    不抛异常、不打日志，只是容器永远空着——页面上什么都看不到。
 *    本应用是自托管、要能在内网跑，所以由 scripts/vendor-vditor.mjs
 *    把这些文件放进 public/vditor/，cdn 指向自己的站点根。
 *    `cdn: import.meta.env.BASE_URL + 'vditor'` 而不是写死 '/vditor'：
 *    应用将来挂到子路径下（如 /app/）时，绝对路径会把资源指到根。
 */
import { onBeforeUnmount, onMounted, ref, shallowRef, watch } from 'vue'
import Vditor from 'vditor'
import 'vditor/dist/index.css'
import { api } from '@/lib/api'
import { ATTACHMENT_REF_RE, attachmentRef, attachmentURL, restoreAttachmentRefs, type Attachment } from '@/lib/types'

const props = defineProps<{
  modelValue: string
  taskId: string
  /** 是否禁用编辑（任务在回收站等）。 */
  readonly?: boolean
}>()

const emit = defineEmits<{
  (e: 'update:modelValue', v: string): void
  /** 上传成功后通知外层刷新附件列表。 */
  (e: 'attached', a: Attachment): void
  (e: 'error', msg: string): void
}>()

/**
 * 有两种模式：
 *   - wysiwyg：所见即所得，看不到 Markdown 标记；
 *   - sv：左侧源码、右侧实时预览。
 * 不提供 ir（即时渲染）作为第三档：它和 wysiwyg 对普通用户难以区分，
 * 多一个按钮反而增加选择成本。
 */
type Mode = 'wysiwyg' | 'sv'
const mode = ref<Mode>('wysiwyg')

/**
 * 自托管资源根。见文件头第 4 点：不写死 '/vditor'，按 base 拼。
 *
 * 指向 public/vditor（包根），不是 public/vditor/dist。
 * Vditor 内部是 cdn + "/dist/js/lute/lute.min.js" 这样拼的，
 * 写少一层会 404，写多一层会变成 /vditor/dist/dist/... 一样 404。
 * 末尾去掉斜杠——多一个会拼出 //dist。
 */
const VENDOR_CDN = `${import.meta.env.BASE_URL}vditor`.replace(/\/+$/, '')

const host = ref<HTMLDivElement | null>(null)
const vd = shallowRef<Vditor | null>(null)
const uploading = ref(0)
/** 初始化失败时的兜底提示。空值表示正常。 */
const initError = ref('')

/**
 * Vditor 是否已经就绪（after 回调跑过）。
 *
 * 为什么需要这个状态：Vditor 初始化时要先用 <script> 拉 lute.min.js
 * 和语言包，这段时间容器是空的——用户看到一块空灰框，敲字没反应，
 * 会以为按钮点错了。首次访问尤其明显（哪怕服务端已经压过，冷启动
 * 仍要等一次网络往返 + 解压 + 解析）。
 *
 * 所以这里先放一个**可立即输入的纯文本框**占位，编辑器就绪后再交换。
 * 用户在等待期间敲下的字不会丢：交接时把 textarea 的当前值交给
 * Vditor。宁可短暂地看到一个朴素文本框，也不要让人对着空框怀疑人生。
 */
const ready = ref(false)
/** 占位文本框里用户已经敲下的内容（Vditor 就绪前的真实输入）。 */
const pendingText = ref('')

/**
 * 内部写入标记。
 *
 * 自己调 setValue 也会触发 input 回调，如果不加这个标记，
 * 每次程序化写入都会 emit 一次 update:modelValue，外层再回传
 * 同值——小数据看不出问题，长正文会明显卡顿甚至丢光标。
 */
let suppress = false

/** 初始化超时定时器，见 build() 末尾。 */
let bootTimer: number | undefined

/**
 * 当前该用哪套配色。
 *
 * Vditor 的 theme.current 写死成 light 时，深色主题下整块编辑区是一片
 * 死白的 380px 高画布——它比页面里任何元素都亮，视线全被吸过去，
 * 深色模式等于白做。所以这里必须跟着 <html data-theme> 走。
 *
 * 取值来源与 auth store 的 applyTheme() 一一对应：有 data-theme 就用它，
 * 没有（= system）则看系统偏好。
 */
function resolveTheme(): 'dark' | 'light' {
  const attr = document.documentElement.getAttribute('data-theme')
  if (attr === 'dark') return 'dark'
  if (attr === 'light') return 'light'
  return window.matchMedia?.('(prefers-color-scheme: dark)').matches ? 'dark' : 'light'
}
/** 建编辑器时的配色，用于判断主题切换后是否需要重建。 */
let builtTheme: 'dark' | 'light' = 'light'

function destroy() {
  clearTimeout(bootTimer)
  stopObserver()
  vd.value?.destroy()
  vd.value = null
  ready.value = false
}

/**
 * 把占位文本框里的内容交接给 Vditor。
 *
 * 只做「textarea 有内容且与初始值不同」这一种情况：用户在等待期间确实
 * 敲了字，才需要覆盖。否则一定要用传入的 initial——那是服务端的数据，
 * 不能被一个空的占位框冲掉（这是最容易写错的地方，改错就等于打开一条
 * 任务就把它的正文清空了）。
 */
function handoff(initial: string): string {
  const typed = pendingText.value
  if (typed && typed !== initial) return typed
  return initial
}

/** 按当前模式重建编辑器。切换模式必须重建，Vditor 不支持原地切。 */
function build(initialRaw: string) {
  if (!host.value) return
  destroy()
  host.value.innerHTML = ''
  initError.value = ''

  const initial = handoff(initialRaw)
  builtTheme = resolveTheme()

  const v = new Vditor(host.value, {
    mode: mode.value,
    /*
     * Vditor 的初始高度取一个「够用就行」的值，真正的高度由外层容器决定。
     *
     * 详情面板里正文是唯一适合吃掉剩余高度的一块：它内容不定、
     * 写的时候要长、不写的时候不该白占屏。而属性和提醒那两块是定高的
     * 表单，它们各自的高度不该被面板总高左右。
     *
     * 所以做法是：外层容器（.md）撑满父级给的空间，父级用
     * flex 把剩余高度分给它；面板再矮，这里也不会低于 MIN_HOST_H
     * （见 .md-host 的 min-height），滚动的责任交给 Vditor 内部的
     * 正文区，而不是整块面板。
     *
     * 分屏模式留一档更高的下限，否则两栏都只能看到三行。
     */
    height: mode.value === 'sv' ? 400 : 320,
    // 自托管资源根，见文件头第 4 点。
    cdn: VENDOR_CDN,
    lang: 'zh_CN',
    icon: 'ant',
    // 关掉缓存：内容以任务记录为准，浏览器本地缓存会和它打架，
    // 表现为「打开一条任务却看到上一条的内容」。
    cache: { enable: false },
    value: initial,
    placeholder: '写点什么…可以直接粘贴截图',
    // 只保留需要的工具栏。
    // 去掉 undo/redo：Vditor 的撤销重做按钮在窄栏里占用宝贵宽度，
    // 而 Ctrl+Z / Ctrl+Y 是肌肉记忆，按钮价值很低。
    toolbar: [
      'headings',
      'bold',
      'italic',
      'strike',
      '|',
      'list',
      'ordered-list',
      'check',
      '|',
      'quote',
      'code',
      'table',
      'link',
      'upload',
    ],
    toolbarConfig: { pin: true },
    // 预览与所见即所得共用同一套渲染选项。
    // theme.current 是正文排版主题（light/dark/ant-design/wechat），
    // 代码块配色走 preview.hljs.style；两者的取值域不是一回事，别混。
    // theme.path 要写到 content-theme 那一层，Vditor 会在后面拼
    // `/<current>.css`，少写 dist 就 404（它会静默回退到无主题）。
    preview: {
      // 分屏模式下默认同时显示源码与预览。
      mode: mode.value === 'sv' ? 'both' : 'editor',
      // 跟随页面主题，见 resolveTheme()。写死 light 会让深色模式里
      // 出现一块刺眼的白板。
      theme: { current: builtTheme, path: `${VENDOR_CDN}/dist/css/content-theme` },
      hljs: { enable: true, lineNumber: false, style: builtTheme === 'dark' ? 'github-dark' : 'github' },
      math: { engine: 'KaTeX' },
      /**
       * 把正文里的 attachment://<id> 换成真实可访问的 URL。
       *
       * 这一处只覆盖**预览区**（sv 模式右栏）。wysiwyg 模式的正文不经过
       * 这个回调，走的是下面 upload.renderLinkDest，两处都要写。
       */
      transform(html: string): string {
        return html.replace(ATTACHMENT_REF_RE, (_m, id) => attachmentURL(id))
      },
    },
    upload: {
      accept: 'image/*,.pdf,.txt,.md,.docx,.xlsx,.pptx',
      // 不用 accept 里的 filename 过滤：浏览器给 accept 只是提示，
      // 真正的限制在服务端（大小与类型），前端再拦一遍只会拦错。
      multiple: true,
      handler: handleFiles,
    },
    input: () => {
      if (suppress) return
      emit('update:modelValue', readValue())
    },
    after: () => {
      // 记住初始值，供外部判断是否有未保存改动。
      vd.value = v
      initError.value = ''
      clearTimeout(bootTimer)

      /*
       * 交接占位文本框里用户已经敲下的字。
       *
       * suppress 必须包住这次 setValue：否则会触发一次 input 回调，
       * 把值再 emit 出去，外层以为用户改了内容而点亮「未保存」。
       */
      if (pendingText.value && pendingText.value !== v.getValue()) {
        suppress = true
        try {
          v.setValue(pendingText.value)
          emit('update:modelValue', readValue())
        } finally {
          suppress = false
        }
      }

      // 就绪标志置位后模板才撤掉占位文本框、露出编辑器。
      ready.value = true

      // 初始化完成后再装渲染回调与观察器：lute 是异步加载的，
      // 太早设置会被覆盖。
      installRenderers()
      startObserver()
    },
  })

  // Vditor 的资源加载是「静默失败」：脚本 404 时它既不抛错也不提示，
  // 只是永远走不到 after 回调。这里用超时兜住这种情况，给出可见提示。
  clearTimeout(bootTimer)
  bootTimer = window.setTimeout(() => {
    if (!host.value?.querySelector('.vditor')) {
      initError.value = '编辑器加载失败：未能载入渲染资源（/vditor/）。请检查前端资源是否完整部署。'
    }
  }, 8000)
}

/**
 * 上传文件并插入引用。
 *
 * 走 FormData 直传：先拿到附件 id，再往正文插 attachment://id。
 * 不做 base64 内联，理由见文件头注释。
 *
 * 返回 null 是 Vditor 的约定：handler 返回字符串会被它当成
 * 「要插入的 Markdown」自动塞进正文。我们自己控制插入时机与格式，
 * 所以一律返回 null，避免图片被插两次。
 */
async function handleFiles(files: File[]): Promise<null> {
  for (const f of files) {
    uploading.value++
    try {
      const fd = new FormData()
      fd.append('file', f)
      const a = await api.post<Attachment | { items: Attachment[] }>(
        `/api/v1/tasks/${props.taskId}/attachments`,
        fd,
      )
      const item = 'items' in a ? a.items[0] : a
      if (!item) throw new Error('上传未返回附件信息')
      emit('attached', item)

      // 只有图片插进正文；其它类型放在附件区，正文里插一行链接反而碍眼。
      if (item.mediaType.startsWith('image/')) {
        insertText(`\n![${item.name}](${attachmentRef(item.id)})\n`)
      }
    } catch (e) {
      emit('error', e instanceof Error ? e.message : '上传失败')
    } finally {
      uploading.value--
    }
  }
  return null
}

/** 在光标处插入文本。 */
function insertText(text: string) {
  if (!vd.value) return
  suppress = true
  try {
    vd.value.insertValue(text, true)
    emit('update:modelValue', readValue())
  } finally {
    suppress = false
  }
}

/**
 * 读出正文 Markdown，并把附件的绝对地址还原成 attachment://<id>。
 *
 * 为什么需要还原：为了让图片能显示，渲染时（renderLinkDest / transform）
 * 把 attachment://<id> 改写成了 /api/v1/attachments/<id>。但**存储必须
 * 保留 attachment:// 形式**，否则：
 *   - 换个部署前缀（挂到 /app/ 下）历史正文全废；
 *   - 导出、复制正文到别处时，那些绝对路径指向的是这个实例，不是内容；
 *   - 「附件被删 → 正文一眼看出碎图」这个能力也失效。
 * 所以渲染出去是 URL，存回来是标记，写在一进一出两个点。
 *
 * 只还原本实例的接口前缀，不误伤用户正文里真实存在的外链。
 */
function readValue(): string {
  const raw = vd.value?.getValue() ?? ''
  return restoreAttachmentRefs(raw)
}

/**
 * 给 lute 装上「把 attachment:// 渲染成真实 URL」的回调。
 *
 * 为什么要在 after 里手动设、而不是在 options 里配 renderers：
 *   options.renderers 只被注册给 Md2HTML（预览区用）。wysiwyg 模式的
 *   正文走的是 Md2VditorDOM / HTML2VditorDOM，两张渲染表都得单独设。
 *
 * 但光靠它不够：insertValue 在 wysiwyg 模式下是直接把 HTML 写进
 * contenteditable，根本不经过 lute；粘贴同样。所以真正的兜底在
 * rewriteAttachmentSrc()——它盯的是渲染完的 DOM。
 */
function installRenderers() {
  const inst = (vd.value as unknown as { lute?: { SetJSRenderers?: (o: unknown) => void } })?.lute
  if (!inst?.SetJSRenderers) return
  const dest = (node: unknown, entering: boolean) => {
    if (!entering) return ['', 1]
    const raw = (node as { TokensStr?: () => string }).TokensStr?.() ?? ''
    const m = /^attachment:\/\/([A-Za-z0-9_-]+)$/.exec(raw)
    return [m ? attachmentURL(m[1]) : raw, 1]
  }
  try {
    inst.SetJSRenderers({
      renderers: {
        Md2VditorDOM: { renderLinkDest: dest },
        HTML2VditorDOM: { renderLinkDest: dest },
        Md2VditorIRDOM: { renderLinkDest: dest },
        HTML2VditorIRDOM: { renderLinkDest: dest },
        Md2VditorSVDOM: { renderLinkDest: dest },
        Md2HTML: { renderLinkDest: dest },
      },
    })
  } catch {
    // 装不上不该阻断编辑，rewriteAttachmentSrc 会兜住。
  }
}

/**
 * 把容器里 src 还是 attachment:// 的图片改成真实地址。
 *
 * 浏览器不认识 attachment:// 这个 scheme，直接挂在 <img src> 上会得到
 *   net::ERR_UNKNOWN_URL_SCHEME
 * 图片永远是破的，而且**不产生 JS 异常**，只表现为「图不显示」，
 * 排查时极易误判成样式或权限问题。
 *
 * 为什么用 MutationObserver 而不是在各个入口各调一次：
 *   会改动 DOM 的路径太多（初始渲染、setValue、insertValue、粘贴、
 *   切换模式、撤销重做），逐个挂钩必然漏。观察器只看结果，
 *   而且是幂等的——改完的 src 不再匹配前缀，不会自我循环。
 */
let observer: MutationObserver | null = null

function rewriteAttachmentSrc() {
  const root = host.value
  if (!root) return
  for (const img of root.querySelectorAll('img[src^="attachment://"]')) {
    const m = /^attachment:\/\/([A-Za-z0-9_-]+)$/.exec(img.getAttribute('src') || '')
    if (m) img.setAttribute('src', attachmentURL(m[1]))
  }
}

function startObserver() {
  stopObserver()
  if (!host.value) return
  observer = new MutationObserver(() => rewriteAttachmentSrc())
  observer.observe(host.value, {
    childList: true,
    subtree: true,
    attributes: true,
    attributeFilter: ['src'],
  })
  rewriteAttachmentSrc()
}

function stopObserver() {
  observer?.disconnect()
  observer = null
}

/**
 * 跟随主题切换重建编辑器。
 *
 * Vditor 的配色在构造时就定死了（正文主题靠 <link> 引入的 css、
 * 高亮靠 hljs 的样式注入），运行时改不动。所以主题一变就整块重建。
 *
 * 用 MutationObserver 盯 <html data-theme> 是唯一不需要改 auth store
 * 的办法：applyTheme() 只是 setAttribute，没有导出事件。顺便也监听
 * 系统偏好，处理 data-theme 缺席（= system）时用户改系统设置的情况。
 */
let themeObserver: MutationObserver | null = null
let mql: MediaQueryList | null = null

function onThemeMaybeChanged() {
  const next = resolveTheme()
  if (next === builtTheme || !vd.value) return
  // 重建时把当前内容带过去，readValue 负责还原 attachment:// 形式。
  const current = readValue()
  build(current)
}

function startThemeWatch() {
  themeObserver = new MutationObserver(onThemeMaybeChanged)
  themeObserver.observe(document.documentElement, {
    attributes: true,
    attributeFilter: ['data-theme'],
  })
  mql = window.matchMedia?.('(prefers-color-scheme: dark)') ?? null
  mql?.addEventListener('change', onThemeMaybeChanged)
}

function stopThemeWatch() {
  themeObserver?.disconnect()
  themeObserver = null
  mql?.removeEventListener('change', onThemeMaybeChanged)
  mql = null
}

/** 切换模式。内容原样带过去。 */
function switchMode(next: Mode) {
  if (next === mode.value) return
  // 用 readValue 而不是 getValue：重建时传进去的必须是 attachment://
  // 形式，否则新实例的 contenteditable 里会带着上一个实例的绝对 URL。
  const current = vd.value ? readValue() : props.modelValue
  mode.value = next
  build(current)
}

// 外部内容变化（切换任务、保存后回填）要同步进编辑器。
// 只在值确实不同时写，避免打断正在输入的用户。
watch(
  () => props.modelValue,
  (next) => {
    const cur = readValue()
    if (cur === next) return
    suppress = true
    try {
      vd.value?.setValue(next ?? '')
    } finally {
      suppress = false
    }
  },
)

// 只有切换任务才重建：同一个编辑器实例跨任务复用会残留撤销栈，
// 用户在新任务里按 Ctrl+Z 会看到上一条任务的内容。
watch(
  () => props.taskId,
  () => build(props.modelValue ?? ''),
)

onMounted(() => {
  build(props.modelValue ?? '')
  startThemeWatch()
})
onBeforeUnmount(() => {
  stopThemeWatch()
  destroy()
})
</script>

<template>
  <div class="md">
    <div class="md-head">
      <!-- 模式切换用分段控件而不是两个独立胶囊：
           它们是互斥的两选一，分段控件天然表达这一点。 -->
      <div class="modes" role="group" aria-label="编辑模式">
        <button
          class="mode"
          type="button"
          :class="{ on: mode === 'wysiwyg' }"
          :aria-pressed="mode === 'wysiwyg'"
          @click="switchMode('wysiwyg')"
        >
          所见即所得
        </button>
        <button
          class="mode"
          type="button"
          :class="{ on: mode === 'sv' }"
          :aria-pressed="mode === 'sv'"
          @click="switchMode('sv')"
        >
          源码 / 预览
        </button>
      </div>
      <Transition name="fade">
        <span v-if="uploading" class="hint">上传中…</span>
      </Transition>
    </div>

    <!--
      资源加载失败时 Vditor 不会抛错，容器就那么空着。没这层兜底，
      用户看到的是一个空的灰框，不知道是加载中还是坏了，也没法自救
      （正文还在，但改不了）。降级成纯文本框至少能继续编辑。
    -->
    <div v-if="initError" class="fallback">
      <p class="err">{{ initError }}</p>
      <textarea
        class="ta"
        :value="modelValue"
        placeholder="编辑器资源加载失败，已降级为纯文本编辑"
        @input="emit('update:modelValue', ($event.target as HTMLTextAreaElement).value)"
      />
    </div>

    <!--
      就绪前的占位：一个可立即输入的纯文本框，**盖在**编辑器容器上面，
      而不是把容器藏起来。

      为什么是覆盖而不是替换：Vditor 在初始化时量容器尺寸来排版工具栏
      和正文区。容器若处在 display:none 里，量到的是 0×0，工具栏会挤成一
      行图标、正文区高度算错——等它显示出来就是一坨错位的布局。
      所以容器必须始终可见、始终有尺寸，占位层浮在它上面。
    -->
    <div class="body-wrap">
      <div v-show="!initError" ref="host" class="md-host" />

      <div v-if="!initError && !ready" class="booting">
        <textarea
          v-model="pendingText"
          class="ta"
          placeholder="正在载入编辑器，可以先写…"
          aria-label="正文"
        />
        <p class="booting-hint">编辑器载入中，敲下的内容不会丢</p>
      </div>
    </div>
  </div>
</template>

<style scoped>
.md {
  display: flex;
  flex-direction: column;
  gap: var(--sp-2);
}

.md-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: var(--sp-2);
}

/* ---- 模式切换：分段控件 ---- */

.modes {
  display: inline-flex;
  gap: 2px;
  padding: 2px;
  background: var(--bg-sunken);
  border-radius: var(--radius-sm);
}

.mode {
  padding: 3px 10px;
  background: transparent;
  border: none;
  border-radius: 4px;
  color: var(--text-faint);
  font-size: var(--fs-xs);
  transition:
    background-color var(--dur-fast) var(--ease),
    color var(--dur-fast) var(--ease),
    box-shadow var(--dur-fast) var(--ease);
}

.mode:hover:not(.on) {
  color: var(--text);
}

.mode.on {
  background: var(--bg-elevated);
  box-shadow: var(--shadow-xs);
  color: var(--text);
  font-weight: 550;
}

.hint {
  color: var(--text-faint);
  font-size: var(--fs-xs);
}

.fade-enter-active,
.fade-leave-active {
  transition: opacity var(--dur-fast) var(--ease);
}

.fade-enter-from,
.fade-leave-to {
  opacity: 0;
}

.fallback {
  display: flex;
  flex-direction: column;
  gap: var(--sp-2);
}

.err {
  margin: 0;
  padding: 8px 10px;
  background: var(--danger-soft);
  border-left: 3px solid var(--danger);
  border-radius: var(--radius-sm);
  color: var(--danger);
  font-size: var(--fs-sm);
}

.ta {
  width: 100%;
  min-height: 240px;
  padding: 10px 12px;
  background: var(--bg);
  border: 1px solid var(--border);
  border-radius: var(--radius-sm);
  color: var(--text);
  font-family: inherit;
  font-size: var(--fs-base);
  line-height: 1.7;
  resize: vertical;
}

/*
  把 Vditor 自带的调色板顶掉，改用它自己的变量名接设计令牌。

  Vditor 的 .vditor--dark 是一套独立的灰蓝系统（#24292e / #2f363d /
  #d1d5da），跟本项目的暖调纸面和玉色强调完全不是一路；如果留着它，
  深色模式下正文区会是一块冷灰的「异类」，和周围对不上。它内部所有
  颜色都走这几个变量，所以只要覆盖变量就能整块接上，不用逐个元素去改。

  变量放在 .md 上而不是 .md-host 上：Vditor 初始化时会把 vditor 类加到
  容器**自己**身上（跑起来之后 .md-host 的 className 是 "md-host vditor"），
  所以 `.md-host :deep(.vditor)` 这种后代选择器一个都匹配不到——之前
  深色下正文区一直是白板，就是因为变量写在那里，从未生效过。变量可继承，
  放到外层容器最稳。
*/
.md {
  --border-color: var(--border);
  --second-color: var(--hairline);
  --panel-background-color: var(--bg-elevated);
  --toolbar-background-color: var(--bg-subtle);
  --toolbar-icon-color: var(--text-faint);
  --toolbar-icon-hover-color: var(--accent);
  --textarea-background-color: var(--bg-elevated);
  --textarea-text-color: var(--text);
  --heading-border-color: var(--text-ghost);
  --blockquote-color: var(--text-muted);
}

/* 正文区的外层：给了它 position:relative，占位层才能盖在编辑器上。 */
.body-wrap {
  position: relative;
}

/*
  载入中的占位层。盖在编辑器容器上，背景必须是不透明的——
  半透明会让底下空容器和它自己的边框透上来，看着像重影。
*/
.booting {
  position: absolute;
  inset: 0;
  display: flex;
  flex-direction: column;
  gap: 4px;
  background: var(--bg-elevated);
  border-radius: var(--radius-sm);
}

/* 占位文本框直接铺满，视觉上就是「已经在写」而不是「在等」 */
.booting .ta {
  flex: 1;
  min-height: 0;
  border-color: transparent;
  background: var(--bg-elevated);
  resize: none;
}

.booting-hint {
  position: absolute;
  right: 8px;
  bottom: 6px;
  margin: 0;
  color: var(--text-ghost);
  font-size: var(--fs-2xs);
  pointer-events: none;
}

/*
  高度交给 Vditor 自己管（配置里设了 height），这里只保证宽度铺满、
  边框圆角跟主题一致。Vditor 会往这个容器里塞自己的 .vditor 节点。
*/
.md-host {
  width: 100%;
}

/* 容器本身就是 .vditor，直接在这个元素上写，不用 :deep。
   （同 scoped 块里的 .md-host 是带 data-v 的，能匹配到。） */
.md-host.vditor {
  background: var(--bg-elevated);
  border: 1px solid var(--border);
  border-radius: var(--radius-sm);
  transition: border-color var(--dur-fast) var(--ease);
}

/* 正文区与分屏源码区：Vditor 用 --panel-background-color 上色，
   但那套变量的默认值是浅色主题的白，且 .vditor-reset 还硬编码了
   color: #24292e。两处都得显式压掉，否则深色下是白底黑字。 */
.md-host :deep(.vditor-reset),
.md-host :deep(.vditor-sv) {
  background-color: var(--bg-elevated);
  color: var(--text);
}

/* 引用块与分隔线跟着墨色阶走，不用 Vditor 的灰。 */
.md-host :deep(.vditor-reset blockquote) {
  border-left-color: var(--border-strong);
  color: var(--text-muted);
}

.md-host :deep(.vditor-reset hr) {
  border-top-color: var(--hairline);
}

/*
  行内代码。Vditor 默认给它一块半透明蓝底（rgba(66,133,244,.36)）——
  那是它自己工具栏高亮用的蓝，放在正文里既不是本项目的颜色，深色下
  还是一块明显的亮斑。改成跟纸面下沉色一致，靠边框说明「这是一段代码」。
*/
.md-host :deep(.vditor-reset code:not(.hljs)) {
  padding: 1px 5px;
  background: var(--bg-sunken);
  border: 1px solid var(--hairline);
  border-radius: var(--radius-xs);
  color: var(--text);
  font-size: 0.92em;
}

.md-host :deep(.vditor-reset pre code) {
  padding: 0;
  background: transparent;
  border: none;
}

.md-host :deep(.vditor-reset pre) {
  background: var(--bg-sunken);
  border: 1px solid var(--hairline);
  border-radius: var(--radius-sm);
}

/* 表格斑马纹。Vditor 里这条写死成 #fff，深色下会横插一道白条。 */
.md-host :deep(.vditor-reset table tbody tr:nth-child(2n)) {
  background: transparent;
}

.md-host :deep(.vditor-reset table th),
.md-host :deep(.vditor-reset table td) {
  border-color: var(--border);
}

/*
  任务列表的复选框。Vditor 完全没给这个控件写样式，用的是浏览器原生
  13px 方块；深色下只剩一条几乎看不见的细边，用户不知道那里能点。
  这里重画成和任务列表同一个勾选框语言：圆角方块、选中填充玉色。
*/
.md-host :deep(.vditor-task input[type='checkbox']) {
  width: 15px;
  height: 15px;
  margin: 0 0.45em 0 -1.55em;
  background: var(--bg-elevated);
  border: 1.5px solid var(--border-strong);
  border-radius: var(--radius-xs);
  /* appearance:none 后原生勾号会消失，用背景图补一个 */
  appearance: none;
  cursor: pointer;
  vertical-align: -2px;
  transition:
    background-color var(--dur-fast) var(--ease),
    border-color var(--dur-fast) var(--ease);
}

.md-host :deep(.vditor-task input[type='checkbox']:hover) {
  border-color: var(--accent);
}

.md-host :deep(.vditor-task input[type='checkbox']:checked) {
  background: var(--success) url("data:image/svg+xml,%3Csvg xmlns='http://www.w3.org/2000/svg' viewBox='0 0 12 12'%3E%3Cpath d='M2.5 6.2l2.3 2.3L9.5 3.8' fill='none' stroke='%23fff' stroke-width='1.9' stroke-linecap='round' stroke-linejoin='round'/%3E%3C/svg%3E")
    center / 11px no-repeat;
  border-color: var(--success);
}

.md-host :deep(.vditor-task input[type='checkbox']:focus-visible) {
  outline: none;
  box-shadow: 0 0 0 3px var(--accent-ring);
}

/* 聚焦时整块编辑器加一圈柔光，和输入框是同一套语言 */
.md-host :deep(.vditor:focus-within) {
  border-color: var(--accent);
  box-shadow: 0 0 0 3px var(--accent-ring);
}

/* 工具栏分隔线与按钮悬停统一到设计令牌，别用 Vditor 自带的蓝 */
.md-host :deep(.vditor-toolbar) {
  padding: 0 6px;
  background: var(--bg-subtle);
  border-bottom: 1px solid var(--hairline);
}

.md-host :deep(.vditor-toolbar__item button) {
  color: var(--text-muted);
}

.md-host :deep(.vditor-toolbar__item button:hover) {
  background: var(--bg-sunken);
  color: var(--accent);
}

.md-host :deep(.vditor-reset) {
  font-size: var(--fs-base);
  line-height: 1.75;
}

.md-host :deep(.vditor-reset h1),
.md-host :deep(.vditor-reset h2),
.md-host :deep(.vditor-reset h3) {
  font-family: var(--font-display);
  font-weight: 500;
  letter-spacing: -0.02em;
}

/*
  分屏模式在窄于 520px 时会变成左右各约一半，源码和预览都读不了。
  详情栏放宽到 420px 后基本够用，但在笔记本 1280 宽加侧栏的情况下
  仍可能不够。这里给一个明确的降级：窄时只显示源码，预览交给
  工具栏的眼睛按钮手动切换，而不是给两块都不能用的半栏。
*/
.md-host :deep(.vditor-sv) {
  min-width: 0;
}

@media (max-width: 1360px) {
  .md-host :deep(.vditor-sv .vditor-preview) {
    display: none;
  }

  .md-host :deep(.vditor-sv) {
    width: 100% !important;
  }
}
</style>