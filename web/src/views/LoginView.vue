<script setup lang="ts">
/**
 * 登录页。
 *
 * 这是产品的第一屏，值得单独设计而不只是「一张居中的表单卡」。
 *
 * 采用左右分栏：左边是品牌陈述（静态、有质感、一句话说清这是什么），
 * 右边是全高的表单区。窄屏时左边收起，表单占满。
 *
 * 右侧刻意不用居中卡片，而是贴着一条看不见的分栏线排布——
 * 居中卡片是最容易撞车的登录页样式，且会让整屏显得很空。
 */
import { onMounted, ref } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { useAuthStore } from '@/stores/auth'
import { useMetaStore } from '@/stores/meta'
import { ApiError } from '@/lib/api'

const auth = useAuthStore()
const meta = useMetaStore()
const router = useRouter()
const route = useRoute()

const username = ref('')
const password = ref('')
const error = ref('')
const submitting = ref(false)

/* 登录页也显示版本号：`GET /api/v1/meta` 免鉴权，未登录就能拿到。
   用户此时最常问的一句是「我装的是哪一版」，就在他看第一屏的时候回答掉。 */
onMounted(() => {
  void meta.load()
})

async function submit() {
  error.value = ''
  submitting.value = true
  try {
    await auth.login(username.value.trim(), password.value)
    const next = typeof route.query.next === 'string' ? route.query.next : '/'
    await router.replace(next)
  } catch (err) {
    error.value = err instanceof ApiError ? err.message : '登录失败，请检查网络后重试'
    password.value = ''
  } finally {
    submitting.value = false
  }
}
</script>

<template>
  <main class="login">
    <!-- 左：品牌陈述 -->
    <section class="aside" aria-label="产品介绍">
      <div class="aside-inner">
        <div class="brand">
          <img class="mark" src="/brand/todolistcloud.svg" width="28" height="28" alt="" />
          <span class="wordmark">云端待办</span>
        </div>

        <h1 class="display statement">待办与日程<br />同一处管理</h1>

        <p class="lede">自托管，单用户，数据存在你自己的机器上。</p>

        <ul class="points">
          <li>
            <svg viewBox="0 0 14 14" width="12" height="12" aria-hidden="true"><path d="M2.6 7.4l3 3 5.8-6.4" /></svg>
            项目树与子任务
          </li>
          <li>
            <svg viewBox="0 0 14 14" width="12" height="12" aria-hidden="true"><path d="M2.6 7.4l3 3 5.8-6.4" /></svg>
            甘特图与日历
          </li>
          <li>
            <svg viewBox="0 0 14 14" width="12" height="12" aria-hidden="true"><path d="M2.6 7.4l3 3 5.8-6.4" /></svg>
            Markdown 正文与附件
          </li>
          <li>
            <svg viewBox="0 0 14 14" width="12" height="12" aria-hidden="true"><path d="M2.6 7.4l3 3 5.8-6.4" /></svg>
            备份与导出，可随时迁走
          </li>
        </ul>

        <!-- 版本号。放在品牌陈述的最末，是这一栏唯一「关于这台机器
             本身」的信息，与上面的产品能力描述分属两件事。 -->
        <p v-if="meta.version" class="version">{{ meta.version }}</p>
      </div>

      <!-- 极淡的网格，让左侧不至于是一块纯色。纯用 CSS 渐变绘制，零额外请求 -->
      <div class="grid" aria-hidden="true" />
    </section>

    <!-- 右：表单 -->
    <section class="panel">
      <form class="form" @submit.prevent="submit">
        <p class="eyebrow">登录</p>
        <h2 class="form-title">输入账号密码</h2>

        <div class="field">
          <label for="username">用户名</label>
          <input
            id="username"
            v-model="username"
            class="input"
            autocomplete="username"
            placeholder="请输入用户名"
            autofocus
            required
          />
        </div>

        <div class="field">
          <label for="password">密码</label>
          <input
            id="password"
            v-model="password"
            class="input"
            type="password"
            autocomplete="current-password"
            placeholder="请输入密码"
            required
          />
        </div>

        <Transition name="drop">
          <p v-if="error" class="alert alert-error" role="alert">{{ error }}</p>
        </Transition>

        <button class="btn submit" type="submit" :disabled="submitting">
          {{ submitting ? '登录中…' : '登录' }}
        </button>

        <p class="foot-note">数据存放在你自己的服务器上，不会同步到任何第三方。</p>
      </form>
    </section>
  </main>
</template>

