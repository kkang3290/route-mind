import { lazy, Suspense, useState, type FormEvent } from 'react'
import { api, dateTime, moneyMicros, type DTO } from '../api/client'
import { useAction, useList, useResource } from '../hooks'
import {
  DataTable,
  Empty,
  ErrorNotice,
  Loading,
  Modal,
  PageHeader,
  Pagination,
  Panel,
} from '../components'

const Analytics = lazy(() => import('./Analytics'))
const permissions: Record<string, string> = {
  'member.manage': '成员管理',
  'group.manage': '组管理',
  'role.manage': '角色管理',
  'budget.manage': '预算管理',
  'analytics.read': '项目分析',
  'audit.read': '审计',
  'key.manage': '个人密钥',
  'inference.use': '推理',
}
type Session = DTO<'Session'>
type Group = DTO<'Group'>
type Role = DTO<'Role'>
const post = <T,>(path: string, body: unknown) =>
  api.data<T>(path, { method: 'POST', body })
type RouteField = 'models' | 'providers'
function RouteAccess({
  field,
  values,
  label,
  example,
}: {
  field: RouteField
  values: string[] | null
  label: string
  example: string
}) {
  const [mode, setMode] = useState(
    values === null ? 'inherit' : values.length ? 'list' : 'deny',
  )
  return (
    <div>
      <label>
        {label}授权
        <select
          name={field + '_mode'}
          value={mode}
          onChange={(e) => setMode(e.target.value)}
        >
          <option value="inherit">继承上级</option>
          <option value="deny">拒绝全部</option>
          <option value="list">指定列表</option>
        </select>
      </label>
      <label hidden={mode !== 'list'}>
        允许{label}
        <input
          name={field}
          disabled={mode !== 'list'}
          required
          pattern=".*[^,，\s].*"
          title="请至少填写一个有效标识"
          defaultValue={values?.join(',')}
          placeholder={example}
        />
      </label>
    </div>
  )
}
function routeValues(data: FormData, field: RouteField) {
  const mode = data.get(field + '_mode')
  if (mode === 'inherit') return null
  if (mode !== 'list') return []
  return String(data.get(field) ?? '')
    .split(/[,，]/)
    .map((x) => x.trim())
    .filter(Boolean)
}

function Pager<T>({ list }: { list: ReturnType<typeof useList<T>> }) {
  return (
    <>
      <ErrorNotice error={list.error} />
      <Pagination
        cursor={list.cursor}
        nextCursor={list.data?.next_cursor}
        pending={list.isFetching}
        next={list.next}
        first={list.first}
      />
    </>
  )
}

export default function Workspace({
  path,
  session,
}: {
  path: string
  session: Session
}) {
  const projects = useList<DTO<'ProjectView'>>('me/projects')
  const [selected, select] = useState('')
  const all = projects.data?.data ?? []
  const visible = all.filter(
    (p) =>
      session.platform ||
      (path === 'personal'
        ? session.grants?.some((g) => g.project_id === p.id)
        : path === 'analytics'
          ? p.permissions.includes('analytics.read')
          : path === 'activity'
            ? p.permissions.includes('audit.read')
            : p.permissions.some(
                (x) => x.endsWith('.manage') && x !== 'key.manage',
              )),
  )
  const project = visible.find((p) => p.id === selected) ?? visible[0]
  const title =
    path === 'organization'
      ? '成员与权限'
      : path === 'analytics'
        ? '数据分析'
        : path === 'activity'
          ? '项目审计'
          : '个人工作台'
  return (
    <>
      <PageHeader
        title={title}
        description={
          project
            ? `租户 ${project.tenant_id} · 项目 ${project.id}`
            : '请选择有访问权限的项目。'
        }
      >
        <label>
          当前项目
          <select
            value={project?.id ?? ''}
            onChange={(e) => select(e.target.value)}
          >
            {visible.map((p) => (
              <option key={p.id} value={p.id}>
                {p.name}
              </option>
            ))}
          </select>
        </label>
      </PageHeader>
      {projects.cursor || projects.data?.next_cursor ? (
        <Pager list={projects} />
      ) : (
        <ErrorNotice error={projects.error} />
      )}
      {projects.isPending ? (
        <Loading />
      ) : project ? (
        <section className="work-stack" key={project.id}>
          {path === 'organization' ? (
            <Directory session={session} project={project} />
          ) : path === 'activity' ? (
            <Activity project={project.id} />
          ) : (
            <>
              {path === 'personal' && (
                <Personal session={session} project={project.id} />
              )}
              <Suspense fallback={<Loading />}>
                <Analytics
                  maxDays={session.analysis_days ?? 30}
                  personal={path === 'personal'}
                  project={project.id}
                />
              </Suspense>
            </>
          )}
        </section>
      ) : (
        <Empty>暂无可访问的项目，请联系管理员加入用户组。</Empty>
      )}
    </>
  )
}

