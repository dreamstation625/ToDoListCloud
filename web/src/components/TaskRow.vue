<script setup lang="ts">
/**
 * 任务行。
 *
 * 交互上的取舍：勾选框是完成动作的入口，点击行主体打开详情。
 * 两者分开是因为「完成」是高频且不可误触的动作，把整个行做成
 * 完成开关很容易在滚动时误点。
 *
 * 视觉上的取舍：行本身没有边框，靠选中/悬停的背景与左侧那道竖线
 * 表达状态。一整屏任务如果每条都加框，会变成表格——而表格让人
 * 想「扫」，列表让人想「做」。
 */
import { computed } from 'vue'
import { formatPlan, formatPlanWithHint } from '@/lib/datetime'
import { isOpen, type Task } from '@/lib/types'
import { useWorkbenchStore } from '@/stores/workbench'

const props = defineProps<{
  task: Task
  /** 是否显示所属项目名。收件箱视图里没必要重复显示。 */
  showProject?: boolean
  /** 「我的一天」里额外的徽标文案。 */
  badge?: string
  /** 是否标记为手动加入。 */
  picked?: boolean
}>()

const emit = defineEmits<{
  (e: 'complete', task: Task): void
  (e: 'reopen', task: Task): void
  (e: 'open', task: Task): void
  (e: 'remove', task: Task): void
  /**
   * 右键。
   *
   * 只上报「在哪儿右键的」，菜单内容与动作全由父组件决定。
   * 让行自己拥有一套菜单意味着工作日历、「我的一天」、搜索结果各要
   * 维护一份；而且不同页面对同一行能做的事本来就不同（比如「我的一天」
   * 多一个「移出我的一天」）。行只负责把事件递出去是最省事的切法。
   */
  (e: 'context', payload: { task: Task; x: number; y: number }): void
}>()

const wb = useWorkbenchStore()

const done = computed(() => !isOpen(props.task.status))
const canceled = computed(() => props.task.status === 'canceled')
const projectName = computed(() =>
  props.showProject ? (wb.projectIndex.get(props.task.projectId)?.name ?? '') : '',
)
/* 未完成的给出「11 月 24 日 · 逾期 4 天」这样的完整信息；
   已完成的只留纯日期——「逾期 4 天」对一个做完的事没有意义。 */
const due = computed(() =>
  isOpen(props.task.status)
    ? formatPlanWithHint(props.task.plannedEnd, wb.timeZone)
    : formatPlan(props.task.plannedEnd, wb.timeZone),
)

const overdue = computed(() => props.task.overdue && !done.value)

/* 0 正常 / 1 重要 / 2 紧急。分三档而不是「有或没有」：
   把「重要」和「紧急」都染成红色，等于没有区分，用户会一起忽略。 */
const priorityLevel = computed(() => {
  const p = props.task.priority
  if (p >= 2) return 'urgent'
  if (p === 1) return 'important'
  return ''
})

const priorityLabel = computed(() => {
  if (priorityLevel.value === 'urgent') return '紧急'
  if (priorityLevel.value === 'important') return '重要'
  return ''
})

function toggle() {
  if (done.value) emit('reopen', props.task)
  else emit('complete', props.task)
}

/**
 * 右键。
 *
 * 这里**必须 stopPropagation**，不能只 preventDefault。
 *
 * 工作台的空白区右键挂在 .work 上（那里是「新建任务」菜单），而任务行
 * 是它的后代。事件从行冒泡上去时，.work 的处理函数还会再跑一次，
 * 把任务菜单覆盖成空白菜单——表现是「在任务上右键，弹出的是新建任务」。
 * 两条逻辑同时生效，最后跑的那个赢。
 *
 * 第一版就是只写了 preventDefault，验收脚本报「空白菜单里有任务操作」，
 * 一开始以为是脚本取错了坐标；实际是行的右键事件冒到了外层。
 * 用 elementFromPoint 扫出真空白点之后仍然复现，才定位到这里。
 *
 * 不做「右键先选中这一行」：右键菜单本身已经用位置表明了它作用于哪一条，
 * 额外加一层选中态反而让用户以为自己误选了别的任务。
 */
