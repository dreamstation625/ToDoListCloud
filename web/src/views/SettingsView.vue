<script setup lang="ts">
import { ref } from 'vue'
import AppShell from '@/components/AppShell.vue'
import { applyTheme, useAuthStore, type Theme } from '@/stores/auth'
import { ApiError } from '@/lib/api'

const auth = useAuthStore()
const saving = ref(false)
const message = ref('')
const error = ref('')

const themes: { value: Theme; label: string }[] = [
  { value: 'system', label: '跟随系统' },
  { value: 'light', label: '浅色' },
  { value: 'dark', label: '深色' },
]

async function setTheme(theme: Theme) {
  if (auth.user?.preferences.theme === theme) return
  saving.value = true
  message.value = ''
  error.value = ''
  try {
    await auth.updatePreferences({ theme })
    message.value = '已保存'
  } catch (err) {
    error.value = err instanceof ApiError ? err.message : '保存失败'
    // 保存失败时回退到服务端仍认可的主题。
    if (auth.user) applyTheme(auth.user.preferences.theme)
  } finally {
    saving.value = false
  }
}
</script>

<template>
  <AppShell>
    <header class="head">
      <h1>设置</h1>
    </header>

    <section class="section">
      <h2>外观</h2>
      <div class="segmented" role="radiogroup" aria-label="主题">
        <button
          v-for="t in themes"
          :key="t.value"
          type="button"
          role="radio"
          :aria-checked="auth.user?.preferences.theme === t.value"
          :class="['segment', { on: auth.user?.preferences.theme === t.value }]"
          :disabled="saving"
          @click="setTheme(t.value)"
        >
          {{ t.label }}
        </button>
      </div>
      <p v-if="message" class="note">{{ message }}</p>
      <p v-if="error" class="alert alert-error">{{ error }}</p>
    </section>

    <section class="section">
      <h2>区域</h2>
      <dl class="kv">
        <dt>账号</dt>
        <dd>{{ auth.user?.username }}</dd>
        <dt>时区</dt>
        <dd>{{ auth.user?.preferences.timeZone }}</dd>
        <dt>逾期列表条数</dt>
        <dd>{{ auth.user?.preferences.overdueLimit }}</dd>
      </dl>
    </section>
  </AppShell>
</template>

<style scoped>
h1 {
  margin: 0;
  font-size: 20px;
  font-weight: 600;
  letter-spacing: -0.02em;
}

.head {
  margin-bottom: 24px;
}

.section {
  margin-bottom: 28px;
  max-width: 480px;
}

h2 {
  margin: 0 0 10px;
  font-size: 13px;
  font-weight: 600;
  color: var(--text-muted);
  text-transform: uppercase;
  letter-spacing: 0.04em;
}

.segmented {
  display: inline-flex;
  padding: 2px;
  background: var(--bg-subtle);
  border: 1px solid var(--border);
  border-radius: var(--radius-sm);
}

.segment {
  padding: 6px 14px;
  border: none;
  border-radius: 4px;
  background: transparent;
  color: var(--text-muted);
  font-size: 13px;
}

.segment.on {
  background: var(--bg-elevated);
  color: var(--text);
  box-shadow: var(--shadow);
}

.note {
  margin: 8px 0 0;
  color: var(--text-muted);
  font-size: 12.5px;
}

.kv {
  display: grid;
  grid-template-columns: 96px 1fr;
  gap: 6px 12px;
  margin: 0;
  font-size: 13.5px;
}

.kv dt {
  color: var(--text-muted);
}

.kv dd {
  margin: 0;
}
</style>