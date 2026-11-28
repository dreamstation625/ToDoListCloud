<script setup lang="ts">
/**
 * 备份与恢复。
 *
 * 这一页的每一处设计都在防同一件事：**用户在不知道后果的情况下覆盖掉
 * 自己的全部数据**。所以：
 *
 *   1. 恢复分两步。上传后先预检、展示摘要（里面有多少任务、多少附件、
 *      有哪些警告），用户看完再点确认。一步到位的上传即恢复，会让
 *      「选错文件」直接变成「数据没了」。
 *   2. 确认框里明写「会覆盖当前全部数据」，并且要求输入备份的文件名
 *      片段才允许点。这道摩擦是刻意的——它是唯一一次不可撤销的操作。
 *   3. 恢复成功后服务端会撤销全部会话，页面必须跳登录。留在原地看着
 *      接口 401 会让用户以为恢复失败了。
 *
 * 另一条贯穿全页的：**状态要说清楚**。一次备份的 `pending` 既可能是
 * 「正在打包」也可能是「打包途中进程被杀」，界面上必须能区分，否则
 * 「定时备份到底跑过没有」永远没有答案。
 */
import { computed, onMounted, ref } from 'vue'
import { useRouter } from 'vue-router'
import AppShell from '@/components/AppShell.vue'
import { formatInstant } from '@/lib/datetime'
import {
  BACKUP_KIND_LABEL,
  BACKUP_STATE_LABEL,
  formatBytes,
  type BackupRun,
} from '@/lib/types'
import { describeSummary, downloadBackup, useBackupStore } from '@/stores/backup'
import { useAuthStore } from '@/stores/auth'
import { useWorkbenchStore } from '@/stores/workbench'

const store = useBackupStore()
const auth = useAuthStore()
const wb = useWorkbenchStore()
const router = useRouter()

const err = ref('')
const ok = ref('')

/** 待删除的备份 id。非空时弹确认。 */
const confirmingDelete = ref('')

/** 定时配置的本地编辑值。不直接绑 store，避免每次输入都发请求。 */
const dailyAt = ref('03:00')
const keep = ref(7)
const savingSettings = ref(false)

/** 恢复确认的输入框。要求用户抄一遍文件名，制造一次「真的要看」。 */
const confirmText = ref('')
const restoringID = ref('')

/** 上传用的 file input 引用。 */
const fileInput = ref<HTMLInputElement | null>(null)

onMounted(async () => {
  await store.load()
  await store.loadPending()
  if (store.settings) {
    dailyAt.value = store.settings.dailyAt
    keep.value = store.settings.keep
  }
})

/* -------------------------------- 列表 -------------------------------- */

/**
 * 列表按创建时间倒序，这里不再排：后端已经 ORDER BY created_at DESC。
 *
 * 但要把 state 分开呈现——失败的那几条必须显眼，否则用户会在
 * 「列表里有一堆备份」的错觉中，直到恢复时才发现最近三天的全失败了。
 */
const runs = computed(() => store.runs)

const lastGood = computed(() => runs.value.find((r) => r.state === 'published') ?? null)

const failedCount = computed(() => runs.value.filter((r) => r.state === 'failed').length)

/** 中文时间。备份时间要精确到分钟，因为用户是靠它区分同一天多次备份的。 */
function at(iso?: string): string {
  if (!iso) return '—'
  return formatInstant(iso, wb.timeZone)
}

/**
 * 一份备份的可读大小摘要。
 *
 * 「12.3 MB · 88 个任务 · 14 个附件」比单独一个大小有用得多：
 * 大小异常时（例如只有 2 KB）用户立刻能看出这份包是空的。
 */
function describeRun(r: BackupRun): string {
  const parts = [formatBytes(r.sizeBytes)]
  if (r.taskCount) parts.push(`${r.taskCount} 个任务`)
  if (r.attachmentCount) parts.push(`${r.attachmentCount} 个附件`)
  return parts.join(' · ')
}

/* ------------------------------ 生成备份 ------------------------------ */

