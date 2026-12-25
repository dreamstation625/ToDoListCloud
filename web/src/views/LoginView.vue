<script setup lang="ts">
/**
 * 登录页 / 首启设置页。
 *
 * 这是产品的第一屏，值得单独设计而不只是「一张居中的表单卡」。
 *
 * 采用左右分栏：左边是品牌陈述（静态、有质感、一句话说清这是什么），
 * 右边是全高的表单区。窄屏时左边收起，表单占满。
 *
 * 右侧刻意不用居中卡片，而是贴着一条看不见的分栏线排布——
 * 居中卡片是最容易撞车的登录页样式，且会让整屏显得很空。
 *
 * ── 为什么设置账号和登录共用一个页面 ──
 *
 * 新实例第一次打开，用户看到的第一屏就是这里。此时页面上只有
 * 「创建账号」有意义；建好之后再打开，只有「登录」有意义。
 * 两者是同一个页面的两个状态，不是两个页面：
 *
 *   - 分成两个路由，用户就可能在「设置页」直接输入 /login，
 *     或者反过来，得到一张必然是错误形态的表单；
 *   - 共用一个页面时，形态由 `GET /api/v1/setup` 决定，用户
 *     无论打开哪个地址都会落到正确的那个形态。
 *
 * 这个判断不能靠「先试登录、401 再猜」：新实例上那次必然
 * 失败的登录会白白消耗一次限流额度，而登录失败限流是按
 * 用户名 + IP 计的 5 次/15 分钟——用户还没开始用就被自己
 * 的尝试次数挡住了。
 */
