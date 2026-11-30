<script setup lang="ts">
/**
 * 通用的右键菜单。
 *
 * 只负责「把一组项目画在对的位置上，并处理键盘与关闭」，不关心项目
 * 内容是什么——菜单项由调用方给。这样工作日历、任务、项目树都能复用，
 * 不必各写一份定位逻辑。
 *
 * 几件必须做对、否则用起来会别扭的事：
 *
 * 1. **贴边要翻转。** 在屏幕右下角右键，菜单往右下展开会直接飞出视口，
 *    用户看不到任何东西。要按可用空间翻到左侧/上方，并在翻过去之后
 *    再夹一次（窗口比菜单还小时两个方向都不够，只能夹）。
 *
 * 2. **要用 close 时机的真实坐标。** 不能用 clientX/clientY 直接当
 *    fixed 的 left/top 就完事——还得减掉滚动条宽度之外的那些东西吗？
 *    不用，clientX 是相对视口左上角的，配 position: fixed 正好对齐。
 *    但如果菜单父级有 transform，fixed 的参照物会变成那个祖先，
 *    所以必须 Teleport 到 body。这一条踩过：详情浮层的遮罩曾经因为
 *    祖先的 z-index 把 toast 整块盖住，同一个道理。
 *
 * 3. **关闭的路径要全。** 点外面、按 Esc、滚动、窗口失焦、点了某一项、
 *    再次右键别处——任何一条漏了，菜单就会挂在屏幕上关不掉。
 *
 * 4. **键盘要能用。** 右键菜单是鼠标动作，但菜单一出来就该能按上下
 *    选择、回车确认、Esc 退出；这是 Windows 与 macOS 都成立的约定，
 *    不做的话键盘用户被挡在门外。
 */
import { computed, nextTick, onBeforeUnmount, ref, watch } from 'vue'
import type { MenuItem } from '@/lib/menu'

export type { MenuItem }

const props = defineProps<{
  /** 是否显示。由父组件控制，配合 :style 里的坐标一起给。 */
  open: boolean
  /** 客户端坐标（相对视口）。 */
  x: number
  y: number
  items: MenuItem[]
}>()

const emit = defineEmits<{
  (e: 'select', key: string): void
  (e: 'close'): void
}>()

const el = ref<HTMLElement | null>(null)
/* 菜单实际落点。先按传入坐标放，测出尺寸后再纠正到视口内。 */
const pos = ref({ left: 0, top: 0 })
/** 键盘高亮项的下标。-1 表示没有。 */
const active = ref(-1)

/**
 * 视口边缘留白。
 *
 * 8px 而不是 0：贴着边缘的菜单看起来像被窗口切掉了一块，而且鼠标
 * 从菜单移出去时容易误触到系统边缘（比如 Windows 的窗口缩放区）。
 */
const EDGE = 8

/**
 * 把菜单摆到视口内的位置。
 *
 * 顺序很重要：先按「右下展开」算，若右/下溢出就翻到另一侧，
 * 翻完再夹一次。只翻不夹的话，窗口比菜单还小时会翻到负坐标；
 * 只夹不翻的话，右下角右键永远看不到菜单。
 *
 * ⚠️ 量尺寸必须用 offsetWidth / offsetHeight，**不能用
 * getBoundingClientRect()**。
 *
 * 这个函数是在菜单刚插入 DOM 之后跑的，此刻入场动画正要开始，
 * 元素带着 `.ctx-enter-from` 的 `transform: scale(0.96)`。
 * getBoundingClientRect 返回的是**受 transform 影响后的**矩形，
 * 于是量到的是缩放后的 161×80，而真实布局尺寸是 168×83——
 * 用偏小 4% 的尺寸去算「往左翻多少」，翻完右边还是会戳出视口。
 *
 * 实测：在 (1438, 998) 右键，菜单落点 [1277, 918, 1445, 1001]，
 * 右溢出 5px、下溢出 1px。窗口中间右键永远看不出来，因为那里不需要
 * 翻转，只有贴到边缘才暴露——这正是「静态截图验不出来」的典型。
 *
 * offsetWidth / offsetHeight 是布局尺寸，与 transform 无关，正是
 * 定位该用的量。
 */
