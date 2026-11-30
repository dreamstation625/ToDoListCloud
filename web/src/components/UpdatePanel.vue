<script setup lang="ts">
/**
 * 更新详情面板。
 *
 * 从侧边栏版本号旁边的角标点开，显示新版本号、发布日期、发行说明和
 * 下载入口。
 *
 * 定位与关闭策略（和 ContextMenu 一致的思路，但不完全照搬）：
 *
 * 1. **必须 Teleport 到 body。** `.shell` 有 `position: relative` 和
 *    `z-index: 1`，在其中写多大的 z-index 都只在壳层内部比较。而弹层
 *    要盖住整个应用（包括详情浮层的遮罩），只能挂到根层级。
 *
 * 2. **固定在左下角，不做贴边翻转。** 触发点是侧边栏页脚，位置本来就是
 *    确定的；而外面套的是窄侧边栏，向右展开会立刻盖住主内容区，看起来
 *    像误触。直接锚在左下角、宽度 320~380 之间，最稳定。
 *
 * 3. **关闭路径要全：** 点外面、Esc、滚动主内容区、点「知道了」。
 *    少一条就会出现「面板挂在屏幕上关不掉」。滚动要不要关？这里**不关**
 *    ——它是固定定位、不指向具体内容，滚动主区时它仍然有效，跟着关掉
 *    反而打断了正在读说明的人。这条和 ContextMenu 相反，是有意为之。
 */
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { useUpdateStore } from '@/stores/update'
import { formatBytes, parseReleaseNotes } from '@/lib/releaseNotes'

const upd = useUpdateStore()

const el = ref<HTMLElement | null>(null)

/* 发行说明只解析一次，不要放在 template 的表达式里——解析是逐行扫描，
   每次渲染都重跑一遍纯属浪费。 */
const blocks = computed(() => parseReleaseNotes(upd.notes))

/** 发布日期按浏览器本地时区渲染成「2026 年 9 月 1 日」。 */
const publishedLabel = computed(() => {
  if (!upd.publishedAt) return ''
  const d = new Date(upd.publishedAt)
  if (Number.isNaN(d.getTime())) return ''
  return `${d.getFullYear()} 年 ${d.getMonth() + 1} 月 ${d.getDate()} 日`
})

/** 「检查于」——让人知道这个结果是不是刚取的（服务端有缓存）。 */
const checkedLabel = computed(() => {
  if (!upd.checkedAt) return ''
  const d = new Date(upd.checkedAt)
  if (Number.isNaN(d.getTime())) return ''
  const pad = (n: number) => String(n).padStart(2, '0')
  return `${pad(d.getHours())}:${pad(d.getMinutes())}`
})

function onGlobalPointerDown(e: PointerEvent): void {
  const node = el.value
  if (node && e.target instanceof Node && node.contains(e.target)) return
  /* 点角标本身不算「点外面」——否则 pointerdown 先关掉、click 再打开，
     面板会闪一下又回来。角标由它自己的 click 处理。 */
  if (e.target instanceof Element && e.target.closest('[data-update-badge]')) return
  upd.close()
}

function onGlobalKey(e: KeyboardEvent): void {
  if (e.key === 'Escape') {
    e.preventDefault()
    upd.close()
  }
}

watch(
  () => upd.open,
  (open, prev) => {
    if (open === prev) return
    if (open) {
      window.addEventListener('pointerdown', onGlobalPointerDown, true)
      window.addEventListener('keydown', onGlobalKey)
    } else {
      window.removeEventListener('pointerdown', onGlobalPointerDown, true)
      window.removeEventListener('keydown', onGlobalKey)
    }
  },
  { immediate: true },
)

onBeforeUnmount(() => {
  window.removeEventListener('pointerdown', onGlobalPointerDown, true)
  window.removeEventListener('keydown', onGlobalKey)
})

async function recheck(): Promise<void> {
  await upd.check(true)
}
</script>