async function createBackup(): Promise<void> {
  err.value = ''
  ok.value = ''
  const run = await store.create()
  if (run) {
    ok.value = `已生成 ${run.fileName}（${formatBytes(run.sizeBytes)}）`
  } else if (store.error) {
    err.value = store.error
  }
}

function askDelete(id: string): void {
  confirmingDelete.value = id
}

async function doDelete(id: string): Promise<void> {
  err.value = ''
  ok.value = ''
  try {
    await store.remove(id)
    confirmingDelete.value = ''
    ok.value = '已删除'
  } catch (e) {
    err.value = e instanceof Error ? e.message : '删除失败'
  }
}

/* ------------------------------ 定时设置 ------------------------------ */

const settingsDirty = computed(() => {
  if (!store.settings) return false
  return (
    store.settings.dailyAt !== dailyAt.value || store.settings.keep !== keep.value
  )
})

async function toggleEnabled(): Promise<void> {
  if (!store.settings) return
  err.value = ''
  try {
    await store.saveSettings({ enabled: !store.settings.enabled })
  } catch (e) {
    err.value = e instanceof Error ? e.message : '保存失败'
  }
}

async function saveSettings(): Promise<void> {
  savingSettings.value = true
  err.value = ''
  ok.value = ''
  try {
    await store.saveSettings({ dailyAt: dailyAt.value, keep: keep.value })
    ok.value = '定时配置已保存'
  } catch (e) {
    err.value = e instanceof Error ? e.message : '保存失败'
  } finally {
    savingSettings.value = false
  }
}

/* ------------------------------ 上传恢复 ------------------------------ */

/** 选文件后立刻上传预检。用户不需要再点一次「上传」。 */
async function onPickFile(ev: Event): Promise<void> {
  const input = ev.target as HTMLInputElement
  const file = input.files?.[0]
  // 清空 input 的 value：否则连续选同一个（改过内容的）文件不会触发 change，
  // 用户会以为点击没生效。
  input.value = ''
  if (!file) return

  err.value = ''
  ok.value = ''
  try {
    await store.upload(file)
  } catch (e) {
    err.value = e instanceof Error ? e.message : '上传失败'
  }
}

function pickFile(): void {
  fileInput.value?.click()
}

const uploadPct = computed(() => Math.round(store.uploadProgress * 100))

/* ------------------------------ 确认恢复 ------------------------------ */

const target = computed(() =>
  restoringID.value ? store.pending.find((p) => p.restoreId === restoringID.value) ?? null : null,
)

/** 用户要抄的片段：文件名的前 8 个字符。太长抄不动，太短没意义。 */
const confirmToken = computed(() => {
  const name = target.value?.summary.fileName ?? ''
  return name.slice(0, Math.min(8, name.length))
})

const canConfirm = computed(
  () => !!target.value && confirmText.value.trim() === confirmToken.value,
)

async function doRestore(): Promise<void> {
  const t = target.value
  if (!t || !canConfirm.value) return

  err.value = ''
  try {
    const res = await store.confirm(t.restoreId)
    // 恢复会撤销所有会话。这里必须让用户重新登录，否则接下来所有
    // 请求都是 401，而用户会以为恢复把数据弄坏了。
    await auth.fetchMe().catch(() => undefined)
    ok.value = `恢复完成，用时 ${res.durationSeconds} 秒。请重新登录。`
    restoringID.value = ''
    confirmText.value = ''
    // 会话已撤销，跳登录页并带上回跳地址。
    await router.replace({ name: 'login', query: { next: '/backups' } })
  } catch (e) {
    err.value = e instanceof Error ? e.message : '恢复失败'
  }
}

function cancelPending(id: string): void {
  store.dropPending(id)
  if (restoringID.value === id) {
    restoringID.value = ''
    confirmText.value = ''
  }
}

/* -------------------------------- 展示 -------------------------------- */

/** 状态徽标。pending 用蓝色，published 绿色，failed 红色。 */
function stateClass(s: string): string {
  if (s === 'published') return 'ok'
  if (s === 'failed') return 'bad'
  return 'wait'
}
</script>

