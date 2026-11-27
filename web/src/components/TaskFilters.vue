<script setup lang="ts">
/**
 * 筛选面板。
 *
 * 条件变化即触发查询，没有「应用」按钮：多一次点击就多一次
 * 「改了条件却看到旧结果」的困惑。搜索框单独防抖，其余立即生效。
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
    <div class="line">
      <input
        v-model="search"
        class="input search"
        type="search"
        placeholder="搜索标题与正文…"
        aria-label="搜索"
      />

      <select
        class="input compact"
        :value="modelValue.sort ?? ''"
        aria-label="排序字段"
        @change="setSort(($event.target as HTMLSelectElement).value)"
      >
        <option v-for="o in SORT_OPTIONS" :key="o.value" :value="o.value">{{ o.label }}</option>
      </select>

      <select
        class="input compact"
        :value="modelValue.orderDesc ? 'desc' : 'asc'"
        aria-label="排序方向"
        @change="setOrder(($event.target as HTMLSelectElement).value === 'desc')"
      >
        <option value="asc">升序</option>
        <option value="desc">降序</option>
      </select>
    </div>

    <div class="line">
      <button
        v-for="st in statuses"
        :key="st"
        class="chip"
        type="button"
        :class="{ on: modelValue.status?.includes(st) }"
        @click="toggleStatus(st)"
      >
        {{ STATUS_LABEL[st] }}
      </button>

      <button class="chip" type="button" :class="{ on: modelValue.overdue }" @click="setOverdue(!modelValue.overdue)">
        仅逾期
      </button>

      <button class="chip" type="button" @click="emit('save')">存为视图</button>

      <span class="spacer" />

      <span class="count">
        <template v-if="loading">加载中…</template>
        <template v-else-if="hasActive()">筛出 {{ total }} 条</template>
        <template v-else>共 {{ total }} 条</template>
      </span>
    </div>
  </div>
</template>

<style scoped>
.filters {
  display: flex;
  flex-direction: column;
  gap: 10px;
  margin-bottom: 16px;
}

.line {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 8px;
}

.search {
  flex: 1 1 220px;
  min-width: 160px;
}

.compact {
  flex: 0 0 auto;
  width: auto;
  padding: 8px 10px;
  font-size: 13px;
}

.chip {
  padding: 5px 11px;
  background: var(--bg);
  border: 1px solid var(--border);
  border-radius: 999px;
  color: var(--text-muted);
  font-size: 12.5px;
}

.chip:hover {
  border-color: var(--border-strong);
  color: var(--text);
}

.chip.on {
  background: var(--accent-soft);
  border-color: var(--accent);
  color: var(--accent);
}

.spacer {
  flex: 1;
}

.count {
  color: var(--text-faint);
  font-size: 12.5px;
}
</style>