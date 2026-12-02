<script setup lang="ts">
/**
 * 应用外壳。
 *
 * 布局取舍：左侧固定导航 + 右侧可滚动主区。
 *
 * 侧边栏在这个应用里不是「菜单」，而是常驻的坐标——用户一天里会反复
 * 在「我的一天」和「全部任务」之间跳，把导航收进汉堡菜单会多两次点击。
 * 所以它一直可见，靠字号、图标、留白把它做得安静而不是抢眼。
 */
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import { RouterLink, useRouter } from 'vue-router'
import { useAuthStore } from '@/stores/auth'
import { useMetaStore } from '@/stores/meta'
import { useRemindersStore } from '@/stores/reminders'
import { useUpdateStore } from '@/stores/update'
import NotificationToast from '@/components/NotificationToast.vue'
import UpdatePanel from '@/components/UpdatePanel.vue'
import type { Notification } from '@/lib/types'

const auth = useAuthStore()
const router = useRouter()
const reminders = useRemindersStore()
const meta = useMetaStore()
const upd = useUpdateStore()

/*
 * 右下角的新通知提示。
 *
 * 队列放在壳层而不是 store 里：它是「这一刻屏幕上还有什么没关掉」，
 * 属于界面状态，不是业务状态。放进 store 会跟着热更新、页面切换一起
 * 漂移，而且多个页面同时挂着壳层时会出现重复。
 */
const toasts = ref<Notification[]>([])
const TOAST_MS = 9_000
const toastTimers = new Map<string, number>()

function dismissToast(id: string): void {
  const t = toastTimers.get(id)
  if (t) window.clearTimeout(t)
  toastTimers.delete(id)
  toasts.value = toasts.value.filter((n) => n.id !== id)
}

function pushToasts(items: Notification[]): void {
  // 顶掉已经不在列表里的同 id 项，避免同一通知出现两次。
  const seen = new Set(toasts.value.map((n) => n.id))
  const add = items.filter((n) => !seen.has(n.id))
  if (!add.length) return
  toasts.value = [...add, ...toasts.value]
  for (const n of add) {
    // 每条自己计时，互不覆盖：一次来三条时应该是「先来的先消失」，
    // 而不是「最后一条刷新所有人的倒计时」。
    toastTimers.set(
      n.id,
      window.setTimeout(() => dismissToast(n.id), TOAST_MS),
    )
  }
}

let offFresh: (() => void) | null = null

onMounted(() => {
  /* 轮询放在壳层：原来只有通知页在轮询，等于「不在通知页就永远看不到
     红点变化」，而用户需要红点的时候恰恰是不在通知页的时候。 */
  reminders.startPolling()
  offFresh = reminders.onFreshNotification(pushToasts)
  /* 版本号只在壳层挂载时取一次。它在一次会话里不会变——换版本必然
     重启进程，页面也跟着重新加载。 */
  void meta.load()
  /* 检查更新是「顺带发生的」：不阻塞首屏、失败静默。store 内部
     保证一个会话只查一次，服务端还有自己的缓存兜住配额。 */
  void upd.check()
})

onBeforeUnmount(() => {
  reminders.stopPolling()
  offFresh?.()
  for (const t of toastTimers.values()) window.clearTimeout(t)
  toastTimers.clear()
})

const nav = [
  { name: 'my-day', label: '我的一天', to: '/', icon: 'sun' },
  { name: 'tasks', label: '全部任务', to: '/tasks', icon: 'list' },
  { name: 'gantt', label: '甘特图', to: '/gantt', icon: 'gantt' },
  { name: 'calendar', label: '日历', to: '/calendar', icon: 'calendar' },
  /* 统计放在视图组里而不是底部工具区：它和甘特、日历是同一个性质的
     ——都是「换个角度看同一批任务」，而不是设置类的东西。 */
  { name: 'stats', label: '统计', to: '/stats', icon: 'stats' },
  { name: 'trash', label: '回收站', to: '/trash', icon: 'trash' },
] as const

const username = computed(() => auth.user?.username ?? '')
/* 头像用首字母。没有头像上传功能，但一个圆形色块比一行纯文字
   更能让侧边栏底部「收住」，不至于看着像没做完。 */
const initial = computed(() => (username.value.trim()[0] ?? '?').toUpperCase())

