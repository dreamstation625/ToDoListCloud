<script setup lang="ts">
/**
 * 版本信息弹窗。
 *
 * 从侧边栏页脚的版本号点开。**任何状态下都能点**——这是刻意的：
 * 版本号是用户想确认「我跑的是哪一版」时第一个会去看的地方，它
 * 需要能回答的不仅是「有没有新版本」，还有「我刚点的这次检查到底
 * 有没有查通」。
 *
 * 结构照「版本信息」这类系统弹窗的惯例来，自上而下是一条时间线：
 *
 *   标题栏        版本信息 + 关闭
 *   当前版本      v1.0.0 + 正式版/开发构建 徽章
 *   构建信息      构建于 …，提交 …
 *   ——分隔线——
 *   检查结果      状态条：图标 + 结论 + 一句说明
 *   发行说明      仅在有新版本时出现
 *   下载          仅在有新版本时出现
 *   ——分隔线——
 *   页脚          查看全部版本 / 关闭 · 检查更新
 *
 * 为什么用居中弹窗而不是原先贴着版本号的小面板：那个面板只有 340px
 * 宽、锚在左下角，读完「有新版本」就得往下滚才能看到发行说明，且
 * 面板会盖住侧边栏。这个信息量本来就该占一屏焦点。
 *
 * 四种状态四种说法，互不冒充：
 *
 *   - `update`      有新版本，显示版本号、发行说明、下载入口；
 *   - `latest`      确实查过了，上游就是这一版；
 *   - `unsupported` 开发构建，没有可比对的基准（可能比正式版还新）；
 *   - `unavailable` 没查通（无外网、被墙、配额耗尽……）。
 *
 * 最后两种必须和 `latest` 分开。把它们写成「已是最新」是最容易犯、
 * 也最容易被用户当真的错误：一台连不上外网的机器会告诉用户
 * 「你的升级检查工作正常」，然后用户再也不会怀疑升级这件事。
 *
 * 定位与关闭策略：
 *
 * 1. **必须 Teleport 到 body。** `.shell` 有 `position: relative` 和
 *    `z-index: 1`，在其中写多大的 z-index 都只在壳层内部比较。
 *
 * 2. **遮罩与弹窗分两层。** 遮罩只负责「点空白处关闭」，弹窗自己
 *    吃得到滚动与选中文字——把半透明底加在容器上的话，遮罩会跟着
 *    弹窗一起滚。
 *
 * 3. **关闭路径要全：** 点外面、Esc、关闭按钮、页脚「关闭」。滚动
 *    不关——弹窗是模态的，长内容在它自己的滚动区里。
 *
 * 4. **打开时锁背景滚动。** 复用 `body.detail-modal-open`，这条规则
 *    必须写在全局 styles.css 里（scoped 样式够不到 body）。
 */
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { useMetaStore } from '@/stores/meta'
import { useUpdateStore } from '@/stores/update'
import { formatBytes, parseReleaseNotes } from '@/lib/releaseNotes'

const upd = useUpdateStore()
const meta = useMetaStore()

const el = ref<HTMLElement | null>(null)

/* 发行说明只解析一次，不要放在 template 的表达式里——解析是逐行扫描，
   每次渲染都重跑一遍纯属浪费。 */
const blocks = computed(() => parseReleaseNotes(upd.notes))

/**
 * 当前版本的徽章文案。
 *
 * 只分两种：能比对的是「正式版」，`dev` 构建是「开发构建」。不写
 * 「预发布」——服务端拿到的版本号要么是 vX.Y.Z 形式，要么根本认不出
 * 版本（dev/none），没有第三种可判断的依据。
 */
const channelLabel = computed(() => (upd.status === 'unsupported' ? '开发构建' : '正式版'))

/**
 * 构建信息：「构建于 2026-10-10 09:20，提交 b2670ea」。
 *
 * 三个字段都可能缺失（`go run` 直接跑就是 unknown），缺哪个就少说
 * 哪一段，**不留「构建于 unknown」这种半截话**——那比不显示更让人
 * 怀疑这份信息是不是真的。
 */
