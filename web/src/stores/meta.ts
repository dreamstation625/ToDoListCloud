import { defineStore } from 'pinia'
import { ref } from 'vue'
import { api } from '@/lib/api'

/**
 * 实例基本信息（`GET /api/v1/meta`）。
 *
 * 只做一件事：让界面能显示当前跑的是哪个版本。这一点在自托管场景里
 * 比看起来重要——用户同时可能有「下载的发行包」「自己 build.sh 编的」
 * 「docker pull 的 latest」三份东西，升级完打开页面，第一眼想知道的就是
 * 「我现在跑的是不是新的那个」。
 *
 * 为什么不把它塞进 auth store：这个端点是免鉴权的，登录页也用得上
 * （登录页底部同样显示版本）。挂在 auth 上会让「未登录」这条路径被迫
 * 依赖一个本该与登录无关的状态。
 */
export const useMetaStore = defineStore('meta', () => {
  /** 服务端版本号。未取到前是空串，界面据此决定要不要显示。 */
  const version = ref('')
  /** 提交短哈希与构建时间，用作 title 提示，不占版面。 */
  const commit = ref('')
  const builtAt = ref('')

  /**
   * 只在成功时写值，失败时保持空。
   *
   * 刻意不把失败暴露成错误态：版本号是页脚上的一个装饰性信息，
   * 为它弹一个「加载失败」的提示属于喧宾夺主。取不到就不显示，
   * 界面上少一行，功能一点不受影响。
   */
  async function load(): Promise<void> {
    if (version.value) return
    try {
      const data = await api.get<{
        version?: string
        commit?: string
        builtAt?: string
      }>('/api/v1/meta')
      version.value = (data.version ?? '').trim()
      commit.value = (data.commit ?? '').trim()
      builtAt.value = (data.builtAt ?? '').trim()
    } catch {
      // 见上方注释：静默降级。
    }
  }

  return { version, commit, builtAt, load }
})