/*
 * 版本号的 title 提示。
 *
 * 版本号本身只显示一行 `v1.0.0`，多出来的 commit 与构建时间放进
 * 悬浮提示里。理由：报 bug 时用户能截图说明「我是哪个版本」，但
 * 平时那条 commit 哈希既看不懂也占地方。
 *
 * 用 title 属性而不是自绘 tooltip——这行文字在页脚，不需要
 * 额外的层级与定位逻辑，原生提示足够且不会挡住别的东西。
 */
const versionTitle = computed(() => {
  const parts: string[] = []
  if (meta.version) parts.push(`版本 ${meta.version}`)
  if (meta.commit) parts.push(`提交 ${meta.commit.slice(0, 8)}`)
  if (meta.builtAt) parts.push(`构建于 ${meta.builtAt}`)
  if (upd.available && upd.version) parts.push(`可更新至 ${upd.version}`)
  parts.push('点击查看版本详情')
  return parts.join('\n')
})

/*
 * 版本号**始终可点**。
 *
 * 早先只有检测到新版本时它才变成按钮，这留下一个说不通的空白期：
 * 用户刚升级完，最想确认的恰恰是「我现在到底是不是最新版」，而那时
 * 版本号是死的、点不动，什么也不肯说。同理，一台连不上外网的机器
 * 上它也只是灰字，用户永远不知道检查更新这条路通不通。
 *
 * 所以现在恒为按钮，面板里四种状态各给各的结论（见 UpdatePanel）。
 *
 * 有更新时视觉上才变强调色并加「↑」：
 *   - 不用浮在上面的小圆点，是因为侧边栏页脚已经很挤，绝对定位的
 *     圆点必然压到相邻元素；
 *   - 染色的版本号既表示「有东西」，又表示「点这里」，不需要额外文字。
 *
 * 点击展开本地面板而不是直接跳 GitHub：自托管实例多数在内网，
 * 新窗口打不开，用户会以为坏了。先把内容在本地看全，要不要去
 * 发行页由他决定。
 */
function openUpdate(): void {
  if (!meta.version) return
  upd.toggle()
}

async function signOut() {
  await auth.logout()
  await router.replace({ name: 'login' })
}
</script>

