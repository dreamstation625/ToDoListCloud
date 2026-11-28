<script setup lang="ts">
/**
 * 筛选面板。
 *
 * 条件变化即触发查询，没有「应用」按钮：多一次点击就多一次
 * 「改了条件却看到旧结果」的困惑。搜索框单独防抖，其余立即生效。
 *
 * 视觉上做成一条「工具条」而不是一个表单块：搜索带内嵌放大镜，
 * 排序两个下拉刻意做成无边框的幽灵样式——它们是低频操作，
 * 不该和搜索框争夺注意力。
 */
import { ref, watch } from 'vue'
import { SORT_OPTIONS, STATUS_LABEL, type TaskStatus, type ViewFilter } from '@/lib/types'

const props = defineProps<{
  modelValue: ViewFilter
  total: number
  loading?: boolean
}>()

const emit = defineEmits<{
  (e: 'update:modelValue', v: ViewFilter): void
  (e: 'save'): void
}>()

const search = ref(props.modelValue.search ?? '')
let timer: number | undefined

// 搜索防抖 250ms：每敲一个字就发一次请求，在 5 万条样本上
// 会明显拖慢输入响应。
watch(search, (v) => {
  window.clearTimeout(timer)
  timer = window.setTimeout(() => {
    emit('update:modelValue', { ...props.modelValue, search: v.trim() })
  }, 250)
})

// 外部条件被重置时同步回输入框，否则框里还留着旧关键字。
watch(
  () => props.modelValue.search,
  (v) => {
    if ((v ?? '') !== search.value) search.value = v ?? ''
  },
)

const statuses: TaskStatus[] = ['not_started', 'in_progress', 'completed', 'canceled']

function toggleStatus(st: TaskStatus) {
  const cur = new Set(props.modelValue.status ?? [])
  if (cur.has(st)) cur.delete(st)
  else cur.add(st)
  const next = [...cur]
  emit('update:modelValue', {
    ...props.modelValue,
    status: next.length ? next : undefined,
  })
}

function setOverdue(on: boolean) {
  emit('update:modelValue', { ...props.modelValue, overdue: on || undefined })
}

function setSort(v: string) {
  emit('update:modelValue', { ...props.modelValue, sort: v || undefined })
}

function setOrder(desc: boolean) {
  emit('update:modelValue', { ...props.modelValue, orderDesc: desc || undefined })
}

function hasActive(): boolean {
  const f = props.modelValue
  return Boolean(
    f.search ||
      f.status?.length ||
      f.labels?.length ||
      f.overdue ||
      f.priority !== undefined ||
      f.from ||
      f.to,
  )
}
</script>

<template>
  <div class="filters">
    <div class="bar">
      <label class="search">
        <svg class="search-icon" viewBox="0 0 16 16" width="14" height="14" aria-hidden="true">
          <circle cx="7.1" cy="7.1" r="4.4" />
          <path d="M10.5 10.5l3 3" />
        </svg>
        <input v-model="search" class="input bare" type="search" placeholder="搜索标题与正文" aria-label="搜索" />
      </label>

      <div class="sorters">
        <select
          class="ghost-select"
          :value="modelValue.sort ?? ''"
          aria-label="排序字段"
          @change="setSort(($event.target as HTMLSelectElement).value)"
        >
          <option v-for="o in SORT_OPTIONS" :key="o.value" :value="o.value">{{ o.label }}</option>
        </select>

        <button
          class="order"
          type="button"
          :title="modelValue.orderDesc ? '当前降序，点击改升序' : '当前升序，点击改降序'"
          :aria-label="modelValue.orderDesc ? '改为升序' : '改为降序'"
          @click="setOrder(!modelValue.orderDesc)"
        >
          <svg viewBox="0 0 14 14" width="12" height="12" aria-hidden="true" :class="{ flip: modelValue.orderDesc }">
            <path d="M7 11.4V2.9M3.4 6.4L7 2.7l3.6 3.7" />
          </svg>
        </button>
      </div>
    </div>

    <div class="chips">
      <span class="count" aria-live="polite">
        <template v-if="loading">加载中…</template>
        <template v-else-if="hasActive()">筛出 <strong>{{ total }}</strong> 条</template>
        <template v-else>共 <strong>{{ total }}</strong> 条</template>
      </span>

      <!--
        胶囊包一层以便窄屏横滚。桌面端这层是纯 display: contents，
        不参与布局，间距照旧由 .chips 管。
      -->
      <div class="chip-row">
        <button
          v-for="st in statuses"
          :key="st"
          class="chip"
          type="button"
          :class="{ on: modelValue.status?.includes(st) }"
          :aria-pressed="Boolean(modelValue.status?.includes(st))"
          @click="toggleStatus(st)"
        >
          {{ STATUS_LABEL[st] }}
        </button>

        <span class="divider" aria-hidden="true" />

        <button
          class="chip"
          type="button"
          :class="{ on: modelValue.overdue }"
          :aria-pressed="Boolean(modelValue.overdue)"
          @click="setOverdue(!modelValue.overdue)"
        >
          仅逾期
        </button>

        <button class="chip ghost" type="button" @click="emit('save')">存为视图</button>
      </div>

      <span class="spacer" />
    </div>
  </div>
</template>