<style scoped>
.login {
  position: relative;
  z-index: 1;
  display: grid;
  grid-template-columns: minmax(0, 1fr) minmax(0, 0.88fr);
  min-height: 100%;
}

/* ---------------------------------- 左栏 --------------------------------- */

.aside {
  position: relative;
  display: flex;
  align-items: center;
  padding: var(--sp-12) var(--sp-16);
  overflow: hidden;
  background: var(--bg-subtle);
  border-right: 1px solid var(--hairline);
}

.aside-inner {
  position: relative;
  z-index: 1;
  max-width: 430px;
}

.brand {
  display: flex;
  align-items: center;
  gap: 9px;
  margin-bottom: var(--sp-12);
  color: var(--text);
}

.mark {
  display: block;
  flex: 0 0 auto;
}

.wordmark {
  font-family: var(--font-display);
  font-size: var(--fs-md);
  font-weight: 600;
  letter-spacing: -0.022em;
}

.statement {
  margin-bottom: var(--sp-5);
  font-size: clamp(30px, 3.4vw, 44px);
  line-height: 1.22;
}

.lede {
  max-width: 34ch;
  color: var(--text-muted);
  font-size: var(--fs-md);
  line-height: 1.75;
}

.points {
  display: flex;
  flex-direction: column;
  gap: 10px;
  margin: var(--sp-8) 0 0;
  padding: 0;
  list-style: none;
}

.points li {
  display: flex;
  align-items: center;
  gap: 9px;
  color: var(--text-faint);
  font-size: var(--fs-base);
}

.points svg {
  flex: 0 0 auto;
  fill: none;
  stroke: var(--accent);
  stroke-linecap: round;
  stroke-linejoin: round;
  stroke-width: 1.8;
}

/* 版本号。与侧边栏那条保持同一套字号与颜色，让两个页面上
   「版本在哪」有一致的印象。上面留出比 .points 间距更大的空档，
   避免被读成第四个功能点。 */
.version {
  margin: var(--sp-6) 0 0;
  color: var(--text-ghost);
  font-family: var(--font-mono);
  font-size: 11px;
  letter-spacing: 0.02em;
  user-select: text;
}

/* 织纹网格：两道 45° 渐变交叉，只在左栏右侧渐隐 */
.grid {
  position: absolute;
  inset: 0;
  background-image:
    linear-gradient(to right, var(--hairline) 1px, transparent 1px),
    linear-gradient(to bottom, var(--hairline) 1px, transparent 1px);
  background-size: 46px 46px;
  mask-image: radial-gradient(ellipse 80% 70% at 78% 30%, hsl(0 0% 0% / 55%), transparent 72%);
  pointer-events: none;
}

/* ---------------------------------- 右栏 --------------------------------- */

.panel {
  display: flex;
  align-items: center;
  justify-content: center;
  padding: var(--sp-12) var(--sp-8);
}

.form {
  display: flex;
  flex-direction: column;
  gap: var(--sp-4);
  width: 100%;
  max-width: 330px;
}

.form-title {
  margin-bottom: var(--sp-4);
  font-family: var(--font-display);
  font-size: var(--fs-2xl);
  font-weight: 500;
  letter-spacing: -0.022em;
}

.submit {
  margin-top: var(--sp-2);
  padding: 9px 16px;
}

.foot-note {
  margin-top: var(--sp-2);
  color: var(--text-ghost);
  font-size: var(--fs-xs);
  line-height: 1.6;
}

.drop-enter-active,
.drop-leave-active {
  transition:
    opacity var(--dur-fast) var(--ease),
    transform var(--dur-fast) var(--ease);
}

/* 错误提示从上方压下来，像被「砸」进表单里，比淡入更能引起注意 */
.drop-enter-from,
.drop-leave-to {
  opacity: 0;
  transform: translateY(-6px);
}

/* --------------------------------- 响应式 -------------------------------- */

@media (max-width: 900px) {
  .login {
    grid-template-columns: minmax(0, 1fr);
  }

  .aside {
    padding: var(--sp-8) var(--sp-6) var(--sp-6);
    border-right: none;
    border-bottom: 1px solid var(--hairline);
  }

  .brand {
    margin-bottom: var(--sp-6);
  }

  .statement {
    font-size: 27px;
  }

  .lede {
    font-size: var(--fs-base);
  }

  /* 窄屏上三条卖点会占掉半屏，只留距离最近的表单更实用 */
  .points,
  .grid {
    display: none;
  }

  .panel {
    padding: var(--sp-8) var(--sp-6) var(--sp-12);
    align-items: flex-start;
  }
}
</style>