function place(): void {
  const node = el.value
  if (!node) return
  const width = node.offsetWidth
  const height = node.offsetHeight
  const vw = document.documentElement.clientWidth
  const vh = document.documentElement.clientHeight

  let left = props.x
  // 右边放不下就往左翻：菜单右边缘对齐点击点。
  if (left + width > vw - EDGE) left = props.x - width
  // 左边也放不下（窗口比菜单还窄）就贴左边。
  if (left < EDGE) left = EDGE

  let top = props.y
  if (top + height > vh - EDGE) top = props.y - height
  if (top < EDGE) top = EDGE

  pos.value = { left, top }
}

watch(
  () => [props.open, props.x, props.y],
  async ([open]) => {
    if (!open) {
      active.value = -1
      return
    }
    /* 先放到传入坐标，等 DOM 出来量到真实尺寸后再纠正。
       不这么做的话，第一帧会闪现在错误的位置上。 */
    pos.value = { left: props.x, top: props.y }
    active.value = -1
    await nextTick()
    place()
    el.value?.focus()
  },
)

/* 菜单打开期间挂的全局监听。全部在 close/unmount 时摘掉——漏一个
   就会出现「菜单关了但鼠标一动又触发旧逻辑」。 */
function onGlobalPointerDown(e: PointerEvent): void {
  const node = el.value
  if (node && e.target instanceof Node && node.contains(e.target)) return
  emit('close')
}

/* 滚动时关掉。菜单是 fixed 定位的，跟着滚动留在原地就会和它描述
   的那个目标错位——看起来像菜单在乱飘。直接关掉比重新定位干净。 */
function onGlobalScroll(): void {
  emit('close')
}

function onGlobalKey(e: KeyboardEvent): void {
  if (!props.open) return
  const items = enabledItems.value
  if (!items.length) return
  switch (e.key) {
    case 'Escape':
      e.preventDefault()
      emit('close')
      break
    case 'ArrowDown':
      e.preventDefault()
      active.value = (active.value + 1) % items.length
      break
    case 'ArrowUp':
      e.preventDefault()
      active.value = active.value <= 0 ? items.length - 1 : active.value - 1
      break
    case 'Enter':
    case ' ':
      e.preventDefault()
      if (active.value >= 0 && items[active.value]) emit('select', items[active.value].key)
      break
    default:
      break
  }
}

/* 键盘上下移动要在「可选项目」里走，不能按带 disabled 的全量走，
   否则高亮会停在一条点不动的项上。 */
const enabledItems = computed(() => props.items.filter((i) => !i.disabled))

/* 高亮的是 enabledItems 的下标，映射回 key 才能判断某个 item 是否高亮。 */
function isActive(item: MenuItem): boolean {
  if (active.value < 0) return false
  return enabledItems.value[active.value]?.key === item.key
}

watch(
  () => props.open,
  (open, prev) => {
    if (open === prev) return
    if (open) {
      window.addEventListener('pointerdown', onGlobalPointerDown, true)
      window.addEventListener('scroll', onGlobalScroll, true)
      window.addEventListener('resize', onGlobalScroll)
      window.addEventListener('keydown', onGlobalKey)
      window.addEventListener('blur', onGlobalScroll)
    } else {
      window.removeEventListener('pointerdown', onGlobalPointerDown, true)
      window.removeEventListener('scroll', onGlobalScroll, true)
      window.removeEventListener('resize', onGlobalScroll)
      window.removeEventListener('keydown', onGlobalKey)
      window.removeEventListener('blur', onGlobalScroll)
    }
  },
  { immediate: true },
)

onBeforeUnmount(() => {
  window.removeEventListener('pointerdown', onGlobalPointerDown, true)
  window.removeEventListener('scroll', onGlobalScroll, true)
  window.removeEventListener('resize', onGlobalScroll)
  window.removeEventListener('keydown', onGlobalKey)
  window.removeEventListener('blur', onGlobalScroll)
})

