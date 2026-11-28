<script setup lang="ts">
/**
 * 统计页。
 *
 * 四块指标各自独立：概览、趋势、完成率、工时负载。它们刻意不合并成
 * 一张大图，因为四者回答的是四个不同的问题——「现在有多少活」、
 * 「节奏在变快还是变慢」、「哪些项目卡住了」、「时间花在哪」。
 * 硬凑在一块只会让每一块都看不清。
 *
 * 图表全部自研 SVG，不引图表库：
 *   1. 这里要的三张图（折线、条、热力格）都很窄，通用库为了通用性
 *      带的坐标轴、图例、动画层在这里全是要去掉的东西；
 *   2. 颜色必须走设计令牌（`currentColor` / CSS 变量），否则深浅主题
 *      切换时图表会突然变成一块不搭的白底或黑底；
 *   3. 通用库的 tooltip 是浮层，而这里更想要的是「条上直接写数字」。
 *
 * 一条贯穿全文件的约定：**空数据要说清楚是「没有数据」还是「查询失败」**。
 * 这两件事在界面上都是「没有柱子」，但用户要做的事完全不同。
 */
import { computed, onMounted, ref, watch } from 'vue'
import AppShell from '@/components/AppShell.vue'
import { formatLocalDate } from '@/lib/datetime'
import { downloadExport, useBackupStore } from '@/stores/backup'
import { useStatsStore } from '@/stores/stats'
import { formatMinutes, type StatsBucket } from '@/lib/types'

const st = useStatsStore()
const backup = useBackupStore()

/** 图表宽度用容器宽度而不是固定值：窄屏下要能缩。 */
const chartW = 880
const chartH = 180
/** 折线图的上下留白。上留给最大值标注，下留给日期。 */
const PAD_TOP = 22
const PAD_BOTTOM = 26
const PAD_LEFT = 34
const PAD_RIGHT = 12

onMounted(async () => {
  // 窗口缺省「最近 30 天含今天」。不默认全量：全量在 5 万条上要扫全表，
  // 而用户真正关心的总是某个时间段。
  if (!st.from || !st.to) st.preset(30)
  await st.loadAll()
})

/** 切换预设窗口后整体重拉。 */
async function applyPreset(days: number): Promise<void> {
  st.preset(days)
  await st.loadAll()
}

/** 切按日/按周只重拉趋势，其余三块与粒度无关。 */
async function setUnit(u: 'day' | 'week'): Promise<void> {
  if (st.unit === u) return
  st.unit = u
  await st.loadTrend()
}

/* -------------------------------- 概览 -------------------------------- */

/**
 * 概览卡片。
 *
 * `overdue` 单独拿出来并且用警示色：其余四个数字是「现状」，逾期是
 * 「需要动作」。把它和 total/completed 并排同色显示，用户会扫过去
 * 而不做任何事。
 */
const summaryCards = computed(() => {
  const s = st.summary
  if (!s) return []
  return [
    { key: 'total', label: '窗口内任务', value: String(s.total), hint: '创建或完成于窗口内' },
    { key: 'open', label: '未完成', value: String(s.open), hint: '含进行中与未开始' },
    { key: 'completed', label: '已完成', value: String(s.completed), hint: '' },
    { key: 'canceled', label: '已取消', value: String(s.canceled), hint: '不计入完成率分母' },
    {
      key: 'overdue',
      label: '逾期未完成',
      value: String(s.overdue),
      hint: s.withDue > 0 ? `有截止时间的 ${s.withDue} 件中` : '没有设截止时间的任务',
      warn: s.overdue > 0,
    },
    {
      key: 'work',
      label: '投入工时',
      value: formatMinutes(s.workMinutes),
      hint: s.estimateMinutes > 0 ? `预计合计 ${formatMinutes(s.estimateMinutes)}` : '',
    },
  ]
})

/** 逾期率。分母是有截止时间的那些，不是全部——见后端 Summary 口径。 */
const overdueRate = computed(() => {
  const s = st.summary
  if (!s || s.withDue <= 0) return ''
  return `${Math.round((s.overdue / s.withDue) * 100)}%`
})

/* -------------------------------- 趋势 -------------------------------- */

/**
 * 趋势折线的几何。
 *
 * 两条线共用一套 y 轴刻度。分开各自归一化会让「新建 3 条 / 完成 1 条」
 * 看起来比「新建 30 条 / 完成 10 条」还陡——那是在骗人。
 */
const trendMax = computed(() => {
  const bs = st.trend?.buckets ?? []
  let m = 0
  for (const b of bs) {
    m = Math.max(m, b.created, b.completed)
  }
  // 至少 4，否则「只有 1 条」时整条线会贴着顶端，视觉上像爆表。
  return Math.max(4, m)
})

