<script setup lang="ts">
/**
 * 任务详情里的工时区。
 *
 * 三件事必须同时呈现，缺一件用户就会开始怀疑数字不对：
 *   1. 一共记了多久（合计）
 *   2. 记在哪些天（逐笔列表，日期是**本地日历日**不是时间戳）
 *   3. 这一刻能不能再记（终态任务不允许，与后端一致）
 *
 * 终态（已完成/已取消）任务不能登记新工时，但**已有的工时照常显示**——
 * 完成一个任务不会让它过去投入的时间变成不存在。这一点很容易做错：
 * 图省事把整个区块隐藏，用户会以为工时被删了。
 */
import { computed, ref, watch } from 'vue'
import { formatLocalDate } from '@/lib/datetime'
import { formatMinutes, type WorkLog } from '@/lib/types'
import { useWorkLogStore } from '@/stores/stats'

const props = defineProps<{
  taskId: string
  /** 任务是否已进入终态。终态下不能再登记新工时。 */
  closed: boolean
  /** 任务上的预计工时，用来和实际投入对照。 */
  estimateMinutes: number | null
}>()

const emit = defineEmits<{
  /** 工时变动后通知父组件刷新统计（项目总额会变）。 */
  (e: 'changed'): void
}>()

const store = useWorkLogStore()

const composing = ref(false)
const busy = ref(false)
const err = ref('')

/* ---- 新建表单的本地状态 ---- */
/** 默认今天。绝大多数登记发生在当天，逼用户每次选日期只会让它选错。 */
const date = ref(todayLocal())
/**
 * 分钟数用两个输入：小时 + 分钟。
 *
 * 单个「分钟」输入框会让人对着「1 小时 30 分」心算 90，而算错一位数
 * 就是一个记录被放大十倍，且事后完全看不出。分开填是更慢但更准的交互。
 */
const hours = ref(0)
const minutes = ref(30)
const note = ref('')

/** 正在就地编辑的那一笔。 */
const editing = ref('')
const editDate = ref('')
const editHours = ref(0)
const editMinutes = ref(0)
const editNote = ref('')

const items = computed(() => store.items)
const total = computed(() => store.totalMinutes)

/**
 * 实际投入与预计的偏差。
 *
 * 只在两者都有值时给：只有预计没有实际时，「超出 100%」是假的；
 * 只有实际没有预计时，也没什么可比的。
 */
const deviation = computed(() => {
  if (!props.estimateMinutes || props.estimateMinutes <= 0) return null
  if (total.value === 0) return null
  const ratio = total.value / props.estimateMinutes
  return {
    ratio,
    text: ratio > 1 ? `超出预计 ${Math.round((ratio - 1) * 100)}%` : `预计的 ${Math.round(ratio * 100)}%`,
    over: ratio > 1.05,
  }
})

watch(
  () => props.taskId,
  (id) => {
    composing.value = false
    editing.value = ''
    err.value = ''
    if (id) void store.load(id)
  },
  { immediate: true },
)

/** 本地今天。不能用 toISOString().slice(0,10)——那按 UTC 切，清晨会错一天。 */
function todayLocal(): string {
  const d = new Date()
  return `${d.getFullYear()}-${String(d.getMonth() + 1).padStart(2, '0')}-${String(d.getDate()).padStart(2, '0')}`
}

/** 把分钟数拆成 (小时, 分钟) 两个输入框的值。 */
function splitMinutes(n: number): [number, number] {
  return [Math.floor(n / 60), n % 60]
}

function resetForm(): void {
  date.value = todayLocal()
  hours.value = 0
  minutes.value = 30
  note.value = ''
  err.value = ''
}

async function submit(): Promise<void> {
  const total = hours.value * 60 + minutes.value
  if (total <= 0) {
    err.value = '工时必须是正数'
    return
  }
  // 一天 1440 分钟的上限在前端也拦一次：后端会拒，但那要等一个来回，
  // 而这里的错误是用户多打了一个 0，当场提示才改得动。
  if (total > 1440) {
    err.value = '单笔工时不能超过 24 小时'
    return
  }

  busy.value = true
  err.value = ''
  try {
    await store.create(props.taskId, {
      date: date.value,
      minutes: total,
      note: note.value.trim(),
    })
    composing.value = false
    resetForm()
    emit('changed')
  } catch (e) {
    err.value = e instanceof Error ? e.message : '登记失败'
  } finally {
    busy.value = false
  }
}

function startEdit(w: WorkLog): void {
  editing.value = w.id
  editDate.value = w.logDate
  const [h, m] = splitMinutes(w.minutes)
  editHours.value = h
  editMinutes.value = m
  editNote.value = w.note
  err.value = ''
}

async function saveEdit(w: WorkLog): Promise<void> {
  const total = editHours.value * 60 + editMinutes.value
  if (total <= 0 || total > 1440) {
    err.value = '工时必须在 1 分钟到 24 小时之间'
    return
  }
  busy.value = true
  err.value = ''
  try {
    await store.update(props.taskId, w.id, {
      date: editDate.value,
      minutes: total,
      note: editNote.value.trim(),
      version: w.version,
    })
    editing.value = ''
    emit('changed')
  } catch (e) {
    // 版本冲突（409）在这里最可能发生：另一个页签刚改过同一笔。
    // 报错的同时把最新列表拉回来，用户能立刻看到现在是什么状态。
    err.value = e instanceof Error ? e.message : '保存失败'
    await store.load(props.taskId)
  } finally {
    busy.value = false
  }
}

