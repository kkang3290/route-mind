import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { afterEach, expect, it, vi } from 'vitest'
import { Models } from './Models'
afterEach(()=>vi.unstubAllGlobals())
it('creates a draft with two registered deployments without publishing or changing agent settings',async()=>{
 let saved:unknown
 const agent={decision_model:'decision',models:['small'],providers:['mock'],limits:{max_steps:3}}
 vi.stubGlobal('fetch',vi.fn(async(path:string,options:RequestInit)=>{
  if(options.method==='POST')saved=JSON.parse(String(options.body))
  const data=path.endsWith('/provider-connections')?[{id:'mock',resource:'shared',format:'openai'}]:path.endsWith('/state')?{desired_revision:1,revision:1}:path.endsWith('/config-revisions/1')?{id:1,document:{models:[],agent}}:options.method==='POST'?{id:2}:[]
  return new Response(JSON.stringify({data}))
 }))
 render(<QueryClientProvider client={new QueryClient({defaultOptions:{queries:{retry:false}}})}><Models/></QueryClientProvider>)
 await waitFor(()=>expect(screen.getByRole('button',{name:'新增逻辑模型'})).toBeEnabled())
 fireEvent.click(screen.getByRole('button',{name:'新增逻辑模型'}))
 fireEvent.change(screen.getByLabelText('逻辑模型 ID'),{target:{value:'new-model'}})
 fireEvent.change(screen.getByLabelText('Deployment ID 1'),{target:{value:'first'}})
 fireEvent.change(screen.getByLabelText('上游模型 1'),{target:{value:'native-a'}})
 fireEvent.click(screen.getByRole('button',{name:'添加 Deployment'}))
 fireEvent.change(screen.getByLabelText('Deployment ID 2'),{target:{value:'second'}})
 fireEvent.change(screen.getByLabelText('上游模型 2'),{target:{value:'native-b'}})
 fireEvent.click(screen.getByRole('button',{name:'创建配置草稿'}))
 await waitFor(()=>expect(saved).toMatchObject({source_revision:1,document:{agent,models:[{id:'new-model',kind:'chat',deployments:[{id:'first',provider:'mock',resource:'shared',upstream:'native-a'},{id:'second',provider:'mock',resource:'shared',upstream:'native-b'}]}]}}))
 expect(await screen.findByText(/草稿 #2 已创建/)).toBeInTheDocument()
})
