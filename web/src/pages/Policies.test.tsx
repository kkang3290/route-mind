import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { afterEach, expect, it, vi } from 'vitest'
import { Policies } from './Policies'
afterEach(()=>vi.unstubAllGlobals())
it('updates a live hierarchical policy with CAS and retains per-model constraints',async()=>{
 let saved:unknown
 let rev=4
 vi.stubGlobal('fetch',vi.fn(async(_path:string,options:RequestInit)=>{if(options.method==='PUT'){saved=JSON.parse(String(options.body));rev=5}return new Response(JSON.stringify({data:{scope:'projects',id:'default',revision:rev,accounts:[{metric:'cost',window_start:'2026-12-01T00:00:00Z',used:12,reserved:5,carried_reserved:66}],policy:{request_rpm:10,models:{small:{tpm:30}}}}}))}))
 render(<QueryClientProvider client={new QueryClient({defaultOptions:{queries:{retry:false}}})}><Policies/></QueryClientProvider>)
 fireEvent.click(screen.getByRole('button',{name:'加载策略'})); const amount=await screen.findByLabelText('月度预算（USD micros）');expect(screen.getByText('$0.000066')).toBeInTheDocument();fireEvent.change(amount,{target:{value:'123'}});fireEvent.click(screen.getByLabelText('确认更新实时策略，保留既有消耗和预留'))
 fireEvent.click(screen.getByRole('button',{name:'保存策略'}));await waitFor(()=>expect(saved).toMatchObject({revision:4,policy:{monthly_budget_micros:123,request_rpm:10,models:{small:{tpm:30}}}}))
 expect(await screen.findByText('策略已更新，下一次准入生效。')).toBeInTheDocument()
})
