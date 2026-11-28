<script setup lang="ts">
/**
 * 任务详情面板。
 *
 * 编辑与状态转换刻意分成两条路径：
 *   - 字段改动走 PATCH，需要回传读取到的 version，冲突时提示刷新；
 *   - 完成/取消/重开走专用端点，不需要 version。
 * 这个区分来自后端约定（完成动作要写截止快照，不能和改排期混在
 * 同一次提交里），前端照做，避免出现「改了排期又完成」的歧义顺序。
 *
 * 结构上分成三段：固定头部（状态 + 关闭）、可滚动的编辑器区、
 * 固定底部操作栏。底部固定是因为「保存」必须始终可点——
 * 长正文一滚动，按钮就跑到屏幕外是这类面板最常见的毛病。
 */
import { computed, ref, watch } from 'vue'
import MarkdownEditor from '@/components/MarkdownEditor.vue'
import AttachmentPanel from '@/components/AttachmentPanel.vue'
import ReminderPanel from '@/components/ReminderPanel.vue'
import WorkLogPanel from '@/components/WorkLogPanel.vue'
import { api } from '@/lib/api'
import { formatPlan } from '@/lib/datetime'
import {
  CHANNEL_LABEL,
  STATUS_LABEL,
  attachmentRef,
  isOpen,
  type Attachment,
  type NudgeSetting,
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
  /** 工时变动。父组件据此刷新统计页或列表里的工时列。 */
  (e: 'worklog-changed'): void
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

/* ---- 逾期催办 ----
   催办是「每天到点还没完成就催一次」，与提醒规则是两套东西：
   提醒是「这次任务的一次性通知」，催办是「逾期后的持续加压」。
   界面上因此分开——合成一个开关会让用户以为「关掉催办就不会再有
   任何提醒」。

   这段必须在下面那个 immediate watch **之前**定义。watch 的
   immediate 是同步执行的，回调里会调 loadNudge()；若它还在下面，
   此刻 const 尚未初始化，浏览器直接抛
   `ReferenceError: Cannot access 'u' before initialization`（压缩后
   变量名），整页白屏。 */
const nudge = ref<NudgeSetting | null>(null)
const nudgeBusy = ref(false)
const nudgeErr = ref('')

async function loadNudge() {
  nudgeErr.value = ''
  try {
    nudge.value = await api.get<NudgeSetting>(`/api/v1/tasks/${props.task.id}/nudge`)
  } catch {
    // 催办信息拉不到不影响主流程，静默降级为不显示。
    nudge.value = null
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
    void loadNudge()
  },
  { immediate: true },
)

async function patchNudge(patch: { enabled?: boolean; local?: string }) {
  if (nudgeBusy.value) return
  nudgeBusy.value = true
  nudgeErr.value = ''
  try {
    nudge.value = await api.patch<NudgeSetting>(`/api/v1/tasks/${props.task.id}/nudge`, patch)
  } catch (e) {
    nudgeErr.value = e instanceof Error ? e.message : '催办设置保存失败'
  } finally {
    nudgeBusy.value = false
  }
}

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
const canceled = computed(() => props.task.status === 'canceled')

const planEndPayload = computed(() => {
  if (endKind.value === 'date' && endDate.value) {
    return { kind: 'date', date: endDate.value, timeZone: wb.timeZone }
  }
  if (endKind.value === 'date_time' && endAt.value) {
    return { kind: 'date_time', at: fromLocalInput(endAt.value), timeZone: wb.timeZone }
  }
  return null
})

/* 有没有未保存的改动。用于在底部操作栏提示，避免用户以为
   改了就已经生效——这个面板长得像表单，但实际上是「改完要点保存」。 */
const dirty = computed(
  () =>
    title.value !== props.task.title ||
    body.value !== (props.task.body ?? '') ||
    projectID.value !== props.task.projectId ||
    priority.value !== props.task.priority ||
    estimate.value !== (props.task.estimateMinutes?.toString() ?? '') ||
    (planEndPayload.value?.date ?? planEndPayload.value?.at ?? '') !==
      (props.task.plannedEnd?.date ?? props.task.plannedEnd?.at ?? ''),
)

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
    window.setTimeout(() => (okHint.value = ''), 2200)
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
  <aside class="panel" aria-label="任务详情">
    <header class="panel-head">
      <span class="status" :class="{ 'is-done': done, 'is-canceled': canceled }">
        <span class="status-dot" aria-hidden="true" />{{ statusLabel }}
      </span>
      <button class="close" type="button" title="关闭" aria-label="关闭" @click="emit('close')">
        <svg viewBox="0 0 14 14" width="13" height="13" aria-hidden="true">
          <path d="M3.6 3.6l6.8 6.8M10.4 3.6l-6.8 6.8" />
        </svg>
      </button>
    </header>

    <div class="panel-body">
      <Transition name="memo">
        <p v-if="err" class="alert alert-error">{{ err }}</p>
        <p v-else-if="okHint" class="alert alert-success">{{ okHint }}</p>
      </Transition>

      <!-- 标题不用带 label 的表单字段：它是这条任务本身，
           应该是面板里最大的字，而不是「一个输入框」 -->
      <input
        v-model="title"
        class="title-input"
        type="text"
        maxlength="500"
        placeholder="任务标题"
        aria-label="任务标题"
      />

      <div class="field">
        <label class="field-label">备注</label>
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

      <!-- 属性区：用一个浅底分组把「元信息」和「正文」分开。
           正文是内容，下面这些是这条任务的坐标。 -->
      <div class="meta-block">
        <div class="field">
          <label class="field-label" for="t-project">所属项目</label>
          <select id="t-project" v-model="projectID" class="input">
            <option v-for="p in flatProjects" :key="p.id" :value="p.id">{{ p.label }}</option>
          </select>
        </div>

        <div class="field">
          <label class="field-label">计划完成</label>
          <div class="kind" role="group" aria-label="计划完成类型">
            <button
              v-for="k in [
                { v: 'none', l: '无' },
                { v: 'date', l: '按日期' },
                { v: 'date_time', l: '精确到分钟' },
              ]"
              :key="k.v"
              class="chip"
              type="button"
              :class="{ on: endKind === k.v }"
              :aria-pressed="endKind === k.v"
              @click="endKind = k.v as typeof endKind"
            >
              {{ k.l }}
            </button>
          </div>
          <input v-if="endKind === 'date'" v-model="endDate" class="input" type="date" aria-label="计划完成日期" />
          <input
            v-if="endKind === 'date_time'"
            v-model="endAt"
            class="input"
            type="datetime-local"
            aria-label="计划完成时刻"
          />
          <p v-if="endDisplay" class="hint">当前：{{ endDisplay }}</p>
        </div>

        <div class="two">
          <div class="field">
            <label class="field-label" for="t-priority">优先级</label>
            <select id="t-priority" v-model.number="priority" class="input">
              <option :value="2">紧急</option>
              <option :value="1">重要</option>
              <option :value="0">普通</option>
              <option :value="-1">较低</option>
              <option :value="-2">最低</option>
            </select>
          </div>

          <div class="field">
            <label class="field-label" for="t-est">预估分钟</label>
            <input id="t-est" v-model="estimate" class="input" type="number" min="0" placeholder="—" />
          </div>
        </div>
      </div>

      <!-- 提醒与催办放在属性区之外：它们不是「这条任务的坐标」，
           而是「它要怎么打扰你」，是两个不同的问题。 -->
      <div class="notify-block">
        <!-- 工时排在提醒之前。理由：工时是「已经发生了什么」（事实），
             提醒是「将来要发生什么」（约定）。在一份任务的记录里，
             事实应该先于约定被看到。 -->
        <WorkLogPanel
          :task-id="props.task.id"
          :closed="done"
          :estimate-minutes="props.task.estimateMinutes"
          @changed="emit('worklog-changed')"
        />

        <ReminderPanel :task-id="props.task.id" :closed="done" />

        <div v-if="nudge" class="nudge">
          <div class="nudge-head">
            <span class="field-label">逾期催办</span>
            <label class="switch">
              <input
                type="checkbox"
                :checked="nudge.enabled"
                :disabled="nudgeBusy"
                @change="patchNudge({ enabled: ($event.target as HTMLInputElement).checked })"
              />
              <span class="track" aria-hidden="true"><span class="knob" /></span>
              <span class="switch-text">{{ nudge.enabled ? '已开启' : '未开启' }}</span>
            </label>
          </div>

          <div v-if="nudge.enabled" class="nudge-body">
            <label class="inline-field">
              <span>每天</span>
              <input
                class="input time-input"
                type="time"
                :value="nudge.local"
                :disabled="nudgeBusy"
                @change="patchNudge({ local: ($event.target as HTMLInputElement).value })"
              />
              <span>之后催一次</span>
            </label>
            <!-- 「实际会发到哪」必须显示：项目没配渠道时是回退站内，
                 不是不发。不写清楚会被理解成「没配渠道所以不催了」。 -->
            <p class="hint">
              发到：{{ nudge.effectiveChannels.map((c) => CHANNEL_LABEL[c] ?? c).join('、')
              }}<template v-if="!nudge.channels.length">（默认，项目未单独配置）</template>
            </p>
          </div>
          <p v-if="nudgeErr" class="hint err-text">{{ nudgeErr }}</p>
        </div>
      </div>
    </div>

    <!-- 底部操作栏固定：正文再长也不用滚回来找保存 -->
    <footer class="panel-foot">
      <button class="btn save" type="button" :disabled="saving" @click="save">
        {{ saving ? '保存中…' : '保存' }}
      </button>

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

      <!-- 未保存提示只在该出现时出现，且用很轻的字，不抢按钮 -->
      <span v-if="dirty" class="dirty-hint">未保存</span>

      <button class="icon-btn" type="button" title="删除任务" aria-label="删除任务" :disabled="saving" @click="remove">
        <svg viewBox="0 0 16 16" width="14" height="14" aria-hidden="true">
          <path d="M2.6 4.6h10.8" />
          <path d="M6.1 4.6V3.4a.8.8 0 0 1 .8-.8h2.2a.8.8 0 0 1 .8.8v1.2" />
          <path d="M4.2 4.6l.55 7.9a1 1 0 0 0 1 .95h4.5a1 1 0 0 0 1-.95l.55-7.9" />
        </svg>
      </button>
    </footer>
  </aside>