const buildLine = computed(() => {
  const parts: string[] = []
  const t = meta.builtAt
  if (t && t !== 'unknown') {
    const d = new Date(t)
    if (Number.isNaN(d.getTime())) {
      /* 构建脚本注入的未必是 RFC 3339，兜底按原样显示，总比吞掉强。 */
      parts.push(`构建于 ${t}`)
    } else {
      const pad = (n: number) => String(n).padStart(2, '0')
      parts.push(
        `构建于 ${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())} ` +
          `${pad(d.getHours())}:${pad(d.getMinutes())}`,
      )
    }
  }
  if (meta.commit && meta.commit !== 'none') {
    parts.push(`提交 ${meta.commit.slice(0, 7)}`)
  }
  return parts.join('，')
})

/** 「检查于 09:20」——让人知道这个结果是不是刚取的（服务端有缓存）。 */
const checkedLabel = computed(() => {
  if (!upd.checkedAt) return ''
  const d = new Date(upd.checkedAt)
  if (Number.isNaN(d.getTime())) return ''
  const pad = (n: number) => String(n).padStart(2, '0')
  return `${pad(d.getHours())}:${pad(d.getMinutes())}`
})

/** 发布日期文案，只有有更新时才用得上。 */
const publishedLine = computed(() => {
  if (!upd.publishedAt) return ''
  const d = new Date(upd.publishedAt)
  if (Number.isNaN(d.getTime())) return ''
  return `${d.getFullYear()} 年 ${d.getMonth() + 1} 月 ${d.getDate()} 日`
})

/**
 * 各状态下的说明文字。
 *
 * 写在这里而不是模板里，是为了让四种说法排在一起——它们的区别
 * 只在措辞，分散到模板的四个分支里就很容易写窜。
 *
 * 「检查于」并进这句而不是单独占一行：服务端有缓存，这个时间戳
 * 是结论唯一的时效凭据，放在结论旁边才有人读；推到行尾单独一行
 * 更像是可以忽略的脚注。
 */
const hint = computed(() => {
  const at = checkedLabel.value ? `（检查于 ${checkedLabel.value}）` : ''
  switch (upd.status) {
    case 'update':
      return publishedLine.value
        ? `${publishedLine.value}发布${at}，下面是这一版的内容。`
        : `下面是这一版的内容${at}。`
    case 'latest':
      return `当前已是最新的正式版本${at}，预发布版不会提示给正式版用户。`
    case 'unsupported':
      return '开发构建没有可比的正式版本，它通常比最新发布还要新，因此不做版本比较。'
    default:
      return '可能没有外网出口，或者暂时连不上发布页。这不影响正常使用。'
  }
})

/** 状态条的色调。三色对三态，不靠读文字也能分辨。 */
const tone = computed(() => {
  switch (upd.status) {
    case 'update':
      return 'accent'
    case 'latest':
      return 'ok'
    default:
      return 'muted'
  }
})

function onGlobalPointerDown(e: PointerEvent): void {
  const node = el.value
  if (node && e.target instanceof Node && node.contains(e.target)) return
  /* 点触发按钮本身不算「点外面」——否则 pointerdown 先关掉、
     click 再打开，弹窗会闪一下又回来。按钮由它自己的 click 处理。 */
  if (e.target instanceof Element && e.target.closest('[data-update-trigger]')) return
  upd.close()
}

function onGlobalKey(e: KeyboardEvent): void {
  if (e.key === 'Escape') {
    e.preventDefault()
    upd.close()
  }
}

/**
 * 打开/关闭时挂载监听并锁背景滚动。
 *
 * 锁滚动必须在关窗时精确还原：用户可能本来就在浮层详情里（body 上
 * 已经有 detail-modal-open），这时直接 remove 会把别人的锁拆掉。
 * 所以记下「是不是我加的」，只还原自己加的那次。
 */
let lockedByMe = false

watch(
  () => upd.open,
  (open, prev) => {
    if (open === prev) return
    if (open) {
      /* meta 只在成功时写值且自带去重，这里调一次是安全的；弹窗要
         显示构建信息，不能只靠 AppShell 那一次调用。 */
      void meta.load()
      window.addEventListener('pointerdown', onGlobalPointerDown, true)
      window.addEventListener('keydown', onGlobalKey)
      if (!document.body.classList.contains('detail-modal-open')) {
        document.body.classList.add('detail-modal-open')
        lockedByMe = true
      }
    } else {
      window.removeEventListener('pointerdown', onGlobalPointerDown, true)
      window.removeEventListener('keydown', onGlobalKey)
      if (lockedByMe) {
        document.body.classList.remove('detail-modal-open')
        lockedByMe = false
      }
    }
  },
  { immediate: true },
)

