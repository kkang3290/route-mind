import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { afterEach, expect, it, vi } from 'vitest'
import { MemoryRouter } from 'react-router-dom'
import { App } from './App'

afterEach(() => vi.unstubAllGlobals())
it('shows cookie-session login, clears the credential, and loads actual API data', async () => {
 let loggedIn = false
 const calls: string[]=[]
 vi.stubGlobal('fetch', vi.fn(async (path: string, options?: RequestInit) => {
  calls.push(path)
  if (path.endsWith('/auth/session')) return new Response(JSON.stringify(loggedIn ? {data:{id:'s',platform:true,csrf_token:'csrf',expires_at:'2099-01-01T00:00:00Z'}} : {error:{code:'unauthorized',message:'login'}}),{status:loggedIn?200:401})
  if (path.endsWith('/auth/login')) { expect(JSON.parse(String(options?.body)).credential).toBe('a-long-admin-credential');loggedIn=true;return new Response(JSON.stringify({data:{id:'s',platform:true,csrf_token:'csrf',expires_at:'2099-01-01T00:00:00Z'}})) }
  if (path.includes('/usage')) return new Response(JSON.stringify({data:{from:'2026-12-01T00:00:00Z',to:'2026-12-02T00:00:00Z',totals:{attempts:7,input_tokens:42,output_tokens:8,cost_micros:'13',unknown_count:2,unpriced_count:1},series:[],top_models:[]}}))
  if (path.endsWith('/state')) return new Response(JSON.stringify({data:{desired_revision:1,revision:1,draining:false}}))
  return new Response(JSON.stringify({data:[]}))
 }))
 render(<MemoryRouter initialEntries={['/']}><App /></MemoryRouter>)
 const credential=await screen.findByLabelText('管理员凭据')
 fireEvent.change(credential,{target:{value:'a-long-admin-credential'}})
 fireEvent.click(screen.getByRole('button',{name:'登录控制台'}))
 expect(await screen.findByRole('heading',{name:'网关概览'})).toBeInTheDocument()
 await waitFor(()=>expect(screen.getByText('$0.000013')).toBeInTheDocument())
 expect(calls.some(path=>path.includes('/usage'))).toBe(true)
 expect(window.localStorage.length).toBe(0)
 expect(screen.queryByDisplayValue('a-long-admin-credential')).not.toBeInTheDocument()
})
it.each([['/keys','API 密钥'],['/connections','渠道与资源'],['/models','逻辑模型'],['/policies','配额与预算'],['/requests','请求账本'],['/revisions','配置发布'],['/audit','管理审计']])('mounts the real %s administration page',async(path,title)=>{
 vi.stubGlobal('fetch',vi.fn(async(path:string)=>new Response(JSON.stringify(path.endsWith('/auth/session')?{data:{id:'s',platform:true,csrf_token:'csrf',expires_at:'2099-01-01T00:00:00Z'}}:path.endsWith('/state')?{data:{revision:1,desired_revision:1,draining:false}}:{data:[]}))))
 render(<MemoryRouter initialEntries={[path]}><App/></MemoryRouter>)
 expect(await screen.findByRole('heading',{name:title})).toBeInTheDocument()
})
it('does not render model or administrator data as executable HTML', async()=>{
 vi.stubGlobal('fetch',vi.fn(async(path:string)=>new Response(JSON.stringify(path.endsWith('/auth/session')?{data:{id:'s',platform:true,csrf_token:'csrf',expires_at:'2099-01-01T00:00:00Z'}}:{data:[{id:'<img src=x onerror=alert(1)>',name:'<script>alert(1)</script>',kind:'tenants',enabled:true,revision:1,policy:{},models:null,providers:null,created_at:'2026-12-01T00:00:00Z'}]}))))
 const {container}=render(<MemoryRouter initialEntries={['/tenants']}><App /></MemoryRouter>)
 expect(await screen.findByText('<script>alert(1)</script>')).toBeInTheDocument()
 expect(container.querySelector('script, img')).toBeNull()
})
