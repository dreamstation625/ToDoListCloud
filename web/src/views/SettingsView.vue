<script setup lang="ts">
/**
 * 设置。
 *
 * 用「卡片分节」而不是整页表单：每一项之间是独立的功能块，
 * 分开后每块都能单独解释自己，也便于以后往里加新分节。
 */
import { computed, onMounted, ref } from 'vue'
import AppShell from '@/components/AppShell.vue'
import { applyTheme, useAuthStore, type Theme } from '@/stores/auth'
import { ApiError } from '@/lib/api'
import { useRemindersStore } from '@/stores/reminders'
import {
  CHANNEL_HINT,
  CHANNEL_LABEL,
  CONFIGURABLE_CHANNELS,
  type Channel,
  type ChannelConfig,
} from '@/lib/types'

const auth = useAuthStore()
const rem = useRemindersStore()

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

/* ==========================================================================
   通知渠道
   ========================================================================== */

onMounted(async () => {
  await Promise.all([rem.loadChannels(), rem.loadPush()])
})

/** 每类渠道自己需要的字段。key 与后端 config map 的键一一对应。 */
const CHANNEL_FIELDS: Record<string, { key: string; label: string; hint?: string; secret?: boolean }[]> = {
  email: [
    { key: 'host', label: 'SMTP 主机', hint: '例如 smtp.example.com' },
    { key: 'port', label: '端口', hint: '465（SSL）或 587（STARTTLS）' },
    { key: 'username', label: '用户名' },
    { key: 'password', label: '密码或授权码', secret: true },
    { key: 'from', label: '发件地址' },
    { key: 'to', label: '收件地址', hint: '多个用逗号分隔' },
  ],
  dingtalk: [
    { key: 'url', label: '机器人 Webhook', secret: true, hint: '群设置 → 智能群助手 → 添加机器人' },
    { key: 'secret', label: '加签密钥', hint: '可选。启用了「加签」才需要填', secret: true },
  ],
  feishu: [{ key: 'url', label: '机器人 Webhook', secret: true, hint: '群设置 → 群机器人 → 自定义机器人' }],
  webhook: [{ key: 'url', label: '目标地址', secret: true, hint: '会收到一个 JSON POST' }],
}

/** 正在编辑的配置。为空表示没有打开任何编辑态。 */
const editing = ref<{
  id: string
  kind: Channel
  name: string
  config: Record<string, string>
  enabled: boolean
  savedSecrets: string[]
  clear: Record<string, boolean>
  version?: number
} | null>(null)
const editingErr = ref('')
const editingBusy = ref(false)

/** 测试结果按渠道记：失败原因必须留在屏幕上，而不是一闪而过。 */
const testResult = ref<Record<string, { ok: boolean; reason: string }>>({})
const testing = ref('')

function startCreate(kind: Channel) {
  editingErr.value = ''
  editing.value = {
    id: '',
    kind,
    name: CHANNEL_LABEL[kind],
    config: Object.fromEntries((CHANNEL_FIELDS[kind] ?? []).map((f) => [f.key, ''])),
    savedSecrets: [],
    clear: {},
    enabled: true,
  }
}

function startEdit(cfg: ChannelConfig) {
  editingErr.value = ''
  editing.value = {
    id: cfg.id,
    kind: cfg.kind,
    name: cfg.name,
    config: { ...cfg.config },
    savedSecrets: cfg.savedSecrets ?? [],
    clear: {},
    version: cfg.version,
    enabled: cfg.enabled,
  }
}

async function submitChannel() {
  const ed = editing.value
  if (!ed || editingBusy.value) return
  editingBusy.value = true
  editingErr.value = ''
  try {
    const config = { ...ed.config }
    for (const key of ed.savedSecrets) {
      if (ed.clear[key]) config[key] = ''
      else if (!config[key]) delete config[key]
    }
    await rem.saveChannel({
      id: ed.id || undefined,
      version: ed.version,
      kind: ed.kind,
      name: ed.name.trim() || CHANNEL_LABEL[ed.kind],
      config,
      enabled: ed.enabled,
    })
    editing.value = null
  } catch (e) {
    editingErr.value = e instanceof ApiError ? e.message : '保存失败'
  } finally {
    editingBusy.value = false
  }
}

