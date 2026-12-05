<script setup lang="ts">
/**
 * 任务附件面板：上传、预览、下载、移除。
 *
 * 关键取舍：
 *
 * - **预览状态是四态，不是「能/不能」**。pending（转换中）、failed（转换
 *   失败）、unsupported（没装转换器或不支持）三种情况界面上给的动作
 *   都是「下载」，但文案不同——把 failed 说成「不支持」，用户会放弃一个
 *   本来重试就能成功的文件。
 *
 * - **移除前先问引用影响**。正文里 `attachment://<id>` 还有几处引用，
 *   后端会算好并在 409 里带回来。直接删掉会让正文留下碎图，而用户往往
 *   不知道那张图是哪来的。
 *
 * - **预览用 <img>/<video>/<embed> 直接指向接口**，不预先 fetch 成 blob。
 *   走 blob 会丢掉 Range 支持（大视频拖不动），也没法利用浏览器缓存。
 */
import { computed, nextTick, ref, watch } from 'vue'
import { api, ApiError } from '@/lib/api'
import { formatBytes, previewKind, type Attachment } from '@/lib/types'

const props = defineProps<{
  taskId: string
  /** 由外层传入，上传成功后外层也会 refresh，这里共用同一份列表。 */
  items: Attachment[]
  readonly?: boolean
}>()

const emit = defineEmits<{
  (e: 'changed'): void
  (e: 'error', msg: string): void
  (e: 'insert', a: Attachment): void
}>()

const uploading = ref(false)
const fileInput = ref<HTMLInputElement | null>(null)
const dragOver = ref(false)
const localErr = ref('')

/**
 * 预览中的附件 id。
 *
 * 只在这一条上渲染放大视图：列表里每项都给一个大预览会把面板撑爆，
 * 而且多个视频同时加载会明显卡。
 */
const previewing = ref('')

const hasItems = computed(() => props.items.length > 0)

watch(
  () => props.taskId,
  () => {
    // 换任务时必须中止 docx 加载并清 DOM：慢网络下旧请求回来会把
    // 上一个任务的文档画进新面板，看起来像串号。
    closePreview()
    localErr.value = ''
  },
)

async function upload(files: FileList | File[] | null) {
  if (!files || props.readonly) return
  const list = Array.from(files)
  if (!list.length) return

  uploading.value = true
  localErr.value = ''
  try {
    for (const f of list) {
      const fd = new FormData()
      fd.append('file', f)
      await api.post<Attachment | { items: Attachment[] }>(
        `/api/v1/tasks/${props.taskId}/attachments`,
        fd,
      )
    }
    emit('changed')
  } catch (e) {
    // 上限错误单独说清楚，用户才能知道该压图还是分卷。
    if (e instanceof ApiError && e.code === 'attachment.too_large') {
      localErr.value = `${e.message}。可以先压缩，或换一个更小的文件。`
    } else if (e instanceof ApiError && e.code === 'request.invalid_argument') {
      localErr.value = e.message
    } else {
      localErr.value = e instanceof Error ? e.message : '上传失败'
    }
  } finally {
    uploading.value = false
    // 允许重复上传同一个文件：清空 value，否则 change 不再触发。
    if (fileInput.value) fileInput.value.value = ''
  }
}

function pick() {
  fileInput.value?.click()
}

function onDrop(e: DragEvent) {
  dragOver.value = false
  void upload(e.dataTransfer?.files ?? null)
}

/** 下载走原生链接，不需要 JS 介入。 */
function downloadUrl(a: Attachment): string {
  return a.url ?? `/api/v1/attachments/${a.id}`
}

function previewUrl(a: Attachment): string {
  return a.previewUrl ?? `/api/v1/attachments/${a.id}/preview`
}

const kindOf = (a: Attachment) => previewKind(a.mediaType)

const canPreview = (a: Attachment) => a.previewState === 'ready' && !!a.previewUrl