</template>

<style scoped>
.panel {
  display: flex;
  flex-direction: column;
  max-height: calc(100vh - var(--sp-12));
  background: var(--bg-elevated);
  border: 1px solid var(--border);
  border-radius: var(--radius-lg);
  box-shadow: var(--shadow-sm);
  overflow: hidden;
}

/* -------------------------------- 头部 -------------------------------- */

.panel-head {
  display: flex;
  flex: 0 0 auto;
  align-items: center;
  justify-content: space-between;
  gap: var(--sp-2);
  padding: 10px var(--sp-4);
  border-bottom: 1px solid var(--hairline);
}

.status {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  color: var(--text-muted);
  font-size: var(--fs-xs);
  font-weight: 500;
  letter-spacing: 0.02em;
}

/* 状态用一枚小圆点表达，而不是给一张彩色胶囊加底。
   三种状态三色：进行中=玉色、已完成=绿、已取消=灰。 */
.status-dot {
  width: 6px;
  height: 6px;
  background: var(--accent);
  border-radius: var(--radius-full);
}

.status.is-done .status-dot {
  background: var(--success);
}

.status.is-canceled .status-dot {
  background: var(--text-ghost);
}

.close {
  display: grid;
  place-items: center;
  width: 24px;
  height: 24px;
  padding: 0;
  background: transparent;
  border: none;
  border-radius: var(--radius-xs);
  color: var(--text-ghost);
  transition:
    background-color var(--dur-fast) var(--ease),
    color var(--dur-fast) var(--ease);
}

