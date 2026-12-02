<script setup lang="ts">
/**
 * 我的一天。
 *
 * 三组内容分开渲染而不是混成一张列表：这三条来源的「为什么出现」
 * 完全不同（今天计划、已逾期、我手动挑的），混在一起后用户
 * 无法判断某条是不是该今天做。分组标题就是这个解释。
 */
import { computed, onMounted, ref } from 'vue'
import { RouterLink } from 'vue-router'
import AppShell from '@/components/AppShell.vue'
import QuickAdd from '@/components/QuickAdd.vue'
import TaskRow from '@/components/TaskRow.vue'
import { formatLocalDate } from '@/lib/datetime'
import type { MyDayItem, Task } from '@/lib/types'
import { useMyDayStore } from '@/stores/myday'
import { useWorkbenchStore } from '@/stores/workbench'

const myday = useMyDayStore()
const wb = useWorkbenchStore()

const carried = ref<MyDayItem[]>([])
const carriedBusy = ref(false)
const err = ref('')

onMounted(async () => {
  await Promise.all([wb.loadProjects(), myday.load()])
  syncCarried()
})

function syncCarried() {
  carried.value = myday.data?.carriedOver ?? []
}

/** 按来源分组，一条任务可能同时命中多组，按优先级只归一组。 */
const groups = computed(() => {
  const items = myday.data?.items ?? []
  const scheduled = items.filter((i) => i.sources.includes('scheduled') && !i.overdue)
  const overdue = items.filter((i) => i.sources.includes('overdue'))
  const picked = items.filter((i) => i.picked && !i.sources.includes('scheduled') && !i.overdue)
  return { scheduled, overdue, picked }
})

const dateText = computed(() => (myday.data?.date ? formatLocalDate(myday.data.date, true) : ''))

/* 今日进度：完成数 / 总数。这是这一页唯一适合放数字的地方——
   用户来这一页的目的就是「知道还剩多少」。 */
const total = computed(() => myday.data?.items.length ?? 0)
const doneCount = computed(() => (myday.data?.items ?? []).filter((i) => i.status === 'completed').length)

async function onCreated(title: string) {
  try {
    const t = await wb.quickCreate(title)
    // 新建后顺手加进今天，否则用户会去「全部任务」里找它。
    await myday.pick(t, myday.data?.date)
    syncCarried()
  } catch (e) {
    err.value = e instanceof Error ? e.message : '新建失败'
  }
}

async function complete(t: Task) {
  try {
    await myday.complete(t)
    syncCarried()
  } catch (e) {
    err.value = e instanceof Error ? e.message : '标记完成失败'
  }
}

async function reopen(t: Task) {
  try {
    const { api } = await import('@/lib/api')
    await api.post(`/api/v1/tasks/${t.id}/reopen`)
    await myday.load(myday.data?.date)
    syncCarried()
  } catch (e) {
    err.value = e instanceof Error ? e.message : '重新打开失败'
  }
}

async function remove(t: Task) {
  try {
    await myday.unpick(t, myday.data?.date)
    syncCarried()
  } catch (e) {
    err.value = e instanceof Error ? e.message : '移出失败'
  }
}

/** 「今天不做」：当天压制，次日自然恢复。 */
async function dismiss(t: Task) {
  try {
    await myday.dismiss(t, myday.data?.date)
    syncCarried()
  } catch (e) {
    err.value = e instanceof Error ? e.message : '操作失败'
  }
}

/** 把昨天没做完的搬过来。只搬用户勾选的。 */
async function carryOver(ids: string[]) {
  if (!myday.data?.date || carriedBusy.value) return
  carriedBusy.value = true
  try {
    const d = new Date(myday.data.date + 'T00:00:00')
    d.setDate(d.getDate() - 1)
    const from = d.toISOString().slice(0, 10)
    await myday.carryOver(from, myday.data.date, ids)
    carried.value = []
  } catch (e) {
    err.value = e instanceof Error ? e.message : '搬迁失败'
  } finally {
    carriedBusy.value = false
  }
}

function dismissCarried() {
  // 忽略：任务留在原项目，一条都不会丢。
  carried.value = []
  myday.carryOverDismissed = true
}
</script>