async function runTest(kind: Channel, targetId?: string) {
  const key = targetId || kind
  testing.value = key
  try {
    // 这个接口总是返回 200，成败在响应体里。因此不用 try/catch 判成败。
    testResult.value = { ...testResult.value, [key]: await rem.testChannel(kind, targetId) }
    /*
     * 站内通知测完要立刻把「有新消息」反映到界面上。
     *
     * 不发这一下的话，用户点完看到「已发出：…」，然后左下角那个铃铛
     * 一点变化都没有——因为未读数是各处按需拉取的，没有任何东西会
     * 因为「刚刚发了一条」而主动去取。用户只会以为测试没生效，实际
     * 上通知已经躺在库里了，点进通知页才看得到。
     */
    if (kind === 'inapp') await rem.refreshUnread()
  } catch (e) {
    // 只有请求本身失败（网络、未登录）才会走到这里。
    testResult.value = {
      ...testResult.value,
      [key]: { ok: false, reason: e instanceof Error ? e.message : '请求失败' },
    }
  } finally {
    testing.value = ''
  }
}

async function removeChannel(cfg: ChannelConfig) {
  if (!window.confirm(`删除「${cfg.name}」？引用它的提醒不会自动改，会变成「渠道未配置」。`)) return
  try {
    await rem.deleteChannel(cfg)
  } catch (e) {
    error.value = e instanceof ApiError ? e.message : '删除失败'
  }
}

const configsOf = (kind: Channel) => rem.channels.filter((c) => c.kind === kind)

/* ==========================================================================
   浏览器推送
   ========================================================================== */

const pushBusy = ref(false)
const pushMsg = ref('')
const pushErr = ref('')

/**
 * 本机是否已经订阅。
 *
 * 判断依据是浏览器里的订阅 + 服务端的设备数。只看服务端数不够：
 * 别的设备订阅过，本机仍然是没订阅的状态，界面若显示「已开启」
 * 用户就会在这里等一条永远不会来的通知。
 */
const thisDeviceSubscribed = ref(false)

async function refreshLocalSubscription() {
  if (!('serviceWorker' in navigator) || !('PushManager' in window)) {
    thisDeviceSubscribed.value = false
    return
  }
  try {
    const reg = await navigator.serviceWorker.ready
    const sub = await reg.pushManager.getSubscription()
    thisDeviceSubscribed.value = !!sub
  } catch {
    thisDeviceSubscribed.value = false
  }
}

onMounted(() => {
  void refreshLocalSubscription()
})

async function enablePush() {
  pushBusy.value = true
  pushMsg.value = ''
  pushErr.value = ''
  try {
    await rem.subscribePush()
    await refreshLocalSubscription()
    pushMsg.value = '本机推送已开启。之后即使没开这个页面，也能收到系统通知。'
  } catch (e) {
    pushErr.value = e instanceof Error ? e.message : '开启失败'
  } finally {
    pushBusy.value = false
  }
}

async function disablePush() {
  pushBusy.value = true
  pushMsg.value = ''
  pushErr.value = ''
  try {
    await rem.unsubscribePush()
    await refreshLocalSubscription()
    pushMsg.value = '本机推送已停止。'
  } catch (e) {
    pushErr.value = e instanceof Error ? e.message : '停止失败'
  } finally {
    pushBusy.value = false
  }
}

