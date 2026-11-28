<script setup lang="ts">
/**
 * 任务详情里的提醒区。
 *
 * 这个组件要回答三个问题，且必须逐个答：
 *   1. 这条任务什么时候会提醒我？（`fire.nextFireAt`）
 *   2. 设了提醒但我收不到，为什么？（`fire.skipReason`）
 *   3. 上次发出去到底成没成？（`/reminder-jobs` 的 state/attempts/lastError）
 *
 * 第 2、3 点是这个界面存在的主要理由。只做「加一条提醒」的表单很容易，
 * 但用户真正会卡住的地方是「我明明设了，为什么没响」——那句话只能靠
 * 这两块信息回答。
 */
import { computed, ref, watch } from 'vue'
import { api } from '@/lib/api'
import { formatInstant } from '@/lib/datetime'
import {
  CHANNELS,
  CHANNEL_LABEL,
  describeFire,
  toMinutes,
  triggerLabel,
  type Channel,
  type ChannelStatus,
  type ReminderJob,
  type ReminderView,
  type TriggerKind,
} from '@/lib/types'
import { useRemindersStore } from '@/stores/reminders'
import { useWorkbenchStore } from '@/stores/workbench'

const props = defineProps<{
  taskId: string
  /** 任务是否已进入终态。终态下不能再加提醒——加了也不会响。 */
  closed: boolean
}>()

const wb = useWorkbenchStore()
const store = useRemindersStore()

const rules = ref<ReminderView[]>([])
const jobs = ref<ReminderJob[]>([])
const loading = ref(false)
const busy = ref(false)
const err = ref('')

/** 表单是否展开。默认收起：多数任务不需要提醒，摊开一个表单会让面板变长。 */
const composing = ref(false)
const showJobs = ref(false)

/* ---- 新建表单的本地状态 ---- */
const kind = ref<TriggerKind>('before_end')
/** 提前量的「数量 + 单位」。用户填 1 天比填 1440 更自然。 */
const offsetAmount = ref(1)
const offsetUnit = ref<'分钟' | '小时' | '天'>('天')
/** 日期精度排期时的本地提醒时刻。 */
const atLocalClock = ref('09:00')
/** `at_time` 用的绝对时刻，datetime-local 格式。 */
const atTimeInput = ref('')
const pickedChannels = ref<Channel[]>(['inapp'])

async function load() {
  loading.value = true
  err.value = ''
  try {
    const res = await api.get<{ items: ReminderView[] }>(
      `/api/v1/tasks/${props.taskId}/reminders`,
    )
    rules.value = res.items ?? []
  } catch (e) {
    err.value = e instanceof Error ? e.message : '提醒加载失败'
    rules.value = []
  } finally {
    loading.value = false
  }
}

async function loadJobs() {
  try {
    const res = await api.get<{ items: ReminderJob[] }>(
      `/api/v1/tasks/${props.taskId}/reminder-jobs?limit=30`,
    )
    jobs.value = res.items ?? []
  } catch {
    // 发送历史拉不到不该影响提醒本身的增删。
    jobs.value = []
  }
}

watch(
  () => props.taskId,
  () => {
    composing.value = false
    showJobs.value = false
    atTimeInput.value = ''
    pickedChannels.value = ['inapp']
    kind.value = 'before_end'
    void load()
  },
  { immediate: true },
)

/** 渠道状态：界面要能提前说明「钉钉还没配，勾了也发不出去」。 */
const statusOf = computed(() => store.statusOf)
const statusesLoaded = ref(false)

watch(
  () => props.taskId,
  async () => {
    if (statusesLoaded.value) return
    await store.loadChannels()
    statusesLoaded.value = true
  },
  { immediate: true },
)

function channelUsable(ch: Channel): { ok: boolean; hint: string } {
  const st: ChannelStatus | undefined = statusOf.value(ch)
  if (!st) return { ok: false, hint: '状态未知' }
  if (!st.configured) return { ok: false, hint: st.reason || '尚未配置' }
  return { ok: true, hint: st.detail || '' }
}

function toggleChannel(ch: Channel) {
  const i = pickedChannels.value.indexOf(ch)
  if (i >= 0) {
    // 至少留一项：空渠道的提醒等于不提醒，服务端也会拒绝。
    if (pickedChannels.value.length === 1) return
    pickedChannels.value = pickedChannels.value.filter((c) => c !== ch)
  } else {
    pickedChannels.value = [...pickedChannels.value, ch]
  }
}

