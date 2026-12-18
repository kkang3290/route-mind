import { lazy, Suspense, useEffect, useState, type FormEvent } from 'react'
import { Navigate, NavLink, Route, Routes, useLocation } from 'react-router-dom'
import { QueryClient, QueryClientProvider, useQueryClient } from '@tanstack/react-query'
import { api, ApiError, type DTO } from './api/client'
import { ErrorNotice, Loading, PageHeader } from './components'

const Overview = lazy(() => import('./pages/Overview').then((m) => ({ default: m.Overview })))
const Entities = lazy(() => import('./pages/Entities').then((m) => ({ default: m.Entities })))
const Keys = lazy(() => import('./pages/Keys').then((m) => ({ default: m.Keys })))
const Connections = lazy(() => import('./pages/Connections').then((m) => ({ default: m.Connections })))
const Models = lazy(() => import('./pages/Models').then((m) => ({ default: m.Models })))
const Policies = lazy(() => import('./pages/Policies').then((m) => ({ default: m.Policies })))
const Requests = lazy(() => import('./pages/Requests').then((m) => ({ default: m.Requests })))
const Revisions = lazy(() => import('./pages/Revisions').then((m) => ({ default: m.Revisions })))
const Audit = lazy(() => import('./pages/Audit').then((m) => ({ default: m.Audit })))
const Workspace = lazy(() => import('./pages/Workspace'))
const workNav = [
  ['organization', '▤', '成员与权限'],
  ['personal', '◎', '个人工作台'],
  ['analytics', '∿', '数据分析'],
  ['activity', '◷', '项目审计'],
] as const
const navigation = [
  ['', '◈', '网关概览'],
  ['connections', '⇄', '渠道与资源'],
  ['models', '◇', '逻辑模型'],
  ['tenants', '▦', '租户'],
  ['projects', '▤', '项目'],
  ['principals', '◎', '主体'],
  ['keys', '⚿', 'API 密钥'],
  ['policies', '≋', '配额与预算'],
  ['requests', '☷', '请求账本'],
  ['revisions', '⤴', '配置发布'],
  ['audit', '◷', '管理审计'],
] as const
export function App() {
  const [client] = useState(
    () =>
      new QueryClient({
        defaultOptions: {
          queries: {
            staleTime: 10000,
            retry: (n, e) =>
              !(e instanceof ApiError && e.status < 500) && n < 1,
          },
          mutations: { retry: false, gcTime: 0 },
        },
      }),
  )
  return (
    <QueryClientProvider client={client}>
      <SessionShell />
    </QueryClientProvider>
  )
}
function SessionShell() {
  const queryClient = useQueryClient()
  const [session, setSession] = useState<DTO<'Session'> | null>(null),
    [checking, setChecking] = useState(true),
    [error, setError] = useState<Error | null>(null),
    [activatedNotice, setActivatedNotice] = useState(false)
  const [credential, setCredential] = useState(''),
    [pending, setPending] = useState(false)
  const location = useLocation()
  const [account, setAccount] = useState(''),
    [activate, setActivate] = useState(false),
    [code, setCode] = useState('')
  useEffect(() => {
    const controller = new AbortController()
    const expired = () => {
      api.csrf = null
      setSession(null)
      setAccount('')
      setCode('')
      setActivate(false)
      setError(null)
      queryClient.clear()
    }
    window.addEventListener('route-mind:session-expired', expired)
    void api
      .data<DTO<'Session'>>('auth/session', { signal: controller.signal })
      .then((s) => {
        api.csrf = s.csrf_token ?? null
        setSession(s)
      })
      .catch((err) => {
        if (controller.signal.aborted) return
        if (err instanceof ApiError && err.status === 401) return
        setError(err instanceof Error ? err : new Error('无法连接管理服务，请稍后重试。'))
      })
      .finally(() => {
        if (!controller.signal.aborted) setChecking(false)
      })
    return () => {
      controller.abort()
      window.removeEventListener('route-mind:session-expired', expired)
    }
  }, [queryClient])
  async function login(e: FormEvent) {
    e.preventDefault()
    setPending(true)
    setError(null)
    setActivatedNotice(false)
    try {
      if (activate) {
        await api.request('auth/activate', {
          method: 'POST',
          body: { token: code.trim(), password: credential },
        })
        setActivate(false)
        setCode('')
        setActivatedNotice(true)
        return
      }
      const s = await api.data<DTO<'Session'>>('auth/login', {
        method: 'POST',
        body: { credential, login: account.trim() || undefined },
      })
      api.csrf = s.csrf_token ?? null
      setSession(s)
    } catch (e) {
      setError(e instanceof Error ? e : new Error('登录失败'))
    } finally {
      setCredential('')
      setPending(false)
    }
  }
  async function logout() {
    setPending(true)
    setError(null)
    try {
      await api.request('auth/logout', { method: 'POST' })
      api.csrf = null
      setSession(null)
      setAccount('')
      setCode('')
      setActivate(false)
      queryClient.clear()
    } catch (e) {
      if (e instanceof ApiError && e.status === 401) {
        api.csrf = null
        setSession(null)
        setAccount('')
        queryClient.clear()
      } else {
        setError(e instanceof Error ? e : new Error('退出失败'))
      }
    } finally {
      setPending(false)
    }
  }
  if (checking)
    return (
      <main className="login-page">
        <Loading />
      </main>
    )
  if (!session)
    return (
      <main className="login-page">
        <section className="login-card">
          <div className="brand-mark">⌘</div>
          <h1>Route Mind</h1>
          <p>
            {activate
              ? '输入管理员提供的一次性激活码。设置密码后请重新登录。'
              : '使用个人账号登录。首次配置可留空登录名并使用管理员凭据。'}
          </p>
          {activatedNotice && (
            <div className="notice" role="status">
              账号已激活，请使用新密码登录。
            </div>
          )}
          <form onSubmit={login}>
            {activate ? (
              <label>
                激活码
                <input
                  type="password"
                  required
                  value={code}
                  onChange={(e) => setCode(e.target.value)}
                  autoComplete="off"
                />
              </label>
            ) : (
              <label>
                登录名
                <input
                  autoComplete="username"
                  value={account}
                  onChange={(e) => setAccount(e.target.value)}
                  maxLength={128}
                  autoFocus
                />
              </label>
            )}
            <label>
              {activate ? '设置密码' : account ? '密码' : '管理员凭据'}
              <input
                type="password"
                autoComplete={activate ? 'new-password' : 'current-password'}
                value={credential}
                onChange={(e) => setCredential(e.target.value)}
                required
                minLength={activate ? 12 : 1}
                maxLength={activate ? 256 : 8192}
              />
            </label>
            <ErrorNotice error={error} />
            <button className="primary" disabled={pending} type="submit">
              {pending
                ? '正在处理…'
                : activate
                  ? '设置密码并激活'
                  : '登录控制台'}
            </button>
            <button
              type="button"
              disabled={pending}
              onClick={() => {
                setActivate(!activate)
                setCredential('')
                setError(null)
                setCode('')
              }}
            >
              {activate ? '返回登录' : '激活账号或重置密码'}
            </button>
          </form>
        </section>
      </main>
    )
  const platform = session.platform === true
  const grants = session.grants ?? []
  const perms = grants.flatMap((g) => g.permissions)
  const work = workNav.filter(([path]) =>
    path === 'personal'
      ? grants.length > 0
      : platform ||
        perms.includes('tenant.manage') ||
        (path === 'analytics'
          ? perms.includes('analytics.read')
          : path === 'activity'
            ? perms.includes('audit.read')
            : perms.some((p) => p.endsWith('.manage') && p !== 'key.manage')),
  )
  const links = platform
    ? [navigation[0], ...work, ...navigation.slice(1)]
    : work
  const current =
    links.find(([path]) => path === location.pathname.slice(1))?.[2] ??
    '工作空间'
  const panel = (path: string) => (
    <Suspense fallback={<Loading />}>
      <Workspace key={path} path={path} session={session} />
    </Suspense>
  )
  return (
    <div className="app-shell">
      <a className="skip-link" href="#main">
        跳转到主要内容
      </a>
      <aside className="sidebar">
        <NavLink to="/" className="brand">
          <span className="brand-mark">⌘</span>
          <span>
            Route Mind<small>LLM GATEWAY</small>
          </span>
        </NavLink>
        <div className="sidebar-caption">工作空间 / 管理控制台</div>
        <nav aria-label="主要导航">
          {links.map(([path, icon, name]) => (
            <NavLink end={path === ''} key={path} to={`/${path}`}>
              <span aria-hidden="true">{icon}</span>
              {name}
            </NavLink>
          ))}
        </nav>
        <div className="sidebar-bottom">
          <span className="status good">✓ 服务端会话</span>
          <p>
            权限与预算由网关执行
            <br />
            控制台不持有 Provider 密钥
          </p>
        </div>
      </aside>
      <div className="workspace">
        <header className="topbar">
          <div>
            <span className="muted">控制台</span>
            <span className="slash">/</span>
            {current}
          </div>
          <div className="topbar-right">
            <span className="muted">{session.login ?? '初始管理员'}</span>
            <button disabled={pending} onClick={() => void logout()}>
              退出登录 ↗
            </button>
          </div>
        </header>
        <main id="main" className="page">
          <ErrorNotice error={error} />
          <Suspense fallback={<Loading />}>
            <Routes>
              {work.map(([path]) => (
                <Route key={path} path={'/' + path} element={panel(path)} />
              ))}
              <Route
                path="/"
                element={
                  platform ? (
                    <Overview />
                  ) : grants.length ? (
                    <Navigate to="/personal" replace />
                  ) : (
                    panel('personal')
                  )
                }
              />
              {platform && (
                <>
                  {(['tenants', 'projects', 'principals'] as const).map(
                    (kind) => (
                      <Route
                        key={kind}
                        path={`/${kind}`}
                        element={<Entities key={kind} kind={kind} />}
                      />
                    ),
                  )}
                  <Route path="/keys" element={<Keys />} />
                  <Route path="/connections" element={<Connections />} />
                  <Route path="/models" element={<Models />} />
                  <Route path="/policies" element={<Policies />} />
                  <Route path="/requests" element={<Requests />} />
                  <Route path="/revisions" element={<Revisions />} />
                  <Route path="/audit" element={<Audit />} />
                </>
              )}
              <Route
                path="*"
                element={
                  <PageHeader
                    title="页面不存在"
                    description="请从导航选择可用页面。未知 API 始终返回 JSON 错误。"
                  />
                }
              />
            </Routes>
          </Suspense>
        </main>
        <footer>
          Route Mind <span>明确权限 · 可核对用量 · 可追溯配置</span>
        </footer>
      </div>
    </div>
  )
}