<template>
  <Teleport to="body">
    <Transition name="upd">
      <div
        v-if="upd.open && upd.available"
        ref="el"
        class="update-panel"
        role="dialog"
        aria-modal="false"
        aria-labelledby="update-title"
      >
        <header class="head">
          <div class="head-main">
            <p id="update-title" class="title">
              有新版本
              <span class="tag">{{ upd.version }}</span>
            </p>
            <p class="sub">
              <template v-if="publishedLabel">发布于 {{ publishedLabel }}</template>
              <template v-if="publishedLabel && checkedLabel"> · </template>
              <template v-if="checkedLabel">检查于 {{ checkedLabel }}</template>
            </p>
          </div>
          <button class="close" type="button" title="关闭" aria-label="关闭" @click="upd.close()">
            <svg viewBox="0 0 16 16" width="14" height="14" aria-hidden="true">
              <path d="M4 4l8 8M12 4l-8 8" />
            </svg>
          </button>
        </header>

        <!-- 当前版本 → 新版本。一眼看出「从哪来、能到哪」，
             比只写「有新版本」有用得多。 -->
        <p class="journey">
          <span class="from">{{ upd.current }}</span>
          <svg class="arrow" viewBox="0 0 16 16" width="13" height="13" aria-hidden="true">
            <path d="M3 8h9M9 5l3 3-3 3" />
          </svg>
          <span class="to">{{ upd.version }}</span>
        </p>

        <div class="notes-scroll">
          <template v-if="blocks.length">
            <template v-for="(b, i) in blocks" :key="i">
              <p v-if="b.kind === 'heading'" class="md-h" :class="`lv${b.level}`">
                <template v-for="(s, j) in b.spans" :key="j">
                  <strong v-if="s.kind === 'strong'">{{ s.text }}</strong>
                  <code v-else-if="s.kind === 'code'">{{ s.text }}</code>
                  <template v-else>{{ s.text }}</template>
                </template>
              </p>
              <ul v-else-if="b.kind === 'list' && !b.ordered" class="md-list">
                <li v-for="(item, k) in b.items" :key="k">
                  <template v-for="(s, j) in item" :key="j">
                    <strong v-if="s.kind === 'strong'">{{ s.text }}</strong>
                    <code v-else-if="s.kind === 'code'">{{ s.text }}</code>
                    <template v-else>{{ s.text }}</template>
                  </template>
                </li>
              </ul>
              <ol v-else-if="b.kind === 'list'" class="md-list">
                <li v-for="(item, k) in b.items" :key="k">
                  <template v-for="(s, j) in item" :key="j">
                    <strong v-if="s.kind === 'strong'">{{ s.text }}</strong>
                    <code v-else-if="s.kind === 'code'">{{ s.text }}</code>
                    <template v-else>{{ s.text }}</template>
                  </template>
                </li>
              </ol>
              <pre v-else-if="b.kind === 'code'" class="md-code">{{ b.text }}</pre>
              <hr v-else-if="b.kind === 'divider'" class="md-sep" />
              <p v-else class="md-p">
                <template v-for="(s, j) in b.spans" :key="j">
                  <strong v-if="s.kind === 'strong'">{{ s.text }}</strong>
                  <code v-else-if="s.kind === 'code'">{{ s.text }}</code>
                  <template v-else>{{ s.text }}</template>
                </template>
              </p>
            </template>
          </template>
          <p v-else class="md-p empty">这个版本没有写发行说明。</p>
        </div>

        <div v-if="upd.assets.length" class="assets">
          <p class="assets-label">下载</p>
          <ul class="assets-list">
            <li v-for="a in upd.assets" :key="a.name">
              <a :href="a.url" target="_blank" rel="noopener noreferrer" class="asset">
                <span class="asset-name">{{ a.name }}</span>
                <span v-if="formatBytes(a.size)" class="asset-size">{{ formatBytes(a.size) }}</span>
              </a>
            </li>
          </ul>
        </div>

        <footer class="foot">
          <button class="ghost" type="button" :disabled="upd.checking" @click="recheck">
            {{ upd.checking ? '检查中…' : '重新检查' }}
          </button>
          <a
            v-if="upd.url"
            class="primary"
            :href="upd.url"
            target="_blank"
            rel="noopener noreferrer"
          >
            查看发行页
          </a>
          <button v-else class="primary" type="button" @click="upd.close()">知道了</button>
        </footer>
      </div>
    </Transition>
  </Teleport>
