<script setup lang="ts">
/**
 * 项目树的一个节点，递归渲染子项目。
 *
 * 只在悬停/选中时才浮出动作按钮，但触屏设备永远没有 hover——所以用
 * @media (hover: none) 常驻显示，否则手机端建不了子项目、也改不了名。
 *
 * 改名走就地编辑而不是弹框：项目名短、改的是文本本身，弹一个模态框
 * 让人「进去改、再出来」比直接就地改多两次交互，而且会挡住下半屏的
 * 项目树——正在改多个项目名时尤其明显。
 */
import { computed, nextTick, ref } from 'vue'
import { api } from '@/lib/api'
import type { ProjectNode } from '@/lib/types'

const props = defineProps<{
  node: ProjectNode
  activeId?: string
  depth: number
}>()

const emit = defineEmits<{
  (e: 'select', id: string): void
  (e: 'add-child', parentId: string): void
  (e: 'changed'): void
}>()

const collapsed = ref(false)
const hasChildren = computed(() => Boolean(props.node.children?.length))
const on = computed(() => props.activeId === props.node.id)

/* 收件箱是系统内置项目，改名会让「新任务默认落这里」这条找不到落点，
   后端也会拒绝。留一个恒为 false 的分支比在模板里到处写 !isInbox 好读。 */
const canRename = computed(() => !props.node.isInbox)

const renaming = ref(false)
const draft = ref('')
const saving = ref(false)
const err = ref('')
const inputEl = ref<HTMLInputElement | null>(null)

function toggleCollapse(e: MouseEvent) {
  e.stopPropagation()
  collapsed.value = !collapsed.value
}

async function startRename() {
  if (!canRename.value) return
  draft.value = props.node.name
  err.value = ''
  renaming.value = true
  // 等输入框真的挂上再聚焦、全选：用户开始改名时十有八九是要整个换掉，
  // 预选中可以省掉一次「先按 Ctrl+A」。
  await nextTick()
  inputEl.value?.focus()
  inputEl.value?.select()
}

function cancelRename() {
  renaming.value = false
  draft.value = ''
  err.value = ''
}

async function commitRename() {
  if (saving.value) return
  const name = draft.value.trim()
  // 没改、或只改了首尾空格，直接收起来，不发请求。
  if (!name || name === props.node.name) {
    cancelRename()
    return
  }

  saving.value = true
  err.value = ''
  try {
    /*
     * PATCH 要求带 version：这是乐观并发，两个标签页同时改同一个项目时
     * 后提交的那个会拿到 409 而不是静默覆盖对方的改名。
     * version 用节点的当前值——它来自最近一次 loadProjects。
     */
    await api.patch(`/api/v1/projects/${props.node.id}`, {
      name,
      version: props.node.version,
    })
    renaming.value = false
    emit('changed')
  } catch (e) {
    // 改名失败时**留在编辑态**并显示原因：退出去等于把用户刚敲的字吃掉。
    err.value = e instanceof Error ? e.message : '改名失败'
  } finally {
    saving.value = false
  }
}
</script>

<template>
  <li>
    <div
      class="node"
      :class="{ on, renaming }"
      :style="{ paddingLeft: `${6 + depth * 13}px` }"
    >
      <button
        v-if="hasChildren"
        class="twist"
        type="button"
        :aria-label="collapsed ? '展开子项目' : '收起子项目'"
        :aria-expanded="!collapsed"
        @click="toggleCollapse"
      >
        <svg viewBox="0 0 10 10" width="9" height="9" aria-hidden="true" :class="{ fold: collapsed }">
          <path d="M2.4 3.6L5 6.4l2.6-2.8" />
        </svg>
      </button>
      <span v-else class="twist placeholder" aria-hidden="true" />

      <!--
        改名状态下用输入框替换掉名字按钮，位置宽度都不变。
        双击名字也能进改名——这是列表类界面里改名的通用手势，
        不用先找到那个只在 hover 时出现的铅笔。
      -->
      <input
        v-if="renaming"
        ref="inputEl"
        v-model="draft"
        class="rename"
        type="text"
        maxlength="100"
        aria-label="项目名称"
        :disabled="saving"
        @keydown.enter.prevent="commitRename"
        @keydown.esc.prevent="cancelRename"
        @blur="commitRename"
      />
      <button
        v-else
        class="name"
        type="button"
        :title="node.name"
        @click="emit('select', node.id)"
        @dblclick="startRename"
      >
        {{ node.name }}
      </button>

      <button
        v-if="canRename && !renaming"
        class="act rename-btn"
        type="button"
        title="重命名"
        aria-label="重命名项目"
        @click.stop="startRename"
      >
        <svg viewBox="0 0 12 12" width="11" height="11" aria-hidden="true">
          <path d="M8.4 1.9l1.7 1.7L4.4 9.3l-2.5.5.5-2.5L8.4 1.9z" />
        </svg>
      </button>

      <button
        v-if="!node.isInbox && depth < 2"
        class="act add"
        type="button"
        title="在下面新建子项目"
        aria-label="新建子项目"
        @click="emit('add-child', node.id)"
      >
        <svg viewBox="0 0 12 12" width="11" height="11" aria-hidden="true">
          <path d="M6 2.6v6.8M2.6 6h6.8" />
        </svg>
      </button>
    </div>

    <p v-if="err" class="err">{{ err }}</p>

    <Transition name="fold">
      <ul v-if="hasChildren && !collapsed" class="children">
        <ProjectTreeItem
          v-for="c in node.children"
          :key="c.id"
          :node="c"
          :active-id="activeId"
          :depth="depth + 1"
          @select="(id) => emit('select', id)"
          @add-child="(id) => emit('add-child', id)"
          @changed="emit('changed')"
        />
      </ul>
    </Transition>
  </li>
