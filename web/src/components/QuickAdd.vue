<script setup lang="ts">
/**
 * 标题快速创建。
 *
 * 只收一个标题，回车即建，建完清空并保持焦点，方便连续录入。
 * 不做「确认对话框」：收拾零散想法时打断一次就散了。
 * 其余字段用服务端默认值（收件箱、未开始、无计划），需要补细节
 * 时再打开详情——那一步才是低频的。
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
  } finally {
    busy.value = false
  }
}

defineExpose({ focus: () => (document.getElementById('quick-add') as HTMLInputElement | null)?.focus() })
</script>

<template>
  <div class="quick">
    <input
      id="quick-add"
      v-model="title"
      class="input"
      type="text"
      :placeholder="placeholder ?? '输入标题后回车新建…'"
      :disabled="busy"
      maxlength="500"
      autocomplete="off"
      @keydown.enter.prevent="submit"
    />
    <button class="btn" type="button" :disabled="busy || !title.trim()" @click="submit">
      添加
    </button>
  </div>
  <p v-if="err" class="alert alert-error">{{ err }}</p>
</template>

<style scoped>
.quick {
  display: flex;
  gap: 8px;
  margin-bottom: 14px;
}

.quick .input {
  flex: 1;
}

.quick .btn {
  flex: 0 0 auto;
  padding: 9px 18px;
}
</style>