function onContextMenu(ev: MouseEvent) {
  ev.preventDefault()
  ev.stopPropagation()
  emit('context', { task: props.task, x: ev.clientX, y: ev.clientY })
}
</script>

<template>
  <div class="row" :class="{ done, canceled, overdue }" @contextmenu="onContextMenu">
    <button
      class="check"
      type="button"
      :aria-label="done ? '重新打开' : '标记完成'"
      :title="done ? '重新打开' : '标记完成'"
      @click.stop="toggle"
    >
      <!-- 勾的路径用一个缩放动画带出来，比直接出现有分量 -->
      <svg v-if="done" viewBox="0 0 16 16" width="11" height="11" aria-hidden="true">
        <path
          d="M3 8.4l3.3 3.3L13 5"
          fill="none"
          stroke="currentColor"
          stroke-width="2.2"
          stroke-linecap="round"
          stroke-linejoin="round"
        />
      </svg>
    </button>

    <button class="body" type="button" @click="emit('open', task)">
      <span class="title-line">
        <span class="title">{{ task.title }}</span>
        <span v-if="priorityLabel" class="badge" :class="`badge-${priorityLevel}`">
          <span class="pip" aria-hidden="true" />{{ priorityLabel }}
        </span>
        <span v-if="badge" class="badge badge-tint">{{ badge }}</span>
        <span v-if="picked" class="badge badge-tint">手动加入</span>
        <span v-if="canceled" class="badge">已取消</span>
        <span v-if="task.childCount > 0" class="badge badge-sub">
          子任务 {{ task.doneChildCount }}/{{ task.childCount }}
        </span>
      </span>

      <!--
        元信息与标题同属 .body 内部，靠 flex 排成左右两列。
        必须放在 .body 里面：容器查询改的是 .body 的 flex-direction，
        放到外面就回落不了，窄容器下标题会被右侧元信息挤成省略号。
      -->
      <span v-if="projectName || due || task.estimateMinutes" class="meta">
        <span v-if="projectName" class="meta-item">
          <svg class="meta-icon" viewBox="0 0 12 12" width="11" height="11" aria-hidden="true">
            <path d="M1.8 3.6h8.4M1.8 7.4h5.6" />
          </svg>
          {{ projectName }}
        </span>
        <!-- 截止时间：逾期的高亮成警示色，其余保持安静的灰 -->
        <span v-if="due" class="meta-item" :class="{ 'is-overdue': overdue }">
          <svg class="meta-icon" viewBox="0 0 12 12" width="11" height="11" aria-hidden="true">
            <rect x="1.7" y="2.6" width="8.6" height="7.7" rx="1.4" />
            <path d="M1.7 5.1h8.6M4.2 1.6v1.9M7.8 1.6v1.9" />
          </svg>
          {{ due }}
        </span>
        <span v-if="task.estimateMinutes" class="meta-item">
          <svg class="meta-icon" viewBox="0 0 12 12" width="11" height="11" aria-hidden="true">
            <circle cx="6" cy="6" r="4.2" />
            <path d="M6 3.6V6l1.7 1.1" />
          </svg>
          {{ task.estimateMinutes }} 分钟
        </span>
      </span>
    </button>

    <button
      v-if="picked"
      class="remove"
      type="button"
      title="移出我的一天"
      aria-label="移出我的一天"
      @click.stop="emit('remove', task)"
    >
      <svg viewBox="0 0 12 12" width="12" height="12" aria-hidden="true">
        <path d="M3.2 3.2l5.6 5.6M8.8 3.2L3.2 8.8" />
      </svg>
    </button>
  </div>
</template>

<style scoped>
.row {
  position: relative;
  display: flex;
  align-items: center;
  gap: 11px;
  padding: 0 10px 0 9px;
  border-radius: var(--radius-sm);
  transition:
    background-color var(--dur-fast) var(--ease),
    box-shadow var(--dur-fast) var(--ease);
}