onBeforeUnmount(() => {
  window.removeEventListener('pointerdown', onGlobalPointerDown, true)
  window.removeEventListener('keydown', onGlobalKey)
  if (lockedByMe) document.body.classList.remove('detail-modal-open')
})

async function recheck(): Promise<void> {
  await upd.check(true)
}
</script>

<template>
  <Teleport to="body">
    <Transition name="upd">
      <div
        v-if="upd.open"
        class="upd-layer"
        role="dialog"
        aria-modal="true"
        aria-labelledby="update-title"
      >
        <!-- 遮罩单独一层：它只负责「点空白处关闭」，弹窗自己吃滚动。 -->
        <div class="upd-scrim" aria-hidden="true" />

        <!-- data-status 挂在弹窗本体而不是外层：外层是纯定位容器，
             拿它做断言的都得先记住「状态不在弹窗上」这件事。 -->
        <div ref="el" class="update-panel" :data-status="upd.status">
          <header class="head">
            <h2 id="update-title" class="title">版本信息</h2>
            <button class="close" type="button" title="关闭" aria-label="关闭" @click="upd.close()">
              <svg viewBox="0 0 16 16" width="15" height="15" aria-hidden="true">
                <path d="M4 4l8 8M12 4l-8 8" />
              </svg>
            </button>
          </header>

          <!-- 当前版本：号 + 渠道徽章。用户点开弹窗最想看到的一行。 -->
          <div class="current-row">
            <span class="current-label">当前版本</span>
            <span class="current-num">{{ upd.current || '未注入' }}</span>
            <span class="channel" :class="tone">{{ channelLabel }}</span>
          </div>

          <p v-if="buildLine" class="build">{{ buildLine }}</p>

          <hr class="rule" />

          <!--
            检查结果状态条。
            四种状态共用这一个盒子，只换图标、色调与文案——拆成四段
            各写一遍的话，改一处措辞要翻四个地方，最容易写窜。
          -->
          <div class="verdict" :class="tone">
            <span class="verdict-icon" aria-hidden="true">
              <svg viewBox="0 0 20 20" width="20" height="20">
                <template v-if="upd.status === 'update'">
                  <circle cx="10" cy="10" r="9" class="badge-bg" />
                  <path d="M10 5.8v7M7 9.8l3 3 3-3" class="badge-tick" />
                </template>
                <template v-else-if="upd.status === 'latest'">
                  <circle cx="10" cy="10" r="9" class="badge-bg" />
                  <path d="M6 10.4l2.6 2.6L14 7.4" class="badge-tick" />
                </template>
                <template v-else>
                  <circle cx="10" cy="10" r="7.6" />
                  <path d="M10 6.4v4.4M10 13.4h.01" />
                </template>
              </svg>
            </span>
            <div class="verdict-body">
              <p class="verdict-title">
                {{ upd.headline }}
                <span v-if="upd.status === 'update' && upd.version" class="verdict-tag">
                  {{ upd.version }}
                </span>
              </p>
              <p class="verdict-hint">{{ hint }}</p>
            </div>
          </div>

          <!--
            版本对比只放在真有可比对象时——也就是「有更新」。
            已是最新不再重复摆一遍：上方「当前版本」已经写着 v1.0.0，
            再写「v1.0.0 = v1.0.0」就是把同一个号说两遍，而「已是最新」
            这句话状态条里已经说清楚了。
            「检查于」也不放这里，它已经并进状态条那句说明。
          -->
          <p v-if="upd.status === 'update'" class="journey">
            <span class="from">{{ upd.current }}</span>
            <svg class="arrow" viewBox="0 0 16 16" width="13" height="13" aria-hidden="true">
              <path d="M3 8h9M9 5l3 3-3 3" />
            </svg>
            <span class="to">{{ upd.version }}</span>
          </p>

          <!-- 发行说明只在有更新时出现。
               外面这层只负责底部渐隐：滚动容器的 ::after 会跟着内容
               一起滚走，必须挂在不滚动的那一层上。 -->
          <div v-if="upd.status === 'update'" class="notes-wrap">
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
                <!-- 表格。外层套一个可横向滚动的容器：发行说明里的表格
                     列数不定，窄屏上宁可让表格自己横向滚，也不要挤压正文
                     把它变成一行流水字（那正是加表格前的老毛病）。 -->
                <div v-else-if="b.kind === 'table'" class="md-table-wrap">
                  <table class="md-table">
                    <thead>
                      <tr>
                        <th v-for="(cell, c) in b.head" :key="c">
                          <template v-for="(s, j) in cell" :key="j">
                            <strong v-if="s.kind === 'strong'">{{ s.text }}</strong>
                            <code v-else-if="s.kind === 'code'">{{ s.text }}</code>
                            <template v-else>{{ s.text }}</template>
                          </template>
                        </th>
                      </tr>
                    </thead>
                    <tbody>
                      <tr v-for="(row, r) in b.rows" :key="r">
                        <td v-for="(cell, c) in row" :key="c">
                          <template v-for="(s, j) in cell" :key="j">
                            <strong v-if="s.kind === 'strong'">{{ s.text }}</strong>
                            <code v-else-if="s.kind === 'code'">{{ s.text }}</code>
                            <template v-else>{{ s.text }}</template>
                          </template>
                        </td>
                      </tr>
                    </tbody>
                  </table>
                </div>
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
          </div>

          <div v-if="upd.status === 'update' && upd.assets.length" class="assets">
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

          <hr class="rule foot-rule" />

          <!-- 页脚：左侧一个文字出口，右侧关闭 + 检查更新。
               出口任何状态下都有——查不到时也不能让人两手空空地关掉。 -->
          <footer class="foot">
            <a
              v-if="upd.status === 'update' && upd.url"
              class="more"
              :href="upd.url"
              target="_blank"
              rel="noopener noreferrer"
            >
              查看发行页
            </a>
            <a
              v-else-if="upd.releasesUrl"
              class="more"
              :href="upd.releasesUrl"
              target="_blank"
              rel="noopener noreferrer"
            >
              查看全部版本
            </a>
            <span v-else class="more-spacer" />

            <div class="foot-actions">
              <button class="btn btn-ghost" type="button" @click="upd.close()">关闭</button>
              <button class="btn" type="button" :disabled="upd.checking" @click="recheck">
                {{ upd.checking ? '检查中…' : '检查更新' }}
              </button>
            </div>
          </footer>
        </div>
      </div>
    </Transition>
  </Teleport>
