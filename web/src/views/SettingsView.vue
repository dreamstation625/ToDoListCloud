<script setup lang="ts">
/**
 * 设置。
 *
 * 用「卡片分节」而不是整页表单：每一项之间是独立的功能块，
 * 分开后每块都能单独解释自己，也便于以后往里加新分节。
 */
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
      <p class="eyebrow">设置</p>
      <h1 class="display">偏好</h1>
    </header>

    <section class="card">
      <div class="card-head">
        <h2>外观</h2>
        <p class="desc">选择界面的明暗。跟随系统时会随操作系统的日夜切换自动变化。</p>
      </div>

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
          <svg v-if="t.value === 'system'" viewBox="0 0 16 16" width="13" height="13" aria-hidden="true">
            <rect x="2" y="3" width="12" height="8" rx="1.3" />
            <path d="M6 13.4h4M8 11v2.4" />
          </svg>
          <svg v-else-if="t.value === 'light'" viewBox="0 0 16 16" width="13" height="13" aria-hidden="true">
            <circle cx="8" cy="8" r="3" />
            <path d="M8 1.6v1.5M8 12.9v1.5M1.6 8h1.5M12.9 8h1.5M3.5 3.5l1 1M11.5 11.5l1 1M12.5 3.5l-1 1M4.5 11.5l-1 1" />
          </svg>
          <svg v-else viewBox="0 0 16 16" width="13" height="13" aria-hidden="true">
            <path d="M13.2 9.6A5.6 5.6 0 0 1 6.4 2.8a5.6 5.6 0 1 0 6.8 6.8z" />
          </svg>
          {{ t.label }}
        </button>
      </div>

      <Transition name="memo">
        <p v-if="message" class="note">{{ message }}</p>
      </Transition>
      <p v-if="error" class="alert alert-error">{{ error }}</p>
    </section>

    <section class="card">
      <div class="card-head">
        <h2>账户与区域</h2>
        <p class="desc">时区影响「今天」「逾期」的判定，以及所有时间的显示。</p>
      </div>

      <!-- 定义列表用行分隔而不是卡片套卡片：这三项是纯展示，不需要边界 -->
      <dl class="kv">
        <div class="kv-row">
          <dt>账号</dt>
          <dd>{{ auth.user?.username }}</dd>
        </div>
        <div class="kv-row">
          <dt>时区</dt>
          <dd class="mono">{{ auth.user?.preferences.timeZone }}</dd>
        </div>
        <div class="kv-row">
          <dt>逾期列表条数</dt>
          <dd>{{ auth.user?.preferences.overdueLimit }}</dd>
        </div>
      </dl>
    </section>
  </AppShell>
</template>

<style scoped>
.head {
  margin-bottom: var(--sp-6);
}

.head .eyebrow {
  margin-bottom: 6px;
}

h1 {
  margin: 0;
}

/* --------------------------------- 卡片 --------------------------------- */

.card {
  max-width: 560px;
  margin-bottom: var(--sp-4);
  padding: var(--sp-5) var(--sp-6) var(--sp-6);
  background: var(--bg-elevated);
  border: 1px solid var(--border);
  border-radius: var(--radius-lg);
  box-shadow: var(--shadow-xs);
}

.card-head {
  margin-bottom: var(--sp-4);
}

h2 {
  margin: 0 0 4px;
  font-size: var(--fs-md);
  font-weight: 600;
  letter-spacing: -0.01em;
}

/* 46ch 在这里是错的：卡片本身只有 560px 宽，减去内边距还有约 508px，
   而 46 个中文字符（等宽约 12.5px）只有 575px 之外——它并不会生效，
   真正截断的是卡片边界。于是「自动变化。」被甩到第二行末尾，
   变成一行只有四个字的孤行。直接用卡片宽度，靠 text-wrap: pretty
   让浏览器在断行时尽量平衡两行长度。 */
.desc {
  color: var(--text-faint);
  font-size: var(--fs-sm);
  line-height: 1.6;
  text-wrap: pretty;
}

/* ------------------------------- 分段控件 ------------------------------- */

.segmented {
  display: inline-flex;
  gap: 2px;
  padding: 3px;
  background: var(--bg-sunken);
  border: 1px solid var(--border);
  border-radius: var(--radius);
}

.segment {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  padding: 6px 13px;
  background: transparent;
  border: none;
  border-radius: var(--radius-sm);
  color: var(--text-muted);
  font-size: var(--fs-sm);
  transition:
    background-color var(--dur-fast) var(--ease),
    color var(--dur-fast) var(--ease),
    box-shadow var(--dur-fast) var(--ease);
}

.segment svg {
  fill: none;
  stroke: currentColor;
  stroke-linecap: round;
  stroke-linejoin: round;
  stroke-width: 1.4;
}

.segment:hover:not(:disabled):not(.on) {
  color: var(--text);
}

.segment.on {
  background: var(--bg-elevated);
  box-shadow: var(--shadow-xs);
  color: var(--text);
  font-weight: 550;
}

.note {
  margin: var(--sp-3) 0 0;
  color: var(--text-faint);
  font-size: var(--fs-xs);
}

/* ------------------------------- 信息列表 ------------------------------- */

.kv {
  margin: 0;
}

.kv-row {
  display: flex;
  align-items: baseline;
  justify-content: space-between;
  gap: var(--sp-4);
  padding: 10px 0;
  border-top: 1px solid var(--hairline);
}

.kv-row:first-child {
  padding-top: 0;
  border-top: none;
}

.kv dt {
  color: var(--text-muted);
  font-size: var(--fs-base);
}

.kv dd {
  margin: 0;
  color: var(--text);
  font-size: var(--fs-base);
  text-align: right;
}

.mono {
  font-family: var(--font-mono);
  font-size: var(--fs-sm);
}

.memo-enter-active,
.memo-leave-active {
  transition:
    opacity var(--dur-fast) var(--ease),
    transform var(--dur-fast) var(--ease);
}

.memo-enter-from,
.memo-leave-to {
  opacity: 0;
  transform: translateY(-3px);
}

@media (max-width: 640px) {
  .card {
    padding: var(--sp-4);
    border-radius: var(--radius);
  }

  .segmented {
    display: flex;
  }

  .segment {
    flex: 1;
    justify-content: center;
  }
}
</style>