async function remove(w: WorkLog): Promise<void> {
  busy.value = true
  err.value = ''
  try {
    await store.remove(props.taskId, w.id, w.version)
    emit('changed')
  } catch (e) {
    err.value = e instanceof Error ? e.message : '删除失败'
  } finally {
    busy.value = false
  }
}

/** 日期的显示。同一年省略年份，列表才不会满屏「2026 年」。 */
function dateLabel(d: string): string {
  return formatLocalDate(d, false)
}

/** 某一天的小计，用于列表里按日期归组时对齐视线。 */
const byDate = computed(() => {
  const map = new Map<string, number>()
  for (const w of items.value) {
    map.set(w.logDate, (map.get(w.logDate) ?? 0) + w.minutes)
  }
  return map
})
</script>

<template>
  <div class="wl">
    <div class="wl-head">
      <span class="field-label">工时</span>
      <span v-if="total > 0" class="wl-total">{{ formatMinutes(total) }}</span>
      <button
        v-if="!composing && !closed"
        class="add-btn"
        type="button"
        :disabled="store.loading"
        @click="composing = true"
      >
        <svg viewBox="0 0 14 14" width="12" height="12" aria-hidden="true">
          <path d="M7 2.8v8.4M2.8 7h8.4" />
        </svg>
        登记工时
      </button>
    </div>

    <!-- 预计与实际对照。只对「有预计工时」的任务显示，
         否则这一行就是「实际 3 小时，无预计」，没有信息量。 -->
    <p v-if="deviation" class="wl-dev" :class="{ over: deviation.over }">
      {{ deviation.text }}
    </p>
    <p v-if="closed" class="hint">任务已结束，不能再登记新工时；已有的记录照常保留。</p>
    <p v-if="err" class="alert alert-error">{{ err }}</p>
    <p v-if="store.error" class="alert alert-error">{{ store.error }}</p>

    <!-- 逐笔列表 -->
    <ul v-if="items.length" class="wl-list">
      <li v-for="w in items" :key="w.id" class="wl-row">
        <template v-if="editing === w.id">
          <div class="wl-edit">
            <input v-model="editDate" class="input wl-date" type="date" />
            <div class="wl-nums">
              <input v-model.number="editHours" class="input wl-num" type="number" min="0" max="24" />
              <span class="unit">时</span>
              <input v-model.number="editMinutes" class="input wl-num" type="number" min="0" max="59" />
              <span class="unit">分</span>
            </div>
          </div>
          <input v-model="editNote" class="input wl-note" placeholder="备注（可选）" maxlength="500" />
          <div class="wl-actions">
            <button class="mini" type="button" :disabled="busy" @click="saveEdit(w)">保存</button>
            <button class="mini" type="button" :disabled="busy" @click="editing = ''">取消</button>
          </div>
        </template>

        <template v-else>
          <div class="wl-main">
            <div class="wl-top">
              <span class="wl-day">{{ dateLabel(w.logDate) }}</span>
              <span class="wl-min">{{ formatMinutes(w.minutes) }}</span>
              <!-- 当天有多笔时给一个日小计：用户按天核对时不用自己加 -->
              <span v-if="(byDate.get(w.logDate) ?? 0) !== w.minutes" class="wl-daysum">
                当天共 {{ formatMinutes(byDate.get(w.logDate) ?? 0) }}
              </span>
            </div>
            <p v-if="w.note" class="wl-note-text">{{ w.note }}</p>
          </div>
          <div class="wl-actions">
            <button class="mini" type="button" :disabled="busy || closed" @click="startEdit(w)">
              改
            </button>
            <button class="mini danger" type="button" :disabled="busy || closed" @click="remove(w)">
              删
            </button>
          </div>
        </template>
      </li>
    </ul>

    <p v-else-if="!store.loading" class="hint">还没有登记过工时。</p>

    <!-- 新建表单 -->
    <div v-if="composing" class="wl-compose">
      <div class="wl-edit">
        <input v-model="date" class="input wl-date" type="date" />
        <div class="wl-nums">
          <input v-model.number="hours" class="input wl-num" type="number" min="0" max="24" />
          <span class="unit">时</span>
          <input v-model.number="minutes" class="input wl-num" type="number" min="0" max="59" />
          <span class="unit">分</span>
        </div>
      </div>
      <input v-model="note" class="input wl-note" placeholder="做了什么（可选）" maxlength="500" />
      <div class="wl-actions">
        <button class="btn sm" type="button" :disabled="busy" @click="submit">
          {{ busy ? '登记中…' : '登记' }}
        </button>
        <button
          class="btn btn-ghost sm"
          type="button"
          :disabled="busy"
          @click="composing = false; resetForm()"
        >
          取消
        </button>
      </div>
    </div>
  </div>