</template>

<style scoped>
/* ---------------------------------------------------------------------------
   层级与容器
   --------------------------------------------------------------------------- */

/* 全屏层用 flex 居中而不是 translate(-50%, -50%)：面板高度带 max-height，
   absolute 居中在内容超高时会把标题栏顶出视口，flex 的 align-items
   配 max-height 会自己收住。 */
.upd-layer {
  position: fixed;
  z-index: 68;
  inset: 0;
  display: flex;
  align-items: center;
  justify-content: center;
  padding: var(--sp-5);
}

/* 遮罩只负责点击穿透判定，不承载面板的滚动。 */
.upd-scrim {
  position: absolute;
  inset: 0;
  background: hsl(220 20% 8% / 46%);
}

/* 640px 宽。
 *
 * 尺寸演进：440 → 560 → 640。第一次加宽是因为发行说明里的两列表格
 * 在 440 下被压成流水字；560 能让表格一行放下一行，但「文件名 + 说明」
 * 这类行仍然频繁折行，而且两列宽度接近时读起来像在扫两段独立文字。
 * 640 让左列的长文件名基本不折，右列说明也能整句显示。
 *
 * 上限守在这里而不是随心放大：再宽就成一屏空行，且正文段落超过
 * 这个宽度要回头换行。
 *
 * 高度方向刻意收紧（配合下面的 padding 与 gap）：
 * 这个弹窗是「看一眼就走」的信息窗，在 900px 高的窗口里占掉 85%
 * 会让人误以为它是主界面。宽而矮比窄而高更适合它的内容形态。 */