<template>
  <AppShell>
    <!-- 这一页是「读」，不是「扫」：任务标题短、每行信息少。
         让它铺满 1180px 的话，1440 屏上会出现一条从左到右拉得很长的
         单列，视线每次换行都要横跨半屏。收在 720px（约 60~70 个汉字宽，
         正是舒适阅读区间）更像一张当天的手写清单。 -->
    <div class="page">
    <header class="head">
      <p class="eyebrow">我的一天</p>
      <h1 class="display">{{ dateText || '今天' }}</h1>

      <!-- 进度紧跟在日期下面，作为日期的一行注脚。
           放到右上角会悬在空处，跟内容没有关系。 -->
      <div v-if="total" class="progress" :title="`已完成 ${doneCount} / ${total}`">
        <!-- 做成刻度而不是细线：0/8 时填充宽度为 0，一条 3px 的轨道在
             纸面上几乎看不出来，用户只看到一句「已完成 0 / 8」悬在那儿。
             刻度的空槽本身就说明「还有 8 格要走」。 -->
        <span
          class="progress-scale"
          role="progressbar"
          :aria-valuenow="doneCount"
          aria-valuemin="0"
          :aria-valuemax="total"
          :aria-label="`今天已完成 ${doneCount} 条，共 ${total} 条`"
        >
          <span
            v-for="i in total"
            :key="i"
            class="tick"
            :class="{ filled: i <= doneCount }"
          />
        </span>
        <span class="progress-text">
          已完成 <strong>{{ doneCount }}</strong> / {{ total }}
        </span>
      </div>
    </header>

    <p v-if="err" class="alert alert-error">{{ err }}</p>
    <p v-if="myday.error" class="alert alert-error">{{ myday.error }}</p>

    <QuickAdd placeholder="加入今天，回车确定" @created="onCreated" />

    <!-- 跨日提示：昨天手动加入且仍未完成的，问一次要不要搬过来 -->
    <section v-if="carried.length" class="carried anim-fade-rise">
      <span class="carried-mark" aria-hidden="true">
        <svg viewBox="0 0 20 20" width="18" height="18">
          <path d="M10 3.4a6.6 6.6 0 1 0 6.6 6.6" />
          <path d="M16.2 4.2v3.6h-3.6" />
        </svg>
      </span>
      <div class="carried-body">
        <p class="carried-title">昨天有 {{ carried.length }} 条没做完</p>
        <p class="carried-hint">未完成的仍留在原项目。</p>
        <ul class="carried-list">
          <li v-for="c in carried" :key="c.id">{{ c.title }}</li>
        </ul>
        <div class="carried-actions">
          <button class="btn sm" type="button" :disabled="carriedBusy" @click="carryOver(carried.map((c) => c.id))">
            {{ carriedBusy ? '加入中…' : '全部加入今天' }}
          </button>
          <button class="btn btn-ghost sm" type="button" :disabled="carriedBusy" @click="dismissCarried">
            忽略
          </button>
        </div>
      </div>
    </section>

    <div v-if="myday.loading && !myday.data" class="skeleton-list" aria-hidden="true">
      <div v-for="i in 5" :key="i" class="skeleton-row">
        <span class="skeleton dot" />
        <span class="skeleton line" :style="{ width: `${[58, 74, 46, 80, 63][i - 1]}%` }" />
      </div>
    </div>

    <!-- anim-content-in：骨架屏换真实内容时淡入一下，避免「啪」地闪现。
         加在 TransitionGroup 上而不是外层 div：TransitionGroup 自己就是
         真实内容的分支，外层套一层会多出一个节点影响 .groups 的布局。

         这里**不加 appear**：加了会让每个任务项各播一次 row-enter，
         页面每次进入都整列错峰浮现，看多了拖沓。要的只是
         「骨架→内容」这一次状态切换的呼吸感，由 CSS 动画承担即可。 -->
    <TransitionGroup name="row" tag="div" class="groups anim-content-in">
      <section v-if="groups.overdue.length" class="group">
        <h2 class="group-title">
          <span>已逾期 · {{ groups.overdue.length }}</span>
          <RouterLink v-if="myday.data?.hasMoreOverdue" class="more-link" to="/tasks?overdue=true">
            还有 {{ myday.data.overdueTotal }} 条
          </RouterLink>
        </h2>
        <!-- 不再给每一行挂「已逾期」徽标：分组标题已经说过了，
             一屏里重复七八次只会让标题行变吵。 -->
        <TaskRow
          v-for="t in groups.overdue"
          :key="t.id"
          :task="t"
          show-project
          @complete="complete"
          @reopen="reopen"
          @remove="dismiss"
        />
      </section>

      <section v-if="groups.scheduled.length" class="group">
        <h2 class="group-title"><span>今天计划 · {{ groups.scheduled.length }}</span></h2>
        <TaskRow
          v-for="t in groups.scheduled"
          :key="t.id"
          :task="t"
          show-project
          @complete="complete"
          @reopen="reopen"
          @remove="dismiss"
        />
      </section>

      <section v-if="groups.picked.length" class="group">
        <h2 class="group-title"><span>手动加入 · {{ groups.picked.length }}</span></h2>
        <TaskRow
          v-for="t in groups.picked"
          :key="t.id"
          :task="t"
          picked
          show-project
          @complete="complete"
          @reopen="reopen"
          @remove="remove"
        />
      </section>
    </TransitionGroup>

    <div v-if="myday.data && !myday.data.items.length && !carried.length" class="empty anim-fade-rise">
      <!-- 空状态给一个「今天的圈」，比放个通用插画更有指向性 -->
      <svg class="empty-mark" viewBox="0 0 56 56" width="52" height="52" aria-hidden="true">
        <circle cx="28" cy="28" r="17" />
        <path class="accent" d="M28 11a17 17 0 0 1 0 34" stroke-dasharray="2 4" />
        <path d="M21 28.5l4.6 4.6L35 23" class="accent-solid" />
      </svg>
      <p class="empty-title">今天还没有任务</p>
      <p class="empty-hint">在上方添加，或去全部任务里挑。</p>
      <RouterLink class="btn btn-ghost" to="/tasks">打开全部任务</RouterLink>
    </div>
    </div>
  </AppShell>
