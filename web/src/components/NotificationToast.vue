<script setup lang="ts">
/**
 * 右上角的新通知提示。
 *
 * 为什么做成「浮在右下角的一叠卡片」而不是一个横幅：
 * 这是一个左侧导航 + 右侧内容的应用，右上角那块地方在全部任务、甘特、
 * 日历里都被页面自己的操作区占着，浮上去会挡住「浮层 / 存为视图」这类
 * 按钮。右下角在任何页面上都是空的，且离用户的视线落点（读内容的位置）
 * 更近，符合「有新东西」这个提示的语义。
 *
 * 为什么不用浏览器原生 Notification：
 * 站内通知的定义就是「不离开页面也能看到」，而原生通知要走权限、会
 * 被系统折叠、在无痕窗口里直接不出现。把两条路混在一个提示里，用户
 * 分不清哪个是「网页里的」哪个是「系统弹的」。原生通知归 Web Push 那条
 * 渠道，这里只做页内提示，两者职责边界清楚。
 *
 * 这个组件自己不轮询、不持有队列来源：它只负责把父组件传进来的数组
 * 画出来，以及超时后通知父组件撤掉。数据从哪来是 store 的事。
 */
import { computed } from 'vue'
import { useRouter } from 'vue-router'
import type { Notification } from '@/lib/types'

const props = defineProps<{ items: Notification[] }>()
const emit = defineEmits<{ (e: 'dismiss', id: string): void }>()

const router = useRouter()

/**
 * 最多同时显示三条。
 *
 * 一次来八条时全铺开会盖住半个屏幕，那不叫提示而叫打断。三条之后
 * 用「还有 N 条」收口，用户想看完整列表点进去就是。
 */
const MAX_VISIBLE = 3
const visible = computed(() => props.items.slice(0, MAX_VISIBLE))
const rest = computed(() => Math.max(0, props.items.length - MAX_VISIBLE))

function open(n: Notification): void {
  emit('dismiss', n.id)
  // 能落到具体任务的就带上 task 参数，通知页会直接打开那条任务。
  if (n.resourceType === 'task' && n.resourceId) {
    void router.push({ name: 'notifications', query: { task: n.resourceId } })
  } else {
    void router.push({ name: 'notifications' })
  }
}

/**
 * 「还有 N 条」只负责进通知页，不要走 open()。
 *
 * 走 open() 需要拿一条通知来取 id 和 resourceId，而这里的语义是
 * 「剩下的我没显示，你去看列表」，与某一条具体通知无关。硬把第一条
 * 塞进去会把它当成「剩下那些」的代表，点下去直接跳到一条已经看过的
 * 任务上，用户会觉得很怪。
 */
function goAll(): void {
  void router.push({ name: 'notifications' })
}
</script>

<template>
  <!--
    aria-live="polite" 而不是 assertive：提示不该打断屏幕阅读器正在读的
    正文。polite 会等当前这句读完再说，对「有新通知」这种非紧急信息合适。
  -->
  <section class="toasts" aria-live="polite" aria-label="新通知">
    <div v-for="n in visible" :key="n.id" class="toast" :data-nid="n.id">
      <button class="toast-main" type="button" @click="open(n)">
        <span class="glyph" aria-hidden="true">
          <svg viewBox="0 0 16 16" width="15" height="15">
            <path d="M4.2 6.6a3.8 3.8 0 0 1 7.6 0c0 2.4.5 3.6 1.1 4.4.3.4 0 1-.5 1H3.6c-.5 0-.8-.6-.5-1 .6-.8 1.1-2 1.1-4.4z" />
            <path d="M6.5 13.2a1.6 1.6 0 0 0 3 0" />
          </svg>
        </span>
        <span class="text">
          <span class="title">{{ n.title }}</span>
          <span v-if="n.body" class="body">{{ n.body }}</span>
        </span>
      </button>
      <button class="close" type="button" aria-label="关闭这条提示" @click="emit('dismiss', n.id)">
        <svg viewBox="0 0 16 16" width="12" height="12" aria-hidden="true">
          <path d="M4.4 4.4l7.2 7.2M11.6 4.4l-7.2 7.2" />
        </svg>
      </button>
    </div>

    <button v-if="rest" class="more" type="button" @click="goAll">还有 {{ rest }} 条通知</button>
  </section>
</template>