.update-panel {
  position: relative;
  display: flex;
  flex-direction: column;
  /* 12 → 10：六个间隔累积省 12px，且 10 比 12 更贴这套界面的密度 */
  gap: 10px;
  width: min(640px, 100%);
  /* 高度上限从 100vh-40 收到 100vh-72：上下各留 36px 呼吸，
     让遮罩明显露出来，弹窗不再「顶天立地」。 */
  max-height: calc(100vh - 72px);
  padding: var(--sp-4);
  overflow: hidden;
  background: var(--bg-elevated);
  border: 1px solid var(--border);
  border-radius: var(--radius-lg);
  box-shadow: var(--shadow-lg);
}

@media (max-width: 640px) {
  .upd-layer {
    padding: var(--sp-3);
  }

  .update-panel {
    max-height: calc(100vh - var(--sp-6));
    padding: var(--sp-4);
  }
}

/* ---------------------------------------------------------------------------
   标题栏
   --------------------------------------------------------------------------- */

.head {
  display: flex;
  align-items: flex-start;
  gap: var(--sp-3);
}

.title {
  flex: 1;
  min-width: 0;
  margin: 0;
  color: var(--text);
  font-size: var(--fs-lg);
  font-weight: 600;
  letter-spacing: -0.014em;
  line-height: 1.3;
}