<template>
  <div class="shell">
    <aside class="sidebar">
      <!-- 品牌区：图标 + 两行文字锁定。副标题用一个很小的说明，
           比重复产品名有信息量。 -->
      <RouterLink class="brand" to="/" aria-label="回到我的一天">
        <img class="mark" src="/brand/todolistcloud.svg" width="30" height="30" alt="" />
        <span class="lockup">
          <span class="wordmark">云端待办</span>
          <span class="tagline">待办 · 日程</span>
        </span>
      </RouterLink>

      <nav class="nav" aria-label="主导航">
        <p class="eyebrow nav-label">视图</p>
        <RouterLink
          v-for="item in nav"
          :key="item.name"
          :to="item.to"
          class="nav-item"
          active-class="active"
          :exact-active-class="item.to === '/' ? 'active' : ''"
        >
          <svg class="icon" viewBox="0 0 16 16" width="16" height="16" aria-hidden="true">
            <!-- 日升：半圆 + 地平线 + 三道短射线，比整轮太阳更贴合「今天」 -->
            <template v-if="item.icon === 'sun'">
              <path d="M2.2 12.2h11.6" />
              <path d="M4.3 12.2a3.7 3.7 0 0 1 7.4 0" />
              <path d="M8 4.6v1.3M4.9 6.1l.9.9M11.1 6.1l-.9.9" />
            </template>
            <!-- 清单：三行文字 + 三个圆点 -->
            <template v-else-if="item.icon === 'list'">
              <path d="M5.6 4.4h8.2M5.6 8h8.2M5.6 11.6h8.2" />
              <path d="M2.4 4.4h.01M2.4 8h.01M2.4 11.6h.01" />
            </template>
            <!-- 甘特：三行错开的横条，正是甘特图的形状 -->
            <template v-else-if="item.icon === 'gantt'">
              <path d="M2.6 4.4h3.4M2.6 8h7M2.6 11.6h5.2" />
              <path d="M8.2 4.4h5.2M11.6 8h1.8M9.2 11.6h4.2" opacity="0.42" />
            </template>
            <!-- 日历：一个带装订孔的方框 -->
            <template v-else-if="item.icon === 'calendar'">
              <rect x="2.4" y="3.6" width="11.2" height="10" rx="1.6" />
              <path d="M2.4 6.6h11.2M5.6 2.2v2.4M10.4 2.2v2.4" />
              <path d="M5.4 9.2h.01M8 9.2h.01M10.6 9.2h.01M5.4 11.4h.01M8 11.4h.01" />
            </template>
            <!-- 统计：三根高矮不一的柱，最直观的「数据」符号 -->
            <template v-else-if="item.icon === 'stats'">
              <path d="M2.8 12.6V9.2M6.2 12.6V5.4M9.6 12.6V7.4M13 12.6V3.4" />
            </template>
            <!-- 回收站 -->
            <template v-else>
              <path d="M2.6 4.6h10.8" />
              <path d="M6.1 4.6V3.4a.8.8 0 0 1 .8-.8h2.2a.8.8 0 0 1 .8.8v1.2" />
              <path d="M4.2 4.6l.55 7.9a1 1 0 0 0 1 .95h4.5a1 1 0 0 0 1-.95l.55-7.9" />
              <path d="M6.8 7.1v4M9.2 7.1v4" />
            </template>
          </svg>
          <span class="nav-text">{{ item.label }}</span>
        </RouterLink>
      </nav>

      <div class="foot">
        <!--
          通知入口放在「设置」之上、账户卡之下，是刻意的位置：
          它不是导航目的地（没有独立的页面），而是一个随时会冒出红点的
          收件口。放在主导航里会让它看起来像第五个视图。
        -->
        <RouterLink class="nav-item quiet bell" to="/notifications" active-class="active">
          <svg class="icon" viewBox="0 0 16 16" width="16" height="16" aria-hidden="true">
            <path d="M4.2 6.6a3.8 3.8 0 0 1 7.6 0c0 2.4.5 3.6 1.1 4.4.3.4 0 1-.5 1H3.6c-.5 0-.8-.6-.5-1 .6-.8 1.1-2 1.1-4.4z" />
            <path d="M6.5 13.2a1.6 1.6 0 0 0 3 0" />
          </svg>
          <span class="nav-text">通知</span>
          <!-- 红点只在有未读时出现，且显示具体条数到 9 为止：
               「99+」会让人以为系统出错了。 -->
          <span v-if="reminders.unread" class="badge">{{ reminders.unread > 9 ? '9+' : reminders.unread }}</span>
        </RouterLink>

        <RouterLink class="nav-item quiet" to="/settings" active-class="active">
          <svg class="icon" viewBox="0 0 16 16" width="16" height="16" aria-hidden="true">
            <path d="M2.2 5.5h11.6M2.2 10.5h11.6" />
            <circle cx="10.6" cy="5.5" r="1.7" />
            <circle cx="5.4" cy="10.5" r="1.7" />
          </svg>
          <span class="nav-text">设置</span>
        </RouterLink>

        <!--
          备份入口放在底部工具区而不是主导航：它是「需要时才去的地方」
          （一年可能点三五次），放进视图组会让它每天出现在视线里，
          而它和「今天要做什么」毫无关系。
        -->
        <RouterLink class="nav-item quiet" to="/backups" active-class="active">
          <svg class="icon" viewBox="0 0 16 16" width="16" height="16" aria-hidden="true">
            <!-- 硬盘：一个带分隔线的圆角矩形 + 一个指示灯 -->
            <rect x="2.2" y="3.4" width="11.6" height="9.2" rx="1.6" />
            <path d="M2.2 9.4h11.6" />
            <path d="M4.6 11.4h.01" />
          </svg>
          <span class="nav-text">备份</span>
        </RouterLink>

        <div class="account">
          <span class="avatar" aria-hidden="true">{{ initial }}</span>
          <span class="identity">
            <span class="name">{{ username }}</span>
            <span class="role">本地账户</span>
          </span>
          <button class="signout" type="button" title="退出登录" aria-label="退出登录" @click="signOut">
            <svg viewBox="0 0 16 16" width="15" height="15" aria-hidden="true">
              <path d="M6.2 2.6H3.5a.8.8 0 0 0-.8.8v9.2a.8.8 0 0 0 .8.8h2.7" />
              <path d="M10.2 11.2l3-3.2-3-3.2M12.9 8H6" />
            </svg>
          </button>
        </div>

        <!--
          版本号。**始终是按钮，任何状态下都能点开看详情。**

          刚升级完最想确认的恰恰是「我现在是不是最新版」，那时早先的实现
          里它是死文字，点不动也不说话；一台连不上外网的机器上同样如此，
          用户永远不知道检查更新这条路通不通。所以不再按 available 分叉。

          视觉上只在有新版本时才变成强调色并加「↑」——状态差异靠样式表达，
          可点性不靠样式表达。

          放最底下而不是账户卡里：它不属于「我是谁」，而是「这台机器上
          跑的是哪一版」。自托管场景下用户常同时有发行包、自己编的、
          和 docker pull 的三份东西。

          v-if 而不是永远渲染：取不到就整块不占位置。留一行灰字写着
          「版本 --」比不显示更让人怀疑是不是坏了。
        -->
        <p v-if="meta.version" class="version" :class="{ fresh: upd.available }">
          <button
            type="button"
            class="version-btn"
            data-update-trigger
            aria-haspopup="dialog"
            :aria-expanded="upd.open"
            :title="versionTitle"
            :data-status="upd.status"
            @click="openUpdate"
          >
            <span class="version-text">{{ meta.version }}</span>
            <svg
              v-if="upd.available"
              class="version-arrow"
              viewBox="0 0 16 16"
              width="11"
              height="11"
              aria-hidden="true"
            >
              <path d="M8 12.5V4M4.6 7.2L8 3.8l3.4 3.4" />
            </svg>
            <span v-if="upd.available" class="badge-dot" aria-hidden="true" />
          </button>
        </p>
      </div>
    </aside>

    <main class="content">
      <div class="content-inner">
        <slot />
      </div>
    </main>

    <!--
      右下角的新通知提示。整个壳层只有这一处，所以不会重复。

      必须 Teleport 到 body，不能就地挂在 .shell 里。
      .shell 有 `position: relative; z-index: 1`，这在 CSS 里创建了一个
      stacking context——一旦进了它，里面写多大的 z-index 都只在 .shell
      内部比较大小，对外整体还是 z-index: 1。而任务详情的浮层是
      <Teleport to="body"> 出来的、z-index 60，直接作用在根层级上。
      于是浮层一打开，遮罩就把 toast 整块盖住了：看得见一点影子、点不到，
      关不掉。实测 elementFromPoint 在 toast 中心返回的是 detail-scrim。

      两个解法（把 .shell 的 z-index 去掉 / 把 toast 也提到 body），选了
      后者：.shell 的 z-index: 1 是为了压住 body 上那层纸纹伪元素，
      动它会影响整页的绘制顺序。
    -->
    <Teleport to="body">
      <NotificationToast :items="toasts" @dismiss="dismissToast" />
    </Teleport>

    <!-- 更新详情面板。组件内部自己 Teleport，这里只是挂载点。 -->
    <UpdatePanel />
  </div>