/** 浏览器层面的支持情况。不支持时说清楚原因，别让用户去乱试。 */
const pushSupport = computed(() => {
  if (typeof window === 'undefined') return { ok: false, why: '' }
  if (!window.isSecureContext) {
    // 用 http 访问局域网 IP 是最常见的踩坑点：Service Worker 只在
    // 安全上下文里可用，而 localhost 是例外。
    return { ok: false, why: '当前不是安全上下文。浏览器推送要求 HTTPS，或通过 localhost 访问。' }
  }
  if (!('serviceWorker' in navigator)) return { ok: false, why: '这个浏览器不支持 Service Worker。' }
  if (!('PushManager' in window)) return { ok: false, why: '这个浏览器不支持 Web Push。' }
  return { ok: true, why: '' }
})

/* ==========================================================================
   修改密码
   ========================================================================== */

/**
 * 表单状态。
 *
 * 三个字段都不做「实时校验提示」，只在提交后按服务端返回的 fields 标红。
 * 理由：这是两格密码，用户从头到尾只有十几秒的注意力，边打边弹红字
 * 会让「我正在输入」和「我输错了」两件事混在一起；提交后一次性说清楚
 * 更省事，也和这个应用里其他表单的节奏一致。
 */
const pwd = ref({ current: '', next: '', confirm: '' })
const pwdBusy = ref(false)
const pwdMsg = ref('')
const pwdErr = ref('')
/** 服务端按字段返回的错误，键是 currentPassword / newPassword。 */
const pwdFields = ref<Record<string, string>>({})

/** 新密码最短长度，与服务端 auth.MinPasswordLen 保持一致。
 *
 * 这只是给用户一个提前的提示（`minlength` 与长度计数），真正的判定
 * 在服务端——前端校验只是体验，不能当安全边界。 */
const MIN_PWD = 10
const newPasswordLength = computed(() => Array.from(pwd.value.next).length)

const canSubmitPwd = computed(
  () => pwd.value.current !== '' && pwd.value.next !== '' && pwd.value.confirm !== '' && !pwdBusy.value,
)

function resetPwdForm() {
  pwd.value = { current: '', next: '', confirm: '' }
  pwdFields.value = {}
}