<template>
  <AppShell>
    <header class="head">
      <div>
        <p class="eyebrow">数据</p>
        <h1 class="display">备份与恢复</h1>
      </div>
      <div class="head-side">
        <span v-if="lastGood" class="meta">
          最近成功：{{ at(lastGood.createdAt) }}
        </span>
        <span v-else-if="runs.length === 0 && !store.loading" class="meta warn-text">
          还没有任何备份
        </span>
      </div>
    </header>

    <p v-if="err" class="alert alert-error">{{ err }}</p>
    <p v-if="ok" class="alert alert-success">{{ ok }}</p>
    <p v-if="store.error && !err" class="alert alert-error">{{ store.error }}</p>

    <!-- 最近一次失败必须单独冒出来：列表里混着几条红的，用户不会去看。 -->
    <p v-if="failedCount > 0" class="alert alert-error">
      最近有 {{ failedCount }} 次备份失败。展开对应记录可以看到原因——
      常见的是磁盘空间不足。
    </p>

    <!-- ============================ 生成 ============================ -->
    <section class="block">
      <div class="block-head">
        <h2 class="sec-title">立即备份</h2>
        <button
          class="btn"
          type="button"
          :disabled="store.creating"
          @click="createBackup"
        >
          {{ store.creating ? '正在打包…' : '生成备份' }}
        </button>
      </div>
      <p class="block-hint">
        备份包含数据库、全部附件和重复历史，可以在另一台实例上完整恢复。
        打包过程会暂停附件的物理清理，因此中途删除附件不会产生「索引里有、
        包里没有」的残包。整个过程可能持续几十秒到几分钟。
      </p>
      <!-- 生成中的进度提示：没有它，用户看到的是一个静止的界面，
           最可能的动作是再点一次——而每点一次就是一次完整打包。 -->
      <div v-if="store.creating" class="progress">
        <span class="progress-bar" aria-hidden="true" />
        <span class="progress-text">正在导出数据库快照并打包附件…</span>
      </div>
    </section>

    <!-- ============================ 定时 ============================ -->
    <section v-if="store.settings" class="block">
      <div class="block-head">
        <h2 class="sec-title">定时备份</h2>
        <label class="switch">
          <input
            type="checkbox"
            :checked="store.settings.enabled"
            @change="toggleEnabled"
          />
          <span class="track" aria-hidden="true"><span class="knob" /></span>
          <span class="switch-text">{{ store.settings.enabled ? '已开启' : '未开启' }}</span>
        </label>
      </div>

      <div class="settings-row">
        <label class="inline-field">
          <span>每天</span>
          <input v-model="dailyAt" class="input time" type="time" :disabled="!store.settings.enabled" />
        </label>
        <label class="inline-field">
          <span>保留</span>
          <input
            v-model.number="keep"
            class="input num"
            type="number"
            min="1"
            max="365"
            :disabled="!store.settings.enabled"
          />
          <span>份</span>
        </label>
        <button
          class="btn btn-ghost sm"
          type="button"
          :disabled="!settingsDirty || savingSettings"
          @click="saveSettings"
        >
          {{ savingSettings ? '保存中…' : '保存' }}
        </button>
      </div>

      <p class="block-hint">
        保留份数只作用于定时备份；手动备份永不自动清理——你特意存下来的东西
        不该因为定时策略被删掉。改小保留份数会<strong>立刻</strong>按新值清理一次，
        而不是等下一次备份顺带处理。
      </p>
    </section>

    <!-- ============================ 列表 ============================ -->
    <section class="block">
      <div class="block-head">
        <h2 class="sec-title">备份记录</h2>
        <span class="count">{{ runs.length }} 份</span>
      </div>

      <div v-if="store.loading && !runs.length" class="sk-rows" aria-hidden="true">
        <div v-for="i in 3" :key="i" class="sk-row"><span class="skeleton line" /></div>
      </div>

      <p v-else-if="!runs.length" class="empty-hint quiet">
        还没有备份。先点上面的「生成备份」存一份当前状态。
      </p>

      <ul v-else class="runs">
        <li v-for="r in runs" :key="r.id" class="run" :class="stateClass(r.state)">
          <div class="run-main">
            <div class="run-top">
              <span class="run-state" :class="stateClass(r.state)">
                {{ BACKUP_STATE_LABEL[r.state] }}
              </span>
              <span class="run-kind">{{ BACKUP_KIND_LABEL[r.kind] }}</span>
              <span class="run-at">{{ at(r.createdAt) }}</span>
            </div>
            <p class="run-meta">
              <span class="mono">{{ r.fileName || '（尚未生成文件）' }}</span>
            </p>
            <p class="run-size">{{ describeRun(r) }}</p>
            <!-- 失败原因必须整段显示，不只显示一行摘要：
                 「磁盘满」和「权限不足」的处理方式完全不同。 -->
            <p v-if="r.state === 'failed' && r.error" class="run-err">{{ r.error }}</p>
            <p v-else-if="r.state === 'pending'" class="run-warn">
              这条记录停在「进行中」。若是刚刚点的，请稍候；若已经很久，
              说明打包过程中进程被中断，这份备份没有完成。
            </p>
          </div>

          <div class="run-actions">
            <button
              v-if="r.state === 'published'"
              class="mini"
              type="button"
              @click="downloadBackup(r.id)"
            >
              下载
            </button>
            <button
              v-if="confirmingDelete === r.id"
              class="mini danger"
              type="button"
              @click="doDelete(r.id)"
            >
              确认删除
            </button>
            <button
              v-else
              class="mini"
              type="button"
              @click="askDelete(r.id)"
            >
              删除
            </button>
            <button
              v-if="confirmingDelete === r.id"
              class="mini"
              type="button"
              @click="confirmingDelete = ''"
            >
              取消
            </button>
          </div>
        </li>
      </ul>
    </section>

    <!-- ============================ 恢复 ============================ -->
    <section class="block danger-block">
      <div class="block-head">
        <h2 class="sec-title">从备份恢复</h2>
      </div>
      <p class="block-hint">
        上传一个备份包，先做完整校验（格式、结构、哈希、数据库完整性、
        各表条数），通过后展示摘要，由你确认才真正执行。
        <strong class="warn-text">恢复会覆盖当前全部数据</strong>，
        恢复前会自动留一份当前数据库的快照。
      </p>

      <input
        ref="fileInput"
        class="sr-only"
        type="file"
        accept=".zip,application/zip"
        @change="onPickFile"
      />
      <div class="restore-actions">
        <button class="btn btn-ghost" type="button" :disabled="store.uploading" @click="pickFile">
          {{ store.uploading ? '上传中…' : '选择备份包上传' }}
        </button>
        <span class="meta">上限 20 GB</span>
      </div>

      <!-- 上传进度条。备份包可能几个 GB，没有进度时用户会刷新页面，
           那会中断上传。 -->
      <div v-if="store.uploading" class="progress">
        <span class="progress-fill" :style="{ width: uploadPct + '%' }" />
        <span class="progress-text">{{ uploadPct }}% · 正在上传，上传完成后会自动校验</span>
      </div>

      <!-- 待确认列表 -->
      <ul v-if="store.pending.length" class="pendings">
        <li v-for="p in store.pending" :key="p.restoreId" class="pending">
          <div class="pending-head">
            <span class="pending-name mono">{{ p.summary.fileName }}</span>
            <span class="pending-size">{{ formatBytes(p.summary.packageBytes) }}</span>
          </div>

          <div class="pending-body">
            <p class="pending-sum">{{ describeSummary(p.summary) }}</p>
            <p class="pending-meta">
              备份于 {{ p.summary.createdAt }} ·
              格式 v{{ p.summary.formatVersion }} ·
              已校验 {{ p.summary.verifiedFiles }} 个文件
            </p>
            <p v-if="p.summary.missingAttachments?.length" class="run-warn">
              打包时有 {{ p.summary.missingAttachments.length }} 个附件在磁盘上已找不到，
              恢复后这些附件会缺失。
            </p>
            <!-- warnings 由服务端给出。它们不阻断恢复，但必须念出来：
                 用户点确认时应该知道自己会失去什么。 -->
            <ul v-if="p.summary.warnings?.length" class="warns">
              <li v-for="(w, i) in p.summary.warnings" :key="i">{{ w }}</li>
            </ul>
          </div>

          <!-- 确认区 -->
          <div v-if="restoringID === p.restoreId" class="confirm-box">
            <p class="confirm-title">
              这一步不可撤销。确认后当前全部数据会被这份备份替换。
            </p>
            <p class="confirm-hint">
              请输入文件名前几位 <code>{{ confirmToken }}</code> 以继续：
            </p>
            <input
              v-model="confirmText"
              class="input"
              type="text"
              :placeholder="confirmToken"
              autocomplete="off"
            />
            <div class="confirm-actions">
              <button
                class="btn danger sm"
                type="button"
                :disabled="!canConfirm || store.restoring"
                @click="doRestore"
              >
                {{ store.restoring ? '正在恢复…' : '确认恢复' }}
              </button>
              <button
                class="btn btn-ghost sm"
                type="button"
                :disabled="store.restoring"
                @click="restoringID = ''; confirmText = ''"
              >
                取消
              </button>
            </div>
            <p v-if="store.restoring" class="confirm-hint">
              恢复期间实例不可写，所有写请求会返回 503。恢复完成后需要重新登录。
            </p>
          </div>

          <div v-else class="pending-actions">
            <button class="btn danger sm" type="button" @click="restoringID = p.restoreId">
              恢复这份备份
            </button>
            <button class="mini" type="button" @click="cancelPending(p.restoreId)">
              放弃
            </button>
          </div>
        </li>
      </ul>
    </section>
  </AppShell>