const trendGeom = computed(() => {
  const bs = st.trend?.buckets ?? []
  if (!bs.length) return null

  const innerW = chartW - PAD_LEFT - PAD_RIGHT
  const innerH = chartH - PAD_TOP - PAD_BOTTOM
  const n = bs.length
  // 只有 1 个桶时除零会让所有点落在 NaN 上，整条 path 消失且不报错。
  const step = n > 1 ? innerW / (n - 1) : 0

  const x = (i: number) => PAD_LEFT + i * step
  const y = (v: number) => PAD_TOP + innerH - (v / trendMax.value) * innerH

  const line = (pick: (b: StatsBucket) => number) =>
    bs.map((b, i) => `${i === 0 ? 'M' : 'L'}${x(i).toFixed(1)} ${y(pick(b)).toFixed(1)}`).join(' ')

  // 面积用同一个 path 加一段回到底边。渐变让它在纸面上像一层薄影，
  // 而不是一块实心色——实心会把格线盖掉。
  const area = (pick: (b: StatsBucket) => number) => {
    if (!bs.length) return ''
    const top = bs.map((b, i) => `${i === 0 ? 'M' : 'L'}${x(i).toFixed(1)} ${y(pick(b)).toFixed(1)}`).join(' ')
    return `${top} L${x(n - 1).toFixed(1)} ${(PAD_TOP + innerH).toFixed(1)} L${x(0).toFixed(1)} ${(PAD_TOP + innerH).toFixed(1)} Z`
  }

  // 横向格线取 4 档。多画没有意义：这图的读数精度就是「大概几条」。
  const grid = [0, 0.25, 0.5, 0.75, 1].map((f) => ({
    y: PAD_TOP + innerH * (1 - f),
    v: Math.round(trendMax.value * f),
  }))

  // X 轴标签最多 8 个。30 个桶全标会糊成一片，等间距挑几个就够定位。
  //
  // 「再补一个最后一个桶」这一步会制造重叠：n=30 时 labelEvery=4，
  // 等间距得到 0,4,…,28，再补 i=29，于是最后两个标签只隔一个桶宽，
  // 渲染出来是「11 月 2?11 月 28」叠在一起的一团黑。
  // 所以补完之后要把「离末尾太近的前一个」去掉——末尾那个更重要，
  // 它代表窗口终点，用户是靠它对日的。
  const labelEvery = Math.max(1, Math.ceil(n / 8))
  const idx: number[] = []
  for (let i = 0; i < n; i += labelEvery) idx.push(i)
  if (idx[idx.length - 1] !== n - 1) {
    // 末尾与前一个标签的水平间距小于 60% 桶距时挤掉前一个。
    if (idx.length > 1 && n - 1 - idx[idx.length - 1] < labelEvery * 0.6) {
      idx.pop()
    }
    idx.push(n - 1)
  }
  const labels = idx.map((i) => ({
    x: x(i),
    text: formatLocalDate(bs[i].date, false),
    i,
  }))

  return {
    w: chartW,
    h: chartH,
    innerH,
    x,
    y,
    createdPath: line((b) => b.created),
    completedPath: line((b) => b.completed),
    createdArea: area((b) => b.created),
    completedArea: area((b) => b.completed),
    grid,
    labels,
    points: bs.map((b, i) => ({
      i,
      cx: x(i),
      createdY: y(b.created),
      completedY: y(b.completed),
      bucket: b,
    })),
    bottom: PAD_TOP + innerH,
  }
})

/** 折线图上某个点的悬浮说明。 */
const hoverPoint = ref<number>(-1)
const hoveredBucket = computed(() => {
  const bs = st.trend?.buckets ?? []
  if (hoverPoint.value < 0 || hoverPoint.value >= bs.length) return null
  return bs[hoverPoint.value]
})

/* ------------------------------ 完成率 ------------------------------ */

/** 完成率用百分比整数显示。小数位在这里没有信息量。 */
function pct(v: number): string {
  return `${Math.round(v * 100)}%`
}

/**
 * 环形图的圆周几何。
 *
 * r 用 54 而不是更大：外圈还要留 stroke 的宽度，而这块要和右边的
 * 项目列表并排，太大就挤。
 */
const RING_R = 54
const RING_C = 2 * Math.PI * RING_R

const ringDash = computed(() => {
  const v = st.completion?.overall ?? 0
  const clamped = Math.max(0, Math.min(1, v))
  return `${(clamped * RING_C).toFixed(2)} ${RING_C.toFixed(2)}`
})

/**
 * 项目完成率排序。
 *
 * 只列总任务数 >= 1 的项目，并按完成率升序——用户打开这块是为了
 * 找「哪个项目卡住了」，把 100% 的排在最前面等于什么都没说。
 */
const projectRows = computed(() => {
  const list = st.completion?.projects ?? []
  return [...list].sort((a, b) => a.rate - b.rate || b.total - a.total)
})

/* ------------------------------ 工时负载 ------------------------------ */

