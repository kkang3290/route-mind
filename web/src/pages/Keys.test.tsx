import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { afterEach, expect, it, vi } from 'vitest'
import { Keys } from './Keys'
afterEach(()=>vi.unstubAllGlobals())
const key={id:'k',name:'test-key',prefix:'rm_prefix',principal_id:'alice',revision:3,enabled:true,models:null,providers:null,policy:{},created_at:'2026-12-01T00:00:00Z'}
function mount(){render(<QueryClientProvider client={new QueryClient({defaultOptions:{queries:{retry:false}}})}><Keys/></QueryClientProvider>)}
it('shows a generated key exactly once and clears it after acknowledgement',async()=>{
 vi.stubGlobal('fetch',vi.fn(async(_path:string,options:RequestInit)=>new Response(JSON.stringify(options.method==='POST'?{data:{key,secret:'rm_once_only_secret'}}:{data:[]}))))
 mount();fireEvent.click(screen.getByRole('button',{name:'创建密钥'}));fireEvent.change(screen.getByLabelText('名称'),{target:{value:'test-key'}});fireEvent.change(screen.getByLabelText('主体 ID'),{target:{value:'alice'}});fireEvent.click(screen.getByRole('button',{name:'生成密钥'}))
 expect(await screen.findByText('rm_once_only_secret')).toBeInTheDocument();fireEvent.click(screen.getByRole('button',{name:'我已安全保存'}));expect(screen.queryByText('rm_once_only_secret')).not.toBeInTheDocument();expect(window.localStorage.length).toBe(0)
})
it('handles an unavailable clipboard without exposing an uncaught exception',async()=>{
 vi.stubGlobal('navigator',{clipboard:undefined})
 vi.stubGlobal('fetch',vi.fn(async(_path:string,options:RequestInit)=>new Response(JSON.stringify(options.method==='POST'?{data:{key,secret:'rm_once_only_secret'}}:{data:[]}))))
 mount();fireEvent.click(screen.getByRole('button',{name:'创建密钥'}));fireEvent.change(screen.getByLabelText('名称'),{target:{value:'test-key'}});fireEvent.change(screen.getByLabelText('主体 ID'),{target:{value:'alice'}});fireEvent.click(screen.getByRole('button',{name:'生成密钥'}))
 await screen.findByText('rm_once_only_secret');fireEvent.click(screen.getByRole('button',{name:'复制密钥'}))
 expect(await screen.findByText('复制失败，请手动安全保存。')).toBeInTheDocument()
})
it('uses local wall time for the optional key expiry minimum',()=>{
 const instant=new Date('2026-12-01T00:00:00Z');vi.useFakeTimers({toFake:['Date']});vi.setSystemTime(instant)
 try{
 vi.stubGlobal('fetch',vi.fn(async()=>new Response('{"data":[]}')));mount();fireEvent.click(screen.getByRole('button',{name:'创建密钥'}))
 const local=[instant.getFullYear(),String(instant.getMonth()+1).padStart(2,'0'),String(instant.getDate()).padStart(2,'0')].join('-')+'T'+[instant.getHours(),instant.getMinutes()].map(n=>String(n).padStart(2,'0')).join(':')
 expect(screen.getByLabelText('有效期（本地时间，可选）')).toHaveAttribute('min',local)
 }finally{vi.useRealTimers()}
})
it('rotates with an overlap by default and displays the replacement once',async()=>{
 let body:unknown
 vi.stubGlobal('fetch',vi.fn(async(path:string,options:RequestInit)=>{if(options.method==='POST'){expect(path).toContain('/keys/k/rotation');body=JSON.parse(String(options.body));return new Response(JSON.stringify({data:{key:{...key,id:'replacement'},secret:'rm_replacement'}}),{status:201})};return new Response(JSON.stringify({data:[key]}))}))
 mount();fireEvent.click(await screen.findByRole('button',{name:'轮换'}));fireEvent.click(screen.getByRole('button',{name:'确认轮换'}));expect(await screen.findByText('rm_replacement')).toBeInTheDocument();expect(body).toEqual({revision:3,revoke_old:false})
})
it('requires confirmation and uses the exact revision before revocation',async()=>{
 let posts=0,body:unknown
 vi.stubGlobal('fetch',vi.fn(async(path:string,options:RequestInit)=>{if(options.method==='POST'){expect(path).toContain('/keys/k/revocation');posts++;body=JSON.parse(String(options.body));return new Response(null,{status:204})};return new Response(JSON.stringify({data:[key]}))}))
 mount();fireEvent.click(await screen.findByRole('button',{name:'撤销'}));expect(posts).toBe(0);fireEvent.click(screen.getByRole('button',{name:'确认撤销'}));await waitFor(()=>expect(posts).toBe(1));expect(body).toEqual({revision:3})
})
