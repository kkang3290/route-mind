import { describe, expect, it, vi } from 'vitest'
import { ApiClient, ApiError, moneyMicros } from './client'

describe('administration boundary', () => {
 it('uses only same-origin cookies, and includes in-memory CSRF only on mutations', async () => {
  const fetcher = vi.fn().mockImplementation(async () => new Response(JSON.stringify({ data: { id: 'x' } }), { status: 200 }))
  const api = new ApiClient(fetcher)
  api.csrf = 'csrf-test'
  await api.data('state')
  await api.data('projects', { method: 'POST', body: { name: 'test' } })
  const [path, options] = fetcher.mock.calls[1]
  expect(path).toBe('/admin/api/v1/projects')
  expect(options.credentials).toBe('same-origin')
  expect(options.headers.get('X-CSRF-Token')).toBe('csrf-test')
  expect(options.headers.has('Authorization')).toBe(false)
  expect(fetcher.mock.calls[0][1].headers.has('X-CSRF-Token')).toBe(false)
  await expect(api.data('https://attacker.example')).rejects.toThrow()
  expect(fetcher).toHaveBeenCalledTimes(2)
 })
 it('accepts encoded resource identities without changing the origin', async () => {
 const fetcher=vi.fn().mockResolvedValue(new Response('{"data":{}}',{status:200}));const api=new ApiClient(fetcher)
 await api.data('principals/Team_A%3A1')
 expect(fetcher.mock.calls[0][0]).toBe('/admin/api/v1/principals/Team_A%3A1')
 })
 it.each(['projects/%2e%2e/%2e%2e/auth/logout','projects/%2F..%2Fauth','projects/%252e%252e/auth'])('rejects encoded traversal before sending %s',async(path)=>{
  const fetcher=vi.fn();const api=new ApiClient(fetcher)
  await expect(api.data(path,{method:'POST'})).rejects.toThrow('无效的管理接口路径')
  expect(fetcher).not.toHaveBeenCalled()
 })
 it('exposes conflicts without retrying a mutation', async () => {
  const fetcher = vi.fn().mockResolvedValue(new Response(JSON.stringify({ error: { code: 'conflict', message: 'revision changed' } }), { status: 409 }))
  const api = new ApiClient(fetcher)
  await expect(api.data('projects/p', { method: 'PUT', body: {} })).rejects.toMatchObject({ status: 409, code: 'conflict' })
  expect(fetcher).toHaveBeenCalledTimes(1)
  expect(new ApiError(401, 'unauthorized', 'expired').message).toContain('重新登录')
 })
 it('formats monetary strings without losing micro-dollar precision', () => {
  expect(moneyMicros('9007199254740993')).toBe('$9,007,199,254.740993')
  expect(moneyMicros('3')).toBe('$0.000003')
  expect(moneyMicros(null)).toBe('未定价')
 })
})
