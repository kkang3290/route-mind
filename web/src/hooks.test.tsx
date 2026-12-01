import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { afterEach, expect, it, vi } from 'vitest'
import { useList } from './hooks'
afterEach(()=>vi.unstubAllGlobals())
function List({filter}:{filter:string}){const q=useList<{id:string}>('requests',filter);return <><button onClick={q.next}>next</button><span>{q.data?.data[0]?.id}</span></>}
it('resets pagination when the filter changes instead of reusing another result cursor',async()=>{
 const paths:string[]=[]
 vi.stubGlobal('fetch',vi.fn(async(path:string)=>{paths.push(path);return new Response(JSON.stringify({data:[{id:path}],next_cursor:'cursor-a'}))}))
 const client=new QueryClient({defaultOptions:{queries:{retry:false}}})
 const view=render(<QueryClientProvider client={client}><List filter="model=a"/></QueryClientProvider>)
 await screen.findByText('/admin/api/v1/requests?model=a&limit=30')
 fireEvent.click(screen.getByText('next'))
 await waitFor(()=>expect(paths.some(p=>p.includes('cursor=cursor-a'))).toBe(true))
 view.rerender(<QueryClientProvider client={client}><List filter="model=b"/></QueryClientProvider>)
 await waitFor(()=>expect(paths).toContain('/admin/api/v1/requests?model=b&limit=30'))
 expect(paths.some(p=>p.includes('model=b')&&p.includes('cursor='))).toBe(false)
})