</template>

<style scoped>
.update-panel {
  position: fixed;
  /* 锚在左下角：触发点是侧边栏页脚的版本号，向右展开会盖住主内容区 */
  bottom: 56px;
  left: 12px;
  z-index: 66;
  display: flex;
  flex-direction: column;
  gap: var(--sp-3);
  width: 340px;
  max-width: calc(100vw - 24px);
  max-height: calc(100vh - 80px);
  padding: var(--sp-4);
  background: var(--bg-elevated);
  border: 1px solid var(--border);
  border-radius: var(--radius-lg);
  box-shadow: var(--shadow-md);
  animation: none;
}

@media (max-width: 860px) {
  /* 窄屏没有侧边栏页脚，面板改成居中贴底的抽屉 */
  .update-panel {
    right: 8px;
    bottom: 8px;
    left: 8px;
    width: auto;
    max-height: 70vh;
  }
}

.head {
  display: flex;
  align-items: flex-start;
  gap: var(--sp-2);
}

.head-main {
  flex: 1;
  min-width: 0;
}

.title {
  margin: 0;
  color: var(--text);
  font-size: var(--fs-base);
  font-weight: 600;
  letter-spacing: -0.012em;
  line-height: 1.3;
}

.tag {
  padding: 1px 6px;
  margin-left: 4px;
  background: var(--accent-soft);
  border-radius: var(--radius-xs);
  color: var(--accent);
  font-family: var(--font-mono);
  font-size: var(--fs-2xs);
  font-weight: 600;
  vertical-align: 1px;
}

.sub {
  margin: 3px 0 0;
  color: var(--text-ghost);
  font-size: var(--fs-2xs);
  font-variant-numeric: tabular-nums;
  line-height: 1.4;
}

.close {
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
  transition:
    background-color var(--dur-fast) var(--ease),
    color var(--dur-fast) var(--ease);
}

.close svg {
  fill: none;
  stroke: currentColor;
  stroke-linecap: round;
  stroke-width: 1.5;
}

.close:hover {
  background: var(--bg-subtle);
  color: var(--text);
}

/* 当前 → 新版。等宽字体 + 两端对齐，长度不同的版本号也能对齐着读。 */
.journey {
  display: flex;
  align-items: center;
  gap: 6px;
  padding: 6px 9px;
  margin: 0;
  background: var(--bg-subtle);
  border-radius: var(--radius-sm);
  font-family: var(--font-mono);
  font-size: var(--fs-2xs);
}

.from {
  color: var(--text-ghost);
}

.arrow {
  color: var(--text-faint);
  fill: none;
  stroke: currentColor;
  stroke-linecap: round;
  stroke-linejoin: round;
  stroke-width: 1.4;
}

.to {
  color: var(--accent);
  font-weight: 650;
}

/* 说明区滚动，但整个面板高度有上限——发行说明可能很长，
   不设上限时它会把面板顶出视口，页脚按钮跟着跑掉。 */
.notes-scroll {
  overflow-y: auto;
  overscroll-behavior: contain;
  /* 140px 是「至少能看到五行正文」的下限，配合 max-height 一起用 */
  max-height: 260px;
  min-height: 48px;
  padding-right: 2px;
  border-top: 1px solid var(--hairline);
  border-bottom: 1px solid var(--hairline);
}

.md-h {
  margin: var(--sp-3) 0 5px;
  color: var(--text);
  font-weight: 600;
  letter-spacing: -0.01em;
  line-height: 1.35;
}

.md-h:first-child {
  margin-top: 0;
}

.md-h.lv1 {
  font-size: var(--fs-base);
}

.md-h.lv2 {
  font-size: var(--fs-sm);
}

.md-h.lv3,
.md-h.lv4,
.md-h.lv5,
.md-h.lv6 {
  color: var(--text-muted);
  font-size: var(--fs-sm);
}