/**
 * 热力格里每个格子的颜色深浅。
 *
 * 分成 5 档而不是连续渐变：连续渐变在纸面上很难读出「今天比昨天多」
 * 还是「两天差不多」，而档位能。档位数取 5 是因为超过 5 档人眼分不清。
 */
const heatLevels = 5

const heatMax = computed(() => {
  let m = 0
  for (const c of st.workload?.cells ?? []) m = Math.max(m, c.minutes)
  return m
})

function heatLevel(minutes: number): number {
  if (minutes <= 0 || heatMax.value <= 0) return 0
  // 用 sqrt 而不是线性：工时分布长尾很重（多数日子 0~2 小时，
  // 偶尔一天 10 小时），线性分档会让绝大多数格子都落在最低档，
  // 整张图看起来「全是空的」。
  const f = Math.sqrt(minutes / heatMax.value)
  return Math.max(1, Math.min(heatLevels, Math.ceil(f * heatLevels)))
}

/** 按日汇总（跨项目）。热力图的一行一天。 */
const dailyWork = computed(() => {
  const map = new Map<string, number>()
  for (const c of st.workload?.cells ?? []) {
    map.set(c.date, (map.get(c.date) ?? 0) + c.minutes)
  }
  return [...map.entries()].sort((a, b) => (a[0] < b[0] ? -1 : 1))
})

/** 按项目汇总（从上到下）。 */
const projectWork = computed(() =>
  [...(st.workload?.byProject ?? [])].sort((a, b) => b.minutes - a.minutes),
)

/** 最大单日投入，用于给日柱归一化。 */
const dailyMax = computed(() => {
  let m = 0
  for (const [, v] of dailyWork.value) m = Math.max(m, v)
  return m
})

/* -------------------------------- 导出 -------------------------------- */

const exporting = ref('')

/**
 * 触发一次导出。
 *
 * 用 <a> 让浏览器走原生下载通道，而不是 fetch + Blob：导出可能有几万条，
 * Blob 会把整个文件读进内存。
 */
async function doExport(kind: 'csv' | 'json' | 'ics'): Promise<void> {
  exporting.value = kind
  try {
    const path =
      kind === 'csv'
        ? '/api/v1/exports/tasks.csv'
        : kind === 'json'
          ? '/api/v1/exports/data.json'
          : '/api/v1/exports/calendar.ics'
    downloadExport(path)
    // 给浏览器一点时间发起下载，再解除「导出中」。
    // 这里拿不到完成的回调（原生下载不给事件），200ms 足够让
    // 请求发出去；按钮状态只是防连点，不需要精确。
    await new Promise((r) => setTimeout(r, 200))
  } finally {
    exporting.value = ''
  }
}

/* ------------------------------ 窗口联动 ------------------------------ */

/**
 * 手动改日期后重拉。
 *
 * 只监听这两个输入而不是 watch 整个 store：store 里还有 unit，
 * 切粒度时不该把概览也重算一遍。
 */
const dateDirty = ref(false)
watch([() => st.from, () => st.to], () => {
  if (dateDirty.value) return
  dateDirty.value = true
  window.clearTimeout(reloadTimer)
  reloadTimer = window.setTimeout(async () => {
    dateDirty.value = false
    await st.loadAll()
  }, 260)
})
let reloadTimer = 0

/** 窗口跨度提示。后端上限 366 天，超了会 400，先在界面上解释。 */
const spanHint = computed(() => {
  if (!st.from || !st.to) return ''
  const n = st.spanDays
  if (n <= 0) return '起始日期必须早于结束日期'
  if (n > 366) return `窗口 ${n} 天，超过 366 天上限`
  return `${n} 天`
})
</script>

