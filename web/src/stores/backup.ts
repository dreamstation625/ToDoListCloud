import { defineStore } from 'pinia'
import { ref } from 'vue'
import { api, ApiError } from '@/lib/api'
import type {
  BackupRun,
  BackupSettings,
  PendingRestore,
  RestoreSummary,
} from '@/lib/types'
import { describe } from './stats'

/**
 * 备份与恢复的状态。
 *
 * 恢复被拆成两段（上传预检 → 确认执行），因此这里也保留两段状态：
 * `pending` 是已经预检通过、等用户确认的那份，`lastResult` 是刚完成
 * 那一次的结果。两者的区别不只是数据形状——前者可以被丢弃，后者
 * 意味着会话已经被撤销，页面必须跳登录。
 */
export const useBackupStore = defineStore('backup', () => {
  const runs = ref<BackupRun[]>([])
  const settings = ref<BackupSettings | null>(null)
  const pending = ref<PendingRestore[]>([])

  const loading = ref(false)
  const error = ref('')

  /** 正在生成备份。生成是同步请求，可能跑几十秒。 */
  const creating = ref(false)

  /** 上传 + 预检进行中。 */
  const uploading = ref(false)
  /** 上传进度（0~1）。fetch 没有上传进度事件，这里用 XMLHttpRequest。 */
  const uploadProgress = ref(0)

  /** 确认恢复进行中。这段时间整个实例不可写。 */
  const restoring = ref(false)

  /** 刚完成的一次恢复。有值时页面应该跳登录。 */
  const lastResult = ref<{ restoredAt: string; durationSeconds: number } | null>(null)

  async function load(): Promise<void> {
    loading.value = true
    error.value = ''
    try {
      const res = await api.get<{ items: BackupRun[]; settings: BackupSettings }>(
        '/api/v1/backups',
      )
      runs.value = res.items ?? []
      settings.value = res.settings ?? null
    } catch (e) {
      error.value = describe(e)
      runs.value = []
    } finally {
      loading.value = false
    }
  }

  /**
   * 立即生成一份手动备份。
   *
   * 这个请求可能要跑几十秒到几分钟（打包整个数据库加全部附件）。
   * 界面上必须给出「正在进行」的明确反馈，否则用户会以为按钮没生效
   * 而反复点击——每点一次就是一次完整的打包，磁盘会被瞬间写满。
   */
  async function create(): Promise<BackupRun | null> {
    if (creating.value) return null
    creating.value = true
    error.value = ''
    try {
      const run = await api.post<BackupRun>('/api/v1/backups', {})
      // 插到最前面而不是整表重拉：生成刚完成，这份一定是最新的，
      // 而重拉一次列表会多一个来回，用户在这段时间里看不到结果。
      runs.value = [run, ...runs.value.filter((r) => r.id !== run.id)]
      return run
    } catch (e) {
      error.value = describe(e)
      return null
    } finally {
      creating.value = false
    }
  }

  async function remove(id: string): Promise<void> {
    error.value = ''
    try {
      await api.del(`/api/v1/backups/${id}`)
      runs.value = runs.value.filter((r) => r.id !== id)
    } catch (e) {
      error.value = describe(e)
      throw e
    }
  }

  async function saveSettings(patch: Partial<BackupSettings>): Promise<void> {
    error.value = ''
    try {
      settings.value = await api.patch<BackupSettings>('/api/v1/backup-settings', patch)
      // 改小保留份数会在服务端立刻清理，列表要跟着变。
      await load()
    } catch (e) {
      error.value = describe(e)
      throw e
    }
  }

  /**
   * 上传备份包并预检。
   *
   * 用 XMLHttpRequest 而不是 fetch：备份包可能是几个 GB，上传要几十秒
   * 到几分钟，而 fetch 没有上传进度事件。没有进度条时用户面对一个
   * 静止的界面，最可能的动作是刷新页面——那会中断上传，白等一场。
   */
  function upload(file: File): Promise<PendingRestore> {
    uploading.value = true
    uploadProgress.value = 0
    error.value = ''

    return new Promise((resolve, reject) => {
      const form = new FormData()
      form.append('file', file)

      const xhr = new XMLHttpRequest()
      xhr.open('POST', '/api/v1/backup-restores')
      xhr.withCredentials = true

      // CSRF 双提交令牌。这里是手写请求，request() 里的自动附带用不上。
      const m = document.cookie.match(/(?:^|; )tdc_csrf=([^;]*)/)
      if (m) xhr.setRequestHeader('X-CSRF-Token', decodeURIComponent(m[1]))

      xhr.upload.onprogress = (ev) => {
        if (ev.lengthComputable) uploadProgress.value = ev.loaded / ev.total
      }

      xhr.onload = () => {
        uploading.value = false
        let payload: unknown = undefined
        try {
          payload = xhr.responseText ? JSON.parse(xhr.responseText) : undefined
        } catch {
          // 服务端返回了非 JSON（例如反代返回的 HTML 错误页）。
          payload = undefined
        }
        if (xhr.status >= 200 && xhr.status < 300) {
          const p = payload as PendingRestore
          pending.value = [p, ...pending.value.filter((x) => x.restoreId !== p.restoreId)]
          resolve(p)
          return
        }
        const body = (payload as { code?: string; message?: string }) ?? {
          code: 'internal.unexpected',
          message: `上传失败（HTTP ${xhr.status}）`,
        }
        const err = new ApiError(xhr.status, {
          code: body.code ?? 'internal.unexpected',
          message: body.message ?? `上传失败（HTTP ${xhr.status}）`,
        })
        error.value = err.message
        reject(err)
      }

      xhr.onerror = () => {
        uploading.value = false
        const err = new ApiError(0, {
          code: 'network.error',
          message: '上传中断，请检查网络后重试',
        })
        error.value = err.message
        reject(err)
      }

      xhr.onabort = () => {
        uploading.value = false
        reject(new ApiError(0, { code: 'network.aborted', message: '上传已取消' }))
      }

      xhr.send(form)
    })
  }

  async function loadPending(): Promise<void> {
    try {
      const res = await api.get<{ items: PendingRestore[] }>('/api/v1/backup-restores')
      pending.value = res.items ?? []
    } catch {
      // 待确认列表拉不到不影响主流程（直接上传就行），静默。
      pending.value = []
    }
  }

  function dropPending(id: string): void {
    pending.value = pending.value.filter((p) => p.restoreId !== id)
  }

  /**
   * 确认执行恢复。
   *
   * 成功后服务端会撤销全部会话，所以这里**必须**让调用方跳登录页；
   * 继续留在页面上会看到接口 401，而用户不知道那是因为恢复成功。
   */
  async function confirm(id: string): Promise<{ restoredAt: string; durationSeconds: number }> {
    restoring.value = true
    error.value = ''
    try {
      const res = await api.post<{
        restored: boolean
        restoredAt: string
        durationSeconds: number
        sessionsRevoked: boolean
        requiresReauth: boolean
      }>(`/api/v1/backup-restores/${id}/confirm`)
      dropPending(id)
      lastResult.value = {
        restoredAt: res.restoredAt,
        durationSeconds: res.durationSeconds,
      }
      return lastResult.value
    } catch (e) {
      error.value = describe(e)
      throw e
    } finally {
      restoring.value = false
    }
  }

  return {
    runs,
    settings,
    pending,
    loading,
    error,
    creating,
    uploading,
    uploadProgress,
    restoring,
    lastResult,
    load,
    create,
    remove,
    saveSettings,
    upload,
    loadPending,
    dropPending,
    confirm,
  }
})

