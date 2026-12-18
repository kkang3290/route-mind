import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { afterEach, expect, it, vi } from 'vitest'
import { Requests } from './Requests'
afterEach(()=>vi.unstubAllGlobals())
it('shows unknown holds and reconciles only after confirmation with usage, reason, and CAS',async()=>{
 let saved:unknown
 const attemptURLs:string[]=[]
 const request={id:'r1',project_id:'default',principal_id:'p',key_id:'k',route:'/v1/chat/completions',model:'small',status:'failed',delivery:'failed',started_at:'2026-12-01T00:00:00Z',config_revision:1,http_status:200,error_code:'upstream',stream:true}
 const attempt={id:'a1',request_id:'r1',model:'small',deployment:'d',provider:'mock',resource:'pool',phase:'respond',state:'unknown',version:4,usage_known:false,reserved_cost_micros:25,cost_micros:null,input_tokens:0,output_tokens:0,started_at:'2026-12-01T00:00:00Z',duration_ns:1000000000,first_token_ns:500000000,error_code:'upstream'}
 vi.stubGlobal('fetch',vi.fn(async(path:string,options:RequestInit)=>{
  if(path.includes('/attempts'))attemptURLs.push(path)
  if(options.method==='POST')saved=JSON.parse(String(options.body))
  return new Response(JSON.stringify({data:path.includes('/events')?[]:path.includes('/reconciliations')?{...attempt,state:'settled'}:path.includes('/attempts')?[attempt]:[request]}))
 }))
 render(<QueryClientProvider client={new QueryClient({defaultOptions:{queries:{retry:false}}})}><Requests/></QueryClientProvider>)
 fireEvent.change(screen.getByLabelText('执行状态'),{target:{value:'failed'}})
 fireEvent.click(await screen.findByRole('button',{name:'查看请求 r1'}))
 expect(await screen.findByText('$0.000025')).toBeInTheDocument()
 expect(attemptURLs.some(u=>u.includes('state=failed'))).toBe(false)
 fireEvent.click(screen.getByRole('button',{name:'查看 attempt a1'}))
 fireEvent.change(await screen.findByLabelText('已核实输入 Token'),{target:{value:'12'}})
 fireEvent.change(screen.getByLabelText('已核实输出 Token'),{target:{value:'3'}})
 fireEvent.change(screen.getByLabelText('对账原因 / 证据引用'),{target:{value:'供应商记录 ticket-123 已核实'}})
 fireEvent.click(screen.getByRole('button',{name:'提交对账'}))
 expect(saved).toBeUndefined()
 fireEvent.click(screen.getByRole('button',{name:'确认提交对账'}))
 await waitFor(()=>expect(saved).toEqual({version:4,usage:{known:true,input_tokens:12,output_tokens:3},reason:'供应商记录 ticket-123 已核实'}))
})