/** 预览状态的说明文字。 */
function stateLabel(a: Attachment): string {
  switch (a.previewState) {
    case 'pending':
      return '预览生成中'
    case 'failed':
      return '预览生成失败'
    case 'unsupported':
      return '不支持在线预览'
    default:
      return ''
  }
}

/**
 * 移除附件。
 *
 * 先不带 force，让后端返回引用数；有引用时弹确认框，用户点头
 * 才带 force=1 再删一次。这样「误点删除」不会被静默接受。
 */
async function remove(a: Attachment) {
  if (props.readonly) return
  try {
    await api.del(`/api/v1/attachments/${a.id}`)
    emit('changed')
    return
  } catch (e) {
    if (!(e instanceof ApiError) || e.code !== 'attachment.in_use') {
      emit('error', e instanceof Error ? e.message : '移除失败')
      return
    }
    // 有引用：告知具体处数，让用户自己决定。
    const ok = window.confirm(
      `${e.message}。\n\n确认移除后，正文里对应位置会显示为缺失图片。仍要移除吗？`,
    )
    if (!ok) return
    try {
      await api.del(`/api/v1/attachments/${a.id}?force=1`)
      emit('changed')
    } catch (e2) {
      emit('error', e2 instanceof Error ? e2.message : '移除失败')
    }
  }
}

function togglePreview(a: Attachment) {
  if (previewing.value === a.id) {
    closePreview()
    return
  }
  previewing.value = a.id
  if (kindOf(a) === 'docx') {
    void loadDocx(a)
  }
}

/* ── docx 前端渲染 ──────────────────────────────────────────────────────
 *
 * docx 不用 <embed>/<iframe>，浏览器不会直接显示 OOXML。
 * 这里拉原始文件交给 docx-preview 解析排版（见 lib/docx.ts）。
 *
 * 三个要处理的状态：loading / error / 已渲染。错误按原因给不同文案
 * ——「文件损坏」和「网络断了」对用户意味着完全不同的下一步。
 */
const docxState = ref<'idle' | 'loading' | 'error'>('idle')
const docxErr = ref('')
/** 正在进行的 docx 加载，切换附件或收起时取消，避免把旧文件画进新容器。 */
let docxAbort: AbortController | null = null
/** 当前渲染目标。用 ref 而不是 querySelector，避免同一面板多实例时选错。 */
const docxHost = ref<HTMLElement | null>(null)

function closePreview() {
  previewing.value = ''
  docxAbort?.abort()
  docxAbort = null
  docxState.value = 'idle'
  docxErr.value = ''
  // 清掉上次渲染的 DOM，否则下次打开会先闪一下旧内容。
  docxHost.value?.replaceChildren()
}

async function loadDocx(a: Attachment) {
  docxState.value = 'loading'
  docxErr.value = ''
  docxAbort?.abort()
  const ac = new AbortController()
  docxAbort = ac

  // 等一帧让 v-if 的容器挂上，否则 docxHost 还是 null。
  await nextTick()
  const host = docxHost.value
  if (!host) return
  host.replaceChildren()

  try {
    // 动态导入：docx-preview + jszip 解压后约 1.2 MB，压缩后 150 kB 量级。
    // 静态 import 会把它打进 WorkbenchView 的主 chunk，让所有用户都下载
    // 解析器——而绝大多数人从不预览 docx。改成按需加载后，只有真正
    // 点开预览的那一次才拉这个 chunk。
    const { renderDocxInto } = await import('@/lib/docx')
    await renderDocxInto(host, previewUrl(a), { signal: ac.signal })
    if (!ac.signal.aborted) docxState.value = 'idle'
  } catch (e) {
    if (e instanceof DOMException && e.name === 'AbortError') return
    if (ac.signal.aborted) return
    docxState.value = 'error'
    docxErr.value = docxErrorText(e)
  }
}

