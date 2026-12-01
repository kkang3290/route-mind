import { render, screen, waitFor } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { afterEach, expect, it, vi } from 'vitest'
import { Instances } from './Connections'
afterEach(()=>vi.unstubAllGlobals())
it('refreshes applied state while publication is open without a navigation or mutation',async()=>{
 let applied=1
 vi.stubGlobal('fetch',async()=>new Response(JSON.stringify({data:[{id:'replica',applied_revision:applied,resource_epoch:'epoch',error_code:'',heartbeat_at:new Date().toISOString()}]})))
 const client=new QueryClient({defaultOptions:{queries:{retry:false}}})
 const view=render(<QueryClientProvider client={client}><Instances desired={2}/></QueryClientProvider>)
 expect(await screen.findByText('尚未确认应用当前版本')).toBeInTheDocument()
 applied=2
 await waitFor(()=>expect(screen.getByText('版本一致')).toBeInTheDocument(),{timeout:7000})
 view.unmount();client.clear()
},10000)