</template>

<style scoped>
.wl {
  display: flex;
  flex-direction: column;
  gap: var(--sp-2);
  padding-top: var(--sp-3);
  border-top: 1px solid var(--hairline);
}

.wl-head {
  display: flex;
  align-items: center;
  gap: var(--sp-2);
}

.field-label {
  color: var(--text-muted);
  font-size: var(--fs-xs);
  font-weight: 600;
  letter-spacing: 0.06em;
}

.wl-total {
  color: var(--text);
  font-size: var(--fs-sm);
  font-variant-numeric: tabular-nums;
  font-weight: 550;
}

.add-btn {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  padding: 2px 8px;
  margin-left: auto;
  background: transparent;
  border: 1px solid var(--border);
  border-radius: var(--radius-xs);
  color: var(--text-muted);
  font-size: var(--fs-2xs);
  transition:
    background-color var(--dur-fast) var(--ease),
    border-color var(--dur-fast) var(--ease),
    color var(--dur-fast) var(--ease);
}

.add-btn svg {
  fill: none;
  stroke: currentColor;
  stroke-width: 1.5;
  stroke-linecap: round;
}

.add-btn:hover:not(:disabled) {
  background: var(--bg-elevated);
  border-color: var(--border-strong);
  color: var(--text);
}

.wl-dev {
  margin: 0;
  color: var(--text-faint);
  font-size: var(--fs-2xs);
}

/* 超出预计用暖色：这是值得注意的偏差，但不是错误 */
.wl-dev.over {
  color: var(--warning);
}

.hint {
  margin: 0;
  color: var(--text-ghost);
  font-size: var(--fs-2xs);
  line-height: 1.55;
}

.wl-list {
  display: flex;
  flex-direction: column;
  gap: 2px;
  padding: 0;
  margin: 0;
  list-style: none;
}

.wl-row {
  display: flex;
  align-items: flex-start;
  gap: var(--sp-2);
  padding: 5px 7px;
  border-radius: var(--radius-xs);
  transition: background-color var(--dur-fast) var(--ease);
}

.wl-row:hover {
  background: var(--bg-subtle);
}

.wl-main {
  flex: 1;
  min-width: 0;
}

.wl-top {
  display: flex;
  align-items: baseline;
  flex-wrap: wrap;
  gap: 7px;
}

.wl-day {
  color: var(--text-muted);
  font-size: var(--fs-sm);
  font-variant-numeric: tabular-nums;
}

.wl-min {
  color: var(--text);
  font-size: var(--fs-sm);
  font-variant-numeric: tabular-nums;
  font-weight: 550;
}

.wl-daysum {
  color: var(--text-ghost);
  font-size: var(--fs-2xs);
  font-variant-numeric: tabular-nums;
}

.wl-note-text {
  margin-top: 1px;
  color: var(--text-faint);
  font-size: var(--fs-xs);
  line-height: 1.5;
  overflow-wrap: anywhere;
}

.wl-actions {
  display: flex;
  flex: 0 0 auto;
  gap: 4px;
}

.mini {
  padding: 2px 8px;
  background: transparent;
  border: 1px solid var(--border);
  border-radius: var(--radius-xs);
  color: var(--text-muted);
  font-size: var(--fs-2xs);
  transition:
    background-color var(--dur-fast) var(--ease),
    color var(--dur-fast) var(--ease),
    border-color var(--dur-fast) var(--ease);
}

.mini:hover:not(:disabled) {
  background: var(--bg-elevated);
  border-color: var(--border-strong);
  color: var(--text);
}

.mini.danger:hover:not(:disabled) {
  background: var(--danger-soft);
  border-color: var(--danger);
  color: var(--danger);
}

.mini:disabled {
  opacity: 0.45;
  cursor: not-allowed;
}

/* -------------------------------- 表单 -------------------------------- */

.wl-compose,
.wl-edit {
  display: flex;
  flex-wrap: wrap;
  gap: var(--sp-2);
}

.wl-compose {
  flex-direction: column;
  padding: var(--sp-2);
  background: var(--bg-subtle);
  border: 1px solid var(--border);
  border-radius: var(--radius-sm);
}

.wl-row .wl-edit {
  flex: 1 1 100%;
}

.wl-date {
  flex: 0 0 148px;
  width: 148px;
  padding: 6px 9px;
  font-size: var(--fs-sm);
}

.wl-nums {
  display: flex;
  align-items: center;
  gap: 3px;
}

.wl-num {
  width: 58px;
  padding: 6px 8px;
  font-size: var(--fs-sm);
  font-variant-numeric: tabular-nums;
  text-align: center;
}

.unit {
  color: var(--text-faint);
  font-size: var(--fs-2xs);
}

.wl-note {
  flex: 1 1 180px;
  padding: 6px 9px;
  font-size: var(--fs-sm);
}

.btn.sm {
  padding: 5px 14px;
  font-size: var(--fs-sm);
}

@media (max-width: 640px) {
  .wl-date {
    flex: 1 1 100%;
    width: 100%;
  }
}
</style>