.md-p {
  margin: 0 0 6px;
  color: var(--text-muted);
  font-size: var(--fs-sm);
  line-height: 1.6;
  /* 发行说明里的 URL 可能很长，不折断就会横向撑破面板 */
  overflow-wrap: anywhere;
}

.md-p:last-child {
  margin-bottom: 0;
}

.md-p.empty {
  color: var(--text-ghost);
  font-style: italic;
}

.md-list {
  padding-left: 18px;
  margin: 0 0 6px;
  color: var(--text-muted);
  font-size: var(--fs-sm);
  line-height: 1.6;
}

.md-list li {
  margin-bottom: 2px;
  overflow-wrap: anywhere;
}

.md-code {
  overflow-x: auto;
  padding: 7px 9px;
  margin: 0 0 6px;
  background: var(--bg-subtle);
  border-radius: var(--radius-xs);
  color: var(--text-muted);
  font-family: var(--font-mono);
  font-size: var(--fs-2xs);
  line-height: 1.5;
}

.md-sep {
  height: 1px;
  margin: var(--sp-3) 0;
  background: var(--hairline);
  border: none;
}

/* 行内代码与粗体：说明里最常出现的两种强调 */
.notes-scroll code {
  padding: 0 4px;
  background: var(--bg-subtle);
  border-radius: 3px;
  font-family: var(--font-mono);
  font-size: 0.94em;
}

.notes-scroll strong {
  color: var(--text);
  font-weight: 600;
}

.assets {
  display: flex;
  flex-direction: column;
  gap: 4px;
}

.assets-label {
  margin: 0;
  color: var(--text-ghost);
  font-size: 10px;
  letter-spacing: 0.1em;
  text-transform: uppercase;
}

.assets-list {
  display: flex;
  flex-direction: column;
  gap: 1px;
  max-height: 96px;
  padding: 0;
  margin: 0;
  overflow-y: auto;
  list-style: none;
}

.asset {
  display: flex;
  align-items: center;
  gap: var(--sp-2);
  justify-content: space-between;
  padding: 4px 7px;
  border-radius: var(--radius-xs);
  font-size: var(--fs-2xs);
  transition: background-color var(--dur-fast) var(--ease);
}

.asset:hover {
  background: var(--bg-subtle);
  text-decoration: none;
}

.asset-name {
  overflow: hidden;
  color: var(--text-muted);
  font-family: var(--font-mono);
  text-overflow: ellipsis;
  white-space: nowrap;
}

.asset-size {
  flex: 0 0 auto;
  color: var(--text-ghost);
  font-variant-numeric: tabular-nums;
}

.foot {
  display: flex;
  gap: var(--sp-2);
  justify-content: flex-end;
}

.ghost,
.primary {
  padding: 5px 11px;
  border-radius: var(--radius-sm);
  font-size: var(--fs-2xs);
  font-weight: 550;
  transition:
    background-color var(--dur-fast) var(--ease),
    color var(--dur-fast) var(--ease);
}

.ghost {
  background: transparent;
  border: 1px solid var(--hairline);
  color: var(--text-muted);
}

.ghost:hover:not(:disabled) {
  background: var(--bg-subtle);
  color: var(--text);
}

.ghost:disabled {
  color: var(--text-ghost);
  cursor: default;
}

.primary {
  background: var(--accent);
  border: 1px solid transparent;
  color: #fff;
}

.primary:hover {
  background: var(--accent-strong, var(--accent));
  color: #fff;
  text-decoration: none;
}

/* 入场 90ms：比上下文菜单略慢一点点，因为它面积更大，
   同样速度下位移会显得更快。 */
.upd-enter-active {
  transition:
    opacity 140ms var(--ease-out),
    transform 140ms var(--ease-out);
}

.upd-leave-active {
  transition:
    opacity 90ms var(--ease),
    transform 90ms var(--ease);
}

.upd-enter-from,
.upd-leave-to {
  opacity: 0;
  transform: translateY(6px) scale(0.98);
}
</style>