/** 把渲染失败的原因翻成用户能据此行动的话。 */
function docxErrorText(e: unknown): string {
  // 这里不去 import DocxError 的类型：它来自动态 chunk，静态引用会把
  // 整个模块重新拉进主 bundle。按 kind 字段判形状即可。
  const kind = (e as { kind?: string } | null)?.kind
  switch (kind) {
    case 'network':
      return '读取文档失败，检查网络后重试。'
    case 'corrupt':
      return '文档解析失败，文件可能已损坏或不是标准 docx。'
    case 'empty':
      return '文档是空的。'
  }
  return '预览失败，请下载后查看。'
}
</script>

<template>
  <div class="att">
    <div class="att-head">
      <span class="field-label">附件</span>
      <button v-if="!readonly" class="add-btn" type="button" :disabled="uploading" @click="pick">
        <svg viewBox="0 0 14 14" width="12" height="12" aria-hidden="true">
          <path d="M7 2.8v8.4M2.8 7h8.4" />
        </svg>
        {{ uploading ? '上传中…' : '添加文件' }}
      </button>
    </div>

    <p v-if="localErr" class="alert alert-error">{{ localErr }}</p>

    <!--
      拖拽区始终可见（没有附件时它就是空态）。只在列表为空时渲染一个
      「把文件拖到这里」的提示，用户第一次进来就知道这条路存在。
    -->
    <div
      class="drop"
      :class="{ over: dragOver, empty: !hasItems }"
      @dragover.prevent="dragOver = true"
      @dragleave="dragOver = false"
      @drop.prevent="onDrop"
    >
      <p v-if="!hasItems" class="drop-hint">
        <template v-if="readonly">没有附件</template>
        <template v-else>拖放文件，或点上方「添加文件」</template>
      </p>

      <ul v-else class="list">
        <li v-for="a in items" :key="a.id" class="item">
          <div class="row">
            <span class="icon" :data-kind="kindOf(a)">{{
              kindOf(a) === 'image'
                ? '图'
                : kindOf(a) === 'video'
                  ? '影'
                  : kindOf(a) === 'audio'
                    ? '音'
                    : kindOf(a) === 'pdf'
                      ? 'PDF'
                      : '文'
            }}</span>
            <span class="name" :title="a.name">{{ a.name }}</span>
            <span class="size">{{ formatBytes(a.sizeBytes) }}</span>
            <span v-if="stateLabel(a)" class="state" :data-s="a.previewState">{{ stateLabel(a) }}</span>

            <span class="tools">
              <button v-if="a.previewState === 'ready'" class="mini" type="button" @click="togglePreview(a)">
                {{ previewing === a.id ? '收起' : '预览' }}
              </button>
              <!-- 预览不可用时也要能用，这正是「转换失败或格式不支持时可以下载原文件」 -->
              <a class="mini" :href="downloadUrl(a)" download>下载</a>
              <button
                v-if="!readonly && kindOf(a) === 'image'"
                class="mini"
                type="button"
                title="插入到正文"
                @click="emit('insert', a)"
              >
                插入
              </button>
              <button v-if="!readonly" class="mini danger" type="button" @click="remove(a)">移除</button>
            </span>
          </div>

          <!-- 展开预览。按类型选标签，不做「一律 iframe」那种偷懒实现。 -->
          <div v-if="previewing === a.id && canPreview(a)" class="preview">
            <img v-if="kindOf(a) === 'image'" :src="previewUrl(a)" :alt="a.name" />
            <video v-else-if="kindOf(a) === 'video'" :src="previewUrl(a)" controls />
            <audio v-else-if="kindOf(a) === 'audio'" :src="previewUrl(a)" controls />
            <!-- PDF 用 embed：浏览器内置阅读器在 embed 里比 iframe 稳，
                 且能吃到 Range 支持 -->
            <embed v-else-if="kindOf(a) === 'pdf'" :src="previewUrl(a)" type="application/pdf" />
            <iframe v-else-if="kindOf(a) === 'text'" :src="previewUrl(a)" title="文本预览" />

            <!-- docx：浏览器不会直接显示 OOXML，交给 docx-preview 解析。
                 内容由 JS 写进容器，所以这里不能是自闭合标签。 -->
            <template v-else-if="kindOf(a) === 'docx'">
              <p v-if="docxState === 'loading'" class="docx-hint">正在解析文档…</p>
              <p v-else-if="docxState === 'error'" class="docx-hint docx-hint-err">{{ docxErr }}</p>
              <div ref="docxHost" class="docx-view" :data-loading="docxState === 'loading'" />
            </template>

            <p v-else class="hint">
              这类文件没有内置预览。
              <a :href="downloadUrl(a)" download>下载后查看</a>
            </p>
          </div>
        </li>
      </ul>
    </div>

    <input
      ref="fileInput"
      type="file"
      multiple
      class="hidden"
      @change="upload(($event.target as HTMLInputElement).files)"
    />
  </div>
