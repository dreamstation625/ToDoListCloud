import { defineStore } from 'pinia'
import { ref } from 'vue'
import { api } from '@/lib/api'

/**
 * 实例的初始化状态（`GET /api/v1/setup`）。
 *
 * 单独一个 store 而不是塞进 meta：meta 的语义是「实例静态信息」，
 * 会随版本一直加字段，而且可以在一个会话内随便缓存；needsSetup 是
 * **会变**的状态——设置完账号它就从 true 变成 false了，混在一起会
 * 让「meta 可以缓存」这个前提失效。
 */
export const useSetupStore = defineStore('setup', () => {
  /** 还没建过账号。为 null 表示还没查过。 */
  const needsSetup = ref<boolean | null>(null)
  /** 管理员用环境变量配了账号。此时界面不该再引导用户创建。 */
  const bootstrapConfigured = ref(false)
  /** 新建账号时预填的时区。 */
  const defaultTimeZone = ref('')
  /** 新建账号时预填的用户名。由服务端给，避免前端写死一份。 */
  const defaultUsername = ref('')

  /**
   * 查一次状态。
   *
   * 失败时**不**把 needsSetup 置成 false：那会让界面上直接出现登录
   * 表单，而用户还没有账号，两边都走不通。保持 null，界面按「正在
   * 确认」处理并允许重试。
   */
  async function load(): Promise<void> {
    const data = await api.get<{
      needsSetup?: boolean
      defaultTimeZone?: string
      defaultUsername?: string
      bootstrapConfigured?: boolean
    }>('/api/v1/setup')
    needsSetup.value = data.needsSetup === true
    defaultTimeZone.value = (data.defaultTimeZone ?? '').trim()
    defaultUsername.value = (data.defaultUsername ?? '').trim()
    bootstrapConfigured.value = data.bootstrapConfigured === true
  }

  /**
   * 创建第一位使用者。成功后服务端直接下发会话 Cookie，
   * 所以下一步是 fetchMe 而不是再要求登录一次。
   */
  async function create(username: string, password: string, timeZone: string): Promise<void> {
    await api.post('/api/v1/setup', { username, password, timeZone })
    // 建完就不是「待设置」了。主动改掉，避免路由守卫在拿到
    // fetchMe 结果之前又把人弹回设置页。
    needsSetup.value = false
  }

  /** 供 409 之后调用：服务端说已经初始化过了，本地状态跟着纠正。 */
  function markConfigured(): void {
    needsSetup.value = false
  }

  return { needsSetup, bootstrapConfigured, defaultTimeZone, defaultUsername, load, create, markConfigured }
})