</template>

<style scoped>
.shell {
  /* 纸纹层是固定定位的伪元素，必须让外壳压在它上面 */
  position: relative;
  z-index: 1;
  display: grid;
  grid-template-columns: var(--sidebar-w) minmax(0, 1fr);
  height: 100%;
  min-height: 100%;
}

/* ---------------------------------- 侧边栏 --------------------------------- */

.sidebar {
  display: flex;
  flex-direction: column;
  gap: var(--sp-6);
  padding: var(--sp-5) var(--sp-3) var(--sp-4);
  background: var(--bg-subtle);
  border-right: 1px solid var(--hairline);
}

.brand {
  display: flex;
  align-items: center;
  gap: 10px;
  padding: 0 8px;
  color: var(--text);
}

.brand:hover {
  text-decoration: none;
}

.mark {
  display: block;
  flex: 0 0 auto;
  border-radius: 24%;
  box-shadow: var(--shadow-xs);
  transition:
    transform var(--dur) var(--ease-spring),
    box-shadow var(--dur) var(--ease);
}

.brand:hover .mark {
  box-shadow: var(--shadow-sm);
  transform: rotate(-3deg) scale(1.04);
}

.lockup {
  display: flex;
  flex-direction: column;
  gap: 1px;
  min-width: 0;
}

.wordmark {
  font-family: var(--font-display);
  font-size: var(--fs-md);
  font-weight: 600;
  letter-spacing: -0.024em;
  line-height: 1.2;
}

.tagline {
  color: var(--text-faint);
  font-size: var(--fs-2xs);
  letter-spacing: 0.1em;
  line-height: 1.3;
}

.nav {
  display: flex;
  flex-direction: column;
  gap: 1px;
}