</template>

<style scoped>
.head {
  display: flex;
  align-items: flex-end;
  justify-content: space-between;
  gap: var(--sp-4);
  margin-bottom: var(--sp-5);
}

.head .eyebrow {
  margin-bottom: 5px;
}

h1 {
  margin: 0;
}

.meta {
  color: var(--text-ghost);
  font-size: var(--fs-2xs);
  font-variant-numeric: tabular-nums;
}

.warn-text {
  color: var(--warning);
}

.block {
  margin-bottom: var(--sp-8);
}

.block-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  flex-wrap: wrap;
  gap: var(--sp-3);
  margin-bottom: var(--sp-3);
}

.sec-title {
  margin: 0;
  color: var(--text);
  font-family: var(--font-display);
  font-size: var(--fs-xl);
  font-weight: 500;
  letter-spacing: -0.015em;
}

.block-hint {
  max-width: 72ch;
  margin: 0;
  color: var(--text-faint);
  font-size: var(--fs-xs);
  line-height: 1.7;
}

.block-hint strong {
  color: var(--text-muted);
  font-weight: 600;
}

.btn.sm {
  padding: 5px 13px;
  font-size: var(--fs-sm);
}

.count {
  color: var(--text-ghost);
  font-size: var(--fs-2xs);
}

/* -------------------------------- 进度 -------------------------------- */

