import { useEffect, useState, type FormEvent } from 'react'
import { NavLink, Route, Routes, useLocation } from 'react-router-dom'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { api, ApiError, type DTO } from './api/client'
import { ErrorNotice, Loading, PageHeader } from './components'
import { Overview } from './pages/Overview'
import { Entities } from './pages/Entities'
import { Keys } from './pages/Keys'
import { Connections } from './pages/Connections'
import { Models } from './pages/Models'
import { Policies } from './pages/Policies'
import { Requests } from './pages/Requests'
import { Revisions } from './pages/Revisions'
import { Audit } from './pages/Audit'

const navigation=[['','◈','网关概览'],['connections','⇄','渠道与资源'],['models','◇','逻辑模型'],['tenants','▦','租户'],['projects','▤','项目'],['principals','◎','主体'],['keys','⚿','API 密钥'],['policies','≋','配额与预算'],['requests','☷','请求账本'],['revisions','⤴','配置发布'],['audit','◷','管理审计']] as const
export function App(){
 const [client]=useState(()=>new QueryClient({defaultOptions:{queries:{staleTime:10000,retry:(n,e)=>!(e instanceof ApiError&&e.status<500)&&n<1},mutations:{retry:false,gcTime:0}}}))
 return <QueryClientProvider client={client}><SessionShell clear={()=>client.clear()}/></QueryClientProvider>
}
function SessionShell({clear}:{clear:()=>void}){
 const [session,setSession]=useState<DTO<'Session'>|null>(null),[checking,setChecking]=useState(true),[error,setError]=useState<Error|null>(null)
 const [credential,setCredential]=useState(''),[pending,setPending]=useState(false)
 const location=useLocation()
 useEffect(()=>{
  const controller=new AbortController()
  const expired=()=>{api.csrf=null;setSession(null);clear()}
  window.addEventListener('route-mind:session-expired',expired)
  void api.data<DTO<'Session'>>('auth/session',{signal:controller.signal}).then(s=>{api.csrf=s.csrf_token??null;setSession(s)}).catch(()=>{}).finally(()=>{if(!controller.signal.aborted)setChecking(false)})
  return ()=>{controller.abort();window.removeEventListener('route-mind:session-expired',expired)}
 },[clear])
 async function login(e:FormEvent){e.preventDefault();setPending(true);setError(null);try{const s=await api.data<DTO<'Session'>>('auth/login',{method:'POST',body:{credential}});api.csrf=s.csrf_token??null;setSession(s)}catch(e){setError(e instanceof Error?e:new Error('登录失败'))}finally{setCredential('');setPending(false)}}
 async function logout(){setPending(true);try{await api.request('auth/logout',{method:'POST'});api.csrf=null;setSession(null);clear()}catch(e){setError(e instanceof Error?e:new Error('退出失败'))}finally{setPending(false)}}
 if(checking)return <main className="login-page"><Loading/></main>
 if(!session)return <main className="login-page"><section className="login-card"><div className="brand-mark">⌘</div><div className="eyebrow">ROUTE MIND / CONTROL PLANE</div><h1>让每一次调用<br/>都有迹可循。</h1><p>使用独立管理员凭据登录。推理 API Key 无法访问管理控制台。</p><form onSubmit={login}><label>管理员凭据<input type="password" autoComplete="current-password" value={credential} onChange={e=>setCredential(e.target.value)} required maxLength={8192} autoFocus/></label><ErrorNotice error={error}/><button className="primary" disabled={pending} type="submit">{pending?'正在登录…':'登录控制台'} <span aria-hidden="true">→</span></button></form><small>安全 Cookie 会话 · 凭据不会存入浏览器本地存储</small></section></main>
 const current=navigation.find(([path])=>path===location.pathname.slice(1))?.[2]??'资源详情'
 return <div className="app-shell"><a className="skip-link" href="#main">跳转到主要内容</a><aside className="sidebar"><NavLink to="/" className="brand"><span className="brand-mark">⌘</span><span>Route Mind<small>LLM GATEWAY</small></span></NavLink><div className="sidebar-caption">工作空间 / 管理控制台</div><nav aria-label="主要导航">{navigation.map(([path,icon,name])=><NavLink end={path===''} key={path} to={`/${path}`}><span aria-hidden="true">{icon}</span>{name}</NavLink>)}</nav><div className="sidebar-bottom"><span className="status good">✓ 服务端会话</span><p>权限与预算由网关执行<br/>控制台不持有 Provider 密钥</p></div></aside><div className="workspace"><header className="topbar"><div><span className="muted">控制台</span><span className="slash">/</span>{current}</div><div className="topbar-right"><span className="muted">ADMIN</span><button disabled={pending} onClick={()=>void logout()}>退出登录 ↗</button></div></header><main id="main" className="page"><ErrorNotice error={error}/><Routes><Route path="/" element={<Overview/>}/>{(['tenants','projects','principals'] as const).map(kind=><Route key={kind} path={`/${kind}`} element={<Entities key={kind} kind={kind}/>}/>)}<Route path="/keys" element={<Keys/>}/><Route path="/connections" element={<Connections/>}/><Route path="/models" element={<Models/>}/><Route path="/policies" element={<Policies/>}/><Route path="/requests" element={<Requests/>}/><Route path="/revisions" element={<Revisions/>}/><Route path="/audit" element={<Audit/>}/><Route path="*" element={<PageHeader title="页面不存在" description="请从导航选择可用页面。未知 API 始终返回 JSON 错误。"/>}/></Routes></main><footer>Route Mind <span>明确权限 · 可核对用量 · 可追溯配置</span></footer></div></div>
}