<template>
  <AppShell>
    <header class="head">
      <div>
        <p class="eyebrow">统计</p>
        <h1 class="display">投入与节奏</h1>
      </div>
      <div class="head-actions">
        <button class="btn btn-ghost sm" type="button" :disabled="!!exporting" @click="doExport('csv')">
          导出 CSV
        </button>
        <button class="btn btn-ghost sm" type="button" :disabled="!!exporting" @click="doExport('json')">
          导出 JSON
        </button>
        <button class="btn btn-ghost sm" type="button" :disabled="!!exporting" @click="doExport('ics')">
          导出日历
        </button>
        <RouterLink class="btn btn-ghost sm" to="/backups">备份</RouterLink>
      </div>
    </header>

    <!-- 窗口选择：所有指标共用同一个窗口，否则同一屏上的数字对不上 -->
    <div class="window">
      <div class="presets">
        <button class="chip" type="button" @click="applyPreset(7)">近 7 天</button>
        <button class="chip" type="button" @click="applyPreset(30)">近 30 天</button>
        <button class="chip" type="button" @click="applyPreset(90)">近 90 天</button>
        <button class="chip" type="button" @click="applyPreset(365)">近一年</button>
      </div>
      <div class="range">
        <input v-model="st.from" class="input date" type="date" aria-label="起始日期" />
        <span class="tilde">→</span>
        <input v-model="st.to" class="input date" type="date" aria-label="结束日期" />
        <span class="span-hint" :class="{ bad: st.spanDays > 366 || st.spanDays <= 0 }">
          {{ spanHint }}
        </span>
      </div>
    </div>

    <p v-if="st.error" class="alert alert-error">{{ st.error }}</p>

    <!-- ------------------------------ 概览 ------------------------------ -->
    <section class="block">
      <div class="block-head">
        <h2 class="sec-title">概览</h2>
        <p class="block-hint">
          窗口内<strong>创建</strong>或<strong>完成</strong>的任务都计入；
          逾期率的分母是有截止时间的任务，不是全部。
        </p>
      </div>

      <div v-if="st.loading && !st.summary" class="cards" aria-hidden="true">
        <div v-for="i in 6" :key="i" class="card sk"><span class="skeleton line" /></div>
      </div>
      <div v-else-if="st.summary" class="cards">
        <div
          v-for="c in summaryCards"
          :key="c.key"
          class="card"
          :class="{ warn: c.warn, wide: c.key === 'work' }"
        >
          <span class="card-label">{{ c.label }}</span>
          <span class="card-value">{{ c.value }}</span>
          <span class="card-hint">{{ c.hint }}</span>
        </div>
        <div v-if="overdueRate" class="card rate">
          <span class="card-label">逾期率</span>
          <span class="card-value">{{ overdueRate }}</span>
          <span class="card-hint">逾期 / 有截止时间</span>
        </div>
      </div>
      <p v-else class="empty-hint quiet">这一段时间没有数据。</p>
    </section>

    <!-- ------------------------------ 趋势 ------------------------------ -->
    <section class="block">
      <div class="block-head">
        <h2 class="sec-title">节奏</h2>
        <div class="units" role="group" aria-label="分桶粒度">
          <button
            v-for="u in (['day', 'week'] as const)"
            :key="u"
            class="chip"
            type="button"
            :class="{ on: st.unit === u }"
            :aria-pressed="st.unit === u"
            @click="setUnit(u)"
          >
            {{ u === 'day' ? '按日' : '按周' }}
          </button>
        </div>
      </div>

      <!-- 空桶补 0 是后端保证的，所以这里不需要处理断点。
           如果 buckets 为空，说明整段窗口都没有数据——那和「查询失败」
           必须分开说。 -->
      <div v-if="trendGeom" class="chart-wrap">
        <svg
          class="chart"
          :viewBox="`0 0 ${trendGeom.w} ${trendGeom.h}`"
          role="img"
          aria-label="新建与完成的任务趋势"
        >
          <defs>
            <linearGradient id="g-created" x1="0" y1="0" x2="0" y2="1">
              <stop offset="0%" stop-color="var(--accent)" stop-opacity="0.18" />
              <stop offset="100%" stop-color="var(--accent)" stop-opacity="0" />
            </linearGradient>
            <linearGradient id="g-done" x1="0" y1="0" x2="0" y2="1">
              <stop offset="0%" stop-color="var(--success)" stop-opacity="0.16" />
              <stop offset="100%" stop-color="var(--success)" stop-opacity="0" />
            </linearGradient>
          </defs>

          <!-- 横向格线 -->
          <g class="grid">
            <template v-for="(g, i) in trendGeom.grid" :key="i">
              <line
                :x1="PAD_LEFT"
                :x2="trendGeom.w - PAD_RIGHT"
                :y1="g.y"
                :y2="g.y"
              />
              <text :x="PAD_LEFT - 7" :y="g.y + 3.5" text-anchor="end">{{ g.v }}</text>
            </template>
          </g>

          <!-- 面积与折线 -->
          <path :d="trendGeom.createdArea" fill="url(#g-created)" />
          <path :d="trendGeom.completedArea" fill="url(#g-done)" />
          <path class="line created" :d="trendGeom.createdPath" />
          <path class="line completed" :d="trendGeom.completedPath" />

          <!-- 数据点。悬停时放大到可见，常态几乎不可见——
               30 个桶都画成实心点会让折线看起来像一条珠链。 -->
          <circle
            v-for="p in trendGeom.points"
            :key="p.i"
            class="dot created"
            :class="{ on: hoverPoint === p.i }"
            :cx="p.cx"
            :cy="p.createdY"
            :r="hoverPoint === p.i ? 4 : 2"
          />
          <circle
            v-for="p in trendGeom.points"
            :key="'d' + p.i"
            class="dot completed"
            :class="{ on: hoverPoint === p.i }"
            :cx="p.cx"
            :cy="p.completedY"
            :r="hoverPoint === p.i ? 4 : 2"
          />

          <!-- 命中区。比点大得多，鼠标不用瞄准。 -->
          <rect
            v-for="p in trendGeom.points"
            :key="'h' + p.i"
            class="hit"
            :x="p.cx - 12"
            :y="PAD_TOP"
            width="24"
            :height="trendGeom.innerH"
            @mouseenter="hoverPoint = p.i"
            @mouseleave="hoverPoint = -1"
          />

          <!-- X 轴日期 -->
          <text
            v-for="l in trendGeom.labels"
            :key="l.i"
            class="xlabel"
            :x="l.x"
            :y="trendGeom.bottom + 16"
            text-anchor="middle"
          >
            {{ l.text }}
          </text>
        </svg>

        <div class="legend">
          <span class="lg created"><i aria-hidden="true" />新建</span>
          <span class="lg completed"><i aria-hidden="true" />完成</span>
          <span v-if="hoveredBucket" class="lg-read">
            {{ formatLocalDate(hoveredBucket.date) }} ·
            新建 {{ hoveredBucket.created }} ·
            完成 {{ hoveredBucket.completed }} ·
            工时 {{ formatMinutes(hoveredBucket.workMinutes) }}
          </span>
        </div>
      </div>
      <p v-else-if="!st.loading" class="empty-hint quiet">这一段时间没有任务活动。</p>
    </section>

    <!-- ---------------------------- 完成率 ---------------------------- -->
    <section class="block">
      <div class="block-head">
        <h2 class="sec-title">完成率</h2>
        <p class="block-hint">
          分母是「总数减已取消」。把主动放弃的算进去会让完成率无故变低——
          取消不代表效率下降。
        </p>
      </div>

      <div v-if="st.completion" class="completion">
        <div class="ring-wrap">
          <svg class="ring" viewBox="0 0 140 140" role="img" aria-label="整体完成率">
            <circle class="ring-bg" cx="70" cy="70" :r="RING_R" />
            <circle
              class="ring-fg"
              :class="{ zero: (st.completion.overall ?? 0) <= 0 }"
              cx="70"
              cy="70"
              :r="RING_R"
              :stroke-dasharray="ringDash"
              transform="rotate(-90 70 70)"
            />
            <text class="ring-num" x="70" y="68" text-anchor="middle">
              {{ pct(st.completion.overall) }}
            </text>
            <text class="ring-cap" x="70" y="88" text-anchor="middle">完成率</text>
          </svg>
          <div class="ring-side">
            <div class="metric">
              <span class="m-label">按时完成</span>
              <span class="m-value">{{ pct(st.completion.onTimeRate) }}</span>
              <span class="m-hint">分母是已完成且有截止快照的任务</span>
            </div>
          </div>
        </div>

        <ul v-if="projectRows.length" class="proj-rows">
          <li v-for="p in projectRows" :key="p.projectId" class="proj">
            <span class="proj-name">{{ p.projectName }}</span>
            <span class="proj-bar" aria-hidden="true">
              <span class="proj-fill" :style="{ width: pct(p.rate) }" />
            </span>
            <span class="proj-rate">{{ pct(p.rate) }}</span>
            <span class="proj-count">{{ p.completed }}/{{ p.total - p.canceled }}</span>
          </li>
        </ul>
        <p v-else class="empty-hint quiet">窗口内没有可计算完成率的任务。</p>
      </div>
      <p v-else-if="!st.loading" class="empty-hint quiet">没有数据。</p>
    </section>

    <!-- --------------------------- 工时负载 --------------------------- -->
    <section class="block">
      <div class="block-head">
        <h2 class="sec-title">工时</h2>
        <p class="block-hint">
          只算已登记的工时，不含预计。合计 {{ formatMinutes(st.workload?.total ?? 0) }}。
        </p>
      </div>

      <div v-if="st.workload && dailyWork.length" class="workload">
        <!-- 日柱：一天一根，高度按当天合计归一化 -->
        <div class="daybars">
          <div
            v-for="[d, m] in dailyWork"
            :key="d"
            class="daybar"
            :title="`${formatLocalDate(d)} · ${formatMinutes(m)}`"
          >
            <!-- 轨道单独一层是为了给百分比高度一个确定的参照。
                 直接让 .bar-fill 的 height:X% 相对 .daybar（flex 子项，
                 高度由内容撑）解析，浏览器会算成 auto，柱子全变 0。 -->
            <span class="bar-track">
              <span
                class="bar-fill"
                :class="'lv' + heatLevel(m)"
                :style="{ height: dailyMax ? Math.max(4, (m / dailyMax) * 100) + '%' : '4%' }"
              />
            </span>
            <span class="bar-day">{{ formatLocalDate(d, false).slice(5) }}</span>
          </div>
        </div>

        <ul class="work-rows">
          <li v-for="p in projectWork" :key="p.projectId" class="work-row">
            <span class="work-name">{{ p.projectName }}</span>
            <span class="work-bar" aria-hidden="true">
              <span
                class="work-fill"
                :style="{ width: st.workload.total ? (p.minutes / st.workload.total) * 100 + '%' : '0' }"
              />
            </span>
            <span class="work-min">{{ formatMinutes(p.minutes) }}</span>
            <span class="work-pct">
              {{ st.workload.total ? Math.round((p.minutes / st.workload.total) * 100) : 0 }}%
            </span>
          </li>
        </ul>
      </div>
      <p v-else-if="!st.loading" class="empty-hint quiet">
        这段时间没有登记过工时。在任务详情里添加第一笔。
      </p>
    </section>

    <!-- ---------------------------- 备份入口 ---------------------------- -->
    <section class="block backup-note">
      <div class="block-head">
        <h2 class="sec-title">数据</h2>
      </div>
      <p class="block-hint">
        导出是「把数据带走」，备份是「把整个实例存下来」——备份包含数据库、
        全部附件和重复历史，可以在另一台实例上完整恢复。恢复会覆盖当前全部数据。
      </p>
      <div class="note-actions">
        <RouterLink class="btn sm" to="/backups">打开备份与恢复</RouterLink>
        <span v-if="backup.settings?.enabled" class="note-meta">
          定时备份已开启 · 每天 {{ backup.settings.dailyAt }} · 保留 {{ backup.settings.keep }} 份
        </span>
        <span v-else-if="backup.settings" class="note-meta warn-text">定时备份未开启</span>
      </div>
    </section>
  </AppShell>
