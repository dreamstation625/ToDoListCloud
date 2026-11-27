<script setup lang="ts">
/**
 * 任务详情面板。
 *
 * 编辑与状态转换刻意分成两条路径：
 *   - 字段改动走 PATCH，需要回传读取到的 version，冲突时提示刷新；
 *   - 完成/取消/重开走专用端点，不需要 version。
 * 这个区分来自后端约定（完成动作要写截止快照，不能和改排期混在
 * 同一次提交里），前端照做，避免出现「改了排期又完成」的歧义顺序。
 */
import { computed, ref, watch } from 'vue'
import MarkdownEditor from '@/components/MarkdownEditor.vue'
import AttachmentPanel from '@/components/AttachmentPanel.vue'
import { api } from '@/lib/api'
import { formatPlan } from '@/lib/datetime'
import {
  STATUS_LABEL,
  attachmentRef,
  isOpen,
  type Attachment,
  type ProjectNode,
  type Task,
  type TaskStatus,
} from '@/lib/types'
import { useWorkbenchStore } from '@/stores/workbench'

const props = defineProps<{
  task: Task
}>()

const emit = defineEmits<{
  (e: 'close'): void
  (e: 'updated', task: Task): void
  (e: 'deleted', id: string): void
}>()

const wb = useWorkbenchStore()

const title = ref(props.task.title)
const body = ref(props.task.body ?? '')
const projectID = ref(props.task.projectId)
const endDate = ref(props.task.plannedEnd?.kind === 'date' ? (props.task.plannedEnd.date ?? '') : '')
const endAt = ref(props.task.plannedEnd?.kind === 'date_time' ? toLocalInput(props.task.plannedEnd.at ?? '') : '')
const endKind = ref<'none' | 'date' | 'date_time'>(
  props.task.plannedEnd ? props.task.plannedEnd.kind : 'none',
)
const priority = ref(props.task.priority)
const estimate = ref(props.task.estimateMinutes?.toString() ?? '')

const saving = ref(false)
const err = ref('')
const okHint = ref('')

// 附件列表。切换任务时重新拉，上传/移除后也重新拉——
// 让服务端作为唯一事实来源，不在前端猜预览状态怎么变。
const attachments = ref<Attachment[]>([])
const attErr = ref('')

async function loadAttachments() {
  attErr.value = ''
  try {
    const res = await api.get<{ items: Attachment[] }>(`/api/v1/tasks/${props.task.id}/attachments`)
    attachments.value = res.items ?? []
  } catch (e) {
    // 附件拉取失败不该让整个详情面板不可用：正文和字段还能改。
    attErr.value = e instanceof Error ? e.message : '附件加载失败'
    attachments.value = []
  }
}

// 切换不同任务时重置本地编辑态，否则会带着上一条的内容。
watch(
  () => props.task.id,
  () => {
    title.value = props.task.title
    body.value = props.task.body ?? ''
    projectID.value = props.task.projectId
    endKind.value = props.task.plannedEnd ? props.task.plannedEnd.kind : 'none'
    endDate.value = props.task.plannedEnd?.kind === 'date' ? (props.task.plannedEnd.date ?? '') : ''
    endAt.value =
      props.task.plannedEnd?.kind === 'date_time' ? toLocalInput(props.task.plannedEnd.at ?? '') : ''
    priority.value = props.task.priority
    estimate.value = props.task.estimateMinutes?.toString() ?? ''
    err.value = ''
    okHint.value = ''
    void loadAttachments()
  },
  { immediate: true },
)

/** 编辑器上传/粘贴成功后刷新附件区。 */
function onAttached() {
  void loadAttachments()
}

/** 把附件引用插进正文。 */
function insertAttachment(a: Attachment) {
  const md = `\n![${a.name}](${attachmentRef(a.id)})\n`
  body.value = `${body.value}${md}`
}

/** 把绝对时刻转成 datetime-local 需要的本地无时区格式。 */
function toLocalInput(iso: string): string {
  const t = new Date(iso)
  if (Number.isNaN(t.getTime())) return ''
  const pad = (n: number) => String(n).padStart(2, '0')
  return `${t.getFullYear()}-${pad(t.getMonth() + 1)}-${pad(t.getDate())}T${pad(t.getHours())}:${pad(t.getMinutes())}`
}

