<script setup lang="ts">
/**
 * 任务行。
 *
 * 交互上的取舍：勾选框是完成动作的入口，点击行主体打开详情。
 * 两者分开是因为「完成」是高频且不可误触的动作，把整个行做成
 * 完成开关很容易在滚动时误点。
 */
import { computed } from 'vue'
import { formatPlan, relativeDays } from '@/lib/datetime'
import { STATUS_LABEL, isOpen, type Task } from '@/lib/types'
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
}>()

const wb = useWorkbenchStore()

const done = computed(() => !isOpen(props.task.status))
const projectName = computed(() =>
  props.showProject ? (wb.projectIndex.get(props.task.projectId)?.name ?? '') : '',
)
const due = computed(() => formatPlan(props.task.plannedEnd, wb.timeZone))

/**
 * 截止时间的补充说明只在「未完成且有截止」时给出。
 * 已完成的任务不该显示「逾期 3 天」——它已经做完了。
 */
const dueHint = computed(() => {
  const t = props.task
  if (!t.plannedEnd || !isOpen(t.status)) return ''
  if (t.overdue) {
    const iso = t.plannedEnd.kind === 'date_time' ? (t.plannedEnd.at ?? '') : ''
    return iso ? relativeDays(iso, wb.timeZone) : '已逾期'
  }
  return ''
})

const priorityLabel = computed(() => {
  const p = props.task.priority
  if (p >= 2) return '紧急'
  if (p === 1) return '重要'
  return ''
})

function toggle() {
  if (done.value) emit('reopen', props.task)
  else emit('complete', props.task)
}
</script>

<template>
  <div class="row" :class="{ done }">
    <button
      class="check"
      type="button"
      :aria-label="done ? '重新打开' : '标记完成'"
      :title="done ? '重新打开' : '标记完成'"
      @click.stop="toggle"
    >
      <svg v-if="done" viewBox="0 0 16 16" width="12" height="12" aria-hidden="true">
        <path
          d="M3 8.5l3.2 3.2L13 5"
          fill="none"
          stroke="currentColor"
          stroke-width="2"
          stroke-linecap="round"
          stroke-linejoin="round"
        />
      </svg>
    </button>

    <button class="body" type="button" @click="emit('open', task)">
      <div class="title-line">
        <span class="title">{{ task.title }}</span>
        <span v-if="badge" class="badge">{{ badge }}</span>
        <span v-if="picked" class="badge badge-picked">手动加入</span>
        <span v-if="priorityLabel" class="badge badge-priority">{{ priorityLabel }}</span>
        <span v-if="task.status === 'canceled'" class="badge badge-canceled">
          {{ STATUS_LABEL.canceled }}
        </span>
        <span v-if="task.childCount > 0" class="badge badge-sub">
          子任务 {{ task.doneChildCount }}/{{ task.childCount }}
        </span>
      </div>

      <div v-if="projectName || due || task.estimateMinutes" class="meta">
        <span v-if="projectName" class="meta-item">{{ projectName }}</span>
        <span v-if="due" class="meta-item" :class="{ overdue: task.overdue && !done }">
          截止 {{ due }}
        </span>
        <span v-if="dueHint" class="meta-item overdue">{{ dueHint }}</span>
        <span v-if="task.estimateMinutes" class="meta-item">{{ task.estimateMinutes }} 分钟</span>
      </div>
    </button>

    <button
      v-if="picked"
      class="remove"
      type="button"
      title="移出我的一天"
      aria-label="移出我的一天"
      @click.stop="emit('remove', task)"
    >
      ✕
    </button>
  </div>
</template>

<style scoped>
.row {
  display: flex;
  align-items: flex-start;
  gap: 10px;
  padding: 8px 10px;
  border-radius: var(--radius-sm);
}

.row:hover {
  background: var(--bg-subtle);
}

.check {
  display: flex;
  flex: 0 0 auto;
  align-items: center;
  justify-content: center;
  width: 18px;
  height: 18px;
  margin-top: 3px;
  padding: 0;
  background: transparent;
  border: 1.5px solid var(--border-strong);
  border-radius: 50%;
  color: #fff;
}

.check:hover {
  border-color: var(--accent);
}

.done .check {
  background: var(--success);
  border-color: var(--success);
}

.body {
  display: flex;
  flex: 1;
  flex-direction: column;
  gap: 2px;
  min-width: 0;
  padding: 0;
  background: transparent;
  border: none;
  text-align: left;
}

.title-line {
  display: flex;
  flex-wrap: wrap;
  align-items: baseline;
  gap: 6px;
}

.title {
  overflow: hidden;
  color: var(--text);
  font-size: 14px;
  text-overflow: ellipsis;
}

.done .title {
  color: var(--text-faint);
  text-decoration: line-through;
}

.badge {
  flex: 0 0 auto;
  padding: 0 6px;
  border-radius: 4px;
  background: var(--bg-subtle);
  color: var(--text-muted);
  font-size: 11px;
  line-height: 17px;
  white-space: nowrap;
}

.badge-picked {
  background: var(--accent-soft);
  color: var(--accent);
}

.badge-priority {
  background: var(--danger-soft);
  color: var(--danger);
}

.badge-canceled {
  background: var(--bg-subtle);
  color: var(--text-faint);
}

.badge-sub {
  background: transparent;
  border: 1px solid var(--border);
}

.meta {
  display: flex;
  flex-wrap: wrap;
  gap: 10px;
  color: var(--text-faint);
  font-size: 12px;
}

.meta-item.overdue {
  color: var(--danger);
}

.remove {
  flex: 0 0 auto;
  padding: 2px 6px;
  background: transparent;
  border: none;
  border-radius: 4px;
  color: var(--text-faint);
  font-size: 12px;
  opacity: 0;
}

.row:hover .remove {
  opacity: 1;
}

.remove:hover {
  background: var(--bg-elevated);
  color: var(--danger);
}
</style>