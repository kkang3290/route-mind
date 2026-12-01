import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { afterEach, expect, it, vi } from 'vitest'
import { Entities } from './Entities'
import { api } from '../api/client'

afterEach(()=>vi.unstubAllGlobals())
it('edits an entity using its CAS revision and preserves the existing policy',async()=>{
 let updated:unknown
 const entity={id:'project-x',name:'Before',kind:'projects',parent_id:'default',enabled:true,revision:4,models:null,providers:['p'],policy:{monthly_budget_micros:99},created_at:'2026-12-01T00:00:00Z'}
 vi.stubGlobal('fetch',vi.fn(async(_path:string,options:RequestInit)=>{if(options.method==='PUT'){updated=JSON.parse(String(options.body));return new Response(JSON.stringify({data:{...entity,revision:5}}))};return new Response(JSON.stringify({data:[entity]}))}))
 render(<QueryClientProvider client={new QueryClient({defaultOptions:{queries:{retry:false}}})}><Entities kind="projects"/></QueryClientProvider>)
 fireEvent.click(await screen.findByRole('button',{name:'编辑'}));fireEvent.change(screen.getByLabelText('名称'),{target:{value:'After'}});fireEvent.click(screen.getByRole('button',{name:'保存项目'}))
 await waitFor(()=>expect(updated).toMatchObject({revision:4,name:'After',policy:{monthly_budget_micros:99},models:null,providers:['p']}))
})
it('creates a real project DTO with inherited permissions and no publication dependency',async()=>{
 let posted:unknown
 vi.stubGlobal('fetch',vi.fn(async(_path:string,options:RequestInit)=>{
  if(options.method==='POST'){posted=JSON.parse(String(options.body));return new Response('{"data":{"id":"project-x","revision":1}}',{status:201})}
  return new Response('{"data":[]}')
 }))
 api.csrf='csrf'
 render(<QueryClientProvider client={new QueryClient({defaultOptions:{queries:{retry:false}}})}><Entities kind="projects"/></QueryClientProvider>)
 fireEvent.click(screen.getByRole('button',{name:'创建项目'}))
 expect(screen.getByRole('dialog',{name:'创建项目'})).toBeInTheDocument()
 fireEvent.change(screen.getByLabelText('项目 ID'),{target:{value:'project-x'}})
 fireEvent.change(screen.getByLabelText('名称'),{target:{value:'测试项目'}})
 fireEvent.change(screen.getByLabelText('租户 ID'),{target:{value:'default'}})
 fireEvent.click(screen.getByRole('button',{name:'保存项目'}))
 await waitFor(()=>expect(posted).toMatchObject({id:'project-x',name:'测试项目',parent_id:'default',models:null,providers:null,policy:{}}))
 await waitFor(()=>expect(screen.queryByRole('dialog')).not.toBeInTheDocument())
})
