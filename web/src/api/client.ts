import type { components } from './schema'
export type DTO<K extends keyof components['schemas']> = components['schemas'][K]
export interface Page<T> { data: T[]; next_cursor?: string }

export class ApiError extends Error {
 constructor(public status: number, public code: string, detail: string, preserveDetail = false) {
  super(
   preserveDetail
    ? detail
    : status === 401
     ? '会话已过期，请重新登录。'
     : status === 409 && code === 'conflict'
      ? '数据已被其他操作修改，请刷新后重试。'
      : detail,
  )
 }
}
interface Options { method?: 'GET' | 'POST' | 'PUT'; body?: unknown; signal?: AbortSignal }
export class ApiClient {
 csrf: string | null = null
 constructor(private fetcher: typeof fetch = (...args) => fetch(...args)) {}
 async request<T>(path: string, options: Options = {}): Promise<T> {
  let safe = false
  try {
   const pathname=path.split('?')[0]
   safe=/^[a-z][a-zA-Z0-9_@:.%/-]*(?:\?[^#]*)?$/.test(path)&&!path.includes('://')&&pathname.split('/').every(segment=>/^[a-zA-Z0-9_@:.-]+$/.test(decodeURIComponent(segment))&&!decodeURIComponent(segment).includes('..'))
  } catch { /* malformed escapes are not resource identities */ }
  if(!safe)throw new Error('无效的管理接口路径')
  const method = options.method ?? 'GET'
  const headers = new Headers({ Accept: 'application/json' })
  if (options.body !== undefined) headers.set('Content-Type', 'application/json')
  if (method !== 'GET' && this.csrf) headers.set('X-CSRF-Token', this.csrf)
  const response = await this.fetcher(`/admin/api/v1/${path}`, { method, headers, credentials: 'same-origin', cache: 'no-store', signal: options.signal, body: options.body === undefined ? undefined : JSON.stringify(options.body) })
  if (!response.ok) {
   let code = 'request_failed', message = '请求失败，请稍后重试。'
   try { const error = (await response.json()).error; if (typeof error?.code === 'string') code = error.code; if (typeof error?.message === 'string') message = error.message } catch { /* never render upstream HTML */ }
   const authProbe = path === 'auth/login' || path === 'auth/session' || path === 'auth/activate'
   if (response.status === 401 && !authProbe) { this.csrf = null; window.dispatchEvent(new Event('route-mind:session-expired')) }
   throw new ApiError(response.status, code, message, path === 'auth/login' && response.status === 401)
  }
  if (response.status === 204) return undefined as T
  return response.json() as Promise<T>
 }
 async data<T>(path: string, options: Options = {}): Promise<T> { return (await this.request<{ data: T }>(path, options))?.data }
}
export const api = new ApiClient()
export function moneyMicros(value: string | number | null | undefined): string {
 if (value === null || value === undefined) return '未定价'
 const raw = String(value)
 if (!/^-?\d{1,30}$/.test(raw) || typeof value === 'number' && !Number.isSafeInteger(value)) return '金额超出精确显示范围'
 const n = BigInt(raw), positive = n < 0n ? -n : n
 const tail = (positive % 1_000_000n).toString().padStart(6, '0').replace(/0+$/, '').padEnd(2, '0')
 return `${n < 0n ? '-' : ''}$${(positive / 1_000_000n).toLocaleString('en-US')}.${tail}`
}
export const count = (n: number) => new Intl.NumberFormat('zh-CN').format(n)
export const dateTime = (s: string) => new Date(s).toLocaleString('zh-CN', { hour12: false })
