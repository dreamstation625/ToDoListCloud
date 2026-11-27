/** 后端统一错误响应体。 */
export interface ApiErrorBody {
  code: string
  message: string
  fields?: Record<string, string>
}

/** 带业务错误码的异常。 */
export class ApiError extends Error {
  readonly code: string
  readonly status: number
  readonly fields?: Record<string, string>

  constructor(status: number, body: ApiErrorBody) {
    super(body.message)
    this.name = 'ApiError'
    this.status = status
    this.code = body.code
    this.fields = body.fields
  }
}

const CSRF_COOKIE = 'tdc_csrf'
const CSRF_HEADER = 'X-CSRF-Token'

/** 从 Cookie 读取双提交令牌。前端只读这一个非 HttpOnly 的 Cookie。 */
function csrfToken(): string {
  const match = document.cookie.match(new RegExp(`(?:^|; )${CSRF_COOKIE}=([^;]*)`))
  return match ? decodeURIComponent(match[1]) : ''
}

/**
 * 统一的请求封装。
 *
 * 写请求自动附带 CSRF 头；401 时抛出 ApiError，由调用方决定跳转登录。
 */
export async function request<T>(
  method: string,
  path: string,
  body?: unknown,
  init?: RequestInit,
): Promise<T> {
  const headers = new Headers(init?.headers)
  if (body !== undefined && !(body instanceof FormData)) {
    headers.set('Content-Type', 'application/json')
  }
  if (!['GET', 'HEAD', 'OPTIONS'].includes(method.toUpperCase())) {
    const token = csrfToken()
    if (token) headers.set(CSRF_HEADER, token)
  }

  const res = await fetch(path, {
    method,
    headers,
    credentials: 'same-origin',
    body:
      body === undefined
        ? undefined
        : body instanceof FormData
          ? body
          : JSON.stringify(body),
    ...init,
  })

  if (res.status === 204) {
    return undefined as T
  }

  const text = await res.text()
  const payload = text ? JSON.parse(text) : undefined

  if (!res.ok) {
    const fallback: ApiErrorBody = {
      code: 'internal.unexpected',
      message: `请求失败（HTTP ${res.status}）`,
    }
    throw new ApiError(res.status, (payload as ApiErrorBody) ?? fallback)
  }
  return payload as T
}

export const api = {
  get: <T>(path: string) => request<T>('GET', path),
  post: <T>(path: string, body?: unknown) => request<T>('POST', path, body),
  patch: <T>(path: string, body?: unknown) => request<T>('PATCH', path, body),
  del: <T>(path: string, body?: unknown) => request<T>('DELETE', path, body),
}

/**
 * 把对象拼成查询串，跳过空值。
 *
 * 空串、undefined、null 都不写进 URL：后端把 `?search=` 当成
 * 「检索空关键字」，与「不筛选」并不等价，会查不出任何结果。
 * false 保留，因为 `?overdue=false` 与省略的语义在服务端一致，
 * 但显式写出来更便于在日志里核对前端到底发了什么。
 */
export function buildQuery(params: Record<string, unknown>): string {
  const sp = new URLSearchParams()
  for (const [k, v] of Object.entries(params)) {
    if (v === undefined || v === null || v === '') continue
    if (Array.isArray(v)) {
      if (v.length === 0) continue
      sp.set(k, v.join(','))
      continue
    }
    sp.set(k, String(v))
  }
  const q = sp.toString()
  return q ? `?${q}` : ''
}