/** datetime-local 的值按浏览器本地时区解释，再转成 UTC 绝对时刻提交。 */
function fromLocalInput(v: string): string {
  const t = new Date(v)
  if (Number.isNaN(t.getTime())) return ''
  return t.toISOString().replace(/\.\d{3}Z$/, 'Z')
}

const flatProjects = computed(() => {
  const out: { id: string; label: string }[] = []
  const walk = (nodes: ProjectNode[], depth: number) => {
    for (const n of nodes) {
      out.push({ id: n.id, label: `${'　'.repeat(depth)}${n.name}` })
      if (n.children?.length) walk(n.children, depth + 1)
    }
  }
  walk(wb.projects, 0)
  return out
})

const done = computed(() => !isOpen(props.task.status))

const planEndPayload = computed(() => {
  if (endKind.value === 'date' && endDate.value) {
    return { kind: 'date', date: endDate.value, timeZone: wb.timeZone }
  }
  if (endKind.value === 'date_time' && endAt.value) {
    return { kind: 'date_time', at: fromLocalInput(endAt.value), timeZone: wb.timeZone }
  }
  return null
})

async function save() {
  if (saving.value) return
  saving.value = true
  err.value = ''
  okHint.value = ''
  try {
    const payload: Record<string, unknown> = {
      version: props.task.version,
      title: title.value.trim(),
      body: body.value,
      priority: priority.value,
      projectId: projectID.value,
      plannedEnd: planEndPayload.value,
      estimateMinutes: estimate.value === '' ? null : Number(estimate.value),
    }
    const updated = await api.patch<Task>(`/api/v1/tasks/${props.task.id}`, payload)
    emit('updated', updated)
    okHint.value = '已保存'
  } catch (e) {
    err.value = describeError(e)
  } finally {
    saving.value = false
  }
}

async function transition(kind: 'complete' | 'cancel' | 'reopen') {
  if (saving.value) return
  saving.value = true
  err.value = ''
  try {
    const updated = await api.post<Task>(`/api/v1/tasks/${props.task.id}/${kind}`)
    emit('updated', updated)
  } catch (e) {
    err.value = describeError(e)
  } finally {
    saving.value = false
  }
}

async function remove() {
  if (!window.confirm(`删除「${props.task.title}」？任务会进入回收站，可恢复。`)) return
  saving.value = true
  try {
    await api.del(`/api/v1/tasks/${props.task.id}?version=${props.task.version}`)
    emit('deleted', props.task.id)
  } catch (e) {
    err.value = describeError(e)
  } finally {
    saving.value = false
  }
}

/** 把后端的业务错误翻译成人话，特别是版本冲突。 */
function describeError(e: unknown): string {
  if (e instanceof Error) {
    if ('code' in e && (e as { code: string }).code === 'request.version_conflict') {
      return '这条任务在别处被改过了，请关闭后重新打开再改。'
    }
    return e.message
  }
  return '操作失败'
}

const statusLabel = computed(() => STATUS_LABEL[props.task.status as TaskStatus])
const endDisplay = computed(() => formatPlan(props.task.plannedEnd, wb.timeZone))
</script>