</template>

<style scoped>
.head {
  display: flex;
  align-items: flex-end;
  justify-content: space-between;
  gap: var(--sp-4);
  margin-bottom: var(--sp-5);
}

.head .eyebrow {
  margin-bottom: 5px;
}

h1 {
  margin: 0;
}

.head-actions {
  display: flex;
  flex-wrap: wrap;
  gap: 6px;
}

.btn.sm {
  padding: 6px 13px;
  font-size: var(--fs-sm);
}

/* -------------------------------- 窗口 -------------------------------- */

.window {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: var(--sp-3);
  padding-bottom: var(--sp-3);
  margin-bottom: var(--sp-5);
  border-bottom: 1px solid var(--hairline);
}

.presets,
.range,
.units {
  display: flex;
  align-items: center;
  gap: 5px;
}

.range {
  margin-left: auto;
}

.date {
  width: 148px;
  padding: 6px 9px;
  font-size: var(--fs-sm);
  font-variant-numeric: tabular-nums;
}

.tilde {
  color: var(--text-ghost);
  font-size: var(--fs-xs);
}

.span-hint {
  min-width: 92px;
  color: var(--text-ghost);
  font-size: var(--fs-2xs);
  font-variant-numeric: tabular-nums;
}

.span-hint.bad {
  color: var(--danger);
}