</template>

<style scoped>
/* 这一页是「读」而不是「扫」，所以收窄，但不该靠左：

   `.page` 上一版只写了 max-width: 720px，而它是 .content-inner（本身
   已 max-width: 1180px; margin: 0 auto）里的第一个块。于是 720px 贴着
   这 1180px 的左边缘站住，右边空出 420px——实测 1440 宽下内容左留白
   40px、右留白 420px。同一套外壳，别的页面左右各 40px 是平衡的，只有
   这一页（和回收站）偏在左边，看起来就是「没对齐」。

  margin: 0 auto 让这 720px 在可用宽度里居中：行宽还是 722px 左右，
  没有变宽，只是整条内容带居中。 */
.page {
  max-width: 720px;
  margin: 0 auto;
}

.head {
  margin-bottom: var(--sp-5);
}

.head .eyebrow {
  margin-bottom: 6px;
}

h1 {
  margin: 0;
}

/* ---- 进度 ----
   一条 120px 的细线加一行小字，横向排在日期下方。
   这一页的目标是「看清还剩什么」，进度是背景信息，不该占主视觉。 */

/*
  刻度式进度。每一格对应一条任务，已完成的填成实心。

  换成刻度不只是为了好看：
    - 细线在 0% 时是一片空轨道，只有 3px 高、又用了下沉底色，在纸面上
      几乎看不见，等于什么都没显示；
    - 刻度还会告诉你「总共几条」——8 格和 3 格的长度不同，这条信息
      比百分比更有用，却是细线给不出来的。
  格子宽度固定、间距 3px，总宽度随任务数自然增长，超过约 20 条时
  用 max-width 收住，不至于横穿整个页头。
*/
.progress {
  display: flex;
  align-items: center;
  gap: var(--sp-3);
  margin-top: var(--sp-3);
}

.progress-scale {
  display: flex;
  max-width: 200px;
  gap: 3px;
}

.tick {
  width: 5px;
  height: 5px;
  background: var(--border-strong);
  border-radius: 1.5px;
  transition:
    background-color var(--dur) var(--ease),
    transform var(--dur) var(--ease-spring);
}

.tick.filled {
  background: var(--success);
}

/* 最后完成的那一格轻轻弹一下，是这一页唯一的庆祝动作。
   不做整行撒花——任务台是每天用的工具，不是打卡游戏。 */
.tick.filled:last-of-type {
  transform: scale(1.2);
}

.progress-text {
  color: var(--text-faint);
  font-size: var(--fs-xs);
  letter-spacing: 0.01em;
}

.progress-text strong {
  color: var(--text);
  font-weight: 600;
}

/* ---- 跨日搬运 ---- */

.carried {
  display: flex;
  gap: var(--sp-3);
  margin-bottom: var(--sp-5);
  padding: 14px 16px;
  background: var(--accent-softer);
  border: 1px solid hsl(var(--accent-h) 55% 40% / 16%);
  border-radius: var(--radius);
}

.carried-mark {
  display: grid;
  flex: 0 0 auto;
  place-items: center;
  width: 30px;
  height: 30px;
  background: var(--bg-elevated);
  border-radius: var(--radius-sm);
  box-shadow: var(--shadow-xs);
  color: var(--accent);
}

.carried-mark svg {
  fill: none;
  stroke: currentColor;
  stroke-linecap: round;
  stroke-linejoin: round;
  stroke-width: 1.5;
}