.nav-label {
  padding: 0 10px;
  margin-bottom: 8px;
  font-size: 10px;
  letter-spacing: 0.13em;
}

.nav-item {
  position: relative;
  display: flex;
  align-items: center;
  gap: 10px;
  padding: 7px 10px;
  border-radius: var(--radius-sm);
  color: var(--text-muted);
  font-size: var(--fs-base);
  transition:
    background-color var(--dur-fast) var(--ease),
    color var(--dur-fast) var(--ease);
}

.nav-item:hover {
  background: hsl(220 14% 13% / 4%);
  color: var(--text);
  text-decoration: none;
}

.nav-item .icon {
  flex: 0 0 auto;
  color: var(--text-faint);
  transition:
    color var(--dur-fast) var(--ease),
    transform var(--dur) var(--ease);
  fill: none;
  stroke: currentColor;
  stroke-width: 1.4;
  stroke-linecap: round;
  stroke-linejoin: round;
}

.nav-item:hover .icon {
  color: var(--text);
  transform: translateY(-1px);
}

.nav-item.active {
  background: var(--bg-elevated);
  box-shadow: var(--shadow-xs);
  color: var(--accent);
  font-weight: 550;
}

.nav-item.active .icon {
  color: var(--accent);
}

/* 选中态另加一道左侧竖线：只靠背景色在有纸纹的底子上对比偏弱 */
.nav-item.active::before {
  position: absolute;
  top: 50%;
  left: 0;
  width: 2px;
  height: 15px;
  background: var(--accent);
  border-radius: 0 2px 2px 0;
  content: '';
  transform: translateY(-50%);
}