.close {
  display: grid;
  flex: 0 0 auto;
  place-items: center;
  width: 26px;
  height: 26px;
  padding: 0;
  /* 图标要对着标题的视觉中线，所以往右上提一点，而不是贴着盒顶 */
  margin: -3px -3px 0 0;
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

/* ---------------------------------------------------------------------------
   当前版本
   --------------------------------------------------------------------------- */

.current-row {
  display: flex;
  flex-wrap: wrap;
  align-items: baseline;
  gap: var(--sp-2);
}

.current-label {
  color: var(--text-muted);
  font-size: var(--fs-sm);
}

/* 版本号用等宽字体并放得比正文大：它是这一屏唯一的「身份」信息，
   用户扫一眼就要读出来，不该和标签一个体量。 */
.current-num {
  color: var(--text);
  font-family: var(--font-mono);
  font-size: var(--fs-xl);
  font-variant-numeric: tabular-nums;
  font-weight: 600;
  letter-spacing: -0.02em;
  line-height: 1.1;
}

/* 渠道徽章。与状态条共用 tone——同一个结论不该在一处是绿的、
   在另一处是灰的。 */
.channel {
  padding: 1px 7px;
  border-radius: var(--radius-xs);
  font-size: var(--fs-2xs);
  font-weight: 550;
  vertical-align: 2px;
}

.channel.ok {
  background: var(--success-soft);
  color: var(--success);
}

.channel.accent {
  background: var(--accent-soft);
  color: var(--accent);
}

.channel.muted {
  background: var(--bg-subtle);
  color: var(--text-faint);
}

.build {
  margin: 0;
  color: var(--text-ghost);
  font-size: var(--fs-2xs);
  font-variant-numeric: tabular-nums;
  line-height: 1.5;
}

.rule {
  height: 1px;
  margin: 0;
  background: var(--hairline);
  border: none;
}

/* ---------------------------------------------------------------------------
   检查结果状态条
   --------------------------------------------------------------------------- */

.verdict {
  display: flex;
  align-items: flex-start;
  gap: 10px;
  padding: 11px 13px;
  border-radius: var(--radius-sm);
}

.verdict.ok {
  background: var(--success-soft);
}

.verdict.accent {
  background: var(--accent-soft);
}

/* 查不到/开发构建不给底色：这不是「结果」，是「没有结果」。给它
   和成功态同样重的底色，反而像是在报一个重要发现。 */
.verdict.muted {
  background: var(--bg-subtle);
}

.verdict-icon {
  flex: 0 0 auto;
  display: grid;
  place-items: center;
  margin-top: 1px;
}

.verdict-icon svg {
  fill: none;
  stroke: currentColor;
  stroke-linecap: round;
  stroke-linejoin: round;
  stroke-width: 1.6;
}

/* 有更新/已是最新用实心圆 + 白勾：这是「结论确定」的视觉语言。 */
.verdict.ok .verdict-icon {
  color: var(--success);
}

.verdict.ok .badge-bg {
  fill: var(--success);
  stroke: none;
}

.verdict.accent .verdict-icon {
  color: var(--accent);
}

.verdict.accent .badge-bg {
  fill: var(--accent);
  stroke: none;
}

.badge-tick {
  stroke: #fff;
  stroke-width: 1.9;
}

.verdict.muted .verdict-icon {
  color: var(--text-ghost);
  stroke-width: 1.4;
}

.verdict-body {
  flex: 1;
  min-width: 0;
}

.verdict-title {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 6px;
  margin: 0;
  font-size: var(--fs-base);
  font-weight: 600;
  line-height: 1.35;
}

.verdict.ok .verdict-title {
  color: var(--success);
}

.verdict.accent .verdict-title {
  color: var(--accent);
}

.verdict.muted .verdict-title {
  color: var(--text);
}

/* 新版本号做胶囊。不复用「正式版」那个徽章的样式——那个位置已经被
   当前版本的渠道占了，这里要表达的是「新版本号」，两者不能混。 */
.verdict-tag {
  padding: 1px 6px;
  background: var(--bg-elevated);
  border-radius: var(--radius-xs);
  color: var(--accent);
  font-family: var(--font-mono);
  font-size: var(--fs-2xs);
  font-weight: 650;
}

.verdict-hint {
  margin: 2px 0 0;
  color: var(--text-muted);
  font-size: var(--fs-sm);
  line-height: 1.55;
}

/* ---------------------------------------------------------------------------
   版本对比
   --------------------------------------------------------------------------- */

.journey {
  display: flex;
  align-items: center;
  gap: 6px;
  margin: 0;
  color: var(--text-muted);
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

/* 「检查于」已并进状态条说明，这里不再需要行尾对齐样式。 */

/* ---------------------------------------------------------------------------
   发行说明
   --------------------------------------------------------------------------- */

/* 说明区外层：只为底部渐隐而存在。
 *
 * 为什么不把渐隐做在 .notes-scroll 的 ::after 上：那个容器会滚，
 * 伪元素跟着内容一起走，滚一屏遮罩就跑到中间去了。挂在不滚动、
 * 位置相对的外层上才稳定。
 *
 * `min-height: 0` 不能省：flex 子项默认 min-height:auto，长内容会
 * 拒绝收缩，渐隐层就会被撑到和内容一样高、露出下半截。
 *
 * `pointer-events: none` 让渐隐层不吃鼠标事件，否则它盖住的那几行
 * 滚不动也选不中。 */
.notes-wrap {
  position: relative;
  display: flex;
  flex-direction: column;
  min-height: 0;
}

.notes-wrap::after {
  content: '';
  position: absolute;
  right: 0;
  bottom: 0;
  left: 0;
  height: 18px;
  pointer-events: none;
  /* 从透明到弹窗底色：提示「下面还有」，比只靠滚动条明显 */
  background: linear-gradient(to bottom, transparent, var(--bg-elevated));
}

/* 说明区自己滚，弹窗高度有上限——发行说明可能很长，不设上限时
   页脚按钮会被顶出视口。

   尺寸演进：360 → 280。360 那次的理由是「300 时第一屏看不到几条」，
   但实测 360 加上整窗其余部分，弹窗在 900px 高的窗口里到 766px，
   占 85%，观感更像主界面而不是速览窗。

   280 配合外层 `.notes-wrap::after` 的底部渐变：滚到哪儿都不会出现
   「一行只露半截」的生硬切边，渐变本身就在说「下面还有」。所以这里
   不必再去追行高整数倍——渐变已把半行吃成柔和过渡。 */
.notes-scroll {
  overflow-y: auto;
  overscroll-behavior: contain;
  flex: 1 1 auto;
  /* 280 → 232：用户要「再矮一点」。减掉的 48px 全给说明区，
     因为它是唯一带滚动条的区块——缩小它只是让滚动条更早出现，
     不会丢内容。232 仍能放下「## 版本号 + 三条变更 + 一个小标题」，
     再小就连标题带两条都装不下，会让人以为内容被截断。 */
  max-height: 232px;
  min-height: 0;
  padding-top: var(--sp-2);
  /* 底部留出渐隐层的高度：否则滚到底时最后一行被遮罩压掉半行 */
  padding-bottom: 14px;
  padding-right: 4px;
  border-top: 1px solid var(--hairline);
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
  /* 发行说明里的 URL 可能很长，不折断就会横向撑破弹窗 */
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

/* 表格。发行说明里的表格主要是「文件名 / 说明」这类对照，
   结构比排版更重要：加这张表之前，解析器不认表格语法，把
   `| 文件 | 说明 |` 和后续几行用空格拼成一个段落，读起来是一团
   流水字（编号与竖线全在，但看不出哪一列是什么）。

   外层允许横向滚动：列数不定，窄屏上挤压正文比让表格自己滚更糟。 */
.md-table-wrap {
  margin: 0 0 8px;
  overflow-x: auto;
  /* 滚动条在浅色底上不抢注意力 */
  scrollbar-width: thin;
}

.md-table {
  width: 100%;
  border-collapse: collapse;
  color: var(--text-muted);
  font-size: var(--fs-sm);
  line-height: 1.6;
}

.md-table th,
.md-table td {
  padding: 5px 10px 5px 0;
  text-align: left;
  vertical-align: top;
  /* 单元格里可能是长文件名，允许在任意处折行，否则整表被撑宽 */
  overflow-wrap: anywhere;
}

.md-table th {
  color: var(--text);
  font-weight: 600;
  /* 表头只加下边框，不加背景：这个弹窗已经有两层底色了 */
  border-bottom: 1px solid var(--border);
  white-space: nowrap;
}

.md-table tbody tr + tr td {
  border-top: 1px solid var(--hairline);
}

.md-table th:last-child,
.md-table td:last-child {
  padding-right: 0;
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

/* ---------------------------------------------------------------------------
   下载
   --------------------------------------------------------------------------- */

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
  /* 96 → 78。
   *
   * 本来想收到 72，实测翻车：三个条目各 21px、间隙 1px，理论 65px
   * 装得下，但每行还有 1px 边框与亚像素取整，累计下来溢出 2~3px，
   * 于是**弹窗里出现第二根滚动条**——一个速览窗带两条滚动条，比
   * 多 6px 高度难看得多。
   *
   * 取 78 留 13px 余量：发行物通常就是 3 个，一屏能全看到；再多才滚。
   * 教训是给滚动容器定高度时，别卡在「理论刚好装下」那个值上。 */
  max-height: 78px;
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

/* ---------------------------------------------------------------------------
   页脚
   --------------------------------------------------------------------------- */

.foot-rule {
  margin-top: var(--sp-1);
}

.foot {
  display: flex;
  align-items: center;
  gap: var(--sp-3);
  justify-content: space-between;
}

/* 左侧出口用强调色，和右边两个按钮区分开：它是导航，不是决定。 */
.more {
  color: var(--accent);
  font-size: var(--fs-sm);
  font-weight: 500;
}

.more:hover {
  text-decoration: underline;
}

.more-spacer {
  flex: 1;
}

.foot-actions {
  display: flex;
  gap: var(--sp-2);
  margin-left: auto;
}

/* 弹窗里的按钮不必撑满，但要比侧栏面板那版略大一点——
   这是给鼠标点的，不是给指尖点的。 */
.foot-actions .btn {
  padding: 7px 14px;
  font-size: var(--fs-sm);
}

/* ---------------------------------------------------------------------------
   动效
   --------------------------------------------------------------------------- */

.upd-enter-active {
  transition: opacity 160ms var(--ease-out);
}

.upd-leave-active {
  transition: opacity 110ms var(--ease);
}

.upd-enter-active .update-panel {
  transition:
    opacity 160ms var(--ease-out),
    transform 160ms var(--ease-out);
}

.upd-leave-active .update-panel {
  transition:
    opacity 110ms var(--ease),
    transform 110ms var(--ease);
}

.upd-enter-from,
.upd-leave-to {
  opacity: 0;
}

/* 弹窗轻微放大落定。位移只 2%——再大就成了「从远处飞来」，
   这种信息型弹窗不该有那么强的动作。 */
.upd-enter-from .update-panel {
  opacity: 0;
  transform: translateY(6px) scale(0.98);
}

.upd-leave-to .update-panel {
  opacity: 0;
  transform: scale(0.99);
}
</style>