.progress {
  position: relative;
  display: flex;
  align-items: center;
  gap: var(--sp-3);
  padding: 9px 12px;
  margin-top: var(--sp-3);
  overflow: hidden;
  background: var(--bg-sunken);
  border-radius: var(--radius-sm);
}

/* 不确定进度：一条来回跑的条。备份耗时不可预知，给一个假百分比
   比不给更糟——它会在 100% 停住然后继续等。 */
.progress-bar {
  position: absolute;
  top: 0;
  bottom: 0;
  width: 34%;
  background: linear-gradient(
    90deg,
    transparent,
    color-mix(in srgb, var(--accent) 26%, transparent),
    transparent
  );
  animation: sweep 1.4s linear infinite;
}

@keyframes sweep {
  from {
    left: -34%;
  }

  to {
    left: 100%;
  }
}

/* 确定进度：上传有真实字节数，给百分比 */
.progress-fill {
  position: absolute;
  top: 0;
  bottom: 0;
  left: 0;
  background: color-mix(in srgb, var(--accent) 16%, transparent);
  transition: width var(--dur) var(--ease);
}

.progress-text {
  position: relative;
  color: var(--text-muted);
  font-size: var(--fs-2xs);
  font-variant-numeric: tabular-nums;
}

/* -------------------------------- 开关 -------------------------------- */

