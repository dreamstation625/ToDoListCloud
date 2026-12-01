<script setup lang="ts">
/**
 * 通知中心。
 *
 * 做成独立页面而不是抽屉，理由是它要能被**深链接**：Web Push 的通知
 * 点击后要落到具体某一条上（`/notifications?task=xxx`），而抽屉是
 * 覆盖在别的页面上的临时层，没有自己的地址，被推送点开时无法直达。
 *
 * 列表与未读数一次请求同源（见后端 handleListNotifications），
 * 因此这里不做任何本地计数——本地数只能数到已加载的那一页。
 */
import { computed, onMounted, ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import AppShell from '@/components/AppShell.vue'
import { formatInstant, formatLocalDate } from '@/lib/datetime'
import { CHANNEL_LABEL, type Channel, type Notification } from '@/lib/types'
import { useRemindersStore } from '@/stores/reminders'
import { useWorkbenchStore } from '@/stores/workbench'

const store = useRemindersStore()
const wb = useWorkbenchStore()
const router = useRouter()
const route = useRoute()

const err = ref('')

onMounted(async () => {
  await store.loadNotifications()
  /*
   * 这一页**不自己轮询**未读数。
   *
   * 原来这里挂了一个 60 秒的定时器，问题是它只在这一页存在——用户离开
   * 通知页之后，左下角的红点就再也不会自己更新了，而需要红点的时候
   * 恰恰是他不在这一页的时候。现在轮询统一由 AppShell 驱动（见
   * reminders.startPolling），壳层里跳过 /notifications 这个路径，
   * 因为这一页自己会拉完整列表，未读数随列表一起回来。
   */

  // 从推送点进来时带着 ?task=<id>，直接打开那条任务。
  const taskID = typeof route.query.task === 'string' ? route.query.task : ''
  if (taskID) void jumpToTask(taskID)
})

/** 切换「只看未读」时游标失效，必须从第一页重来。 */
watch(
  () => store.unreadOnly,
  () => {
    store.nextCursor = ''
    void store.loadNotifications()
  },
)

const items = computed(() => store.notifications)

/**
 * 通知的时间显示。
 *
 * 今天的只显示时分，更早的带上日期：一份十几条的通知列表如果每条
 * 都是「11 月 28 日 15:04」，最重要的「哪条是新的」反而看不出来。
 */
function timeLabel(n: Notification): string {
  const t = new Date(n.createdAt)
  if (Number.isNaN(t.getTime())) return n.createdAt
  const fmt = new Intl.DateTimeFormat('en-CA', {
    timeZone: wb.timeZone,
    year: 'numeric',
    month: '2-digit',
    day: '2-digit',
  })
  const today = fmt.format(new Date())
  const that = fmt.format(t)
  if (today === that) return formatInstant(n.createdAt, wb.timeZone).split(' ').slice(-1)[0]
  return formatLocalDate(that)
}

function channelLabel(ch?: string): string {
  if (!ch) return ''
  return CHANNEL_LABEL[ch as Channel] ?? ch
}

/**
 * 跳回产生这条通知的任务。
 *
 * 走 `/tasks?task=<id>` 而不是直接往工作台 store 里塞一个 selected：
 * 后者要求工作台已经挂载，而用户可能从来没打开过工作台（通知是
 * 从推送点进来的）。用查询参数让工作台在挂载时自己认领。
 */
async function jumpToTask(id: string) {
  await router.push({ name: 'tasks', query: { task: id } })
}

/**
 * 点开一条通知。
 *
 * 顺序是「先标已读，再跳」：反过来的话，跳转引起的组件卸载会让
 * 标记请求半路取消，红点又弹回来。标已读失败不该拦住跳转——
 * 用户此刻要的是那条任务，不是一次成功的写操作。
 */
async function openNotification(n: Notification) {
  if (!n.read) {
    try {
      await store.markRead(n.id)
    } catch (e) {
      err.value = e instanceof Error ? e.message : '标记已读失败'
    }
  }
  if (n.resourceType === 'task' && n.resourceId) {
    await jumpToTask(n.resourceId)
    return
  }
  if (n.resourceType === 'event') {
    await router.push({ name: 'calendar' })
  }
}

async function markAll() {
  err.value = ''
  try {
    await store.markAllRead()
  } catch (e) {
    err.value = e instanceof Error ? e.message : '标记失败'
  }
}
</script>

<template>
  <AppShell>
    <header class="head">
      <div>
        <p class="eyebrow">通知</p>
        <h1 class="display">收件箱</h1>
      </div>
      <div class="head-side">
        <span v-if="store.unread" class="count">{{ store.unread }} 条未读</span>
        <span v-else class="count muted">已全部读完</span>
      </div>
    </header>

    <div class="toolbar">
      <button
        class="chip"
        type="button"
        :class="{ on: store.unreadOnly }"
        :aria-pressed="store.unreadOnly"
        @click="store.unreadOnly = !store.unreadOnly"
      >
        {{ store.unreadOnly ? '只看未读' : '显示全部' }}
      </button>
      <button class="link-btn" type="button" :disabled="!store.unread" @click="markAll">
        全部标为已读
      </button>
    </div>

    <p v-if="err" class="alert alert-error">{{ err }}</p>
    <p v-if="store.notifError" class="alert alert-error">{{ store.notifError }}</p>

    <!-- 骨架屏用三条占位，比转圈更能暗示「这里将出现一个列表」 -->
    <div v-if="store.notifLoading && !items.length" class="skeleton-list" aria-hidden="true">
      <div v-for="i in 3" :key="i" class="skeleton-row">
        <span class="skeleton line" style="width: 38%" />
        <span class="skeleton line" style="width: 86%" />
      </div>
    </div>

    <div v-else-if="!items.length" class="empty">
      <p class="empty-title">{{ store.unreadOnly ? '没有未读通知' : '还没有通知' }}</p>
      <p class="empty-hint">
        达到提醒时刻或被逾期催办时，消息会出现在这里。
      </p>
    </div>

    <!--
      用 TransitionGroup 而不是普通 ul：通知是「陆续到达」的东西，
      一次性全部出现会让列表看起来像刷新了一下、而不是「收到了几条」。

      `appear` 不能省。没有它的话，TransitionGroup 只在「进入后**新增**」
      的子项上触发过渡；而这里的通知是随页面一起挂载的——首次渲染时
      所有条目都已经在模板里了，Vue 视为「初始内容」而不是 enter，
      动画一次也不会跑。这一点从源码完全看不出来，是靠实测采样
      `.note-enter-active` 抓到 0 帧才发现的。

      错峰靠 :style 里的 --i（封顶 8）：不加封顶时一次拉 50 条，
      最后一条要等 1.3 秒才开始出现，那种「越往下等越久」很糟。
    -->
    <TransitionGroup v-else name="note" tag="ul" class="list anim-content-in" appear>
      <li
        v-for="(n, i) in items"
        :key="n.id"
        class="item"
        :class="{ unread: !n.read }"
        :style="{ '--i': Math.min(i, 8) }"
        @click="openNotification(n)"
      >
        <!-- 未读用左侧一枚实心圆点表示，而不是整条染色：
             整条染色会让列表看起来像一片告警，而其中大部分只是
             普通的到点提醒。 -->
        <span class="dot" aria-hidden="true" />
        <div class="item-main">
          <div class="item-top">
            <span class="title">{{ n.title }}</span>
            <span class="time">{{ timeLabel(n) }}</span>
          </div>
          <p v-if="n.body" class="body-text">{{ n.body }}</p>
          <div class="item-foot">
            <span v-if="n.channel" class="tag">{{ channelLabel(n.channel) }}</span>
            <span v-if="n.resourceType === 'task'" class="tag jump">打开任务</span>
          </div>
        </div>
      </li>
    </TransitionGroup>

    <button
      v-if="store.nextCursor"
      class="btn btn-ghost more"
      type="button"
      :disabled="store.notifLoading"
      @click="store.loadNotifications({ append: true })"
    >
      {{ store.notifLoading ? '加载中…' : '更早的通知' }}
    </button>
  </AppShell>
</template>

<style scoped>
.head {
  display: flex;
  align-items: flex-end;
  justify-content: space-between;
  gap: var(--sp-4);
  margin-bottom: var(--sp-4);
}

.head .eyebrow {
  margin-bottom: 5px;
}

h1 {
  margin: 0;
}

.count {
  color: var(--accent);
  font-size: var(--fs-sm);
  font-weight: 550;
  white-space: nowrap;
}

.count.muted {
  color: var(--text-ghost);
  font-weight: 450;
}

.toolbar {
  display: flex;
  align-items: center;
  gap: var(--sp-3);
  max-width: 720px;
  padding-bottom: var(--sp-3);
  margin-bottom: var(--sp-3);
  border-bottom: 1px solid var(--hairline);
}

.link-btn {
  padding: 0;
  margin-left: auto;
  background: none;
  border: none;
  color: var(--accent);
  font-size: var(--fs-xs);
}

.link-btn:disabled {
  color: var(--text-ghost);
  cursor: not-allowed;
}

.list {
  max-width: 720px;
  padding: 0;
  margin: 0;
  list-style: none;
}

.item {
  display: flex;
  gap: 10px;
  padding: 13px 12px 14px;
  border-radius: var(--radius-sm);
  cursor: pointer;
  transition: background-color var(--dur-fast) var(--ease);
}

/* 错峰入场：延时时长由 --i 决定（模板里封顶到 8）。
   用 transition-delay 而不是 animation-delay：TransitionGroup 在
   真删除/插入时也走这条路径，用 transition 能和 leave/move 复用
   同一套缓动，不会出现「入场是弹簧、离场是线性」的割裂。 */
.note-enter-active {
  transition:
    opacity var(--dur-slow) var(--ease-out),
    transform var(--dur-slow) var(--ease-out);
  transition-delay: calc(var(--i, 0) * 26ms);
}

.note-enter-from {
  opacity: 0;
  transform: translateY(6px);
}

.note-leave-active {
  transition:
    opacity var(--dur-fast) var(--ease),
    transform var(--dur-fast) var(--ease);
}

.note-leave-to {
  opacity: 0;
}

/* move 让剩余条目在一条被删掉时平滑上移，而不是瞬移。
   没有它的话，删一条通知后下面的会「跳」一下。 */
.note-move {
  transition: transform var(--dur) var(--ease-out);
}

.item + .item {
  border-top: 1px solid var(--hairline);
}

.item:hover {
  background: var(--bg-subtle);
}

/* 圆点在已读项上留空但占位，否则已读/未读两行文字会错开 10px */
.dot {
  flex: 0 0 auto;
  width: 6px;
  height: 6px;
  margin-top: 8px;
  background: transparent;
  border-radius: var(--radius-full);
}

.item.unread .dot {
  background: var(--accent);
}

.item-main {
  display: flex;
  flex: 1;
  flex-direction: column;
  gap: 3px;
  min-width: 0;
}

.item-top {
  display: flex;
  align-items: baseline;
  justify-content: space-between;
  gap: var(--sp-3);
}

.title {
  overflow: hidden;
  color: var(--text-muted);
  font-size: var(--fs-base);
  font-weight: 450;
  text-overflow: ellipsis;
  white-space: nowrap;
}

/* 未读标题加重、转墨色。这是「新消息」唯一需要的视觉强调。 */
.item.unread .title {
  color: var(--text);
  font-weight: 600;
}

.time {
  flex: 0 0 auto;
  color: var(--text-ghost);
  font-size: var(--fs-2xs);
  font-variant-numeric: tabular-nums;
}

.body-text {
  display: -webkit-box;
  overflow: hidden;
  color: var(--text-faint);
  font-size: var(--fs-sm);
  line-height: 1.58;
  -webkit-box-orient: vertical;
  -webkit-line-clamp: 3;
}

.item-foot {
  display: flex;
  gap: 5px;
  margin-top: 2px;
}

.tag {
  padding: 1px 6px;
  background: var(--bg-sunken);
  border-radius: var(--radius-xs);
  color: var(--text-ghost);
  font-size: var(--fs-2xs);
  letter-spacing: 0.02em;
}

.tag.jump {
  color: var(--text-faint);
}

.more {
  max-width: 720px;
  margin-top: var(--sp-4);
  font-size: var(--fs-sm);
}

.skeleton-list {
  display: flex;
  flex-direction: column;
  gap: var(--sp-5);
  max-width: 720px;
  padding: var(--sp-4) 12px;
}

.skeleton-row {
  display: flex;
  flex-direction: column;
  gap: 7px;
}

.skeleton.line {
  height: 9px;
}

@media (max-width: 640px) {
  .head {
    align-items: flex-start;
    flex-direction: column;
    gap: var(--sp-2);
  }
}
</style>