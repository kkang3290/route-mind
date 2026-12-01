import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { afterEach, expect, it, vi } from 'vitest'
import { Audit } from './Audit'
afterEach(()=>{vi.unstubAllGlobals();vi.useRealTimers()})
it('refreshes the audit time upper bound to include newly created events',async()=>{
 vi.useFakeTimers({toFake:['Date']});vi.setSystemTime(new Date('2026-12-01T01:00:00Z'))
 const paths:string[]=[]
 vi.stubGlobal('fetch',vi.fn(async(path:string)=>{paths.push(path);return new Response('{"data":[]}')}))
 render(<QueryClientProvider client={new QueryClient({defaultOptions:{queries:{retry:false}}})}><Audit/></QueryClientProvider>)
 await waitFor(()=>expect(paths).toHaveLength(1))
 vi.setSystemTime(new Date('2026-12-01T02:00:00Z'));fireEvent.click(screen.getByRole('button',{name:'刷新'}))
 await waitFor(()=>expect(paths.some(p=>new URL(p,'http://localhost').searchParams.get('to')==='2026-12-01T02:00:00.000Z')).toBe(true))
})