function Activity({ project }: { project: string }) {
  const list = useList<DTO<'AuditEvent'>>(
    'me/audit',
    'project_id=' + encodeURIComponent(project),
  )
  return (
      <Panel title="近 30 天的项目变更">
        {list.isPending ? (
          <Loading />
        ) : (
          <DataTable
            rows={list.data?.data ?? []}
            rowKey={(r) => r.id}
            columns={[
              { label: '时间', cell: (r) => dateTime(r.created_at) },
              { label: '操作人', cell: (r) => r.actor },
              { label: '动作', cell: (r) => r.action },
              { label: '目标', cell: (r) => r.target },
            ]}
          />
        )}
        <Pager list={list} />
      </Panel>
  )
}

function Personal({ session, project }: { session: Session; project: string }) {
  const grants = (session.grants ?? []).filter((g) => g.project_id === project)
  const [selected, select] = useState(''),
    [secret, show] = useState(''),
    [name, setName] = useState('')
  const active = grants.find((g) => g.group_id === selected) ?? grants[0]
  const keys = useList<DTO<'KeyInfo'>>(
    'me/keys',
    'project_id=' + encodeURIComponent(project),
  )
  const action = useAction()
  if (!active) return <Empty>加入项目用户组后可创建个人密钥。</Empty>
  async function issue(e: FormEvent) {
    e.preventDefault()
    const v = await action.run(() =>
      post<DTO<'KeyCreated'>>('me/keys', { name, group_id: active.group_id }),
    )
    if (v) {
      show(v.secret)
      setName('')
    }
  }
  return (
    <>
      <Panel title="我的 API 密钥" aside={<span className="tag tag-accent">有效期 90 天</span>}>
        <form className="filters" onSubmit={issue}>
          <label>
            归属组
            <select
              value={active.group_id}
              onChange={(e) => select(e.target.value)}
            >
              {grants.map((g) => (
                <option key={g.group_id} value={g.group_id}>
                  {g.name}
                </option>
              ))}
            </select>
          </label>
          {active.permissions.includes('key.manage') &&
            active.permissions.includes('inference.use') && (
              <>
                <label>
                  密钥名称
                  <input
                    value={name}
                    required
                    maxLength={120}
                    onChange={(e) => setName(e.target.value)}
                    placeholder="例如，开发环境"
                  />
                </label>
                <button className="primary" disabled={action.pending}>
                  创建个人密钥
                </button>
              </>
            )}
        </form>
        {active.permissions.includes('inference.use') && (
          <p className="work-access">
            组内模型权限 {active.models.join('、') || '未配置'} · Provider{' '}
            {active.providers.join('、') || '未配置'} · Agent{' '}
            {active.allow_agent ? '可用' : '未授权'}
          </p>
        )}
        <Quota group={active.group_id} />
        <ErrorNotice error={action.error} />
        {keys.isPending ? (
          <Loading />
        ) : (
          <DataTable
            rows={keys.data?.data ?? []}
          rowKey={(r) => r.id}
          columns={[
            { label: '名称', cell: (r) => r.name },
            {
              label: '用户组',
              cell: (r) =>
                grants.find((g) => g.principal_id === r.principal_id)?.name,
            },
            { label: '前缀', cell: (r) => <code>{r.prefix}…</code> },
            {
              label: '到期',
              cell: (r) => (r.expires_at ? dateTime(r.expires_at) : '—'),
            },
            {
              label: '操作',
              cell: (r) =>
                r.enabled ? (
                  <button
                    className="danger"
                    disabled={action.pending}
                    onClick={() => {
                      if (confirm('撤销后该密钥无法恢复，确认撤销？'))
                        void action.run(() =>
                          post('me/revoke', { id: r.id, revision: r.revision }),
                        )
                    }}
                  >
                    撤销
                  </button>
                ) : (
                  '已撤销'
                ),
            },
          ]}
          />
        )}
        <Pager list={keys} />
      </Panel>
      {secret && <Secret text={secret} close={() => show('')} />}
    </>
  )
}
function Quota({ group }: { group: string }) {
  const q = useResource<DTO<'PolicyRecord'>>(
    'me/quota?group_id=' + encodeURIComponent(group),
    15000,
  )
  const cost = q.data?.accounts?.find((x) => x.metric === 'cost')
  return (
    <div className="work-note">
      <ErrorNotice error={q.error} />
      {q.data && (
        <>
          组月预算{' '}
          {q.data.policy.monthly_budget_micros
            ? moneyMicros(q.data.policy.monthly_budget_micros)
            : '继承上级'}{' '}
          · 已用 {moneyMicros(cost?.used ?? 0)} · 预留{' '}
          {moneyMicros((cost?.reserved ?? 0) + (cost?.carried_reserved ?? 0))} ·
          RPM {q.data.policy.request_rpm || '继承上级'}
        </>
      )}
    </div>
  )
}
function Secret({ text, close }: { text: string; close: () => void }) {
  const [copied, setCopied] = useState(false)
  const [copyErr, setCopyErr] = useState('')
  async function copy() {
    setCopyErr('')
    try {
      await navigator.clipboard.writeText(text)
      setCopied(true)
    } catch {
      setCopyErr('浏览器不允许自动复制，请手动选择上方文本复制。')
    }
  }
  return (
    <Modal title="仅显示一次，请妥善保存" closable={false} onClose={close}>
      <pre className="editor">{text}</pre>
      {copyErr && <p className="help">{copyErr}</p>}
      <div className="form-actions">
        <button type="button" onClick={() => void copy()}>
          {copied ? '已复制' : '复制内容'}
        </button>
        <button type="button" className="primary" onClick={close}>
          已保存，关闭
        </button>
      </div>
    </Modal>
  )
}