.switch {
  display: inline-flex;
  align-items: center;
  gap: var(--sp-2);
  cursor: pointer;
}

.switch input {
  position: absolute;
  opacity: 0;
  pointer-events: none;
}

.track {
  position: relative;
  display: inline-block;
  width: 34px;
  height: 19px;
  background: var(--bg-sunken);
  border: 1px solid var(--border);
  border-radius: var(--radius-full);
  transition:
    background-color var(--dur-fast) var(--ease),
    border-color var(--dur-fast) var(--ease);
}

.knob {
  position: absolute;
  top: 2px;
  left: 2px;
  width: 13px;
  height: 13px;
  background: var(--bg-elevated);
  border-radius: var(--radius-full);
  box-shadow: var(--shadow-xs);
  transition: transform var(--dur) var(--ease-spring);
}

.switch input:checked + .track {
  background: var(--accent);
  border-color: transparent;
}

.switch input:checked + .track .knob {
  transform: translateX(15px);
}

.switch-text {
  color: var(--text-muted);
  font-size: var(--fs-xs);
}

/* ------------------------------- 定时设置 ------------------------------- */

.settings-row {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: var(--sp-3);
  margin-bottom: var(--sp-3);
}

.inline-field {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  color: var(--text-faint);
  font-size: var(--fs-xs);
}

.time {
  width: 106px;
  padding: 6px 9px;
  font-size: var(--fs-sm);
  font-variant-numeric: tabular-nums;
}

.num {
  width: 74px;
  padding: 6px 9px;
  font-size: var(--fs-sm);
  font-variant-numeric: tabular-nums;
  text-align: center;
}

/* -------------------------------- 列表 -------------------------------- */

.runs {
  display: flex;
  flex-direction: column;
  gap: var(--sp-2);
  padding: 0;
  margin: 0;
  list-style: none;
}

.run {
  display: flex;
  align-items: flex-start;
  gap: var(--sp-3);
  padding: 11px 13px;
  background: var(--bg-elevated);
  border: 1px solid var(--hairline);
  border-radius: var(--radius);
  transition: border-color var(--dur-fast) var(--ease);
}

.run:hover {
  border-color: var(--border);
}

/* 失败的记录加一道左侧红条：它们必须在一堆正常记录里被一眼看到 */
.run.bad {
  border-left: 2px solid var(--danger);
}

.run.wait {
  border-left: 2px solid var(--info);
}

.run-main {
  flex: 1;
  min-width: 0;
}

.run-top {
  display: flex;
  align-items: baseline;
  flex-wrap: wrap;
  gap: 7px;
}

.run-state {
  font-size: var(--fs-2xs);
  font-weight: 650;
  letter-spacing: 0.02em;
}

.run-state.ok {
  color: var(--success);
}

.run-state.bad {
  color: var(--danger);
}

.run-state.wait {
  color: var(--info);
}

.run-kind {
  padding: 0 5px;
  background: var(--bg-sunken);
  border-radius: var(--radius-xs);
  color: var(--text-ghost);
  font-size: var(--fs-2xs);
}

.run-at {
  color: var(--text-ghost);
  font-size: var(--fs-2xs);
  font-variant-numeric: tabular-nums;
}

.run-meta {
  margin: 2px 0 0;
  color: var(--text-muted);
  font-size: var(--fs-xs);
}

.mono {
  font-family: var(--font-mono);
  overflow-wrap: anywhere;
}

.run-size {
  margin: 1px 0 0;
  color: var(--text-ghost);
  font-size: var(--fs-2xs);
  font-variant-numeric: tabular-nums;
}

.run-err {
  margin: 4px 0 0;
  color: var(--danger);
  font-size: var(--fs-2xs);
  line-height: 1.55;
  overflow-wrap: anywhere;
}

.run-warn {
  margin: 4px 0 0;
  color: var(--warning);
  font-size: var(--fs-2xs);
  line-height: 1.55;
}

.run-actions {
  display: flex;
  flex: 0 0 auto;
  flex-wrap: wrap;
  gap: 4px;
}