/** datetime-local 的值按浏览器本地时区解释，提交前转成 UTC。 */
function fromLocalInput(v: string): string {
  const t = new Date(v)
  if (Number.isNaN(t.getTime())) return ''
  return t.toISOString().replace(/\.\d{3}Z$/, 'Z')
}

/**
 * 组装提交体。
 *
 * `atLocal` 一列两种含义，这里的分支就是它的全部来源：
 *   - at_time → 绝对时刻（RFC 3339）
 *   - before_* → 日期精度排期下的本地提醒时刻（HH:MM）
 * 传错会让服务端算出完全不同的时刻，所以这条分支不能糊。
 */
const payload = computed(() => {
  if (kind.value === 'at_time') {
    return {
      triggerKind: 'at_time' as TriggerKind,
      atLocal: fromLocalInput(atTimeInput.value),
      offsetMinutes: undefined,
      channels: pickedChannels.value,
      enabled: true,
    }
  }
  return {
    triggerKind: kind.value,
    offsetMinutes: toMinutes(Number(offsetAmount.value) || 0, offsetUnit.value),
    atLocal: atLocalClock.value,
    channels: pickedChannels.value,
    enabled: true,
  }
})

const canSubmit = computed(() => {
  if (!pickedChannels.value.length) return false
  if (kind.value === 'at_time') return !!fromLocalInput(atTimeInput.value)
  return Number(offsetAmount.value) >= 0
})

async function create() {
  if (!canSubmit.value || busy.value) return
  busy.value = true
  err.value = ''
  try {
    await api.post(`/api/v1/tasks/${props.taskId}/reminders`, payload.value)
    composing.value = false
    await load()
  } catch (e) {
    err.value = e instanceof Error ? e.message : '添加提醒失败'
  } finally {
    busy.value = false
  }
}

/** 停用/启用一条提醒。这是最常用的动作，单独一个开关而不必进编辑态。 */
async function toggleEnabled(rv: ReminderView) {
  if (busy.value) return
  busy.value = true
  err.value = ''
  try {
    await api.patch(`/api/v1/reminders/${rv.rule.id}`, {
      triggerKind: rv.rule.triggerKind,
      offsetMinutes: rv.rule.offsetMinutes ?? undefined,
      atLocal: rv.rule.atLocal ?? '',
      channels: rv.rule.channels,
      enabled: !rv.rule.enabled,
      version: rv.rule.version,
    })
    await load()
  } catch (e) {
    err.value = describeError(e)
  } finally {
    busy.value = false
  }
}

async function remove(rv: ReminderView) {
  if (busy.value) return
  busy.value = true
  err.value = ''
  try {
    await api.del(`/api/v1/reminders/${rv.rule.id}?version=${rv.rule.version}`)
    await load()
  } catch (e) {
    err.value = describeError(e)
  } finally {
    busy.value = false
  }
}

/** 「先别吵我」：延后到明早九点。这个动作比进编辑态改时间快得多。 */
async function snooze(rv: ReminderView) {
  if (busy.value) return
  busy.value = true
  err.value = ''
  try {
    const until = new Date()
    until.setDate(until.getDate() + 1)
    until.setHours(9, 0, 0, 0)
    await api.post(`/api/v1/reminders/${rv.rule.id}/snooze`, {
      until: until.toISOString().replace(/\.\d{3}Z$/, 'Z'),
    })
    await load()
  } catch (e) {
    err.value = describeError(e)
  } finally {
    busy.value = false
  }
}

function describeError(e: unknown): string {
  if (e instanceof Error) {
    if ('code' in e && (e as { code: string }).code === 'request.version_conflict') {
      return '这条提醒在别处被改过了，刷新后再试。'
    }
    return e.message
  }
  return '操作失败'
}

/** 把 fire 摊成一句话，交给模板直接显示。 */
function fireText(rv: ReminderView) {
  return describeFire(rv.fire, wb.timeZone, formatInstant)
}

/** 一条规则的渠道摘要，不可用的渠道加删除线并说明原因。 */
function channelSummary(rv: ReminderView): { name: string; ok: boolean }[] {
  return rv.rule.channels.map((ch) => ({
    name: CHANNEL_LABEL[ch] ?? ch,
    ok: channelUsable(ch).ok,
  }))
}