.close svg {
  fill: none;
  stroke: currentColor;
  stroke-linecap: round;
  stroke-width: 1.5;
}

.close:hover {
  background: var(--bg-subtle);
  color: var(--text);
}

/* -------------------------------- 主体 -------------------------------- */

.panel-body {
  display: flex;
  flex: 1;
  flex-direction: column;
  gap: var(--sp-4);
  /* 只有这一段滚，头和尾都钉住 */
  min-height: 0;
  padding: var(--sp-4);
  overflow-y: auto;
}

/* 标题输入：去掉输入框的全部装饰，只留一个大的文本块。
   用户点进来是想改标题本身，不是在填一个表单域。 */
.title-input {
  width: 100%;
  padding: 0;
  background: transparent;
  border: none;
  border-radius: var(--radius-xs);
  color: var(--text);
  font-family: var(--font-display);
  font-size: var(--fs-xl);
  font-weight: 500;
  letter-spacing: -0.018em;
  line-height: 1.34;
  transition: background-color var(--dur-fast) var(--ease);
}

.title-input::placeholder {
  color: var(--text-ghost);
}

.title-input:hover {
  background: hsl(220 14% 13% / 3%);
  box-shadow: -8px 0 0 hsl(220 14% 13% / 3%), 8px 0 0 hsl(220 14% 13% / 3%);
}

.title-input:focus {
  outline: none;
  background: hsl(220 14% 13% / 3.6%);
  box-shadow: -8px 0 0 hsl(220 14% 13% / 3.6%), 8px 0 0 hsl(220 14% 13% / 3.6%);
}

.field {
  display: flex;
  flex-direction: column;
  gap: 6px;
}

.field-label {
  color: var(--text-faint);
  font-size: var(--fs-xs);
  font-weight: 600;
  letter-spacing: 0.08em;
  text-transform: uppercase;
}

/* 属性区：浅底 + 圆角把元信息整块圈起来，和正文形成两个区域 */
.meta-block {
  display: flex;
  flex-direction: column;
  gap: var(--sp-4);
  padding: var(--sp-4);
  background: var(--bg-subtle);
  border-radius: var(--radius);
}

.kind {
  display: flex;
  gap: 5px;
}