.mini {
  padding: 3px 9px;
  background: transparent;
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
  background: var(--bg-subtle);
  border-color: var(--border-strong);
  color: var(--text);
}

.mini.danger {
  border-color: var(--danger);
  color: var(--danger);
}

.mini.danger:hover:not(:disabled) {
  background: var(--danger-soft);
}

.sk-rows {
  display: flex;
  flex-direction: column;
  gap: var(--sp-2);
}

.sk-row {
  padding: 16px 13px;
  background: var(--bg-elevated);
  border: 1px solid var(--hairline);
  border-radius: var(--radius);
}

.skeleton.line {
  height: 10px;
  border-radius: var(--radius-xs);
}

.empty-hint.quiet {
  max-width: none;
  padding: var(--sp-5) 0;
  color: var(--text-ghost);
}

/* -------------------------------- 恢复 -------------------------------- */

.danger-block {
  padding-top: var(--sp-4);
  border-top: 1px solid var(--hairline);
}

.restore-actions {
  display: flex;
  align-items: center;
  gap: var(--sp-3);
  margin-top: var(--sp-3);
}

.sr-only {
  position: absolute;
  width: 1px;
  height: 1px;
  padding: 0;
  overflow: hidden;
  border: 0;
  clip: rect(0 0 0 0);
  white-space: nowrap;
}

.pendings {
  display: flex;
  flex-direction: column;
  gap: var(--sp-3);
  padding: 0;
  margin-top: var(--sp-4);
  list-style: none;
}

.pending {
  display: flex;
  flex-direction: column;
  gap: var(--sp-3);
  padding: var(--sp-3);
  background: var(--bg-subtle);
  border: 1px solid var(--border);
  border-left: 2px solid var(--warning);
  border-radius: var(--radius);
}

.pending-head {
  display: flex;
  align-items: baseline;
  justify-content: space-between;
  gap: var(--sp-3);
}

.pending-name {
  color: var(--text);
  font-size: var(--fs-sm);
  font-weight: 550;
}

.pending-size {
  flex: 0 0 auto;
  color: var(--text-ghost);
  font-size: var(--fs-2xs);
  font-variant-numeric: tabular-nums;
}

.pending-body {
  display: flex;
  flex-direction: column;
  gap: 2px;
}

.pending-sum {
  margin: 0;
  color: var(--text-muted);
  font-size: var(--fs-sm);
}

.pending-meta {
  margin: 0;
  color: var(--text-ghost);
  font-size: var(--fs-2xs);
  line-height: 1.55;
}

.warns {
  padding-left: 16px;
  margin: 4px 0 0;
  color: var(--warning);
  font-size: var(--fs-2xs);
  line-height: 1.6;
}

.pending-actions {
  display: flex;
  align-items: center;
  gap: var(--sp-2);
}

/* 确认框：加一层内描边把它从卡片里「抬」出来。
   这一步是整页最需要慢下来的地方，视觉上必须换个层级。 */
.confirm-box {
  display: flex;
  flex-direction: column;
  gap: var(--sp-2);
  padding: var(--sp-3);
  background: var(--danger-soft);
  border: 1px solid var(--danger-ring);
  border-radius: var(--radius-sm);
}

.confirm-title {
  margin: 0;
  color: var(--danger);
  font-size: var(--fs-sm);
  font-weight: 600;
  line-height: 1.55;
}

.confirm-hint {
  margin: 0;
  color: var(--text-muted);
  font-size: var(--fs-2xs);
  line-height: 1.6;
}

.confirm-hint code {
  padding: 1px 4px;
  background: hsl(0 0% 100% / 60%);
  border-radius: 3px;
  color: var(--text);
  font-family: var(--font-mono);
  font-size: 11px;
}

.confirm-actions {
  display: flex;
  gap: var(--sp-2);
}

@media (max-width: 720px) {
  .head {
    align-items: flex-start;
    flex-direction: column;
    gap: var(--sp-2);
  }

  .run {
    flex-direction: column;
  }

  .run-actions {
    align-self: flex-end;
  }
}
</style>