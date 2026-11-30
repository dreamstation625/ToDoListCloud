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
  /**
   * 是否以浮层形态呈现。默认 false（右侧固定栏）。
   *
   * 只影响外观与交互（整高、无圆角、头部可拖动），不改数据和保存路径——
   * 两种形态共用同一套编辑逻辑，否则「切个显示方式」就变成两条要分别
   * 维护的代码路径。
   */
  floating?: boolean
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

/*
 * ---- 浮层拖动 ----
 *
 * 浮层默认垂直居中，但「居中」只对某一种尺寸的任务合适。写长正文时
 * 用户往往想把面板往上拖、露出下面的列表；只想快速扫一眼时又想让它
 * 小一点靠边。给头部加个自由拖动是这两件事里最省事的解法。
 *
 * 位置用 offset（相对居中位），不是绝对坐标：窗口大小变了、或者从
 * 侧栏切到浮层时，居中位会变，绝对坐标会把面板甩到屏幕外，offset
 * 则天然跟着走。
 *
 * 这里刻意不做边界吸附——拖出屏幕还能拖回来，比「硬拦在边缘」
 * 更不容易让人以为界面卡住了。
 */
const dragOffset = ref({ x: 0, y: 0 })
const dragging = ref(false)

/** 按下时的起点。用单独的 ref 而不是在 move 里累加，避免丢帧导致漂移。 */
let dragStart = { x: 0, y: 0, ox: 0, oy: 0 }

function onDragStart(e: PointerEvent) {
  // 在输入框、按钮上按下时不拖——那些地方的指针动作有各自含义。
  const t = e.target as HTMLElement | null
  if (t?.closest('input, button, textarea, a')) return
  // 只认主键。右键和中键拖窗口不是这个应用的手势。
  if (e.button !== 0) return

  dragStart = { x: e.clientX, y: e.clientY, ox: dragOffset.value.x, oy: dragOffset.value.y }
  dragging.value = true

  /*
   * setPointerCapture 让后续的 move/up 都落在头部这个元素上。
   * 不这么做的话，鼠标移出头部（拖到编辑器上）就收不到 move，
   * 面板会停在原地不动——用户会以为拖动坏了。
   */
  ;(e.currentTarget as HTMLElement).setPointerCapture(e.pointerId)
}

function onDragMove(e: PointerEvent) {
  if (!dragging.value) return
  dragOffset.value = {
    x: dragStart.ox + (e.clientX - dragStart.x),
    y: dragStart.oy + (e.clientY - dragStart.y),
  }
}

function onDragEnd(e: PointerEvent) {
  if (!dragging.value) return
  dragging.value = false
  const el = e.currentTarget as HTMLElement | null
  // releasePointerCapture 在指针已被释放时会抛，包一层：
  // 这不是错误，只是指针已经不在这个元素上了。
  try {
    el?.releasePointerCapture(e.pointerId)
  } catch {
    /* 指针早已释放，无需处理 */
  }
}

/** 双击头部复位到居中。拖歪了找不到原来的位置时用这个。 */
function resetDrag() {
  dragOffset.value = { x: 0, y: 0 }
}

/*
 * 位置用**独立的 translate 属性**，不是 transform。
 *
 * 这不是风格选择，是必须的：外层 .detail-slot.modal 给面板挂了一个
 * `animation: scale-in ... both`，而 fill-mode: both 会让动画在结束后
 * 继续把 `transform: none` 钉在元素上——CSS 动画的优先级高于内联样式，
 * 写 style="transform: translate(80px,80px)" 会被它完整覆盖掉。
 * 实测现象是：拖动的类名正常加上、pointermove 也算出了偏移，
 * 但 getComputedStyle 永远是 matrix(1,0,0,1,0,0)，面板纹丝不动。
 *
 * translate 是独立属性，和 transform 各自生效、自动叠加，
 * 动画继续管它的缩放，拖动管它的位移，互不干扰。
 */