import { computed, onMounted, ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { useAuthStore } from '@/stores/auth'
import { useMetaStore } from '@/stores/meta'
import { useSetupStore } from '@/stores/setup'
import { ApiError } from '@/lib/api'

const auth = useAuthStore()
const meta = useMetaStore()
const setup = useSetupStore()
const router = useRouter()
const route = useRoute()

const username = ref('')
const password = ref('')
/** 只在创建模式下出现。留空则用服务端给的默认时区。 */
const timeZone = ref('')
const error = ref('')
const submitting = ref(false)

/** 当前是不是「首次创建账号」。 */
const creating = computed(() => setup.needsSetup === true)

/**
 * 初始化状态是否还没确定。
 *
 * 路由守卫已经保证了进入本页前 `needsSetup` 不为 null，所以正常路径
 * 下这里始终是 false。保留这个判断只为兜底：守卫里那次 load 失败时
 * 会 markConfigured，走的是登录形态；而如果哪天守卫被绕过（比如
 * 直接把 LoginView 挂到别处），这里至少不会把创建表单误当成登录表单。
 */
const probing = computed(() => setup.needsSetup === null)

/* 登录页也显示版本号：`GET /api/v1/meta` 免鉴权，未登录就能拿到。
   用户此时最常问的一句是「我装的是哪一版」，就在他看第一屏的时候回答掉。 */
onMounted(() => {
  void meta.load()
  /* 时区与用户名的预填值。needsSetup 已经由守卫查过，这里只取默认值；
     单独再查一次是因为守卫可能发生在别的入口（例如直接带 next 参数
     进来），而它没有义务替本页记住 defaultTimeZone / defaultUsername。 */
  if (!setup.defaultTimeZone || !setup.defaultUsername) {
    void setup.load().catch(() => undefined)
  }
})

/**
 * 预填。用 watch 而不是在 onMounted 里直接赋值：`setup.load()` 是异步的，
 * 首次渲染时 defaultUsername 还是空串，直接赋值等于什么都没填。
 *
 * 只在创建模式下填用户名——登录表单预填一个用户名没有意义，反而会把
 * 「别人的名字」摆在输入框里误导。用户一旦手动改过就不再覆盖：下面的
 * 判断是「当前值为空才填」，所以编辑过之后 watch 再触发也不会动它。
 */
watch(
  () => [setup.needsSetup, setup.defaultUsername, setup.defaultTimeZone] as const,
  () => {
    if (creating.value && !username.value && setup.defaultUsername) {
      username.value = setup.defaultUsername
    }
    if (!timeZone.value && setup.defaultTimeZone) {
      timeZone.value = setup.defaultTimeZone
    }
  },
  { immediate: true },
)

async function submit() {
  error.value = ''
  if (creating.value && Array.from(password.value).length < 10) {
    error.value = '密码至少 10 位'
    return
  }
  submitting.value = true
  try {
    if (creating.value) {
      await setup.create(username.value.trim(), password.value, timeZone.value)
      await auth.fetchMe()
    } else {
      await auth.login(username.value.trim(), password.value)
    }
    const next = typeof route.query.next === 'string' ? route.query.next : '/'
    await router.replace(next)
  } catch (err) {
    error.value = describe(err)
    password.value = ''
  } finally {
    submitting.value = false
  }
}

/**
 * 把服务端错误翻译成这一屏上说得清的一句话。
 *
 * `fields` 里的逐字段提示优先：它比顶层 message 更贴近用户要改的地方。
 */
function describe(err: unknown): string {
  if (!(err instanceof ApiError)) return '操作失败，请检查网络后重试'
  // 409：实例其实已经初始化过了（典型是两个标签页同时开着设置页，
  // 或者上次提交成功但页面没跳走）。切回登录形态，让用户直接登录。
  if (err.status === 409 && creating.value) {
    setup.markConfigured()
    return '该实例已完成初始化，请用刚才设置的账号登录'
  }
  const f = err.fields
  if (f) {
    if (f.username) return `用户名：${f.username}`
    if (f.password) return `密码：${f.password}`
  }
  return err.message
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
      <!-- 初始化状态还没查回来：留一块等高的占位，不要让下面的
           表单先闪一下登录形态再变成设置形态。 -->
      <div v-if="probing" class="form form-probing" aria-busy="true">
        <p class="eyebrow">正在确认实例状态</p>
      </div>

      <form v-else class="form" :data-mode="creating ? 'setup' : 'login'" @submit.prevent="submit">
        <p class="eyebrow">{{ creating ? '首次使用' : '登录' }}</p>
        <h2 class="form-title">{{ creating ? '创建你的账号' : '输入账号密码' }}</h2>

        <p v-if="creating" class="intro">
          这台实例还没有账号。设置一个，之后用它登录。
          <template v-if="setup.bootstrapConfigured">
            管理员已经通过环境变量配置了账号，直接登录即可。
          </template>
        </p>

        <div class="field">
          <label for="username">用户名</label>
          <input
            id="username"
            v-model="username"
            class="input"
            autocomplete="username"
            :placeholder="creating ? 'admin' : '请输入用户名'"
            autofocus
            required
          />
          <p v-if="creating" class="hint">默认 admin，可以改成别的名字。</p>
        </div>

        <div class="field">
          <label for="password">密码</label>
          <input
            id="password"
            v-model="password"
            class="input"
            type="password"
            :autocomplete="creating ? 'new-password' : 'current-password'"
            :placeholder="creating ? '至少 10 位' : '请输入密码'"
            required
          />
          <p v-if="creating" class="hint">至少 10 位。这个密码没有找回入口，请记牢。</p>
        </div>

        <div v-if="creating" class="field">
          <label for="timezone">时区</label>
          <input
            id="timezone"
            v-model="timeZone"
            class="input"
            placeholder="Asia/Shanghai"
            spellcheck="false"
          />
          <p class="hint">决定「今天」从几点开始、定时备份在几点跑。</p>
        </div>

        <Transition name="drop">
          <p v-if="error" class="alert alert-error" role="alert">{{ error }}</p>
        </Transition>

        <button class="btn submit" type="submit" :disabled="submitting">
          <template v-if="creating">{{ submitting ? '创建中…' : '创建并进入' }}</template>
          <template v-else>{{ submitting ? '登录中…' : '登录' }}</template>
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

/* 等待初始化状态时的占位：保持与表单相近的高度，
   状态确认后不会整屏跳一下。 */
.form-probing {
  min-height: 300px;
  justify-content: center;
}

.form-title {
  margin-bottom: var(--sp-4);
  font-family: var(--font-display);
  font-size: var(--fs-2xl);
  font-weight: 500;
  letter-spacing: -0.022em;
}

/* 创建模式下多出来的几行说明。与表单正文同样式，只是更淡——
   它是解释，不是要用户读得很仔细的内容。 */
.intro {
  margin: calc(var(--sp-4) * -1) 0 0;
  color: var(--text-muted);
  font-size: var(--fs-sm);
  line-height: 1.65;
}

.hint {
  margin: 5px 0 0;
  color: var(--text-ghost);
  font-size: var(--fs-xs);
  line-height: 1.5;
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