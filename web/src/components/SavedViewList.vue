<script setup lang="ts">
/**
 * 保存视图列表。
 *
 * 点一项把它的条件整体套用为当前筛选；这也是「视图只存条件、
 * 不存结果」在界面上的体现——点开时查的是此刻的数据。
 */
import { nextTick, ref, watch } from 'vue'
import type { SavedView, ViewFilter } from '@/lib/types'
import { useViewsStore } from '@/stores/views'

defineProps<{
  activeId?: string
}>()

const emit = defineEmits<{
  (e: 'apply', filter: ViewFilter, id: string): void
}>()

const views = useViewsStore()
const renaming = ref('')
const newName = ref('')
const err = ref('')
const busy = ref(false)

/*
  autofocus 属性只在页面初次挂载时生效，给一个后来才插进 DOM 的输入框
  加 autofocus 是没用的。这里手动聚焦并全选，用户点「✎」后能直接改名。

  用容器上的 ref 再查询，而不是给 input 直接挂 ref：那个 input 在 v-for
  里面，Vue 会把它的模板 ref 收集成数组，`.value.focus()` 会静默失效。
*/
const root = ref<HTMLElement | null>(null)
watch(renaming, async (id) => {
  if (!id) return
  await nextTick()
  const el = root.value?.querySelector<HTMLInputElement>('form.rename input')
  el?.focus()
  el?.select()
})

async function rename(v: SavedView) {
  const name = newName.value.trim()
  if (!name || busy.value) {
    renaming.value = ''
    return
  }
  if (name === v.name) {
    renaming.value = ''
    return
  }
  busy.value = true
  try {
    await views.rename(v, name)
    err.value = ''
    renaming.value = ''
  } catch (e) {
    err.value = e instanceof Error ? e.message : '重命名失败'
  } finally {
    busy.value = false
  }
}

async function remove(v: SavedView) {
  if (!window.confirm(`删除视图「${v.name}」？只会删掉这组筛选条件，任务不受影响。`)) return
  try {
    await views.remove(v.id)
  } catch (e) {
    err.value = e instanceof Error ? e.message : '删除失败'
  }
}

function startRename(v: SavedView) {
  renaming.value = v.id
  newName.value = v.name
  err.value = ''
}

async function move(v: SavedView, delta: -1 | 1) {
  try {
    await views.move(v.id, delta)
  } catch (e) {
    err.value = e instanceof Error ? e.message : '调整顺序失败'
  }
}
</script>

<template>
  <section ref="root" class="views">
    <header class="views-head">
      <span class="eyebrow">保存的视图</span>
    </header>

    <p v-if="err" class="err">{{ err }}</p>

    <!--
      没有任何视图时不能整块藏起来：那样用户永远不知道有这个功能，
      也就不会去点「存为视图」。这里给一句说明替代。

      文案要短。左栏只有 164~184px，减去内边距剩约 140px，
      原来的「筛好条件后点「存为视图」，下次一键还原」在这里折成三行，
      把项目树那一段撑得很高；改成两个短句后正好两行。
    -->
    <p v-if="!views.items.length" class="empty">筛好条件，存为视图，下次一键还原。</p>

    <ul class="list">
      <li v-for="(v, i) in views.items" :key="v.id" class="item">
        <form v-if="renaming === v.id" class="rename" @submit.prevent="rename(v)">
          <input
            v-model="newName"
            class="input tiny"
            type="text"
            maxlength="60"
            aria-label="视图名称"
            @keydown.esc="renaming = ''"
          />
          <!--
            和「存为视图」同样的理由：只靠回车提交，鼠标 / 触屏用户改完
            名字没法确认，输入框还一直留在原地像卡住了。
          -->
          <button class="btn sm" type="submit" :disabled="busy || !newName.trim()">确定</button>
          <button class="btn btn-ghost sm" type="button" @click="renaming = ''">取消</button>
        </form>

        <button v-else class="name" type="button" :title="v.name" @click="emit('apply', v.filter, v.id)">
          <svg class="glyph" viewBox="0 0 13 13" width="12" height="12" aria-hidden="true">
            <path d="M2 3.4h9M2 6.5h9M2 9.6h5.4" />
          </svg>
          <span class="name-text">{{ v.name }}</span>
        </button>

        <span class="tools">
          <button class="mini" type="button" title="上移" aria-label="上移" :disabled="i === 0" @click="move(v, -1)">
            ↑
          </button>
          <button
            class="mini"
            type="button"
            title="下移"
            aria-label="下移"
            :disabled="i === views.items.length - 1"
            @click="move(v, 1)"
          >
            ↓
          </button>
          <button class="mini" type="button" title="重命名" aria-label="重命名" @click="startRename(v)">✎</button>
          <button class="mini" type="button" title="删除视图" aria-label="删除视图" @click="remove(v)">✕</button>
        </span>
      </li>
    </ul>
  </section>
</template>

<style scoped>
.views {
  display: flex;
  flex-direction: column;
  gap: 2px;
}

.views-head {
  padding: 0 10px;
  margin-bottom: var(--sp-2);
}

.list {
  display: flex;
  flex-direction: column;
  gap: 1px;
  margin: 0;
  padding: 0;
  list-style: none;
}

.item {
  display: flex;
  align-items: center;
  gap: 2px;
  padding: 0 4px 0 10px;
  border-radius: var(--radius-sm);
  transition: background-color var(--dur-fast) var(--ease);
}

.item:hover {
  background: hsl(220 14% 13% / 4%);
}

.name {
  display: flex;
  flex: 1;
  align-items: center;
  gap: 7px;
  overflow: hidden;
  padding: 6px 0;
  background: transparent;
  border: none;
  color: var(--text-muted);
  font-size: var(--fs-base);
  text-align: left;
}

.glyph {
  flex: 0 0 auto;
  color: var(--text-ghost);
  fill: none;
  stroke: currentColor;
  stroke-linecap: round;
  stroke-linejoin: round;
  stroke-width: 1.4;
  transition: color var(--dur-fast) var(--ease);
}

.name-text {
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.name:hover {
  color: var(--text);
}

.name:hover .glyph {
  color: var(--text-faint);
}

.tools {
  display: flex;
  gap: 1px;
  opacity: 0;
  transition: opacity var(--dur-fast) var(--ease);
}

.item:hover .tools,
.item:focus-within .tools {
  opacity: 1;
}

.mini {
  padding: 0 4px;
  background: transparent;
  border: none;
  border-radius: var(--radius-xs);
  color: var(--text-faint);
  font-size: var(--fs-xs);
  line-height: 18px;
  transition:
    background-color var(--dur-fast) var(--ease),
    color var(--dur-fast) var(--ease);
}

.mini:hover:not(:disabled) {
  background: var(--bg-elevated);
  color: var(--text);
}

.mini:disabled {
  opacity: 0.28;
  cursor: default;
}

.rename {
  display: flex;
  flex: 1;
  align-items: center;
  gap: 3px;
  padding: 2px 0;
}

.rename .tiny {
  flex: 1;
  min-width: 0;
}

.tiny {
  padding: 5px 7px;
  font-size: var(--fs-sm);
}

.err {
  margin: 0 10px var(--sp-1);
  color: var(--danger);
  font-size: var(--fs-xs);
}

.empty {
  margin: 0;
  padding: 0 10px;
  color: var(--text-ghost);
  font-size: var(--fs-xs);
  line-height: 1.55;
}
</style>