function pick(item: MenuItem): void {
  if (item.disabled) return
  emit('select', item.key)
}
</script>

<template>
  <!--
    必须 Teleport 到 body。
    菜单是 position: fixed 的，一旦祖先上有 transform / filter / contain，
    fixed 的参照物就不再是视口，会整体偏移。而右键菜单会被挂到任务行、
    甘特条、日历格子这些地方，它们中间必然有人带 transform（过渡动画
    就是这么做的）。
  -->
  <Teleport to="body">
    <Transition name="ctx">
      <div
        v-if="open"
        ref="el"
        class="ctx-menu"
        role="menu"
        tabindex="-1"
        :style="{ left: `${pos.left}px`, top: `${pos.top}px` }"
        @contextmenu.prevent
      >
        <template v-for="item in items" :key="item.key">
          <div v-if="item.divider" class="ctx-sep" role="separator" />
          <button
            class="ctx-item"
            type="button"
            role="menuitem"
            :class="{ danger: item.danger, disabled: item.disabled, active: isActive(item) }"
            :data-key="item.key"
            :disabled="item.disabled"
            @mouseenter="active = enabledItems.findIndex((i) => i.key === item.key)"
            @click="pick(item)"
          >
            <span class="ctx-label">{{ item.label }}</span>
            <span v-if="item.hint" class="ctx-hint">{{ item.hint }}</span>
          </button>
        </template>
      </div>
    </Transition>
  </Teleport>
</template>

<style scoped>
.ctx-menu {
  position: fixed;
  /* 比详情浮层（60）高一层，比右下角 toast（70）低一层：
     菜单是「我正在操作的上下文」，该盖住详情；但它是一次性的，
     不该盖住「刚发生的新消息」。 */
  z-index: 65;
  display: flex;
  flex-direction: column;
  gap: 1px;
  min-width: 168px;
  max-width: 260px;
  padding: 4px;
  background: var(--bg-elevated);
  border: 1px solid var(--border);
  border-radius: var(--radius);
  box-shadow: var(--shadow-md);
  outline: none;
}

.ctx-item {
  display: flex;
  align-items: center;
  gap: var(--sp-4);
  justify-content: space-between;
  width: 100%;
  padding: 6px 9px;
  background: transparent;
  border: none;
  border-radius: var(--radius-xs);
  color: var(--text);
  font-size: var(--fs-sm);
  text-align: left;
  white-space: nowrap;
}

.ctx-item.active:not(.disabled) {
  background: var(--accent-soft);
  color: var(--accent);
}

.ctx-item.danger {
  color: var(--danger);
}

.ctx-item.danger.active {
  background: var(--danger-soft);
  color: var(--danger);
}

/* 不可用的项保持可见但不响应。直接隐藏会让菜单项的数量在不同行之间
   跳变，用户每次右键都要重新找位置。 */
.ctx-item.disabled {
  color: var(--text-ghost);
  cursor: default;
}

.ctx-hint {
  flex: 0 0 auto;
  color: var(--text-ghost);
  font-size: var(--fs-2xs);
  font-variant-numeric: tabular-nums;
}

.ctx-item.danger .ctx-hint {
  color: inherit;
  opacity: 0.7;
}

.ctx-sep {
  height: 1px;
  margin: 3px 4px;
  background: var(--hairline);
}

/* 出场比入场快：菜单是即时反馈，慢慢淡入会让人觉得卡。
   入场略缩放（0.96 → 1）给出「从这里展开」的方向感。 */
.ctx-enter-active {
  transition:
    opacity 90ms var(--ease-out),
    transform 90ms var(--ease-out);
}

.ctx-leave-active {
  transition:
    opacity 60ms var(--ease),
    transform 60ms var(--ease);
}

.ctx-enter-from,
.ctx-leave-to {
  opacity: 0;
  transform: scale(0.96);
}

.ctx-enter-to,
.ctx-leave-from {
  transform: scale(1);
}
</style>