async function toggleJobs() {
  showJobs.value = !showJobs.value
  if (showJobs.value) await loadJobs()
}

/**
 * 作业状态的中文说法。
 *
 * `canceled` 必须是「已失效」而不是「失败」：改期、完成、关闭催办都会
 * 让作业进这个状态，把它们混成红色失败会让界面上一片告警，而实际
 * 什么都没出错。
 */
const JOB_STATE: Record<string, { label: string; tone: 'ok' | 'warn' | 'bad' | 'muted' }> = {
  pending: { label: '待发送', tone: 'muted' },
  sending: { label: '发送中', tone: 'muted' },
  sent: { label: '已发送', tone: 'ok' },
  failed: { label: '发送失败', tone: 'bad' },
  canceled: { label: '已失效', tone: 'warn' },
}

function jobState(s: string) {
  return JOB_STATE[s] ?? { label: s, tone: 'muted' as const }
}

const closedHint = computed(() =>
  props.closed ? '任务已完成或已取消，提醒不会响。' : '',
)
</script>

<template>
  <div class="rem">
    <div class="rem-head">
      <span class="field-label">提醒</span>
      <button
        v-if="!composing && !closed"
        class="add-btn"
        type="button"
        :disabled="loading"
        @click="composing = true"
      >
        <svg viewBox="0 0 14 14" width="12" height="12" aria-hidden="true">
          <path d="M7 2.8v8.4M2.8 7h8.4" />
        </svg>
        添加提醒
      </button>
    </div>

    <p v-if="closedHint" class="hint warn-text">{{ closedHint }}</p>
    <p v-if="err" class="alert alert-error">{{ err }}</p>

    <!-- 规则列表 -->
    <ul v-if="rules.length" class="rules">
      <li v-for="rv in rules" :key="rv.rule.id" class="rule" :class="{ off: !rv.rule.enabled }">
        <div class="rule-main">
          <div class="rule-top">
            <span class="rule-when">{{ triggerLabel(rv.rule) }}</span>
            <!-- skipReason 用一道左侧色条而不是红色徽标：它不是错误，
                 是「这样设不会响」的提醒。 -->
            <span class="rule-fire" :class="fireText(rv).level">{{ fireText(rv).text }}</span>
          </div>
          <div class="rule-channels">
            <span
              v-for="c in channelSummary(rv)"
              :key="c.name"
              class="ch"
              :class="{ bad: !c.ok }"
              :title="c.ok ? '' : '这个渠道还没配置好，发不出去'"
            >
              {{ c.name }}
            </span>
          </div>
        </div>
        <div class="rule-actions">
          <button
            class="mini"
            type="button"
            :disabled="busy"
            :title="rv.rule.enabled ? '停用' : '启用'"
            @click="toggleEnabled(rv)"
          >
            {{ rv.rule.enabled ? '停用' : '启用' }}
          </button>
          <button class="mini" type="button" :disabled="busy" title="延后到明天 09:00" @click="snooze(rv)">
            延后
          </button>
          <button class="mini danger" type="button" :disabled="busy" @click="remove(rv)">删除</button>
        </div>
      </li>
    </ul>

    <p v-else-if="!loading && !composing" class="hint">
      还没有提醒。到点或逾期时，这个应用不会主动叫你。
    </p>

    <!-- 新建表单 -->
    <form v-if="composing" class="compose anim-scale-in" @submit.prevent="create">
      <div class="field">
        <label class="field-label">什么时候</label>
        <div class="kinds" role="group" aria-label="触发方式">
          <button
            v-for="k in [
              { v: 'before_end', l: '截止前' },
              { v: 'before_start', l: '开始前' },
              { v: 'at_time', l: '指定时刻' },
            ]"
            :key="k.v"
            class="chip"
            type="button"
            :class="{ on: kind === k.v }"
            :aria-pressed="kind === k.v"
            @click="kind = k.v as TriggerKind"
          >
            {{ k.l }}
          </button>
        </div>
      </div>

      <!-- 绝对时刻：与排期无关，因此不显示提前量 -->
      <div v-if="kind === 'at_time'" class="field">
        <label class="field-label" for="rem-at">提醒时刻</label>
        <input id="rem-at" v-model="atTimeInput" class="input" type="datetime-local" />
      </div>

      <!-- 相对排期：提前量 + （日期精度才需要的）本地提醒时刻 -->
      <template v-else>
        <div class="two">
          <div class="field">
            <label class="field-label" for="rem-amt">提前</label>
            <input id="rem-amt" v-model.number="offsetAmount" class="input" type="number" min="0" />
          </div>
          <div class="field">
            <label class="field-label" for="rem-unit">单位</label>
            <select id="rem-unit" v-model="offsetUnit" class="input">
              <option value="分钟">分钟</option>
              <option value="小时">小时</option>
              <option value="天">天</option>
            </select>
          </div>
        </div>

        <div class="field">
          <label class="field-label" for="rem-clock">当天的提醒时刻</label>
          <input id="rem-clock" v-model="atLocalClock" class="input" type="time" />
          <!-- 这一说明很关键：日期精度（「11 月 30 日截止」）没有钟点，
               提醒时刻只能由用户指定。不解释的话，用户会以为提前
               1 天就是「前一天零点」。 -->
          <p class="hint">
            只对「按日期」的排期有意义：那天在这个时刻提醒（默认 09:00）。
            精确到分钟的排期直接用它的钟点。
          </p>
        </div>
      </template>

      <div class="field">
        <label class="field-label">发到哪</label>
        <div class="channels">
          <button
            v-for="ch in CHANNELS"
            :key="ch"
            class="chip ch-chip"
            type="button"
            :class="{ on: pickedChannels.includes(ch), bad: !channelUsable(ch).ok }"
            :aria-pressed="pickedChannels.includes(ch)"
            @click="toggleChannel(ch)"
          >
            {{ CHANNEL_LABEL[ch] }}
          </button>
        </div>
        <!-- 勾了但没配的渠道要当场说清，否则用户会以为发出去了 -->
        <p
          v-for="ch in pickedChannels.filter((c) => !channelUsable(c).ok)"
          :key="ch"
          class="hint warn-text"
        >
          {{ CHANNEL_LABEL[ch] }}：{{ channelUsable(ch).hint }}——勾了也发不出去，去设置里配一下。
        </p>
      </div>

      <div class="compose-actions">
        <button class="btn sm" type="submit" :disabled="busy || !canSubmit">
          {{ busy ? '添加中…' : '添加' }}
        </button>
        <button class="btn btn-ghost sm" type="button" @click="composing = false">取消</button>
      </div>
    </form>

    <!--
      发送历史。默认收起：只有「为什么没收到」的时候才需要它，
      常驻会让详情面板多出一整块与日常操作无关的内容。
    -->
    <div v-if="rules.length" class="jobs-block">
      <button class="link-btn" type="button" @click="toggleJobs">
        {{ showJobs ? '收起发送记录' : '查看发送记录' }}
      </button>

      <div v-if="showJobs" class="jobs">
        <p v-if="!jobs.length" class="hint">还没有发送记录。</p>
        <ul v-else class="job-list">
          <li v-for="j in jobs" :key="j.id" class="job" :class="jobState(j.state).tone">
            <div class="job-top">
              <span class="job-state">{{ jobState(j.state).label }}</span>
              <span class="job-ch">{{ CHANNEL_LABEL[j.channel as Channel] ?? j.channel }}</span>
              <span class="job-at">{{ formatInstant(j.fireAt, wb.timeZone) }}</span>
              <span v-if="j.attempts > 1" class="job-tries">第 {{ j.attempts }} 次</span>
            </div>
            <!-- 失败原因来自渠道实现，是「能不能修好」的唯一线索 -->
            <p v-if="j.lastError" class="job-err">{{ j.lastError }}</p>
            <!-- 催办作业没有对应的提醒规则，标出来免得用户去找那条不存在的规则 -->
            <p v-if="!j.reminderId" class="job-note">逾期催办（没有对应的提醒规则）</p>
          </li>
        </ul>
      </div>
    </div>
  </div>