/** 下载备份包。
 *
 * 走一个隐藏的 <a> 而不是 fetch + Blob：备份包可能有几个 GB，
 * 用 Blob 会把它整个读进内存。让浏览器自己走下载通道才能流式落盘，
 * 也才能显示浏览器原生的下载进度。
 *
 * 代价是拿不到错误——404 时浏览器会跳到那个 URL 然后显示 JSON。
 * 因此调用前先确认这份备份是 published 的。
 */
export function downloadBackup(id: string): void {
  const a = document.createElement('a')
  a.href = `/api/v1/backups/${id}/download`
  a.rel = 'noopener'
  document.body.appendChild(a)
  a.click()
  a.remove()
}

/**
 * 导出的下载。与备份同理，用 <a> 让浏览器流式落盘。
 *
 * 文件名由服务端在 Content-Disposition 里给，这里不用管。
 */
export function downloadExport(path: string): void {
  const a = document.createElement('a')
  a.href = path
  a.rel = 'noopener'
  document.body.appendChild(a)
  a.click()
  a.remove()
}

/** 由摘要算一句「恢复后会怎样」。给确认页用。 */
export function describeSummary(s: RestoreSummary): string {
  const parts: string[] = []
  if (s.counts?.tasks != null) parts.push(`${s.counts.tasks} 个任务`)
  if (s.attachmentFiles > 0) parts.push(`${s.attachmentFiles} 个附件`)
  if (s.counts?.workLogs != null) parts.push(`${s.counts.workLogs} 条工时`)
  if (!parts.length) return '这份备份里没有可恢复的数据'
  return parts.join(' · ')
}