</template>

<style scoped>
.node {
  display: flex;
  align-items: center;
  gap: 4px;
  padding-right: 4px;
  border-radius: var(--radius-sm);
  transition: background-color var(--dur-fast) var(--ease);
}

.node:hover {
  background: hsl(220 14% 13% / 4%);
}

.node.on {
  background: var(--bg-elevated);
  box-shadow: var(--shadow-xs);
}

.node.on .name {
  color: var(--accent);
  font-weight: 550;
}

.twist {
  display: grid;
  flex: 0 0 auto;
  place-items: center;
  width: 16px;
  height: 16px;
  padding: 0;
  background: transparent;
  border: none;
  border-radius: var(--radius-xs);
  color: var(--text-ghost);
}

.twist svg {
  fill: none;
  stroke: currentColor;
  stroke-linecap: round;
  stroke-linejoin: round;
  stroke-width: 1.5;
  transition: transform var(--dur-fast) var(--ease);
}

/* 折叠时箭头转 -90°，与子项的展开收起是同一个动作 */
.twist svg.fold {
  transform: rotate(-90deg);
}

.twist:hover {
  background: hsl(220 14% 13% / 6%);
  color: var(--text);
}

.twist.placeholder {
  display: inline-block;
}

.name {
  flex: 1;
  overflow: hidden;
  padding: 6px 0;
  background: transparent;
  border: none;
  color: var(--text-muted);
  font-size: var(--fs-base);
  text-align: left;
  text-overflow: ellipsis;
  white-space: nowrap;
  transition: color var(--dur-fast) var(--ease);
}

.name:hover {
  color: var(--text);
}

/* 就地改名的输入框。与 .name 同字号同高度，切换时行不会跳动。
   去掉描边只留一层极淡的底：这一行本来就是文字，突然出现一个标准
   输入框的方框会让整棵树抖一下。 */
.rename {
  flex: 1;
  min-width: 0;
  padding: 6px 4px;
  background: var(--bg-elevated);
  border: none;
  border-radius: var(--radius-xs);
  box-shadow: inset 0 0 0 1px var(--accent);
  color: var(--text);
  font-family: inherit;
  font-size: var(--fs-base);
  line-height: inherit;
}

.rename:focus {
  outline: none;
}

.node.renaming {
  background: hsl(220 14% 13% / 4%);
}

.err {
  margin: 2px 0 4px;
  padding-left: 22px;
  color: var(--danger);
  font-size: var(--fs-xs);
}

.act {
  display: grid;
  flex: 0 0 auto;
  place-items: center;
  width: 18px;
  height: 18px;
  padding: 0;
  background: transparent;
  border: none;
  border-radius: var(--radius-xs);
  color: var(--text-ghost);
  opacity: 0;
  transition:
    opacity var(--dur-fast) var(--ease),
    color var(--dur-fast) var(--ease),
    transform var(--dur) var(--ease-spring);
}

.act svg {
  fill: none;
  stroke: currentColor;
  stroke-linecap: round;
  stroke-linejoin: round;
  stroke-width: 1.6;
}

.node:hover .act,
.act:focus-visible {
  opacity: 1;
}

.rename-btn:hover {
  color: var(--accent);
}

.add:hover {
  color: var(--accent);
  transform: rotate(90deg);
}

/* 触屏没有 hover，按钮必须常驻 */
@media (hover: none) {
  .act {
    opacity: 0.55;
  }
}

.children {
  margin: 0;
  padding: 0;
  list-style: none;
}

/* 子项用一条极细的竖线串起来（靠左边框），层级关系一眼可见，
   也不需要再加深缩 */
.children {
  margin-left: 12px;
  padding-left: 2px;
  border-left: 1px solid var(--hairline);
}

.fold-enter-active,
.fold-leave-active {
  overflow: hidden;
  transition:
    opacity var(--dur-fast) var(--ease),
    transform var(--dur-fast) var(--ease);
}

.fold-enter-from,
.fold-leave-to {
  opacity: 0;
  transform: translateY(-3px);
}
</style>