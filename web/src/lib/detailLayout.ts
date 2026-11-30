/**
 * 任务详情的呈现方式：右侧固定栏，还是浮层弹窗。
 *
 * 为什么是**本机**偏好而不是服务端偏好：
 * 这项选择取决于当前这台设备的屏幕。笔记本上 1440px 宽，右侧栏同时
 * 看得到列表和详情，很合适；而同一账户在 13 寸屏上、或者只想专心写
 * 一条任务时，浮层更合适。把它写进服务端的 preferences 表会变成
 * 「手机上调了、电脑上也跟着变」——那正是用户会抱怨的行为。
 *
 * 主题（light/dark）是另一回事：那是审美偏好，跟设备无关，所以它在
 * 服务端。两者的区别不在「重要程度」，而在「是否随设备变化」。
 *
 * 实现上不引入 pinia：只有一个页面用到它，一个 ref + localStorage
 * 就够了，加一层 store 只是多一个文件。
 */
import { ref, watch } from 'vue'

export type DetailLayout = 'side' | 'modal'

const KEY = 'tdc.detailLayout'

/** 默认右侧栏：这是桌面端信息密度更高的呈现，也是改动前的既有行为。 */
const DEFAULT: DetailLayout = 'side'

function read(): DetailLayout {
  try {
    const v = localStorage.getItem(KEY)
    if (v === 'side' || v === 'modal') return v
  } catch {
    // 隐私模式下 localStorage 会抛异常。读不到就用默认值，
    // 不要因此让整个页面挂掉——这只是一个显示偏好。
  }
  return DEFAULT
}

const layout = ref<DetailLayout>(read())

// 跨标签页同步：在一个标签里改了，另一个标签刷新后应当一致。
window.addEventListener('storage', (e) => {
  if (e.key === KEY && (e.newValue === 'side' || e.newValue === 'modal')) {
    layout.value = e.newValue
  }
})

watch(layout, (v) => {
  try {
    localStorage.setItem(KEY, v)
  } catch {
    // 存不下就算了，本次会话内仍然生效。
  }
})

export function useDetailLayout() {
  function toggle(): void {
    layout.value = layout.value === 'side' ? 'modal' : 'side'
  }
  return { layout, toggle }
}