const dragStyle = computed(() =>
  dragging.value || dragOffset.value.x || dragOffset.value.y
    ? { translate: `${dragOffset.value.x}px ${dragOffset.value.y}px` }
    : undefined,
)

/*
 * 换任务或换呈现方式时把位置复位。
 *
 * 必须放在 dragOffset 声明**之后**：上面那个 task.id 的 watch 带
 * immediate，回调是同步跑的，此时若引用还没初始化的 ref 会直接
 * `Cannot access before initialization` —— 这个文件里已经因为同样的
 * 顺序问题踩过一次（见上面 loadNudge 的注释），不再踩第二次。
 */
watch([() => props.task.id, () => props.floating], () => {
  dragOffset.value = { x: 0, y: 0 }
  dragging.value = false
})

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
  <aside class="panel" :class="{ floating: props.floating, dragging }" :style="dragStyle" aria-label="任务详情">
    <!--
      头部整体是拖动手柄（仅浮层模式下生效，样式里控制 cursor）。

      为什么手柄是头部而不是一条专门的标题栏：浮层里没有第二个地方
      适合放手柄——把「状态 + 标题」上面再加一条 28px 的拖拽条，
      等于用 28px 换一个 28px 的功能，净亏。头部本来就是「这条任务
      是什么」的区域，拖动它最符合直觉。
    -->
    <header
      class="panel-head"
      @pointerdown="props.floating && onDragStart($event)"
      @pointermove="props.floating && onDragMove($event)"
      @pointerup="props.floating && onDragEnd($event)"
      @pointercancel="props.floating && onDragEnd($event)"
      @dblclick="props.floating && resetDrag()"
    >
      <!--
        标题放在钉住的头部里，而不是跟着正文一起滚。

        面板内容 1066px、可视区 655px，滚到下面改「优先级」时标题已经
        滚出视野——纵向长表单里，改到第三屏就不知道自己在改哪一条。
        头部本来就钉着（状态 + 关闭），把标题并进去不增加任何固定高度，
        却换来「任何时候都能看到我在编辑什么」。
      -->
      <div class="head-row">
        <span class="status" :class="{ 'is-done': done, 'is-canceled': canceled }">
          <span class="status-dot" aria-hidden="true" />{{ statusLabel }}
        </span>

        <div class="head-acts">
          <!--
            呈现方式的切换入口。

            浮层打开时遮罩盖住了页面其它部分，列表标题行上那个按钮点不到，
            没有这一处就等于「进来出不去」。用插槽而不是在这里直接引用
            切换组件：面板只管「头部右侧还能放什么」，具体放什么由调用方
            决定——侧栏模式下不需要在这里再重复一个同样的按钮。
          -->
          <slot name="head-actions" />

          <button class="close" type="button" title="关闭" aria-label="关闭" @click="emit('close')">
            <svg viewBox="0 0 14 14" width="13" height="13" aria-hidden="true">
              <path d="M3.6 3.6l6.8 6.8M10.4 3.6l-6.8 6.8" />
            </svg>
          </button>
        </div>
      </div>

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
    </header>

    <div class="panel-body">
      <Transition name="memo">
        <p v-if="err" class="alert alert-error">{{ err }}</p>
        <p v-else-if="okHint" class="alert alert-success">{{ okHint }}</p>
      </Transition>

      <!--
        正文与附件同属「内容」，收进一个分组。
        原先它们是两个平级的 .field，描述区的编辑器背后一个浅底、附件里又
        一个浅底虚线框，同一屏出现三层不同的底色，读的时候分不清哪层是
        容器、哪层是内容。合成一组的代价只是少了两个标题之间的 16px。
      -->
      <div class="block">
        <div class="field">
          <label class="field-label">描述</label>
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
      </div>

      <!--
        属性区：这条任务落在哪个项目、什么时候算完、多重、预计多久。
        四项都是「坐标」，所以同在一个浅底分组里。工时、提醒不在这里——
        那些是「它要怎么占用你」，不是它是什么。
      -->
      <div class="block block-sunken">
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

            <!--
              输入框跟在胶囊后面同一行，而不是掉到下一行。
              掉下去之后它变成一个孤立的、通栏灰框，与上面三个胶囊之间
              隔着 6px 的普通字段间距——看起来像属于「下面那个字段」，
              而下面那个字段是「优先级」。放到同一行后，
              「三个选一个 + 选了才出现的输入框」是一眼能读完的一个整体。
            -->
            <input
              v-if="endKind === 'date'"
              v-model="endDate"
              class="input kind-input"
              type="date"
              aria-label="计划完成日期"
            />
            <input
              v-if="endKind === 'date_time'"
              v-model="endAt"
              class="input kind-input"
              type="datetime-local"
              aria-label="计划完成时刻"
            />
          </div>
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

      <!-- 提醒与催办：两个都是「它要怎么打扰你」，合在一组 -->
      <div class="block block-sunken notify-block">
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
              <span>之后催办</span>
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