function Directory({
  session,
  project,
}: {
  session: Session
  project: DTO<'ProjectView'>
}) {
  const filter = 'project_id=' + encodeURIComponent(project.id)
  const groups = useList<Group>('groups', filter),
    roles = useList<Role>('roles', filter)
  const [group, setGroup] = useState<Group>(),
    [role, setRole] = useState<Role>()
  const [selection, select] = useState(''),
    [secret, show] = useState('')
  const list = groups.data?.data ?? [],
    options = roles.data?.data ?? []
  const can = (p: string) => session.platform || project.permissions.includes(p)
  const edit = can('group.manage') && can('role.manage') && can('budget.manage')
  const chosen = list.find((g) => g.id === selection) ?? list[0]
  const groupAction = useAction(),
    roleAction = useAction()
  const checkbox = (arr: string[], v: string) =>
    arr.includes(v) ? arr.filter((x) => x !== v) : [...arr, v]
  return (
    <>
      {session.platform && !session.user_id && (
        <Panel title="设置首位平台管理员">
          <Invite platform onCode={show} />
        </Panel>
      )}
      <Panel
        title="用户组"
        aside={
          edit && (
            <button
              className="primary"
              onClick={() =>
                setGroup({
                  project_id: project.id,
                  name: '',
                  models: null,
                  providers: null,
                  enabled: true,
                  allow_agent: false,
                  policy: {},
                  roles: ['developer'],
                })
              }
            >
              创建用户组
            </button>
          )
        }
      >
        {groups.isPending ? (
          <Loading />
        ) : (
          <DataTable
            rows={list}
            rowKey={(g) => g.id!}
            columns={[
              { label: '名称', cell: (g) => <strong>{g.name}</strong> },
              {
                label: '角色',
                cell: (g) =>
                  g.roles.map((r) => (
                    <span className="tag" key={r}>
                      {options.find((o) => o.id === r)?.name ?? r}
                    </span>
                  )),
              },
              { label: '模型', cell: (g) => g.models === null ? '继承' : g.models.join('、') || '拒绝全部' },
              {
                label: '月预算',
                cell: (g) =>
                  g.policy.monthly_budget_micros
                    ? moneyMicros(g.policy.monthly_budget_micros)
                    : '继承',
              },
              { label: '状态', cell: (g) => (g.enabled ? '启用' : '禁用') },
              {
                label: '操作',
                cell: (g) =>
                  edit && <button onClick={() => setGroup(g)}>编辑</button>,
              },
            ]}
          />
        )}
        <Pager list={groups} />
      </Panel>
      {can('member.manage') && (
        <Panel
          title="成员管理"
          aside={
            <select
              aria-label="管理用户组"
              value={chosen?.id ?? ''}
              onChange={(e) => select(e.target.value)}
            >
              {list.map((g) => (
                <option key={g.id} value={g.id}>
                  {g.name}
                </option>
              ))}
            </select>
          }
        >
          {chosen ? (
            <>
              <Invite group={chosen.id} onCode={show} />
              <Members
                key={chosen.id}
                project={project.id}
                group={chosen.id!}
                session={session}
                onCode={show}
              />
            </>
          ) : (
            <Empty>请先创建用户组。</Empty>
          )}
        </Panel>
      )}
      <Panel
        title="角色权限矩阵"
        aside={
          can('role.manage') && (
            <button
              onClick={() =>
                setRole({ project_id: project.id, name: '', permissions: [] })
              }
            >
              新增角色
            </button>
          )
        }
      >
        <DataTable
          rows={options}
          rowKey={(r) => r.id!}
          columns={[
            { label: '角色', cell: (r) => r.name },
            ...Object.entries(permissions).map(([p, label]) => ({
              label,
              cell: (r: Role) => (r.permissions.includes(p) ? '✓' : '—'),
            })),
            {
              label: '范围',
              cell: (r) =>
                r.project_id && can('role.manage') ? (
                  <button onClick={() => setRole(r)}>编辑</button>
                ) : (
                  '内置'
                ),
            },
          ]}
        />
        <Pager list={roles} />
      </Panel>
      {session.platform && session.user_id && (
        <Panel title="全平台账号">
          <Invite platform onCode={show} />
          <Members project="" group="" session={session} onCode={show} />
        </Panel>
      )}
      {group && (
        <Modal
          title={group.id ? '编辑用户组' : '创建用户组'}
          closable={!groupAction.pending}
          onClose={() => {
            if (!groupAction.pending) {
              groupAction.clear()
              setGroup(undefined)
            }
          }}
        >
          <form
            className="form-grid"
            onSubmit={async (e) => {
              e.preventDefault()
              const fd = new FormData(e.currentTarget)
              const v = {
                ...group,
                models: routeValues(fd, 'models'),
                providers: routeValues(fd, 'providers'),
              }
              if (await groupAction.run(() => post('groups', v)))
                setGroup(undefined)
            }}
          >
            <label className="full">
              用户组名称
              <input
                required
                value={group.name}
                onChange={(e) => setGroup({ ...group, name: e.target.value })}
              />
            </label>
            <RouteAccess field="models" label="模型" values={group.models} example="small,strong" />
            <RouteAccess field="providers" label="Provider" values={group.providers} example="mock-openai" />
            <small className="full">
              指定列表用逗号分隔，权限与上级取交集。拒绝全部会阻止该组推理。
            </small>
            {(
              [
                'monthly_budget_micros',
                'request_rpm',
                'attempt_rpm',
                'tpm',
              ] as const
            ).map((k, i) => (
              <label key={k}>
                {['月预算（USD micros）', '请求 RPM', '调用 RPM', 'TPM'][i]}
                <input
                  type="number"
                  min={0}
                  step={1}
                  value={group.policy[k] ?? 0}
                  onChange={(e) =>
                    setGroup({
                      ...group,
                      policy: { ...group.policy, [k]: Number(e.target.value) },
                    })
                  }
                />
              </label>
            ))}
            <label className="check">
              <input
                type="checkbox"
                checked={group.enabled}
                onChange={() => setGroup({ ...group, enabled: !group.enabled })}
              />
              启用用户组
            </label>
            <label className="check">
              <input
                type="checkbox"
                checked={group.allow_agent}
                onChange={() =>
                  setGroup({ ...group, allow_agent: !group.allow_agent })
                }
              />
              允许 Agent
            </label>
            {options.map((r) => (
              <label key={r.id} className="check">
                <input
                  type="checkbox"
                  checked={group.roles.includes(r.id!)}
                  onChange={() =>
                    setGroup({ ...group, roles: checkbox(group.roles, r.id!) })
                  }
                />
                {r.name}
              </label>
            ))}
            <ErrorNotice error={groupAction.error} />
            <div className="form-actions full">
              <button
                type="button"
                disabled={groupAction.pending}
                onClick={() => {
                  groupAction.clear()
                  setGroup(undefined)
                }}
              >
                取消
              </button>
              <button className="primary" disabled={groupAction.pending}>
                保存用户组
              </button>
            </div>
          </form>
        </Modal>
      )}
      {role && (
        <Modal
          title="角色权限"
          closable={!roleAction.pending}
          onClose={() => {
            if (!roleAction.pending) {
              roleAction.clear()
              setRole(undefined)
            }
          }}
        >
          <form
            className="form-grid"
            onSubmit={async (e) => {
              e.preventDefault()
              if (await roleAction.run(() => post('roles', role)))
                setRole(undefined)
            }}
          >
            <label className="full">
              角色名称
              <input
                required
                value={role.name}
                onChange={(e) => setRole({ ...role, name: e.target.value })}
              />
            </label>
            {Object.entries(permissions).map(([p, name]) => (
              <label key={p} className="check">
                <input
                  type="checkbox"
                  checked={role.permissions.includes(p)}
                  onChange={() =>
                    setRole({
                      ...role,
                      permissions: checkbox(role.permissions, p),
                    })
                  }
                />
                {name}
              </label>
            ))}
            <ErrorNotice error={roleAction.error} />
            <div className="form-actions full">
              <button
                type="button"
                disabled={roleAction.pending}
                onClick={() => {
                  roleAction.clear()
                  setRole(undefined)
                }}
              >
                取消
              </button>
              <button disabled={roleAction.pending} className="primary">
                保存角色
              </button>
            </div>
          </form>
        </Modal>
      )}
      {secret && <Secret text={secret} close={() => show('')} />}
    </>
  )
}