<template>
  <aside class="panel">
    <header class="head">
      <span class="status">{{ statusLabel }}</span>
      <button class="close" type="button" aria-label="关闭" @click="emit('close')">✕</button>
    </header>

    <p v-if="err" class="alert alert-error">{{ err }}</p>
    <p v-else-if="okHint" class="alert">{{ okHint }}</p>

    <div class="field">
      <label for="t-title">标题</label>
      <input id="t-title" v-model="title" class="input" type="text" maxlength="500" />
    </div>

    <div class="field">
      <label>备注</label>
      <MarkdownEditor
        v-model="body"
        :task-id="props.task.id"
        @attached="onAttached"
        @error="(m) => (err = m)"
      />
    </div>

    <div class="field">
      <AttachmentPanel
        :task-id="props.task.id"
        :items="attachments"
        @changed="onAttached"
        @insert="insertAttachment"
        @error="(m) => (attErr = m)"
      />
      <p v-if="attErr" class="hint err-text">{{ attErr }}</p>
    </div>

    <div class="field">
      <label for="t-project">所属项目</label>
      <select id="t-project" v-model="projectID" class="input">
        <option v-for="p in flatProjects" :key="p.id" :value="p.id">{{ p.label }}</option>
      </select>
    </div>

    <div class="field">
      <label>计划完成</label>
      <div class="kind">
        <button
          v-for="k in [
            { v: 'none', l: '无' },
            { v: 'date', l: '日期' },
            { v: 'date_time', l: '分钟' },
          ]"
          :key="k.v"
          class="chip"
          type="button"
          :class="{ on: endKind === k.v }"
          @click="endKind = k.v as typeof endKind"
        >
          {{ k.l }}
        </button>
      </div>
      <input v-if="endKind === 'date'" v-model="endDate" class="input" type="date" />
      <input v-if="endKind === 'date_time'" v-model="endAt" class="input" type="datetime-local" />
      <p v-if="endDisplay" class="hint">当前：{{ endDisplay }}</p>
    </div>

    <div class="two">
      <div class="field">
        <label for="t-priority">优先级</label>
        <select id="t-priority" v-model.number="priority" class="input">
          <option :value="2">紧急</option>
          <option :value="1">重要</option>
          <option :value="0">普通</option>
          <option :value="-1">较低</option>
          <option :value="-2">最低</option>
        </select>
      </div>

      <div class="field">
        <label for="t-est">预估分钟</label>
        <input id="t-est" v-model="estimate" class="input" type="number" min="0" />
      </div>
    </div>

    <div class="actions">
      <button class="btn" type="button" :disabled="saving" @click="save">保存</button>
      <button
        v-if="!done"
        class="btn btn-ghost"
        type="button"
        :disabled="saving"
        @click="transition('complete')"
      >
        完成
      </button>
      <button
        v-if="!done"
        class="btn btn-ghost"
        type="button"
        :disabled="saving"
        @click="transition('cancel')"
      >
        取消任务
      </button>
      <button v-else class="btn btn-ghost" type="button" :disabled="saving" @click="transition('reopen')">
        重新打开
      </button>
      <span class="spacer" />
      <button class="btn btn-ghost danger" type="button" :disabled="saving" @click="remove">删除</button>
    </div>
  </aside>
</template>

<style scoped>
.panel {
  display: flex;
  flex-direction: column;
  gap: 14px;
  padding: 16px;
  background: var(--bg-elevated);
  border-left: 1px solid var(--border);
  overflow-y: auto;
}

.head {
  display: flex;
  align-items: center;
  justify-content: space-between;
}

.status {
  padding: 2px 8px;
  background: var(--bg-subtle);
  border-radius: 999px;
  color: var(--text-muted);
  font-size: 12px;
}

.close {
  padding: 2px 6px;
  background: transparent;
  border: none;
  border-radius: 4px;
  color: var(--text-faint);
}

.close:hover {
  background: var(--bg-subtle);
  color: var(--text);
}

.area {
  resize: vertical;
  font-family: inherit;
}

.kind {
  display: flex;
  gap: 6px;
  margin-bottom: 6px;
}

.chip {
  padding: 4px 10px;
  background: var(--bg);
  border: 1px solid var(--border);
  border-radius: 999px;
  color: var(--text-muted);
  font-size: 12.5px;
}

.chip.on {
  background: var(--accent-soft);
  border-color: var(--accent);
  color: var(--accent);
}

.two {
  display: grid;
  grid-template-columns: 1fr 1fr;
  gap: 10px;
}

.hint {
  margin: 4px 0 0;
  color: var(--text-faint);
  font-size: 12px;
}

.err-text {
  color: var(--danger);
}

.actions {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 8px;
  margin-top: 4px;
}

.spacer {
  flex: 1;
}

.danger {
  color: var(--danger);
}

.danger:hover:not(:disabled) {
  background: var(--danger-soft);
}
</style>