/*
 * 浮层形态。
 *
 * 与右侧栏的差别只有三条：更强一档的阴影（它压在内容上，靠阴影分层
 * 而不是靠边框）、头部可拖动、以及拖动时的光标。尺寸交给外层容器
 * （.detail-slot.modal 里的 flex 居中 + width 上限）——面板自己再设
 * 一次 width/height 会和那层打架，「两个地方都在管宽度」是这类布局
 * 最容易出 bug 的来源。其余全部共用：两种形态是同一套编辑逻辑的
 * 两种皮，不是为了浮层再写一遍表单。
 */
.panel.floating {
  box-shadow: var(--shadow-lg);
}

/* 只有浮层才提示「这里能拖」。侧栏是钉住的，给个 move 光标会误导师 */
.panel.floating .panel-head {
  cursor: grab;
  /* 拖动时别把标题选中了——整片文字被拉蓝是最常见的拖动实现瑕疵 */
  user-select: none;
}

.panel.floating.dragging .panel-head {
  cursor: grabbing;
}

.panel.floating .title-input {
  /* 标题输入框自己还能选，不然复制不了任务名 */
  user-select: text;
  cursor: text;
}

/* -------------------------------- 头部 -------------------------------- */

.panel-head {
  display: flex;
  flex: 0 0 auto;
  flex-direction: column;
  gap: var(--sp-2);
  padding: 10px var(--sp-4) var(--sp-3);
  border-bottom: 1px solid var(--hairline);
}

.head-row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: var(--sp-2);
}

.head-acts {
  display: flex;
  align-items: center;
  gap: 6px;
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
   用户点进来是想改标题本身，不是在填一个表单域。

   放在钉住的头部里不影响高度：它是 <input>，长标题横向滚动，
   永远不会折行把头部撑高。 */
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

/* 三块内容（正文 / 属性 / 提醒）共用一个容器样式，间距靠 gap 决定。
   「属性」和「提醒」加浅底，把一簇字段圈成一组；正文区不加底色——
   正文自己已经有编辑器的底和附件区的虚线框，再套一层就有三层，
   反而更乱。 */
.block {
  display: flex;
  flex-direction: column;
  gap: var(--sp-4);
}

.block-sunken {
  padding: var(--sp-4);
  background: var(--bg-subtle);
  border-radius: var(--radius);
}

.kind {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 5px;
}

/* 「按日期 / 精确到分钟」选中后才出现的输入框。
   吃掉剩余宽度，和胶囊排成一行；最小宽度兜住窄面板下
   datetime-local 被压得看不出是日期的情况。 */
.kind-input {
  flex: 1;
  min-width: 148px;
  padding-top: 4px;
  padding-bottom: 4px;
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

/* 提醒与催办：内部结构与属性区不同，容器样式复用 .block-sunken */
.notify-block {
  display: flex;
  flex-direction: column;
  gap: var(--sp-4);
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