.nav-text {
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

/* 底部区域：设置 + 账户卡。margin-top auto 把整组推到最下面，
   侧边栏中间留出的空白是刻意的——它让上方导航有一个清晰的终点。 */
.foot {
  display: flex;
  flex-direction: column;
  gap: var(--sp-2);
  margin-top: auto;
}

.nav-item.quiet {
  font-size: var(--fs-sm);
}

.account {
  display: flex;
  align-items: center;
  gap: var(--sp-2);
  padding: 8px;
  background: var(--bg-elevated);
  border: 1px solid var(--hairline);
  border-radius: var(--radius);
  box-shadow: var(--shadow-xs);
}

.avatar {
  display: grid;
  flex: 0 0 auto;
  place-items: center;
  width: 26px;
  height: 26px;
  background: var(--accent-soft);
  border-radius: var(--radius-full);
  color: var(--accent);
  font-size: var(--fs-xs);
  font-weight: 650;
  letter-spacing: 0.02em;
}

.identity {
  display: flex;
  flex: 1;
  flex-direction: column;
  min-width: 0;
  line-height: 1.28;
}

.name {
  overflow: hidden;
  color: var(--text);
  font-size: var(--fs-sm);
  font-weight: 550;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.role {
  color: var(--text-ghost);
  font-size: var(--fs-2xs);
  letter-spacing: 0.02em;
}

.signout {
  display: grid;
  flex: 0 0 auto;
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

.signout svg {
  fill: none;
  stroke: currentColor;
  stroke-width: 1.4;
  stroke-linecap: round;
  stroke-linejoin: round;
}

.signout:hover {
  background: var(--danger-soft);
  color: var(--danger);
}

/* 版本号。刻意做得比 .role 还轻——它在页脚，是「查的时候才看」的信息，
   平时不该参与视觉竞争。
   
   text-align + padding 跟随 .account 的内边距，让它的左边缘与昵称对齐，
   看起来是账户卡下面的一行注脚，而不是另起一块。 */
.version {
  padding: 0 8px;
  margin: 0;
  color: var(--text-ghost);
  font-family: var(--font-mono);
  font-size: 10px;
  letter-spacing: 0.02em;
  line-height: 1.4;
  /* 版本号可能带分支/提交后缀，过长时截断而不是换行把页脚撑高 */
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

/* 有新版本时的版本号。
   染成强调色而不是加个浮点：页脚已经很挤，浮点必然压到相邻元素；
   染色的版本号还顺带说明了「点这里」，不需要额外文字解释。 */
.version.fresh {
  color: var(--accent);
}

/* 恒为按钮。悬停时着色 + 虚线，让「可点」这件事在灰字上也能被发现——
   它能点的时候是一行几乎看不见的小字，不这样处理没人会想起来去点它。
   
   注意这里**不能**用 cursor: default 覆盖，那是早先纯文本时的写法，
   留着会出现「手型没变，看着不像能点」的错位感。 */
.version-btn {
  position: relative;
  display: inline-flex;
  align-items: center;
  gap: 3px;
  max-width: 100%;
  padding: 0;
  background: transparent;
  border: none;
  color: inherit;
  font: inherit;
  letter-spacing: inherit;
  text-align: left;
  cursor: pointer;
  transition: color var(--dur-fast) var(--ease);
}

/* 允许选中版本号文本：用户截图报 bug 时往往想直接复制它。
   用 user-select: text 而不是全局放开，避免拖选时误触按钮。 */
.version-text {
  user-select: text;
}

.version-text {
  overflow: hidden;
  text-overflow: ellipsis;
}

.version-arrow {
  flex: 0 0 auto;
  fill: none;
  stroke: currentColor;
  stroke-linecap: round;
  stroke-linejoin: round;
  stroke-width: 1.5;
  transition: transform var(--dur) var(--ease);
}

.version-btn:hover .version-arrow {
  transform: translateY(-2px);
}

.version-btn:hover {
  /* 恒可点之后，悬停反馈是「它能点」的唯一提示——页脚这行灰字太轻，
     不做点什么没人会想到去点它。 */
  color: var(--text-muted);
  text-decoration: underline;
  text-decoration-style: dotted;
  text-underline-offset: 2px;
}

/* 有更新时悬停保持强调色，别被上面那条规则拉回灰色 */
.version.fresh .version-btn:hover {
  color: var(--accent);
}

.version-btn:focus-visible {
  outline: 2px solid var(--accent);
  outline-offset: 2px;
  border-radius: var(--radius-xs);
}

/* 角标小圆点。位置相对 .version-btn 而不是 .version：
   后者是整行（含 padding），贴边贴得太远看不清是它的角标。 */
.badge-dot {
  position: absolute;
  top: -1px;
  right: -6px;
  width: 5px;
  height: 5px;
  background: var(--accent);
  border-radius: var(--radius-full);
  /* 一点点呼吸感，但不做无限循环的强动画——页脚不需要抢注意力，
     轻微的提示就够，关掉动画偏好时它会静止 */
  animation: badge-pulse 2.4s var(--ease) infinite;
}

@keyframes badge-pulse {
  0%,
  70%,
  100% {
    opacity: 1;
    transform: scale(1);
  }
  85% {
    opacity: 0.55;
    transform: scale(1.35);
  }
}

/* 尊重系统的「减少动态效果」设置 */
@media (prefers-reduced-motion: reduce) {
  .badge-dot {
    animation: none;
  }
}

/* ---------------------------------- 主内容区 -------------------------------- */

.content {
  overflow-y: auto;
  overscroll-behavior: contain;
}

.content-inner {
  max-width: var(--content-max);
  /* 上 48 / 左右 40 / 下 64。
   *
   * 原来上边是 32，比左右 40 还小——这在视觉上会让页面「顶到天花板」，
   * 标题像被压在边沿上。排版讲究「上留白不小于侧留白」：页面顶部是
   * 视线进入的地方，需要一段静默区，否则第一眼就是内容，没有呼吸。
   *
   * 48 而不是 64：这是每日多次打开的工具页，过大的顶部留白会让
   * 「我的一天」这类需要快速扫视的页面首屏信息量下降。48 刚好让
   * 标题与浏览器边缘之间形成一条清晰的气隙，又不浪费首屏。 */
  padding: var(--sp-12) var(--sp-10) var(--sp-16);
  margin: 0 auto;
}

/* --------------------------------- 响应式 --------------------------------- */

/* 中等宽度：收窄内边距，把水平空间让给内容本身 */
@media (max-width: 1200px) {
  .content-inner {
    padding: var(--sp-6) var(--sp-6) var(--sp-12);
  }
}

/* 窄屏：侧边栏变成顶部横条。
   不再做抽屉——这个应用在手机上主要用来「看一眼今天要做什么」和
   快速勾完成，三个导航项横排就够了，抽屉只是增加一层交互。

   间距要算准：390px 减去左右 padding 32px，只剩 358px 要塞下
   品牌 + 3 个图标 + 账户 + 退出。每一步都得省，否则会挤到一起。 */
@media (max-width: 860px) {
  .shell {
    grid-template-rows: auto minmax(0, 1fr);
    grid-template-columns: minmax(0, 1fr);
  }

  .sidebar {
    position: sticky;
    z-index: 10;
    top: 0;
    /*
     * 顶部横条：品牌 + 导航 + 底部账户在一行里排。
     *
     * flex-wrap 不能省。这几块的固有宽度加起来约 771px（品牌 190 左右
     * + 6 个导航 + 通知/设置/备份 + 账户 66 + 退出 26 + 各处 padding），
     * 窗口窄过这个数时，行内子项既不能压缩（都是 nowrap 的文字/图标）
     * 也不换行，整条就不肯变窄——实测 720 和 760 宽下
     * documentElement.scrollWidth 都是 771，于是整页横向滚出一条空白。
     * 允许换行后，装不下的部分折到第二行，横条自己变高，不会撑破页面。
     */
    flex-wrap: wrap;
    flex-direction: row;
    align-items: center;
    gap: var(--sp-2);
    padding: 8px var(--sp-4);
    border-right: none;
    border-bottom: 1px solid var(--hairline);
    /* 顶部条要挡住下方滚动的内容，必须是不透明底 */
    background: color-mix(in srgb, var(--bg-subtle) 88%, transparent);
    backdrop-filter: blur(12px) saturate(1.4);
  }

  /* 品牌区是唯一「可以被压缩」的一块：产品名太长时允许它先缩，
     把空间留给导航和账户。min-width: 0 让 flex 子项真正接受收缩，
     否则它的自动最小尺寸会顶住不缩。 */
  .brand {
    gap: 7px;
    padding: 0;
    min-width: 0;
  }

  .lockup {
    min-width: 0;
  }

  .mark {
    width: 26px;
    height: 26px;
  }

  .tagline {
    display: none;
  }

  .wordmark {
    font-size: var(--fs-sm);
  }

  .nav {
    flex-direction: row;
    gap: 1px;
    margin-left: auto;
  }

  .nav-label {
    display: none;
  }

  .nav-item {
    gap: 6px;
    min-height: 32px;
    padding: 6px 8px;
    font-size: var(--fs-sm);
  }

  .nav-item.active::before {
    display: none;
  }

  .foot {
    flex-direction: row;
    align-items: center;
    gap: 0;
    margin-top: 0;
  }

  .nav-item.quiet {
    padding: 7px 8px;
  }

  .nav-item.quiet .nav-text {
    display: none;
  }

  .account {
    padding: 2px;
    background: transparent;
    border-color: transparent;
    box-shadow: none;
  }

  .identity {
    display: none;
  }

  /* 窄屏的页脚变成横向一条，空间本就紧张（390px 要塞下品牌 + 导航 +
     账户 + 退出）。版本号在这里没有容身之处，直接隐藏——它是桌面端
     的「查一下」信息，不值得为它挤掉导航。
     
     隐藏的是「平时那行灰字」。有新版本时例外：那时它带着角标，
     是这屏上唯一会告诉用户「有事可做」的标记，藏起来等于让移动端
     永远发现不了升级。窄屏下用一个只留圆点的小按钮表达，
     点开仍是同一个面板。 */
  .version {
    display: none;
  }

  .version.fresh {
    display: block;
    padding: 0;
  }

  .version.fresh .version-text,
  .version.fresh .version-arrow {
    display: none;
  }

  .version.fresh .version-btn {
    padding: 6px;
    gap: 0;
  }

  /* 圆点从「压在文字右上角」改成独立成点，位置不再依赖文字宽度 */
  .version.fresh .badge-dot {
    position: static;
    display: block;
    width: 7px;
    height: 7px;
  }

  .content-inner {
    padding: var(--sp-5) var(--sp-4) var(--sp-12);
  }
}

/* 窄于 600px：品牌名也省掉，只留那枚印记。
   但留下「我 / 全 / 回」这样的文字标签——纯图标导航在没有图标的
   情况下会彻底找不到东西。 */
@media (max-width: 600px) {
  .wordmark {
    display: none;
  }

  .brand {
    gap: 0;
  }
}

/* 极窄：三个导航项都只留图标 */
@media (max-width: 460px) {
  .nav-text {
    display: none;
  }

  .nav-item {
    padding: 7px 9px;
  }

  .sidebar {
    gap: var(--sp-1);
    padding-inline: var(--sp-3);
  }
}
</style>