/* -------------------------------- 区块 -------------------------------- */

.block {
  margin-bottom: var(--sp-8);
}

.block-head {
  display: flex;
  align-items: baseline;
  justify-content: space-between;
  flex-wrap: wrap;
  gap: var(--sp-2);
  margin-bottom: var(--sp-3);
}

.sec-title {
  margin: 0;
  color: var(--text);
  font-family: var(--font-display);
  font-size: var(--fs-xl);
  font-weight: 500;
  letter-spacing: -0.015em;
}

.block-hint {
  max-width: 66ch;
  margin: 0;
  color: var(--text-faint);
  font-size: var(--fs-xs);
  line-height: 1.65;
}

.block-hint strong {
  color: var(--text-muted);
  font-weight: 600;
}

.empty-hint.quiet {
  max-width: none;
  padding: var(--sp-5) 0;
  color: var(--text-ghost);
}

/* -------------------------------- 卡片 -------------------------------- */

.cards {
  display: grid;
  grid-template-columns: repeat(auto-fill, minmax(150px, 1fr));
  gap: var(--sp-2);
}

.card {
  display: flex;
  flex-direction: column;
  gap: 2px;
  padding: 12px 14px;
  background: var(--bg-elevated);
  border: 1px solid var(--hairline);
  border-radius: var(--radius);
  box-shadow: var(--shadow-xs);
}

/* 逾期卡：左侧一道警示色条而不是整卡染色。
   整卡染色会让六张卡里有一张突然跳成「告警」，视觉重量失衡。 */
.card.warn {
  border-left: 2px solid var(--warning);
}

.card-label {
  color: var(--text-faint);
  font-size: var(--fs-2xs);
  letter-spacing: 0.02em;
}