</template>

<style scoped>
.rem {
  display: flex;
  flex-direction: column;
  gap: var(--sp-2);
}

.rem-head {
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

.add-btn {
  display: inline-flex;
  align-items: center;
  gap: 5px;
  padding: 2px 8px;
  background: transparent;
  border: 1px solid var(--border);
  border-radius: var(--radius-full);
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
  stroke-linecap: round;
  stroke-width: 1.5;
}

.add-btn:hover:not(:disabled) {
  background: var(--accent-soft);
  border-color: var(--accent);
  color: var(--accent);
}

/* -------------------------------- 规则列表 ------------------------------- */

.rules {
  display: flex;
  flex-direction: column;
  gap: 6px;
  padding: 0;
  margin: 0;
  list-style: none;
}

.rule {
  display: flex;
  flex-direction: column;
  gap: 6px;
  padding: 8px 10px;
  background: var(--bg-subtle);
  border-radius: var(--radius-sm);
}

/* 停用的规则整体降低存在感，但仍完全可读——它还在，只是不响 */
.rule.off {
  opacity: 0.62;
}

.rule-main {
  display: flex;
  flex-direction: column;
  gap: 3px;
  min-width: 0;
}

.rule-top {
  display: flex;
  align-items: baseline;
  flex-wrap: wrap;
  gap: 8px;
}

.rule-when {
  color: var(--text);
  font-size: var(--fs-sm);
  font-weight: 550;
}

.rule-fire {
  font-size: var(--fs-xs);
  font-variant-numeric: tabular-nums;
}

.rule-fire.ok {
  color: var(--text-faint);
}

/* 「不会响」用暖色而不是红色：它不是故障，是配置提醒 */
.rule-fire.warn {
  color: var(--warning);
}

.rule-fire.muted {
  color: var(--text-ghost);
}

.rule-channels {
  display: flex;
  flex-wrap: wrap;
  gap: 4px;
}

.ch {
  padding: 1px 6px;
  background: var(--bg-elevated);
  border-radius: var(--radius-xs);
  color: var(--text-faint);
  font-size: var(--fs-2xs);
}

.ch.bad {
  color: var(--danger);
  text-decoration: line-through;
  text-decoration-thickness: 1px;
}

.rule-actions {
  display: flex;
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

/* -------------------------------- 新建表单 ------------------------------- */

.compose {
  display: flex;
  flex-direction: column;
  gap: var(--sp-3);
  padding: var(--sp-3);
  background: var(--bg-subtle);
  border: 1px solid var(--border);
  border-radius: var(--radius-sm);
}

.field {
  display: flex;
  flex-direction: column;
  gap: 5px;
}

.kinds,
.channels {
  display: flex;
  flex-wrap: wrap;
  gap: 5px;
}

/* 未配置的渠道在 chip 上就标出来，不等到提交才报错 */
.chip.bad {
  border-style: dashed;
  color: var(--danger);
}

.two {
  display: grid;
  grid-template-columns: 1fr 1fr;
  gap: var(--sp-2);
}

.compose-actions {
  display: flex;
  gap: 6px;
}

.btn.sm {
  padding: 5px 14px;
  font-size: var(--fs-sm);
}

.hint {
  margin: 0;
  color: var(--text-faint);
  font-size: var(--fs-xs);
  line-height: 1.55;
}

.warn-text {
  color: var(--warning);
}

/* -------------------------------- 发送历史 ------------------------------- */

.jobs-block {
  display: flex;
  flex-direction: column;
  gap: 6px;
  padding-top: 2px;
}

.link-btn {
  align-self: flex-start;
  padding: 0;
  background: none;
  border: none;
  color: var(--accent);
  font-size: var(--fs-xs);
}

.job-list {
  display: flex;
  flex-direction: column;
  gap: 5px;
  padding: 0;
  margin: 0;
  list-style: none;
}

.job {
  padding: 6px 8px;
  background: var(--bg-sunken);
  border-radius: var(--radius-xs);
}

.job-top {
  display: flex;
  align-items: baseline;
  flex-wrap: wrap;
  gap: 7px;
  font-size: var(--fs-2xs);
}

.job-state {
  font-weight: 600;
}

.job.ok .job-state {
  color: var(--success);
}

.job.bad .job-state {
  color: var(--danger);
}

.job.warn .job-state {
  color: var(--warning);
}

.job.muted .job-state {
  color: var(--text-faint);
}

.job-ch,
.job-at,
.job-tries {
  color: var(--text-ghost);
  font-variant-numeric: tabular-nums;
}

.job-err {
  margin-top: 3px;
  color: var(--danger);
  font-size: var(--fs-2xs);
  line-height: 1.5;
}

.job-note {
  margin-top: 3px;
  color: var(--text-ghost);
  font-size: var(--fs-2xs);
}

.anim-scale-in {
  animation: scale-in var(--dur) var(--ease-out) both;
}

@media (prefers-reduced-motion: reduce) {
  .anim-scale-in {
    animation: none;
  }
}
</style>