.chip {
  padding: 4px 10px;
  background: var(--bg);
  border: 1px solid var(--border);
  border-radius: var(--radius-full);
  color: var(--text-muted);
  font-size: var(--fs-sm);
  transition:
    background-color var(--dur-fast) var(--ease),
    border-color var(--dur-fast) var(--ease),
    color var(--dur-fast) var(--ease);
}

.chip:hover {
  border-color: var(--border-strong);
  color: var(--text);
}

.chip.on {
  background: var(--accent-soft);
  border-color: var(--accent);
  color: var(--accent);
  font-weight: 550;
}

.two {
  display: grid;
  grid-template-columns: 1fr 1fr;
  gap: var(--sp-3);
}

.hint {
  margin: 0;
  color: var(--text-faint);
  font-size: var(--fs-xs);
}

/* 提醒与催办：浅底分组，与属性区同一种容器，但内部结构完全不同 */
.notify-block {
  display: flex;
  flex-direction: column;
  gap: var(--sp-4);
  padding: var(--sp-4);
  background: var(--bg-subtle);
  border-radius: var(--radius);
}

.nudge {
  display: flex;
  flex-direction: column;
  gap: var(--sp-2);
  padding-top: var(--sp-3);
  border-top: 1px solid var(--hairline);
}

.nudge-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: var(--sp-2);
}

/* 开关用自绘的轨道 + 滑块：原生 checkbox 在各平台上的样子差异太大，
   而这一处需要它看起来像个「设置项」而不是「勾选框」 */
.switch {
  display: inline-flex;
  align-items: center;
  gap: 7px;
  cursor: pointer;
}

.switch input {
  position: absolute;
  width: 1px;
  height: 1px;
  opacity: 0;
}

.track {
  position: relative;
  display: block;
  width: 30px;
  height: 17px;
  background: var(--border-strong);
  border-radius: var(--radius-full);
  transition: background-color var(--dur-fast) var(--ease);
}

.knob {
  position: absolute;
  top: 2px;
  left: 2px;
  width: 13px;
  height: 13px;
  background: var(--bg-elevated);
  border-radius: var(--radius-full);
  box-shadow: var(--shadow-xs);
  transition: transform var(--dur) var(--ease-spring);
}

.switch input:checked + .track {
  background: var(--accent);
}

.switch input:checked + .track .knob {
  transform: translateX(13px);
}

.switch input:focus-visible + .track {
  outline: 2px solid var(--accent);
  outline-offset: 2px;
}

.switch-text {
  color: var(--text-muted);
  font-size: var(--fs-xs);
}

.nudge-body {
  display: flex;
  flex-direction: column;
  gap: 5px;
}

.inline-field {
  display: flex;
  align-items: center;
  gap: 6px;
  color: var(--text-muted);
  font-size: var(--fs-sm);
}

.time-input {
  width: auto;
  padding: 4px 8px;
  font-size: var(--fs-sm);
}

.err-text {
  color: var(--danger);
}

/* -------------------------------- 底部 -------------------------------- */

.panel-foot {
  display: flex;
  flex: 0 0 auto;
  align-items: center;
  gap: 6px;
  padding: 10px var(--sp-4);
  background: var(--bg-subtle);
  border-top: 1px solid var(--hairline);
}

.save {
  padding: 6px 15px;
  font-size: var(--fs-sm);
}

.panel-foot .btn-ghost {
  padding: 6px 12px;
  font-size: var(--fs-sm);
}

.spacer {
  flex: 1;
}

.dirty-hint {
  color: var(--text-ghost);
  font-size: var(--fs-2xs);
  letter-spacing: 0.04em;
  white-space: nowrap;
}

.icon-btn {
  display: grid;
  place-items: center;
  width: 26px;
  height: 26px;
  padding: 0;
  background: transparent;
  border: none;
  border-radius: var(--radius-xs);
  color: var(--text-ghost);
  transition:
    background-color var(--dur-fast) var(--ease),
    color var(--dur-fast) var(--ease);
}

.icon-btn svg {
  fill: none;
  stroke: currentColor;
  stroke-linecap: round;
  stroke-linejoin: round;
  stroke-width: 1.4;
}

.icon-btn:hover:not(:disabled) {
  background: var(--danger-soft);
  color: var(--danger);
}

.memo-enter-active,
.memo-leave-active {
  transition:
    opacity var(--dur-fast) var(--ease),
    transform var(--dur-fast) var(--ease);
}

.memo-enter-from,
.memo-leave-to {
  opacity: 0;
  transform: translateY(-4px);
}

/* 面板被浮在列表上方时（窄屏），换回整块的浮层样式 */
@media (max-width: 1240px) {
  .panel {
    max-height: none;
    height: 100%;
    border-radius: 0;
    border: none;
    border-left: 1px solid var(--border);
  }
}
</style>