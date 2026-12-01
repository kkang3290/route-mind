import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { afterEach, expect, it, vi } from 'vitest'
import { Revisions } from './Revisions'
afterEach(() => vi.unstubAllGlobals())
it('preserves edit/revert and saved-version baselines for a large draft', async () => {
 let revision={id:2,version:3,state:'draft',document:{models:[{id:'large',description:'x'.repeat(128000)}],agent:{}},created_at:'2026-12-01T00:00:00Z'}
 const original=JSON.stringify(revision.document,null,2)
 vi.stubGlobal('fetch',vi.fn(async(path:string,options:RequestInit)=>{
  if(options.method==='PUT')revision={...revision,version:revision.version+1,document:JSON.parse(String(options.body)).document}
  const data=path.endsWith('/state')?{revision:7,desired_revision:1,draining:false}:path.includes('/config-revisions/2')?revision:path.includes('/instances')?[]:[revision]
  return new Response(JSON.stringify({data}))
 }))
 render(<QueryClientProvider client={new QueryClient({defaultOptions:{queries:{retry:false}}})}><Revisions/></QueryClientProvider>)
 fireEvent.click(await screen.findByRole('button',{name:'查看 #2'}))
 const editor=await screen.findByRole('textbox',{name:'完整配置快照（JSON）'})
 expect(editor).toHaveValue(original)
 expect(screen.getByRole('button',{name:'保存草稿'})).toBeDisabled()
 fireEvent.change(editor,{target:{value:original+' '}})
 expect(screen.getByRole('button',{name:'保存草稿'})).toBeEnabled()
 expect(screen.getByRole('button',{name:'验证草稿'})).toBeDisabled()
 fireEvent.change(editor,{target:{value:original}})
 expect(screen.getByRole('button',{name:'保存草稿'})).toBeDisabled()
 const updated=JSON.stringify({...revision.document,models:[]},null,2)
 fireEvent.change(editor,{target:{value:updated}})
 fireEvent.click(screen.getByRole('button',{name:'保存草稿'}))
 await waitFor(()=>expect(screen.getByRole('textbox',{name:'完整配置快照（JSON）'})).toHaveValue(updated))
 await waitFor(()=>expect(screen.getByRole('button',{name:'保存草稿'})).toBeDisabled())
 expect(revision.version).toBe(4)
 expect(screen.getByRole('button',{name:'验证草稿'})).toBeEnabled()
})
it('validates a draft and requires confirmation before publishing its exact CAS versions', async () => {
 const writes: {path:string;body:unknown}[] = []
 const revision={id:2,version:3,state:'draft',document:{models:[],agent:{}},created_at:'2026-12-01T00:00:00Z'}
 vi.stubGlobal('fetch',vi.fn(async(path:string, options:RequestInit)=>{
  if(options.method==='POST')writes.push({path,body:JSON.parse(String(options.body))})
  const data=path.includes('/validation')?{valid:true,warnings:['demo price']}:path.includes('/publication')?{revision:8,desired_revision:2}:path.endsWith('/state')?{revision:7,desired_revision:1,draining:false}:path.includes('/config-revisions/2')?revision:path.includes('/instances')?[]:[revision]
  return new Response(JSON.stringify({data}))
 }))
 render(<QueryClientProvider client={new QueryClient({defaultOptions:{queries:{retry:false}}})}><Revisions/></QueryClientProvider>)
 fireEvent.click(await screen.findByRole('button',{name:'查看 #2'}))
 fireEvent.click(await screen.findByRole('button',{name:'验证草稿'}))
 expect(await screen.findByText('demo price')).toBeInTheDocument()
 fireEvent.click(screen.getByRole('button',{name:'发布版本'}))
 expect(writes.filter(w=>w.path.endsWith('/publication'))).toHaveLength(0)
 fireEvent.click(screen.getByRole('button',{name:'确认发布版本'}))
 await waitFor(()=>expect(writes).toContainEqual({path:'/admin/api/v1/config-revisions/2/publication',body:{version:3,expected_revision:7}}))
})