async function submitPassword() {
  if (!canSubmitPwd.value) return
  pwdMsg.value = ''
  pwdErr.value = ''
  pwdFields.value = {}

  if (newPasswordLength.value < MIN_PWD) {
    pwdFields.value = { newPassword: `新密码至少 ${MIN_PWD} 位` }
    return
  }
  // 两次输入不一致在本地就拦下。这一条不值得往服务端跑一趟——
  // 服务端根本不需要知道「确认」这一格。
  if (pwd.value.next !== pwd.value.confirm) {
    pwdFields.value = { confirm: '两次输入的新密码不一致' }
    return
  }

  pwdBusy.value = true
  try {
    await auth.changePassword(pwd.value.current, pwd.value.next)
    resetPwdForm()
    pwdMsg.value = '密码已修改。其他设备上的登录已失效，需要重新登录。'
  } catch (e) {
    if (e instanceof ApiError) {
      pwdErr.value = e.message
      // 服务端的字段级错误直接映射到输入框上；键名换成表单用的
      // confirm / next 两格之外的原名，模板里按原名取。
      if (e.fields) pwdFields.value = e.fields
    } else {
      pwdErr.value = '修改失败，请稍后重试'
    }
  } finally {
    pwdBusy.value = false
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
        <p class="desc">跟随系统时随系统昼夜切换。</p>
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

    <!-- ============================== 通知渠道 ============================== -->
    <section class="card wide">
      <div class="card-head">
        <h2>通知渠道</h2>
        <p class="desc">
          提醒可同时发往多个渠道。站内通知与浏览器推送无需配置；
          其余四个需先填凭据，未配置的渠道不会发出消息。
        </p>
      </div>

      <p v-if="rem.channelsError" class="alert alert-error">{{ rem.channelsError }}</p>

      <!--
        六个渠道全部列出，包括「不需要配置」的那两个。
        只列可配置的四个会让用户以为这个应用不支持下站内通知，
        而它其实是最稳的那一条。
      -->
      <div class="ch-list">
        <div v-for="ch in (['inapp', 'webpush', ...CONFIGURABLE_CHANNELS] as Channel[])" :key="ch" class="ch-row">
          <div class="ch-main">
            <div class="ch-title">
              <span class="ch-name">{{ CHANNEL_LABEL[ch] }}</span>
              <span v-if="rem.statusOf(ch)?.configured" class="pip ok">可用</span>
              <span v-else class="pip off">{{ rem.statusOf(ch)?.reason || '未配置' }}</span>
            </div>
            <p class="ch-hint">{{ CHANNEL_HINT[ch] }}</p>
            <!-- detail 是「可用但还差一步」，最典型的是浏览器推送
                 还没有任何设备订阅。这句必须显示，否则用户看到
                 「可用」然后一直等。 -->
            <p v-if="rem.statusOf(ch)?.detail" class="ch-detail">{{ rem.statusOf(ch)?.detail }}</p>

            <!-- 某类的已有配置 -->
<div v-if="ch !== 'inapp' && ch !== 'webpush'" class="cfg-list">
                  <div v-for="cfg in configsOf(ch)" :key="cfg.id" class="cfg">
                <div class="cfg-top">
                  <span class="cfg-name">{{ cfg.name }}</span>
                  <span v-if="!cfg.enabled" class="pip off">已停用</span>
                  <span v-if="cfg.lastTestOk === true" class="pip ok">上次测试通过</span>
                  <span v-else-if="cfg.lastTestOk === false" class="pip bad">上次测试失败</span>
                </div>
                <p v-if="cfg.lastTestError" class="cfg-err">{{ cfg.lastTestError }}</p>
                <div class="cfg-actions">
                  <button class="mini" type="button" :disabled="testing === cfg.id" @click="runTest(ch, cfg.id)">
                    {{ testing === cfg.id ? '发送中…' : '发测试通知' }}
                  </button>
                  <button class="mini" type="button" @click="startEdit(cfg)">编辑</button>
                  <button class="mini danger" type="button" @click="removeChannel(cfg)">删除</button>
                </div>
                <!-- 测试结果留在原地。这个接口永远 200，成败只能看这里。 -->
                <p
                  v-if="testResult[cfg.id]"
                  class="test-result"
                  :class="testResult[cfg.id].ok ? 'ok' : 'bad'"
                >
                  {{ testResult[cfg.id].ok ? '已发出：' : '发送失败：' }}{{ testResult[cfg.id].reason }}
                </p>
              </div>
            </div>
          </div>

          <div class="ch-side">
            <button
              v-if="ch !== 'inapp' && ch !== 'webpush'"
              class="mini"
              type="button"
              @click="startCreate(ch)"
            >
              添加
            </button>
            <!-- 站内通知也给一个测试按钮。
                 原来的注释说「它一定会成功，测了没有信息量」，但用户点它
                 真正想确认的不是「渠道能不能发」，而是「发出来的东西我到
                 哪里去看」——所以测完必须让左下角的通知角标立刻变，否则
                 点了没反应、还要自己想起来去通知页翻，等于没测。 -->
            <button
              v-else-if="ch === 'inapp'"
              class="mini"
              type="button"
              :disabled="testing === 'inapp'"
              @click="runTest('inapp')"
            >
              {{ testing === 'inapp' ? '发送中…' : '发测试通知' }}
            </button>
            <span v-else class="ch-side-note">见下方</span>
          </div>

          <p
            v-if="testResult[ch]"
            class="test-result wide"
            :class="testResult[ch].ok ? 'ok' : 'bad'"
          >
            {{ testResult[ch].ok ? '已发出：' : '发送失败：' }}{{ testResult[ch].reason }}
          </p>
        </div>
      </div>

      <!-- 渠道配置编辑表单 -->
      <form v-if="editing" class="cfg-form anim-scale-in" @submit.prevent="submitChannel">
        <div class="form-head">
          <h3>{{ editing.id ? '编辑' : '新增' }}{{ CHANNEL_LABEL[editing.kind] }}配置</h3>
          <button class="mini" type="button" @click="editing = null">取消</button>
        </div>

        <div class="field">
          <label class="field-label" for="cfg-name">名称</label>
          <input id="cfg-name" v-model="editing.name" class="input" type="text" maxlength="80" />
          <p class="hint">用于区分同类配置，如「工作邮箱」。</p>
        </div>

        <div v-for="f in CHANNEL_FIELDS[editing.kind] ?? []" :key="f.key" class="field">
          <label class="field-label" :for="`f-${f.key}`">{{ f.label }}</label>
          <input
            :id="`f-${f.key}`"
            v-model="editing.config[f.key]"
            class="input"
            :type="f.secret ? 'password' : 'text'"
            :autocomplete="f.secret ? 'new-password' : 'off'"
            :disabled="editing.clear[f.key]"
            :placeholder="editing.savedSecrets.includes(f.key) ? '已保存，留空保留原值' : undefined"
          />
          <label v-if="f.key !== 'url' && editing.savedSecrets.includes(f.key)" class="check">
            <input v-model="editing.clear[f.key]" type="checkbox" />
            清除已保存的{{ f.label }}
          </label>
          <p v-if="f.hint" class="hint">{{ f.hint }}</p>
        </div>

        <label class="check">
          <input v-model="editing.enabled" type="checkbox" />
          <span>启用这条配置</span>
        </label>

        <p v-if="editingErr" class="alert alert-error">{{ editingErr }}</p>

        <div class="form-actions">
          <button class="btn sm" type="submit" :disabled="editingBusy">
            {{ editingBusy ? '保存中…' : '保存' }}
          </button>
        </div>
      </form>
    </section>

    <!-- ============================== 浏览器推送 ============================== -->
    <section class="card wide">
      <div class="card-head">
        <h2>浏览器推送</h2>
        <p class="desc">
          开启后即使未打开本页，也能在本机收到系统通知。每台设备需单独开启。
        </p>
      </div>

      <p v-if="rem.pushError" class="alert alert-error">{{ rem.pushError }}</p>

      <!-- 浏览器不支持时只说明原因，不显示任何按钮：
           给一个点了必然失败的按钮是最糟的交互 -->
      <p v-if="!pushSupport.ok" class="alert">{{ pushSupport.why }}</p>

      <template v-else>
        <!-- 服务端密钥不可用：这是部署侧的问题，前端只能如实转述 -->
        <p v-if="rem.pushKey && !rem.pushKey.available" class="alert alert-error">
          服务端尚未启用推送：{{ rem.pushKey.reason || '推送密钥不可用' }}。
          请检查实例的 VAPID 密钥配置。
        </p>

        <template v-else>
          <div class="push-state">
            <div class="push-line">
              <span class="pip" :class="thisDeviceSubscribed ? 'ok' : 'off'">
                {{ thisDeviceSubscribed ? '本机已开启' : '本机未开启' }}
              </span>
              <span class="push-count">
                已登记 {{ rem.pushKey?.subscriptions ?? 0 }} 台设备
              </span>
            </div>

            <div class="push-actions">
              <button v-if="!thisDeviceSubscribed" class="btn sm" type="button" :disabled="pushBusy" @click="enablePush">
                {{ pushBusy ? '正在开启…' : '开启本机推送' }}
              </button>
              <button v-else class="btn btn-ghost sm" type="button" :disabled="pushBusy" @click="disablePush">
                {{ pushBusy ? '正在停止…' : '停止本机推送' }}
              </button>
            </div>
          </div>

          <!-- 服务端就绪但没有任何设备订阅：这是最常见的「我配好了却收不到」，
               点破那一步在浏览器里 -->
          <p v-if="rem.pushKey && rem.pushKey.subscriptions === 0" class="hint">
            还没有设备订阅。点上方「开启本机推送」并允许授权。
          </p>

          <Transition name="memo">
            <p v-if="pushMsg" class="note">{{ pushMsg }}</p>
          </Transition>
          <p v-if="pushErr" class="alert alert-error">{{ pushErr }}</p>

          <!-- 设备列表只是让用户确认「哪些地方会响」，不提供远程删除：
               服务端只保存了端点的主机名，按 id 删不掉真正的端点。 -->
          <div v-if="rem.pushDevices.length" class="devices">
            <p class="field-label">已登记的设备</p>
            <div v-for="d in rem.pushDevices" :key="d.id" class="device">
              <span class="device-host mono">{{ d.endpoint }}</span>
              <span class="device-meta">{{ d.userAgent || '未知浏览器' }}</span>
              <span v-if="d.failCount > 0" class="pip bad">连续失败 {{ d.failCount }} 次</span>
            </div>
            <p class="hint">
              停用某台设备：在那台设备上打开本页点「停止本机推送」。
              连续失败 5 次或推送服务返回 404/410 的订阅会自动移除。
            </p>
          </div>
        </template>
      </template>
    </section>

    <section class="card">
      <div class="card-head">
        <h2>账户与区域</h2>
        <p class="desc">影响「今天」「逾期」的判定与时间显示。</p>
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

    <section class="card">
      <div class="card-head">
        <h2>修改密码</h2>
        <p class="desc">
          改完后其他设备上的登录会失效，需要重新登录；当前这台保持登录。
        </p>
      </div>

      <form class="pwd-form" @submit.prevent="submitPassword">
        <div class="field">
          <label class="field-label" for="pwd-current">当前密码</label>
          <input
            id="pwd-current"
            v-model="pwd.current"
            class="input"
            type="password"
            autocomplete="current-password"
            :class="{ bad: pwdFields.currentPassword }"
            :aria-invalid="!!pwdFields.currentPassword"
            :aria-describedby="pwdFields.currentPassword ? 'pwd-current-err' : undefined"
          />
          <p v-if="pwdFields.currentPassword" id="pwd-current-err" class="field-err">
            {{ pwdFields.currentPassword }}
          </p>
        </div>

        <div class="field">
          <label class="field-label" for="pwd-next">新密码</label>
          <input
            id="pwd-next"
            v-model="pwd.next"
            class="input"
            type="password"
            autocomplete="new-password"
            :minlength="MIN_PWD"
            :class="{ bad: pwdFields.newPassword }"
            :aria-invalid="!!pwdFields.newPassword"
            :aria-describedby="pwdFields.newPassword ? 'pwd-next-err' : 'pwd-next-hint'"
          />
          <p v-if="pwdFields.newPassword" id="pwd-next-err" class="field-err">
            {{ pwdFields.newPassword }}
          </p>
          <p v-else id="pwd-next-hint" class="hint">
            至少 {{ MIN_PWD }} 位{{ pwd.next && newPasswordLength < MIN_PWD ? `，还差 ${MIN_PWD - newPasswordLength} 位` : '' }}
          </p>
        </div>

        <div class="field">
          <label class="field-label" for="pwd-confirm">确认新密码</label>
          <input
            id="pwd-confirm"
            v-model="pwd.confirm"
            class="input"
            type="password"
            autocomplete="new-password"
            :class="{ bad: pwdFields.confirm }"
            :aria-invalid="!!pwdFields.confirm"
          />
          <p v-if="pwdFields.confirm" class="field-err">{{ pwdFields.confirm }}</p>
        </div>

        <Transition name="memo">
          <p v-if="pwdMsg" class="note" role="status">{{ pwdMsg }}</p>
        </Transition>
        <p v-if="pwdErr" class="alert alert-error" role="alert">{{ pwdErr }}</p>

        <div class="form-actions">
          <button class="btn sm" type="submit" :disabled="!canSubmitPwd">
            {{ pwdBusy ? '修改中…' : '修改密码' }}
          </button>
        </div>
      </form>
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

/* 渠道与推送两张卡要宽一些：渠道行里有名称、状态、配置列表和按钮，
   560px 会把它们挤成一列，读起来很累。 */
.card.wide {
  max-width: 720px;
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

h3 {
  margin: 0;
  font-size: var(--fs-base);
  font-weight: 600;
}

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

/* ------------------------------- 渠道列表 ------------------------------- */

.ch-list {
  display: flex;
  flex-direction: column;
}

/*
 * 渠道行：左边一块说明，右边一个按钮，测试结果要独占下方一整行。
 *
 * flex-wrap 绝对不能省。第三个子元素 `.test-result.wide` 用
 * `flex: 0 0 100%` 表示「占满整行」，而它只有在容器允许换行时才
 * 真的会折下去；在禁止换行的 flex 容器里，一个 basis 100% 的项
 * 会和前面两项一起硬挤在一行里，把 `.ch-main` 压到只剩一个字宽
 * ——「站内通知」四个字于是竖排成一列，下面那句提示也逐字竖排。
 *
 * 这个 bug 只在**点过「发测试通知」之后**才出现，因为 `.test-result`
 * 是 v-if 渲染的，没测过的行根本不存在第三个子元素。所以从截图上看
 * 是「站内通知这一行坏了、别的行是好的」，很容易误判成那一行特有的问题。
 */
.ch-row {
  display: flex;
  align-items: flex-start;
  flex-wrap: wrap;
  gap: var(--sp-3);
  padding: var(--sp-3) 0;
  border-top: 1px solid var(--hairline);
}

.ch-row:first-child {
  padding-top: 0;
  border-top: none;
}

.ch-main {
  flex: 1;
  min-width: 0;
}

.ch-title {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 7px;
}

.ch-name {
  color: var(--text);
  font-size: var(--fs-base);
  font-weight: 550;
}

/* 状态用一枚小 pip 而不是彩色胶囊：六行都是胶囊会显得整页在报警 */
.pip {
  padding: 1px 7px;
  border-radius: var(--radius-full);
  font-size: var(--fs-2xs);
  letter-spacing: 0.02em;
  white-space: nowrap;
}

.pip.ok {
  background: var(--success-soft);
  color: var(--success);
}

.pip.off {
  background: var(--bg-sunken);
  color: var(--text-faint);
}

.pip.bad {
  background: var(--danger-soft);
  color: var(--danger);
}

.ch-hint {
  margin-top: 2px;
  color: var(--text-faint);
  font-size: var(--fs-xs);
  line-height: 1.55;
}

.ch-detail {
  margin-top: 3px;
  color: var(--warning);
  font-size: var(--fs-xs);
  line-height: 1.55;
}

.ch-side {
  flex: 0 0 auto;
}

.ch-side-note {
  color: var(--text-ghost);
  font-size: var(--fs-2xs);
}

.cfg-list {
  display: flex;
  flex-direction: column;
  gap: 6px;
  margin-top: var(--sp-2);
}

.cfg {
  padding: 8px 10px;
  background: var(--bg-subtle);
  border-radius: var(--radius-sm);
}

.cfg-top {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 6px;
}

.cfg-name {
  color: var(--text);
  font-size: var(--fs-sm);
  font-weight: 550;
}

.cfg-err {
  margin-top: 3px;
  color: var(--danger);
  font-size: var(--fs-2xs);
  line-height: 1.5;
}

.cfg-actions {
  display: flex;
  gap: 4px;
  margin-top: 6px;
}

.test-result {
  margin-top: 5px;
  font-size: var(--fs-2xs);
  line-height: 1.55;
}

.test-result.ok {
  color: var(--success);
}

.test-result.bad {
  color: var(--danger);
}

/* 站内通知的测试结果在行尾，要跨过整行的宽度。
   配合 .ch-row 的 flex-wrap: wrap 才会真的折到下一行；见那里的注释。 */
.test-result.wide {
  flex: 1 0 100%;
  order: 9;
  margin-top: 2px;
}

.mini {
  padding: 3px 9px;
  background: var(--bg-elevated);
  border: 1px solid var(--border);
  border-radius: var(--radius-xs);
  color: var(--text-muted);
  font-size: var(--fs-2xs);
  transition:
    background-color var(--dur-fast) var(--ease),
    border-color var(--dur-fast) var(--ease),
    color var(--dur-fast) var(--ease);
}

.mini:hover:not(:disabled) {
  border-color: var(--border-strong);
  color: var(--text);
}

.mini.danger:hover:not(:disabled) {
  background: var(--danger-soft);
  border-color: var(--danger);
  color: var(--danger);
}

/* ------------------------------ 配置表单 ------------------------------- */

.cfg-form {
  display: flex;
  flex-direction: column;
  gap: var(--sp-3);
  padding: var(--sp-4);
  margin-top: var(--sp-3);
  background: var(--bg-subtle);
  border: 1px solid var(--border);
  border-radius: var(--radius);
}

.form-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: var(--sp-2);
}

.field {
  display: flex;
  flex-direction: column;
  gap: 5px;
}

.field-label {
  color: var(--text-faint);
  font-size: var(--fs-xs);
  font-weight: 600;
  letter-spacing: 0.08em;
  text-transform: uppercase;
}

.hint {
  margin: 0;
  color: var(--text-faint);
  font-size: var(--fs-xs);
  line-height: 1.55;
}

.check {
  display: flex;
  align-items: center;
  gap: 7px;
  color: var(--text-muted);
  font-size: var(--fs-sm);
}

.form-actions {
  display: flex;
  gap: 6px;
}

.btn.sm {
  padding: 5px 15px;
  font-size: var(--fs-sm);
}

/* ------------------------------ 浏览器推送 ------------------------------ */

.push-state {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: var(--sp-3);
  padding: var(--sp-3) 0;
  border-top: 1px solid var(--hairline);
}

.push-line {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 8px;
}

.push-count {
  color: var(--text-faint);
  font-size: var(--fs-xs);
}

.push-actions {
  flex: 0 0 auto;
}

.devices {
  display: flex;
  flex-direction: column;
  gap: 5px;
  padding-top: var(--sp-3);
  margin-top: var(--sp-2);
  border-top: 1px solid var(--hairline);
}

.device {
  display: flex;
  align-items: baseline;
  flex-wrap: wrap;
  gap: 8px;
  padding: 5px 0;
  font-size: var(--fs-xs);
}

.device-host {
  color: var(--text-muted);
}

.device-meta {
  overflow: hidden;
  max-width: 40ch;
  color: var(--text-ghost);
  font-size: var(--fs-2xs);
  text-overflow: ellipsis;
  white-space: nowrap;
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

/* ------------------------------- 修改密码 ------------------------------- */

.pwd-form {
  display: flex;
  flex-direction: column;
  gap: var(--sp-4);
}

/* 输入框出错时只换边框色 + 加一条左内阴影，不做抖动动画：
   密码框抖动在很多浏览器里会连带触发密码管理器的提示，
   反而盖住真正要读的错误文字。 */
.input.bad {
  border-color: var(--danger);
  box-shadow: inset 0 0 0 1px var(--danger);
}

.field-err {
  margin: 0;
  color: var(--danger);
  font-size: var(--fs-xs);
  line-height: 1.5;
}

/* -------------------------------- 动效 --------------------------------- */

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

.anim-scale-in {
  animation: scale-in var(--dur) var(--ease-out) both;
}

@media (prefers-reduced-motion: reduce) {
  .anim-scale-in {
    animation: none;
  }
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

  /* 渠道行在窄屏上折成一列：名称与按钮并排会挤到只剩 100px 给文字 */
  .ch-row {
    flex-direction: column;
    gap: var(--sp-2);
  }

  .ch-side {
    align-self: stretch;
  }

  .push-state {
    align-items: flex-start;
    flex-direction: column;
  }
}
</style>