.carried-body {
  min-width: 0;
}

.carried-title {
  color: var(--text);
  font-size: var(--fs-md);
  font-weight: 550;
  letter-spacing: -0.008em;
}

.carried-hint {
  margin-top: 1px;
  color: var(--text-faint);
  font-size: var(--fs-sm);
}

.carried-list {
  max-height: 116px;
  margin: var(--sp-2) 0 var(--sp-3);
  padding-left: 18px;
  overflow-y: auto;
  color: var(--text-muted);
  font-size: var(--fs-base);
  line-height: 1.7;
}

.carried-actions {
  display: flex;
  gap: var(--sp-2);
}

.sm {
  padding: 5px 13px;
  font-size: var(--fs-sm);
}

/* ---- 分组 ---- */

.groups {
  display: flex;
  flex-direction: column;
}

/* ---------------------------------------------------------------------------
   分组编排（stagger）
   ---------------------------------------------------------------------------
   内容不是「一起出现」，而是按视觉顺序依次落位。这是获奖级作品与普通
   页面的主要差别之一：人眼会顺着顺序读，编排等于替读者排好了阅读节奏。

   用 nth-child 而不是在模板里塞 :style 索引：
     - 不引入响应式开销（分组数量变化时不必重算）；
     - 分组上限就是 4~5 个，写死足够，比 v-for 索引更直观。

   延迟 0/55/110/165ms，步长 55ms——比通知列表的 26ms 大，因为分组
   是「块」级元素，步长太小会看不出先后。封顶 5 个：再多的话第 6 个
   要等 275ms，反而显得慢。

   只做 opacity + 6px 位移，不做横向：纵向单栏页横向位移会让人以为
   页面在左右晃。 */
.group {
  margin-bottom: var(--sp-5);
  animation: stagger-rise var(--dur-slow) var(--ease-out) both;
}

.group:nth-child(1) { animation-delay: 0ms; }
.group:nth-child(2) { animation-delay: 55ms; }
.group:nth-child(3) { animation-delay: 110ms; }
.group:nth-child(4) { animation-delay: 165ms; }
.group:nth-child(5) { animation-delay: 220ms; }

.group-title {
  display: flex;
  align-items: baseline;
  justify-content: space-between;
  gap: var(--sp-3);
  padding: 0 10px;
  margin: 0 0 var(--sp-1);
  color: var(--text-faint);
  font-size: var(--fs-2xs);
  font-weight: 600;
  letter-spacing: 0.1em;
  text-transform: uppercase;
}

.more-link {
  font-size: var(--fs-xs);
  letter-spacing: 0;
  text-transform: none;
}

/* ---- 骨架屏 ---- */

.skeleton-list {
  display: flex;
  flex-direction: column;
  gap: 2px;
}

.skeleton-row {
  display: flex;
  align-items: center;
  gap: 10px;
  padding: 9px 10px;
}

.skeleton.dot {
  flex: 0 0 auto;
  width: 18px;
  height: 18px;
  border-radius: var(--radius-full);
}

.skeleton.line {
  height: 11px;
}

/* ---- 列表转场 ---- */

.row-enter-active {
  transition:
    opacity var(--dur) var(--ease-out),
    transform var(--dur) var(--ease-out);
}

.row-leave-active {
  /* 离场加速（ease-in）而不是 settle：物件要走，干脆比缠绵好看 */
  transition:
    opacity var(--motion-hover) var(--ease-in),
    transform var(--motion-hover) var(--ease-in);
}

.row-enter-from {
  opacity: 0;
  transform: translateY(-5px);
}

.row-leave-to {
  opacity: 0;
  transform: translateX(10px);
}

.row-move {
  /* 被动让位要果断落定，settle 曲线连续移动时会显得拖沓 */
  transition: transform var(--dur-slow) var(--ease-out);
}

/* ---- 空状态 ---- */

.empty-mark {
  margin-bottom: var(--sp-1);
  color: var(--text-ghost);
  fill: none;
  stroke: currentColor;
  stroke-linecap: round;
  stroke-linejoin: round;
  stroke-width: 1.5;
}

.empty-mark .accent {
  color: var(--accent);
  stroke: var(--accent);
  stroke-opacity: 0.4;
}

.empty-mark .accent-solid {
  stroke: var(--accent);
  stroke-width: 2;
}

.empty .btn {
  margin-top: var(--sp-2);
}

@media (max-width: 640px) {
  .progress-scale {
    max-width: 120px;
  }

  .carried {
    padding: 12px 13px;
  }

  .carried-mark {
    display: none;
  }
}
</style>