function Invite({
  platform = false,
  group,
  onCode,
}: {
  platform?: boolean
  group?: string
  onCode: (s: string) => void
}) {
  const action = useAction(),
    [value, set] = useState(''),
    [batchError, setBatchError] = useState<Error | null>(null)
  const maxEntries = platform ? 1 : 100
  const entries = value.split('\n').map((line) => line.trim()).filter(Boolean)
  const overLimit = entries.length > maxEntries
  const disabled = action.pending || entries.length === 0 || overLimit
  async function invite(e: FormEvent) {
    e.preventDefault()
    if (disabled) return
    if (platform && !confirm('该账号拥有全部平台权限，确定创建？')) return
    setBatchError(null)
    const outcome = await action.run(async () => {
      const codes: string[] = []
      const failedLines: string[] = []
      const failedMsgs: string[] = []
      for (const line of entries) {
        const [login, name] = line.split(/[,，]/).map((field) => field.trim())
        try {
          const v = await post<DTO<'InviteResult'>>('invitations', {
            login,
            name: name || login,
            group_id: group,
            platform,
          })
          codes.push(login + '  ' + (v.token ?? '已加入'))
        } catch (err) {
          if (err instanceof Error && 'status' in err && (err as { status: number }).status === 401) {
            throw err
          }
          failedLines.push(line)
          failedMsgs.push(
            login + '：' + (err instanceof Error ? err.message : '邀请失败'),
          )
        }
      }
      return { codes, failedLines, failedMsgs }
    })
    if (outcome) {
      if (outcome.codes.length > 0) {
        onCode(outcome.codes.join('\n'))
      }
      if (outcome.failedLines.length > 0) {
        set(outcome.failedLines.join('\n'))
        setBatchError(new Error(outcome.failedMsgs.join('；')))
      } else {
        set('')
      }
    }
  }
  return (
    <>
      <form className="filters" onSubmit={invite}>
        <label>
          {platform ? '管理员登录名，姓名' : '批量邀请，每行填写登录名，姓名'}
          <textarea
            required
            rows={platform ? 1 : 2}
            placeholder="li.ming,李明"
            value={value}
            onChange={(e) => set(e.target.value)}
          />
        </label>
        <button disabled={disabled}>
          {platform ? '创建管理员' : '邀请加入'}
        </button>
        <small>
          {overLimit
            ? `单次最多提交 ${maxEntries} 条邀请`
            : '激活码 24 小时内有效'}
        </small>
      </form>
      <ErrorNotice error={batchError ?? action.error} />
    </>
  )
}
function Members({
  session,
  project,
  group,
  onCode,
}: {
  session: Session
  project: string
  group: string
  onCode: (s: string) => void
}) {
  const [search, setSearch] = useState('')
  const list = useList<DTO<'Member'>>(
    'users',
    new URLSearchParams({
      project_id: project,
      group_id: group,
      search,
    }).toString(),
  )
  const action = useAction()
  async function update(path: string, row: DTO<'Member'>) {
    const prompt =
      path === 'remove'
        ? `将 ${row.login} 移出该用户组后，其在该组创建的密钥将被立即撤销，确认继续？`
        : path === 'reset'
          ? `重置 ${row.login} 的密码将清除现有密码并注销所有会话，确认继续？`
          : row.enabled
            ? `禁用 ${row.login} 将立即注销其所有会话并阻断推理，确认禁用？`
            : `确认重新启用账号 ${row.login}？`
    if (!confirm(prompt)) return
    const body =
      path === 'remove'
        ? { id: row.id, principal_id: row.principal_id, group_id: group }
        : path === 'reset'
          ? { id: row.id, revision: row.revision }
          : { id: row.id, revision: row.revision, enabled: !row.enabled }
    const v = await action.run(() =>
      post<DTO<'InviteResult'>>('users/' + path, body),
    )
    if (v?.token) onCode(v.token)
  }
  return (
    <>
      <div className="filters">
        <label>
          搜索登录名
          <input
            type="search"
            value={search}
            onChange={(e) => setSearch(e.target.value)}
          />
        </label>
      </div>
      <ErrorNotice error={action.error} />
      {list.isPending ? (
        <Loading />
      ) : (
        <DataTable
          rows={list.data?.data ?? []}
        rowKey={(m) => m.id}
        columns={[
          { label: '姓名', cell: (m) => m.name },
          { label: '登录名', cell: (m) => m.login },
          {
            label: '状态',
            cell: (m) =>
              !m.enabled ? '禁用' : m.pending ? '待激活' : '已激活',
          },
          {
            label: '操作',
            cell: (m) =>
              group ? (
                <button
                  disabled={action.pending}
                  onClick={() => void update('remove', m)}
                >
                  移出组
                </button>
              ) : (
                session.user_id !== m.id && (
                  <>
                    <button
                      disabled={action.pending}
                      onClick={() => void update('status', m)}
                    >
                      {m.enabled ? '禁用' : '启用'}
                    </button>{' '}
                    <button
                      disabled={action.pending}
                      onClick={() => void update('reset', m)}
                    >
                      重置密码
                    </button>
                  </>
                )
              ),
          },
        ]}
        />
      )}
      <Pager list={list} />
    </>
  )
}
