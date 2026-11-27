<script setup lang="ts">
/**
 * 我的一天。
 *
 * 三组内容分开渲染而不是混成一张列表：这三条来源的「为什么出现」
 * 完全不同（今天计划、已逾期、我手动挑的），混在一起后用户
 * 无法判断某条是不是该今天做。分组标题就是这个解释。
 */
import { computed, onMounted, ref } from 'vue'
import { RouterLink } from 'vue-router'
import AppShell from '@/components/AppShell.vue'
import QuickAdd from '@/components/QuickAdd.vue'
import TaskRow from '@/components/TaskRow.vue'
import { formatLocalDate } from '@/lib/datetime'
import type { MyDayItem, MyDaySource, Task } from '@/lib/types'
import { useMyDayStore } from '@/stores/myday'
import { useWorkbenchStore } from '@/stores/workbench'

const myday = useMyDayStore()
const wb = useWorkbenchStore()

const carried = ref<MyDayItem[]>([])
const carriedBusy = ref(false)
const err = ref('')

onMounted(async () => {
  await Promise.all([wb.loadProjects(), myday.load()])
  syncCarried()
})

function syncCarried() {
  carried.value = myday.data?.carriedOver ?? []
}

/** 按来源分组，一条任务可能同时命中多组，按优先级只归一组。 */
const groups = computed(() => {
  const items = myday.data?.items ?? []
  const scheduled = items.filter((i) => i.sources.includes('scheduled') && !i.overdue)
  const overdue = items.filter((i) => i.sources.includes('overdue'))
  const picked = items.filter((i) => i.picked && !i.sources.includes('scheduled') && !i.overdue)
  return { scheduled, overdue, picked }
})

const labelOf: Record<MyDaySource, string> = {
  scheduled: '今天计划',
  overdue: '已逾期',
  event: '今日日程',
  picked: '手动加入',
}

const dateText = computed(() =>
  myday.data?.date ? formatLocalDate(myday.data.date, true) : '',
)

async function onCreated(title: string) {
  try {
    const t = await wb.quickCreate(title)
    // 新建后顺手加进今天，否则用户会去「全部任务」里找它。
    await myday.pick(t, myday.data?.date)
    syncCarried()
  } catch (e) {
    err.value = e instanceof Error ? e.message : '新建失败'
  }
}

async function complete(t: Task) {
  try {
    await myday.complete(t)
    syncCarried()
  } catch (e) {
    err.value = e instanceof Error ? e.message : '标记完成失败'
  }
}

async function reopen(t: Task) {
  try {
    const { api } = await import('@/lib/api')
    await api.post(`/api/v1/tasks/${t.id}/reopen`)
    await myday.load(myday.data?.date)
    syncCarried()
  } catch (e) {
    err.value = e instanceof Error ? e.message : '重新打开失败'
  }
}

async function remove(t: Task) {
  try {
    await myday.unpick(t, myday.data?.date)
    syncCarried()
  } catch (e) {
    err.value = e instanceof Error ? e.message : '移出失败'
  }
}

/** 「今天不做」：当天压制，次日自然恢复。 */
async function dismiss(t: Task) {
  try {
    await myday.dismiss(t, myday.data?.date)
    syncCarried()
  } catch (e) {
    err.value = e instanceof Error ? e.message : '操作失败'
  }
}

/** 把昨天没做完的搬过来。只搬用户勾选的。 */
async function carryOver(ids: string[]) {
  if (!myday.data?.date || carriedBusy.value) return
  carriedBusy.value = true
  try {
    const d = new Date(myday.data.date + 'T00:00:00')
    d.setDate(d.getDate() - 1)
    const from = d.toISOString().slice(0, 10)
    await myday.carryOver(from, myday.data.date, ids)
    carried.value = []
  } catch (e) {
    err.value = e instanceof Error ? e.message : '搬迁失败'
  } finally {
    carriedBusy.value = false
  }
}

function dismissCarried() {
  // 忽略：任务留在原项目，一条都不会丢。
  carried.value = []
  myday.carryOverDismissed = true
}
</script>