.card-value {
  color: var(--text);
  font-family: var(--font-display);
  font-size: var(--fs-2xl);
  font-variant-numeric: tabular-nums;
  font-weight: 500;
  letter-spacing: -0.02em;
  line-height: 1.2;
  /* 「2 小时 15 分」比「3」「0」长得多。不给它留余地时会在中间折行，
     一个数值被拆成两行后视觉重心跑掉，读者会先看到「2 小时 15」再
     往下找「分」。所以这里宁可稍微缩字号也不折行。 */
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}

/* 工时那张卡的值天然更长，给它两列的宽度（窄屏时是一列，
   靠 nowrap + 缩小字号兜住）。 */
.card.wide {
  grid-column: span 2;
}
@media (max-width: 720px) {
  .card.wide {
    grid-column: span 1;
  }
  .card.wide .card-value {
    font-size: var(--fs-xl);
  }
}

.card.warn .card-value {
  color: var(--warning);
}

.card-hint {
  color: var(--text-ghost);
  font-size: var(--fs-2xs);
  line-height: 1.4;
}

.card.sk {
  height: 88px;
  justify-content: center;
}

.skeleton.line {
  height: 10px;
  border-radius: var(--radius-xs);
}

/* -------------------------------- 图表 -------------------------------- */

.chart-wrap {
  padding: var(--sp-2) 0;
}

.chart {
  display: block;
  width: 100%;
  height: auto;
  overflow: visible;
}

.grid line {
  stroke: var(--hairline);
  stroke-width: 1;
}

.grid text {
  fill: var(--text-ghost);
  font-size: 9px;
  font-variant-numeric: tabular-nums;
}

.line {
  fill: none;
  stroke-width: 1.7;
  stroke-linecap: round;
  stroke-linejoin: round;
}

.line.created {
  stroke: var(--accent);
}

.line.completed {
  stroke: var(--success);
}

.dot {
  /* 描边用纸色，让点从折线上「浮」起来而不是融进去 */
  stroke: var(--bg);
  stroke-width: 1.2;
  transition: r var(--dur-fast) var(--ease);
}

.dot.created {
  fill: var(--accent);
}

.dot.completed {
  fill: var(--success);
}

.hit {
  fill: transparent;
}

.xlabel {
  fill: var(--text-ghost);
  font-size: 9.5px;
  font-variant-numeric: tabular-nums;
}

.legend {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: var(--sp-3);
  padding-top: var(--sp-2);
}

.lg {
  display: inline-flex;
  align-items: center;
  gap: 5px;
  color: var(--text-faint);
  font-size: var(--fs-2xs);
}

.lg i {
  width: 14px;
  height: 2px;
  border-radius: 1px;
}

.lg.created i {
  background: var(--accent);
}

.lg.completed i {
  background: var(--success);
}

.lg-read {
  margin-left: auto;
  color: var(--text-muted);
  font-size: var(--fs-2xs);
  font-variant-numeric: tabular-nums;
}

/* ------------------------------ 完成率 ------------------------------ */

.completion {
  display: flex;
  flex-direction: column;
  gap: var(--sp-5);
}

.ring-wrap {
  display: flex;
  align-items: center;
  gap: var(--sp-6);
}

.ring {
  flex: 0 0 auto;
  width: 140px;
  height: 140px;
}

.ring-bg {
  fill: none;
  stroke: var(--bg-sunken);
  stroke-width: 11;
}

.ring-fg {
  fill: none;
  stroke: var(--accent);
  stroke-width: 11;
  stroke-linecap: round;
  transition: stroke-dasharray var(--dur-slow) var(--ease-out);
}

/* 完成率为 0 时不能画那个圆头。
   `stroke-linecap: round` 在 dasharray 长度为 0 时仍会渲染出一个
   直径等于线宽的实心圆点，于是「0%」的环顶端挂着一颗纯色小圆，
   看上去像「已经完成了一点点」。这一格说的必须是「一点都没有」。 */
.ring-fg.zero {
  stroke-linecap: butt;
}

.ring-num {
  fill: var(--text);
  font-family: var(--font-display);
  font-size: 26px;
  font-variant-numeric: tabular-nums;
  font-weight: 500;
  letter-spacing: -0.02em;
}

.ring-cap {
  fill: var(--text-ghost);
  font-size: 10px;
}

.ring-side {
  display: flex;
  flex-direction: column;
  gap: var(--sp-3);
}

.metric {
  display: flex;
  flex-direction: column;
  gap: 1px;
}

.m-label {
  color: var(--text-faint);
  font-size: var(--fs-2xs);
}

.m-value {
  color: var(--text);
  font-size: var(--fs-lg);
  font-variant-numeric: tabular-nums;
  font-weight: 550;
}

.m-hint {
  max-width: 32ch;
  color: var(--text-ghost);
  font-size: var(--fs-2xs);
  line-height: 1.45;
}

.proj-rows {
  display: flex;
  flex-direction: column;
  gap: 5px;
  padding: 0;
  margin: 0;
  list-style: none;
}