<style scoped>
/*
 * 固定在右下角。
 *
 * z-index 取 70，比详情浮层的 60 高一层。这不只是为了「看得见」——
 * 两个都 Teleport 到 body 之后，若 z-index 相同，谁在上面由 DOM 顺序
 * 决定，而那个顺序取决于两个 Teleport 谁先插入 body，随页面切换而变，
 * 是不可依赖的。明确高一层，行为才稳定。
 *
 * 语义上也站得住：任务详情是「我正在编辑的东西」，新通知是「刚刚发生
 * 的事」，一条 9 秒后自己消失的提示不值得被一个可以随时关掉的编辑面板
 * 挡住。但也不能高到离谱——它是提示，不是模态，除浮层之外不该再有
 * 任何东西被它盖住。
 */
.toasts {
  position: fixed;
  z-index: 70;
  right: var(--sp-5);
  bottom: var(--sp-5);
  display: flex;
  flex-direction: column;
  align-items: stretch;
  gap: var(--sp-2);
  width: min(340px, calc(100vw - var(--sp-8)));
  pointer-events: none;
}

.toast {
  display: flex;
  align-items: flex-start;
  gap: 2px;
  padding: 3px 3px 3px 0;
  background: var(--bg-elevated);
  border: 1px solid var(--border);
  border-radius: var(--radius-lg);
  box-shadow: var(--shadow-lg);
  pointer-events: auto;
  /*
   * 用 fade-rise 而不是 scale-in：从下往上浮起一小段，视觉上像是
   * 「从屏幕下方送上来」，与右下角的位置一致。scale-in 会让人以为
   * 它是从中心弹出来的。
   */
  animation: toast-in var(--dur-slow) var(--ease-out) both;
}

@keyframes toast-in {
  from {
    opacity: 0;
    transform: translateY(10px) scale(0.98);
  }

  to {
    opacity: 1;
    transform: none;
  }
}

.toast-main {
  display: flex;
  flex: 1;
  gap: 9px;
  align-items: flex-start;
  min-width: 0;
  padding: 9px 4px 9px 11px;
  background: none;
  border: none;
  color: inherit;
  text-align: left;
  cursor: pointer;
  border-radius: var(--radius);
}

.toast-main:hover {
  background: var(--bg-subtle);
}

.glyph {
  flex: 0 0 auto;
  margin-top: 1px;
  color: var(--accent);
}

.glyph svg {
  fill: none;
  stroke: currentcolor;
  stroke-width: 1.5;
  stroke-linecap: round;
  stroke-linejoin: round;
}

.text {
  display: flex;
  flex-direction: column;
  gap: 2px;
  min-width: 0;
}

.title {
  color: var(--text);
  font-size: var(--fs-sm);
  font-weight: 550;
  /* 标题最多两行：通知标题是我们自己生成的，通常很短；万一被拉长，
     截断比把卡片撑成一片高墙好 */
  display: -webkit-box;
  -webkit-box-orient: vertical;
  -webkit-line-clamp: 2;
  overflow: hidden;
}

.body {
  color: var(--text-faint);
  font-size: var(--fs-xs);
  line-height: 1.5;
  display: -webkit-box;
  -webkit-box-orient: vertical;
  -webkit-line-clamp: 2;
  overflow: hidden;
}

.close {
  display: grid;
  flex: 0 0 auto;
  place-items: center;
  width: 24px;
  height: 24px;
  margin: 5px 5px 0 0;
  background: none;
  border: none;
  border-radius: var(--radius-xs);
  color: var(--text-ghost);
  cursor: pointer;
}

.close:hover {
  color: var(--text-muted);
  background: var(--bg-sunken);
}

.close svg {
  fill: none;
  stroke: currentcolor;
  stroke-width: 1.6;
  stroke-linecap: round;
}

.more {
  /* 不能让它跟着 .toasts 的 align-items: stretch 撑满整行——
     撑满之后它是第三个等宽的圆角块，看上去像第三张卡片，而不是
     「下面还有几条」这样一个轻量的入口。 */
  align-self: center;
  padding: 6px var(--sp-4);
  background: var(--bg-elevated);
  border: 1px solid var(--border);
  border-radius: var(--radius-full);
  box-shadow: var(--shadow-sm);
  color: var(--text-muted);
  font-size: var(--fs-xs);
  pointer-events: auto;
  cursor: pointer;
}

.more:hover {
  color: var(--text);
  border-color: var(--border-strong);
}

/* 窄屏：贴着底部铺满，左右各留一点。右下角在手机上会让卡片和
   拇指操作区重叠。 */
@media (max-width: 640px) {
  .toasts {
    right: var(--sp-3);
    bottom: var(--sp-3);
    left: var(--sp-3);
    width: auto;
  }
}
</style>