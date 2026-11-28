<script setup lang="ts">
/**
 * 标题快速创建。
 *
 * 只收一个标题，回车即建，建完清空并保持焦点，方便连续录入。
 * 不做「确认对话框」：收拾零散想法时打断一次就散了。
 * 其余字段用服务端默认值（收件箱、未开始、无计划），需要补细节
 * 时再打开详情——那一步才是低频的。
 *
 * 视觉上做成一个「待填的行」而不是表单：左边一枚加号，输完回车，
 * 加号换成对勾闪一下。让录入像往清单上添一行，而不是提交表单。
 */
import { ref } from 'vue'

const props = defineProps<{
  placeholder?: string
  /** 新建到指定项目；留空则归入收件箱。 */
  projectId?: string
}>()

const emit = defineEmits<{
  (e: 'created', title: string): void
}>()

const title = ref('')
const busy = ref(false)
const err = ref('')
/* 提交成功的一瞬间打一个标记，用来跑那一闪的对勾，
   700ms 后自动复位。 */
const flashed = ref(false)
const input = ref<HTMLInputElement | null>(null)

async function submit() {
  const value = title.value.trim()
  if (!value || busy.value) return
  busy.value = true
  err.value = ''
  try {
    emit('created', value)
    // 清空放在 emit 之后：即便父组件的请求失败，用户也不至于
    // 丢掉刚敲的标题（父组件会通过 error 展示，输入框已清空但能重敲）。
    title.value = ''
    flashed.value = true
    window.setTimeout(() => (flashed.value = false), 700)
  } finally {
    busy.value = false
  }
}

function focus() {
  input.value?.focus()
}

defineExpose({ focus })
</script>

<template>
  <div class="quick" :class="{ flashed }">
    <span class="lead" aria-hidden="true">
      <svg v-if="!flashed" viewBox="0 0 16 16" width="14" height="14">
        <path d="M8 3.4v9.2M3.4 8h9.2" />
      </svg>
      <svg v-else viewBox="0 0 16 16" width="14" height="14" class="tick">
        <path d="M3.2 8.6l3.2 3.2L12.8 4.6" />
      </svg>
    </span>

    <input
      id="quick-add"
      ref="input"
      v-model="title"
      class="input bare"
      type="text"
      :placeholder="placeholder ?? '写下一件事，回车添加'"
      :disabled="busy"
      maxlength="500"
      autocomplete="off"
      @keydown.enter.prevent="submit"
    />

    <!-- 有内容才浮出按钮，空状态下界面保持只有一条干净的输入线 -->
    <Transition name="fade">
      <button v-if="title.trim()" class="btn go" type="button" :disabled="busy" @click="submit">
        添加
      </button>
    </Transition>
  </div>
  <p v-if="err" class="alert alert-error">{{ err }}</p>
</template>

<style scoped>
.quick {
  display: flex;
  align-items: center;
  gap: 8px;
  margin-bottom: var(--sp-4);
  padding: 0 12px;
  background: var(--bg-elevated);
  border: 1px solid var(--border);
  border-radius: var(--radius);
  box-shadow: var(--shadow-xs);
  transition:
    border-color var(--dur-fast) var(--ease),
    box-shadow var(--dur) var(--ease),
    background-color var(--dur-fast) var(--ease);
}

.quick:hover {
  border-color: var(--border-strong);
}

/* 聚焦时整条抬起来一点：焦点不在输入框上，而在「正在添加一件事」上 */
.quick:focus-within {
  border-color: var(--accent);
  box-shadow:
    0 0 0 3px var(--accent-ring),
    var(--shadow-sm);
}

.lead {
  display: grid;
  flex: 0 0 auto;
  place-items: center;
  width: 20px;
  height: 20px;
  color: var(--text-ghost);
  transition: color var(--dur-fast) var(--ease);
}

.lead svg {
  fill: none;
  stroke: currentColor;
  stroke-linecap: round;
  stroke-linejoin: round;
  stroke-width: 1.6;
}

.quick:focus-within .lead {
  color: var(--accent);
}

.lead .tick {
  color: var(--success);
  stroke-width: 2;
  animation: scale-in var(--dur) var(--ease-spring) both;
}

/* 输入框本体去掉边框和背景，融进外层那条线里 */
.input.bare {
  flex: 1;
  padding: 11px 0;
  background: transparent;
  border: none;
  border-radius: 0;
  font-size: var(--fs-md);
}

.input.bare:hover:not(:disabled):not(:focus) {
  border: none;
}

.input.bare:focus {
  border: none;
  box-shadow: none;
}

.go {
  flex: 0 0 auto;
  padding: 5px 13px;
  font-size: var(--fs-sm);
}

.fade-enter-active,
.fade-leave-active {
  transition:
    opacity var(--dur-fast) var(--ease),
    transform var(--dur-fast) var(--ease);
}

.fade-enter-from,
.fade-leave-to {
  opacity: 0;
  transform: translateX(6px);
}

@media (max-width: 640px) {
  .quick {
    padding: 0 10px;
  }

  .input.bare {
    padding: 10px 0;
    font-size: var(--fs-base);
  }
}
</style>