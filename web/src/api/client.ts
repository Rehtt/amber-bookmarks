import type { APIToken, CreatedAPIToken } from './types'

/** 后端返回的错误：{"error":{"code","message","existing_id?"}} */
export class ApiError extends Error {
  readonly status: number
  readonly code: string
  readonly existingId?: number

  constructor(status: number, code: string, message: string, existingId?: number) {
    super(message)
    this.name = 'ApiError'
    this.status = status
    this.code = code
    this.existingId = existingId
  }
}

let unauthorizedHandler: (() => void) | null = null

/** 登录失效时的回调。登录相关接口（/api/auth/*）自己的 401 不触发它。 */
export function setUnauthorizedHandler(fn: (() => void) | null) {
  unauthorizedHandler = fn
}

interface ErrorBody {
  error?: { code?: unknown; message?: unknown; existing_id?: unknown }
}

function toApiError(status: number, data: unknown): ApiError {
  const e = (data as ErrorBody | undefined)?.error
  if (e && typeof e.code === 'string' && typeof e.message === 'string') {
    return new ApiError(status, e.code, e.message, typeof e.existing_id === 'number' ? e.existing_id : undefined)
  }
  return new ApiError(status, 'http_error', `请求失败（HTTP ${status}）`)
}

/** 用同源相对路径调用后端 API。成功时返回解析后的 JSON，204 返回 undefined。 */
export async function api<T>(method: string, path: string, body?: unknown): Promise<T> {
  const headers: Record<string, string> = {}
  const init: RequestInit = { method, headers, credentials: 'same-origin' }
  if (body instanceof FormData) {
    init.body = body
  } else if (body !== undefined) {
    headers['Content-Type'] = 'application/json'
    init.body = JSON.stringify(body)
  }

  let res: Response
  try {
    res = await fetch(path, init)
  } catch {
    throw new ApiError(0, 'network', '无法连接服务器')
  }

  if (res.status === 204) return undefined as T

  const text = await res.text()
  let data: unknown
  if (text) {
    try {
      data = JSON.parse(text)
    } catch {
      data = undefined
    }
  }

  if (!res.ok) {
    if (res.status === 401 && !path.startsWith('/api/auth/')) unauthorizedHandler?.()
    throw toApiError(res.status, data)
  }
  return data as T
}

export async function listAPITokens(): Promise<APIToken[]> {
  return (await api<{ items: APIToken[] }>('GET', '/api/tokens')).items
}

export function createAPIToken(name: string): Promise<CreatedAPIToken> {
  return api<CreatedAPIToken>('POST', '/api/tokens', { name })
}

export function revokeAPIToken(id: number): Promise<void> {
  return api<void>('DELETE', `/api/tokens/${id}`)
}

export function errorMessage(err: unknown): string {
  return err instanceof Error ? err.message : '发生未知错误'
}