</template>

<style scoped>
.att {
  display: flex;
  flex-direction: column;
  gap: 6px;
}

.att-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: var(--sp-2);
}

.field-label {
  color: var(--text-faint);
  font-size: var(--fs-xs);
  font-weight: 600;
  letter-spacing: 0.08em;
  text-transform: uppercase;
}

/* 「添加文件」是次要动作，做成幽灵按钮而不是实心：
   这一屏的主按钮是底部的「保存」 */
.add-btn {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  padding: 2px 8px;
  background: transparent;
  border: 1px solid var(--border);
  border-radius: var(--radius-full);
  color: var(--text-muted);
  font-size: var(--fs-xs);
  transition:
    background-color var(--dur-fast) var(--ease),
    border-color var(--dur-fast) var(--ease),
    color var(--dur-fast) var(--ease);
}

.add-btn svg {
  fill: none;
  stroke: currentColor;
  stroke-linecap: round;
  stroke-width: 1.6;
}

.add-btn:hover:not(:disabled) {
  background: var(--bg-subtle);
  border-color: var(--accent);
  color: var(--accent);
}

/* 虚线意味着「可投放」，实线会看起来像已经填满的区域 */
.drop {
  padding: 6px;
  border: 1px dashed var(--border-strong);
  border-radius: var(--radius-sm);
  transition:
    border-color var(--dur-fast) var(--ease),
    background-color var(--dur-fast) var(--ease);
}

.drop.over {
  border-color: var(--accent);
  border-style: solid;
  background: var(--accent-softer);
}

.drop.empty {
  padding: 14px 10px;
}

.drop-hint {
  margin: 0;
  color: var(--text-ghost);
  font-size: var(--fs-xs);
  line-height: 1.55;
  text-align: center;
}

.list {
  display: flex;
  flex-direction: column;
  gap: 1px;
  margin: 0;
  padding: 0;
  list-style: none;
}

.item {
  border-radius: var(--radius-xs);
  transition: background-color var(--dur-fast) var(--ease);
}

.item:hover {
  background: hsl(220 14% 13% / 3.6%);
}

.row {
  display: flex;
  align-items: center;
  gap: 7px;
  padding: 4px 5px;
}

.icon {
  flex: none;
  width: 24px;
  padding: 1px 0;
  background: var(--bg);
  border: 1px solid var(--border);
  border-radius: 3px;
  color: var(--text-faint);
  font-size: 9.5px;
  text-align: center;
}

/* 图片和视频用强调色标记，其余保持中性——一屏附件的类型一眼可辨 */
.icon[data-kind='image'],
.icon[data-kind='video'] {
  border-color: hsl(var(--accent-h) 55% 40% / 20%);
  background: var(--accent-soft);
  color: var(--accent);
}