/* 悬停时给一层极淡的底 + 内侧竖线。竖线是「这一行被指着」的
   最小提示，比整块加深底色更克制。 */
.row::before {
  position: absolute;
  top: 8px;
  bottom: 8px;
  left: 0;
  width: 2px;
  background: var(--accent);
  border-radius: var(--radius-full);
  content: '';
  opacity: 0;
  transform: scaleY(0.4);
  transition:
    opacity var(--dur-fast) var(--ease),
    transform var(--dur) var(--ease);
}

.row:hover {
  background: hsl(220 14% 13% / 3.2%);
}

.row:hover::before {
  opacity: 0.32;
  transform: scaleY(1);
}

/* 逾期行整行不改色，只在勾选框上留一点警示：
   整行染红会让一屏里出现七八处红色，反而失去警示作用。 */
.overdue .check {
  border-color: hsl(2 60% 55% / 55%);
}

.overdue .check:hover {
  background: var(--danger-soft);
  border-color: var(--danger);
}

/* ------------------------------- 勾选框 ------------------------------- */

.check {
  display: flex;
  flex: 0 0 auto;
  align-items: center;
  justify-content: center;
  width: 18px;
  height: 18px;
  padding: 0;
  background: transparent;
  border: 1.5px solid var(--border-strong);
  border-radius: var(--radius-full);
  color: var(--accent-contrast);
  /* 拆成两组速度，这是微交互的关键：
   *   颜色走 hover 速度（140ms）——颜色变化慢一点才显得柔；
   *   transform 走 tap 速度（90ms）——按下必须「立刻」，150ms 的
   *   按压延迟手指是能感觉到的，表现为「点了没反应」。
   * 原来三者共用 --dur-fast，按下和变色一样慢，就是那种说不清
   * 但能感觉到的「钝」。 */
  transition:
    background-color var(--motion-hover) var(--ease),
    border-color var(--motion-hover) var(--ease),
    transform var(--motion-tap) var(--ease-out);
}

.check:hover {
  background: var(--accent-soft);
  border-color: var(--accent);
  transform: scale(1.1);
}

  /* 按下比抬起更快：手指压下去时就该立刻看到回应。
     抬起时走 .check 里的 90ms，自然回弹。 */
  .check:active {
    transition-duration: 60ms;
    transform: scale(0.9);
  }

.done .check {
  background: var(--success);
  border-color: var(--success);
  /* 打钩的瞬间给一个轻微过冲，这是完成一件事该有的一点愉悦 */
  animation: check-pop var(--dur-slow) var(--ease-spring);
}

.done .check:hover {
  background: var(--text-faint);
  border-color: var(--text-faint);
}

/* ------------------------------- 主体 --------------------------------- */

.body {
  display: flex;
  flex: 1;
  align-items: center;
  gap: 12px;
  min-width: 0;
  padding: 9px 0;
  background: transparent;
  border: none;
  text-align: left;
}

/* 标题占满剩余空间，元信息被推到右端。
   flex:1 而不是固定宽度：这样长标题能自然用到右边空着的空间，
   短标题也不会让右侧信息浮在中间。 */
.title-line {
  display: flex;
  flex: 1;
  align-items: center;
  gap: 6px;
  min-width: 0;
}