.proj {
  display: grid;
  grid-template-columns: minmax(90px, 168px) minmax(0, 1fr) 44px 54px;
  align-items: center;
  gap: var(--sp-3);
}

.proj-name {
  overflow: hidden;
  color: var(--text-muted);
  font-size: var(--fs-sm);
  text-overflow: ellipsis;
  white-space: nowrap;
}

.proj-bar,
.work-bar {
  height: 6px;
  overflow: hidden;
  background: var(--bg-sunken);
  border-radius: var(--radius-full);
}

.proj-fill,
.work-fill {
  display: block;
  height: 100%;
  background: var(--accent);
  border-radius: var(--radius-full);
  /* 从 0 长到目标宽度：刷新时能看见「变化」，不是瞬间换值 */
  transition: width var(--dur-slow) var(--ease-out);
}

.proj-rate,
.work-pct {
  color: var(--text-muted);
  font-size: var(--fs-2xs);
  font-variant-numeric: tabular-nums;
  text-align: right;
}

.proj-count {
  color: var(--text-ghost);
  font-size: var(--fs-2xs);
  font-variant-numeric: tabular-nums;
  text-align: right;
}

/* ------------------------------ 工时负载 ------------------------------ */

.workload {
  display: flex;
  flex-direction: column;
  gap: var(--sp-5);
}

.daybars {
  display: flex;
  align-items: stretch;
  gap: 2px;
  height: 126px;
  padding-bottom: 16px;
  overflow-x: auto;
  border-bottom: 1px solid var(--hairline);
}

.daybar {
  display: flex;
  flex: 1 0 8px;
  flex-direction: column;
  align-items: center;
  max-width: 26px;
  height: 100%;
}

/* 柱子的参照系。这一段必须有确定的 height，否则子元素的
   height:X% 会解析成 auto，所有柱子都会塌成 0 高度。 */
.bar-track {
  display: flex;
  flex: 1;
  align-items: flex-end;
  width: 100%;
  min-height: 0;
}

.bar-fill {
  width: 100%;
  min-height: 3px;
  border-radius: 2px 2px 0 0;
  transition: height var(--dur-slow) var(--ease-out);
}

/* 五档由浅到深。全部用同一个色相的不同明度，深浅主题下都对：
   强调色本身在深色主题下已经被令牌换过一遍。 */
.bar-fill.lv1 {
  background: color-mix(in srgb, var(--accent) 22%, var(--bg-sunken));
}

.bar-fill.lv2 {
  background: color-mix(in srgb, var(--accent) 42%, var(--bg-sunken));
}

.bar-fill.lv3 {
  background: color-mix(in srgb, var(--accent) 62%, var(--bg-sunken));
}

.bar-fill.lv4 {
  background: color-mix(in srgb, var(--accent) 82%, var(--bg-sunken));
}

.bar-fill.lv5 {
  background: var(--accent);
}

.bar-day {
  flex: 0 0 auto;
  margin-top: 3px;
  color: var(--text-ghost);
  font-size: 9px;
  font-variant-numeric: tabular-nums;
  white-space: nowrap;
}

.work-rows {
  display: flex;
  flex-direction: column;
  gap: 5px;
  padding: 0;
  margin: 0;
  list-style: none;
}

.work-row {
  display: grid;
  grid-template-columns: minmax(90px, 168px) minmax(0, 1fr) 84px 40px;
  align-items: center;
  gap: var(--sp-3);
}

.work-name {
  overflow: hidden;
  color: var(--text-muted);
  font-size: var(--fs-sm);
  text-overflow: ellipsis;
  white-space: nowrap;
}

.work-min {
  color: var(--text-muted);
  font-size: var(--fs-2xs);
  font-variant-numeric: tabular-nums;
  text-align: right;
}

/* ------------------------------ 备份入口 ------------------------------ */

.backup-note {
  padding: var(--sp-4);
  background: var(--bg-subtle);
  border: 1px solid var(--hairline);
  border-radius: var(--radius);
}

.note-actions {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: var(--sp-3);
  margin-top: var(--sp-3);
}

.note-meta {
  color: var(--text-faint);
  font-size: var(--fs-2xs);
}

.warn-text {
  color: var(--warning);
}

/* -------------------------------- 响应式 ------------------------------- */

@media (max-width: 900px) {
  .range {
    margin-left: 0;
  }

  .proj,
  .work-row {
    grid-template-columns: minmax(76px, 120px) minmax(0, 1fr) 44px;
  }

  .proj-count,
  .work-pct {
    display: none;
  }
}

@media (max-width: 640px) {
  .head {
    align-items: flex-start;
    flex-direction: column;
    gap: var(--sp-2);
  }

  .ring-wrap {
    flex-direction: column;
    align-items: flex-start;
    gap: var(--sp-3);
  }

  .cards {
    grid-template-columns: repeat(auto-fill, minmax(120px, 1fr));
  }
}
</style>