.name {
  flex: 1;
  overflow: hidden;
  color: var(--text);
  font-size: var(--fs-sm);
  text-overflow: ellipsis;
  white-space: nowrap;
}

.size {
  flex: none;
  color: var(--text-ghost);
  font-size: var(--fs-2xs);
}

.state {
  flex: none;
  padding: 1px 6px;
  border-radius: var(--radius-full);
  font-size: var(--fs-2xs);
}

.state[data-s='pending'] {
  background: var(--accent-soft);
  color: var(--accent);
}

.state[data-s='failed'] {
  background: var(--danger-soft);
  color: var(--danger);
}

.state[data-s='unsupported'] {
  background: var(--bg-sunken);
  color: var(--text-faint);
}

.tools {
  display: flex;
  flex: none;
  gap: 1px;
  opacity: 0;
  transition: opacity var(--dur-fast) var(--ease);
}

.item:hover .tools,
.item:focus-within .tools {
  opacity: 1;
}

/* 触屏没有 hover，附件操作必须常驻可见 */
@media (hover: none) {
  .tools {
    opacity: 0.7;
  }
}

.mini {
  padding: 1px 5px;
  background: transparent;
  border: none;
  border-radius: 3px;
  color: var(--text-faint);
  font-size: var(--fs-xs);
  text-decoration: none;
  transition:
    background-color var(--dur-fast) var(--ease),
    color var(--dur-fast) var(--ease);
}

.mini:hover {
  background: var(--bg);
  color: var(--text);
}

.mini.danger:hover {
  color: var(--danger);
}

.preview {
  padding: 4px 4px 10px 36px;
}

.preview img {
  max-width: 100%;
  border-radius: var(--radius-xs);
}

.preview video,
.preview embed,
.preview iframe {
  width: 100%;
  height: 300px;
  background: var(--bg);
  border: 1px solid var(--border);
  border-radius: var(--radius-xs);
}

.hint {
  margin: 0;
  color: var(--text-faint);
  font-size: var(--fs-xs);
}

/* docx 前端渲染。
 *
 * 高度固定并内部滚动：docx 可能几十页，不限高会把整个面板撑到无法
 * 定位到别的附件。滚动留在容器内，面板长度才稳定。
 *
 * 白底是必须的：文档样式默认假定白纸，深色主题下若继承 --bg 会出现
 * 黑底黑字。字体也钉成常见无衬线，避免文档里的字体名本机没有时
 * 回落到衬线体而显得脏。 */
.docx-view {
  max-height: 420px;
  overflow: auto;
  padding: 12px;
  background: #fff;
  color: #000;
  border: 1px solid var(--border);
  border-radius: var(--radius-xs);
  font-family: -apple-system, 'Segoe UI', 'PingFang SC', 'Microsoft YaHei', sans-serif;
  line-height: 1.6;
}

/* 解析中/失败时留一块同高的占位，避免内容出现时面板高度突跳。 */
.docx-view[data-loading='true'] {
  display: none;
}

.docx-hint {
  margin: 0 0 8px;
  color: var(--text-faint);
  font-size: var(--fs-xs);
}

.docx-hint-err {
  color: var(--danger, #b42318);
}

/* docx-preview 的默认外层带固定 A4 宽度与灰底，在侧栏里会横向溢出。
 * 这里覆盖成自适应宽度。选择器要带 .docx-view 前缀，否则管不到
 * 它注入的子树。 */
.docx-view :deep(.docx-wrapper) {
  padding: 0;
  background: transparent;
}

.docx-view :deep(.docx-wrapper > section.docx) {
  width: auto !important;
  min-width: 0 !important;
  padding: 0 !important;
  margin: 0 0 12px !important;
  box-shadow: none !important;
  border-bottom: 1px dashed var(--border);
}

.docx-view :deep(.docx-wrapper > section.docx:last-child) {
  margin-bottom: 0 !important;
  border-bottom: 0;
}

.hidden {
  display: none;
}
</style>