.title {
  overflow: hidden;
  color: var(--text);
  font-size: var(--fs-md);
  line-height: 1.42;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.done .title {
  color: var(--text-faint);
  text-decoration: line-through;
  /* 删除线不要跟文字撞在一起，稍微抬一点 */
  text-decoration-color: var(--text-ghost);
  text-decoration-thickness: 1px;
  text-underline-offset: 2px;
}

.canceled .title {
  color: var(--text-faint);
}

/* ------------------------------- 徽标 --------------------------------- */

.badge {
  display: inline-flex;
  flex: 0 0 auto;
  align-items: center;
  gap: 4px;
  padding: 1px 7px;
  background: var(--bg-sunken);
  border-radius: var(--radius-xs);
  color: var(--text-muted);
  font-size: var(--fs-2xs);
  font-weight: 500;
  letter-spacing: 0.01em;
  line-height: 1.6;
  white-space: nowrap;
}

.badge-tint {
  background: var(--accent-soft);
  color: var(--accent);
}

.badge-priority {
  background: var(--danger-soft);
  color: var(--danger);
}

/* 「重要」用琥珀色，「紧急」才用红色。两档同色是常见的错误做法：
   屏幕上同时出现三个红标签时，红色就不再是警告，而变成了背景噪音。 */
.badge-important {
  background: var(--warning-soft);
  color: var(--warning);
}

.badge-urgent {
  background: var(--danger-soft);
  color: var(--danger);
}

/* 优先级用小圆点而不是感叹号图标：圆点在这么小的尺寸下更清楚 */
.badge-important .pip,
.badge-urgent .pip {
  width: 4px;
  height: 4px;
  background: currentColor;
  border-radius: var(--radius-full);
}

.badge-sub {
  background: transparent;
  box-shadow: inset 0 0 0 1px var(--border);
  color: var(--text-faint);
}

/* ------------------------------- 元信息 ------------------------------- */

.meta {
  display: flex;
  flex: 0 0 auto;
  align-items: center;
  gap: 12px;
  color: var(--text-faint);
  font-size: var(--fs-xs);
  line-height: 1.5;
  white-space: nowrap;
}

.meta-item {
  display: inline-flex;
  align-items: center;
  gap: 4px;
}

/* 项目名限宽：项目名可以很长（用户随便起的），不限的话它会挤掉日期，
   而日期才是这一行里更重要的信息。 */
.meta-item:first-child {
  max-width: 12ch;
  overflow: hidden;
  text-overflow: ellipsis;
}

.meta-icon {
  flex: 0 0 auto;
  opacity: 0.72;
  fill: none;
  stroke: currentColor;
  stroke-linecap: round;
  stroke-linejoin: round;
  stroke-width: 1.3;
}

.meta-item.is-overdue {
  color: var(--danger);
  font-weight: 500;
}

/* ------------------------------- 移除按钮 ----------------------------- */

.remove {
  display: grid;
  flex: 0 0 auto;
  place-items: center;
  width: 22px;
  height: 22px;
  padding: 0;
  background: transparent;
  border: none;
  border-radius: var(--radius-xs);
  color: var(--text-ghost);
  opacity: 0;
  transition:
    opacity var(--dur-fast) var(--ease),
    background-color var(--dur-fast) var(--ease),
    color var(--dur-fast) var(--ease);
}

.remove svg {
  fill: none;
  stroke: currentColor;
  stroke-linecap: round;
  stroke-width: 1.5;
}

.row:hover .remove,
.remove:focus-visible {
  opacity: 1;
}

.remove:hover {
  background: var(--danger-soft);
  color: var(--danger);
}

/* 触屏设备没有 hover，移除按钮必须一直可见，否则永远点不到 */
@media (hover: none) {
  .remove {
    opacity: 0.6;
  }
}

@media (max-width: 640px) {
  .row {
    gap: 10px;
    padding: 0 8px;
  }

  .title {
    font-size: var(--fs-base);
    /* 窄屏放开折行：截断在手机上会让人看不到任务到底是什么 */
    white-space: normal;
  }

  .meta {
    gap: 10px;
  }
}

/*
  容器查询：详情面板一打开，列表栏就从 896px 缩到 456px。
  那个宽度下「标题 + 右侧元信息」并排会把标题挤到只剩一百多像素，
  必须退回「元信息在标题下方」的两行式。

  用容器查询而不是媒体查询，是因为触发条件是**这一行所在的栏有多宽**，
  不是窗口有多宽——同一个 1440px 窗口下，详情开与不开是两种完全不同的
  排版。媒体查询在这里判断不了。
*/
@container (max-width: 560px) {
  .body {
    flex-direction: column;
    align-items: stretch;
    gap: 2px;
  }

  .meta {
    flex-wrap: wrap;
    gap: 4px 10px;
  }

  .meta-item:first-child {
    max-width: none;
  }
}
</style>