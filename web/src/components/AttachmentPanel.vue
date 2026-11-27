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
import { computed, ref, watch } from 'vue'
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
    previewing.value = ''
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

/** 下载走原生链接，不需要 jS 介入。 */
function downloadUrl(a: Attachment): string {
  return a.url ?? `/api/v1/attachments/${a.id}`
}

function previewUrl(a: Attachment): string {
  return a.previewUrl ?? `/api/v1/attachments/${a.id}/preview`
}

const kindOf = (a: Attachment) => previewKind(a.mediaType)

const canPreview = computed(() => (a: Attachment) => a.previewState === 'ready' && !!a.previewUrl)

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
  previewing.value = previewing.value === a.id ? '' : a.id
}
</script>

<template>
  <div class="att">
    <div class="att-head">
      <span class="label">附件</span>
      <button v-if="!readonly" class="btn btn-ghost sm" type="button" :disabled="uploading" @click="pick">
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
        {{ readonly ? '没有附件' : '把文件拖到这里，或点「添加文件」。支持粘贴截图到正文。' }}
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
            <span v-if="stateLabel(a)" class="state" :data-s="a.previewState">{{
              stateLabel(a)
            }}</span>

            <span class="tools">
              <button
                v-if="a.previewState === 'ready'"
                class="mini"
                type="button"
                @click="togglePreview(a)"
              >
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
              <button v-if="!readonly" class="mini danger" type="button" @click="remove(a)">
                移除
              </button>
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
}

.label {
  color: var(--text-faint);
  font-size: 11.5px;
  letter-spacing: 0.04em;
  text-transform: uppercase;
}

.sm {
  padding: 3px 10px;
  font-size: 12px;
}

.drop {
  border: 1px dashed var(--border);
  border-radius: var(--radius-sm);
  padding: 6px;
}

.drop.over {
  border-color: var(--accent);
  background: var(--accent-soft);
}

.drop.empty {
  padding: 12px 8px;
}

.drop-hint {
  margin: 0;
  color: var(--text-faint);
  font-size: 12px;
  line-height: 1.5;
  text-align: center;
}

.list {
  display: flex;
  flex-direction: column;
  gap: 2px;
  margin: 0;
  padding: 0;
  list-style: none;
}

.item {
  border-radius: 4px;
}

.item:hover {
  background: var(--bg-subtle);
}

.row {
  display: flex;
  align-items: center;
  gap: 6px;
  padding: 4px 4px;
}

.icon {
  flex: none;
  width: 26px;
  padding: 1px 0;
  background: var(--bg);
  border: 1px solid var(--border);
  border-radius: 3px;
  color: var(--text-faint);
  font-size: 10px;
  text-align: center;
}

.name {
  flex: 1;
  overflow: hidden;
  color: var(--text);
  font-size: 12.5px;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.size {
  flex: none;
  color: var(--text-faint);
  font-size: 11.5px;
}

.state {
  flex: none;
  padding: 1px 6px;
  border-radius: 999px;
  font-size: 11px;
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
  background: var(--bg);
  color: var(--text-faint);
}

.tools {
  display: flex;
  flex: none;
  gap: 2px;
  opacity: 0;
}

.item:hover .tools {
  opacity: 1;
}

.mini {
  padding: 1px 5px;
  background: transparent;
  border: none;
  border-radius: 3px;
  color: var(--text-faint);
  font-size: 11.5px;
  text-decoration: none;
}

.mini:hover {
  background: var(--bg);
  color: var(--text);
}

.mini.danger:hover {
  color: var(--danger);
}

.preview {
  padding: 6px 4px 10px 36px;
}

.preview img {
  max-width: 100%;
  border-radius: 4px;
}

.preview video,
.preview embed,
.preview iframe {
  width: 100%;
  height: 320px;
  border: 1px solid var(--border);
  border-radius: 4px;
  background: var(--bg);
}

.hint {
  margin: 0;
  color: var(--text-faint);
  font-size: 12px;
}

.hidden {
  display: none;
}
</style>