<template>
  <AppShell>
    <header class="head">
      <div>
        <h1>我的一天</h1>
        <p v-if="dateText" class="sub">{{ dateText }}</p>
      </div>
    </header>

    <p v-if="err" class="alert alert-error">{{ err }}</p>
    <p v-if="myday.error" class="alert alert-error">{{ myday.error }}</p>

    <QuickAdd placeholder="往今天加一条…" @created="onCreated" />

    <!-- 跨日提示：昨天手动加入且仍未完成的，问一次要不要搬过来 -->
    <section v-if="carried.length" class="carried">
      <div class="carried-head">
        <strong>昨天有 {{ carried.length }} 条没做完</strong>
        <span class="dim">要搬过来吗？不搬的会留在原项目，不会丢。</span>
      </div>
      <ul class="carried-list">
        <li v-for="c in carried" :key="c.id">{{ c.title }}</li>
      </ul>
      <div class="carried-actions">
        <button
          class="btn"
          type="button"
          :disabled="carriedBusy"
          @click="carryOver(carried.map((c) => c.id))"
        >
          全部搬过来
        </button>
        <button class="btn btn-ghost" type="button" :disabled="carriedBusy" @click="dismissCarried">
          忽略
        </button>
      </div>
    </section>

    <p v-if="myday.loading && !myday.data" class="dim pad">加载中…</p>

    <section v-if="groups.overdue.length" class="group">
      <h2 class="group-title">
        已逾期 {{ groups.overdue.length }}
        <RouterLink
          v-if="myday.data?.hasMoreOverdue"
          class="more-link"
          :to="'/tasks?overdue=true'"
        >
          查看全部 {{ myday.data.overdueTotal }} 条
        </RouterLink>
      </h2>
      <TaskRow
        v-for="t in groups.overdue"
        :key="t.id"
        :task="t"
        :badge="labelOf.overdue"
        show-project
        @complete="complete"
        @reopen="reopen"
        @remove="dismiss"
      />
    </section>

    <section v-if="groups.scheduled.length" class="group">
      <h2 class="group-title">今天计划 {{ groups.scheduled.length }}</h2>
      <TaskRow
        v-for="t in groups.scheduled"
        :key="t.id"
        :task="t"
        :badge="labelOf.scheduled"
        show-project
        @complete="complete"
        @reopen="reopen"
        @remove="dismiss"
      />
    </section>

    <section v-if="groups.picked.length" class="group">
      <h2 class="group-title">手动加入 {{ groups.picked.length }}</h2>
      <TaskRow
        v-for="t in groups.picked"
        :key="t.id"
        :task="t"
        pointed
        picked
        show-project
        @complete="complete"
        @reopen="reopen"
        @remove="remove"
      />
    </section>

    <div v-if="myday.data && !myday.data.items.length && !carried.length" class="empty">
      <p>今天没有安排。</p>
      <p class="dim">上面输入标题，或者在项目里挑几条加进来。</p>
      <RouterLink class="btn btn-ghost" to="/tasks">去任务列表挑</RouterLink>
    </div>
  </AppShell>
</template>

<style scoped>
.head {
  display: flex;
  align-items: flex-end;
  justify-content: space-between;
  margin-bottom: 16px;
}

h1 {
  margin: 0;
  font-size: 22px;
  font-weight: 600;
  letter-spacing: -0.02em;
}

.sub {
  margin: 2px 0 0;
  color: var(--text-faint);
  font-size: 13px;
}

.carried {
  margin-bottom: 18px;
  padding: 14px 16px;
  background: var(--bg-subtle);
  border: 1px solid var(--border);
  border-radius: var(--radius);
}

.carried-head {
  display: flex;
  flex-wrap: wrap;
  gap: 8px;
  align-items: baseline;
  margin-bottom: 8px;
}

.dim {
  color: var(--text-muted);
  font-size: 13px;
}

.carried-list {
  max-height: 140px;
  margin: 0 0 10px;
  padding-left: 18px;
  overflow-y: auto;
  color: var(--text-muted);
  font-size: 13.5px;
}

.carried-actions {
  display: flex;
  gap: 8px;
}

.group {
  margin-bottom: 20px;
}

.group-title {
  display: flex;
  align-items: baseline;
  justify-content: space-between;
  margin: 0 0 4px;
  padding: 0 10px;
  color: var(--text-faint);
  font-size: 12px;
  font-weight: 500;
}

.more-link {
  font-size: 12px;
}

.empty {
  padding: 40px 0;
  color: var(--text-muted);
  text-align: center;
}

.empty .dim {
  margin-bottom: 14px;
  color: var(--text-faint);
  font-size: 13px;
}

.pad {
  padding: 20px 10px;
}
</style>