<style scoped>
.filters {
  display: flex;
  flex-direction: column;
  gap: 10px;
  margin-bottom: var(--sp-5);
}

.bar {
  display: flex;
  align-items: center;
  gap: var(--sp-3);
  padding: 0 12px;
  background: var(--bg-elevated);
  border: 1px solid var(--border);
  border-radius: var(--radius);
  box-shadow: var(--shadow-xs);
  transition:
    border-color var(--dur-fast) var(--ease),
    box-shadow var(--dur) var(--ease);
}

.bar:focus-within {
  border-color: var(--accent);
  box-shadow:
    0 0 0 3px var(--accent-ring),
    var(--shadow-sm);
}

/* ---- 搜索 ---- */

.search {
  display: flex;
  flex: 1;
  align-items: center;
  gap: 7px;
  min-width: 0;
}

.search-icon {
  flex: 0 0 auto;
  color: var(--text-ghost);
  fill: none;
  stroke: currentColor;
  stroke-linecap: round;
  stroke-linejoin: round;
  stroke-width: 1.5;
  transition: color var(--dur-fast) var(--ease);
}

.bar:focus-within .search-icon {
  color: var(--accent);
}

.input.bare {
  flex: 1;
  padding: 9px 0;
  background: transparent;
  border: none;
  border-radius: 0;
}

.input.bare:hover:not(:disabled):not(:focus) {
  border: none;
}

.input.bare:focus {
  border: none;
  box-shadow: none;
}

/* 去掉 type=search 在 WebKit 下的原生清除按钮，它的造型与整体不搭 */
.input.bare::-webkit-search-cancel-button {
  appearance: none;
}

/* ---- 排序 ---- */

.sorters {
  display: flex;
  flex: 0 0 auto;
  align-items: center;
  gap: 2px;
}

/* 幽灵下拉：无边框无底色，看起来就是一行文字带个箭头。
   排序是低频操作，不值得占用一条视觉边界。 */
.ghost-select {
  padding: 5px 4px;
  background: transparent;
  border: none;
  border-radius: var(--radius-xs);
  color: var(--text-faint);
  font-size: var(--fs-sm);
  cursor: pointer;
  transition: color var(--dur-fast) var(--ease);
}

.ghost-select:hover {
  color: var(--text);
}

.order {
  display: grid;
  place-items: center;
  width: 22px;
  height: 22px;
  padding: 0;
  background: transparent;
  border: none;
  border-radius: var(--radius-xs);
  color: var(--text-ghost);
  transition:
    color var(--dur-fast) var(--ease),
    background-color var(--dur-fast) var(--ease);
}

.order svg {
  fill: none;
  stroke: currentColor;
  stroke-linecap: round;
  stroke-linejoin: round;
  stroke-width: 1.5;
  transition: transform var(--dur) var(--ease-spring);
}

.order svg.flip {
  transform: rotate(180deg);
}

.order:hover {
  background: var(--bg-subtle);
  color: var(--text);
}

/* ---- 胶囊行 ---- */

.chips {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 6px;
}

/* 桌面端这层不参与布局，胶囊直接排进 .chips 的 flex 流里，
   视觉与包一层之前完全一致。 */
.chip-row {
  display: contents;
}

.chip {
  padding: 4px 11px;
  background: transparent;
  border: 1px solid var(--border);
  border-radius: var(--radius-full);
  color: var(--text-muted);
  font-size: var(--fs-sm);
  transition:
    background-color var(--dur-fast) var(--ease),
    border-color var(--dur-fast) var(--ease),
    color var(--dur-fast) var(--ease),
    transform var(--dur-fast) var(--ease);
}

.chip:hover {
  border-color: var(--border-strong);
  color: var(--text);
}

.chip:active {
  transform: scale(0.96);
}

.chip.on {
  background: var(--accent-soft);
  border-color: var(--accent);
  color: var(--accent);
  font-weight: 550;
}

/* 「存为视图」不是筛选条件，用虚线框区分开，避免被误认为可选项 */
.chip.ghost {
  border-style: dashed;
  color: var(--text-faint);
}

.chip.ghost:hover {
  border-color: var(--accent);
  color: var(--accent);
}

.divider {
  width: 1px;
  height: 16px;
  margin: 0 3px;
  background: var(--border);
}

.spacer {
  flex: 1;
}

.count {
  color: var(--text-faint);
  font-size: var(--fs-sm);
  white-space: nowrap;
}

.count strong {
  color: var(--text);
  font-weight: 600;
}

@media (max-width: 640px) {
  .bar {
    padding: 0 10px;
  }

  .ghost-select {
    max-width: 70px;
  }

  /* 手机上「共 N 条」放到筛选胶囊上方，不跟胶囊抢横向空间。
     原来的做法是让胶囊横滚、计数靠右——结果计数被挤出视口，
     用户完全看不到。 */
  .chips {
    display: grid;
    grid-template-columns: minmax(0, 1fr);
    gap: 6px;
    padding-bottom: 2px;
  }

  .count {
    margin-bottom: 2px;
  }

  .chip-row {
    display: flex;
    gap: 6px;
    overflow-x: auto;
    scrollbar-width: none;
  }

  .chip-row::-webkit-scrollbar {
    display: none;
  }

  .chip {
    flex: 0 0 auto;
  }

  .spacer,
  .divider {
    display: none;
  }
}
</style>