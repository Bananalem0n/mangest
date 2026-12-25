import { useEffect, useMemo, useState } from 'react'
import { Link, useLocation, useNavigate } from 'react-router'
import { asApiError } from '../api/client.ts'
import { projectCalls } from '../api/project-calls.ts'
import type { AuditEvent, Project, Role, Server, Task, TaskRun } from '../api/types.ts'
import { useClient } from '../app/client-context.ts'
import { RUN_WORDS, runPath, runTone } from '../run/words.ts'
import { LongValue, Pair, Pairs, Panel, PanelList, Say } from '../app/panel.tsx'
import { plural } from '../app/panel-words.ts'
import { at } from '../app/time.ts'
import { hostKeyPath, keyStateOf } from '../servers/hostkey-words.ts'
import { Problem } from '../servers/parts.tsx'
import { resultMark } from '../servers/words.ts'
import { Waiting } from '../tasks/TasksPage.tsx'
import { tasksPath, when } from '../tasks/words.ts'

type Tab = 'runs' | 'changes'

type Loaded = {
  project: Project
  tasks: Task[]
  servers: Server[]
}

const ACTION_WORDS: Record<string, string> = {
  'user.created': 'Created user account',
  'user.updated': 'Updated user account',
  'user.password_set': 'Set user password',
  'user.password_changed': 'Changed own password',
  'group.created': 'Created group',
  'group.updated': 'Updated group',
  'group.deleted': 'Deleted group',
  'group.person_added': 'Added person to group',
  'group.person_removed': 'Removed person from group',
  'project.created': 'Created project',
  'project.updated': 'Updated project',
  'project.webhook_created': 'Created outbound webhook',
  'project.webhook_updated': 'Updated outbound webhook',
  'project.webhook_deleted': 'Deleted outbound webhook',
  'project.webhook_tested': 'Sent a test to a webhook',
  'member.added': 'Added person to project',
  'member.changed': 'Changed person role',
  'member.removed': 'Removed person from project',
  'group.added': 'Added group to project',
  'group.changed': 'Changed group role',
  'group.removed': 'Removed group from project',
  'environment.created': 'Created environment',
  'environment.updated': 'Updated environment',
  'environment.deleted': 'Deleted environment',
  'repository.connected': 'Connected repository',
  'repository.updated': 'Updated repository settings',
  'repository.deleted': 'Disconnected repository',
  'inventory_source.followed': 'Followed inventory file',
  'inventory_source.updated': 'Updated followed file',
  'inventory_source.unfollowed': 'Unfollowed inventory file',
  'server.added': 'Added server',
  'server.updated': 'Updated server',
  'server.host_key_trusted': 'Trusted server host key',
  'server.host_key_invalidated': 'Server host key no longer confirmed',
  'server.host_key_changed': 'Server host key changed',
  'server.host_key_kept': 'Kept the old server host key',
  'server.host_key_change_cleared': 'Server host key back to the confirmed one',
  'project.git_host_key_trusted': 'Confirmed git host key',
  'project.git_host_key_invalidated': 'Git host key no longer confirmed',
  'project.git_host_key_changed': 'Git host key changed',
  'project.git_host_key_kept': 'Kept the old git host key',
  'project.git_host_key_change_cleared': 'Git host key back to the confirmed one',
  'server.left_inventory': 'Server left inventory file',
  'server.removed': 'Removed server',
  'credential.created': 'Created credential',
  'credential.updated': 'Updated credential',
  'credential.deleted': 'Deleted credential',
  'task.created': 'Created task',
  'task.updated': 'Updated task',
  'task.restored': 'Restored task version',
  'task.archived': 'Archived task',
  'task.unarchived': 'Unarchived task',
  'task.access_changed': 'Changed task access',
  'task.pins_updated': 'Updated pinned server groups',
  'task.schedule_created': 'Created task schedule',
  'task.schedule_updated': 'Updated task schedule',
  'task.schedule_deleted': 'Deleted task schedule',
  'task.run_approval_requested': 'Requested two-person run approval',
  'task.run_approved': 'Approved protected run',
  'task.run_rejected': 'Rejected protected run request',
  'task.run_approval_cancelled': 'Cancelled protected run request',
  'task.unreadable': 'Task file unreadable',
  'tags.changed': 'Changed tags',
  'playbook_note.changed': 'Updated playbook notes',
}

function sinceISO(period: string): string | undefined {
  const now = Date.now()
  switch (period) {
    case '24h':
      return new Date(now - 24 * 3600 * 1000).toISOString().replace(/\.\d{3}Z$/, 'Z')
    case '7d':
      return new Date(now - 7 * 24 * 3600 * 1000).toISOString().replace(/\.\d{3}Z$/, 'Z')
    case '30d':
      return new Date(now - 30 * 24 * 3600 * 1000).toISOString().replace(/\.\d{3}Z$/, 'Z')
    default:
      return undefined
  }
}

export function HistoryPage({ projectId }: { projectId: number }) {
  const client = useClient()
  const calls = useMemo(() => projectCalls(client, projectId), [client, projectId])
  const location = useLocation()
  const navigate = useNavigate()
  const [tab, setTab] = useState<Tab>('runs')
  const [meta, setMeta] = useState<Loaded | null>(null)
  const [metaErr, setMetaErr] = useState('')
  const [metaAttempt, setMetaAttempt] = useState(0)

  // Runs filters persisted in URL search params so filtered views can be linked and reloaded.
  const searchParams = useMemo(() => new URLSearchParams(location.search), [location.search])
  const status = searchParams.get('status') ?? ''
  const taskId = searchParams.get('task_id') ?? ''
  const serverId = searchParams.get('server_id') ?? ''
  const period = searchParams.get('period') ?? ''
  const setFilter = (key: string, val: string) => {
    const next = new URLSearchParams(location.search)
    if (val) next.set(key, val)
    else next.delete(key)
    const qs = next.toString()
    navigate({ pathname: location.pathname, search: qs ? `?${qs}` : '' }, { replace: true })
  }
  const [search, setSearch] = useState('')
  const [runs, setRuns] = useState<TaskRun[] | null>(null)
  const [runsErr, setRunsErr] = useState('')
  const [selRun, setSelRun] = useState<number | null>(null)

  // Changes filters
  const [subjectType, setSubjectType] = useState('')
  const [eventSearch, setEventSearch] = useState('')
  const [events, setEvents] = useState<AuditEvent[] | null>(null)
  const [eventsErr, setEventsErr] = useState('')

  useEffect(() => {
    const ctl = new AbortController()
    const o = { signal: ctl.signal }
    Promise.all([calls.project(o), calls.tasks(o), calls.servers(o)]).then(
      ([project, tasks, servers]) => {
        setMeta({ project, tasks, servers })
        setMetaErr('')
      },
      (err: unknown) => {
        if (!ctl.signal.aborted) setMetaErr(asApiError(err).message)
      },
    )
    return () => ctl.abort()
  }, [calls, metaAttempt])

  useEffect(() => {
    if (tab !== 'runs') return
    const ctl = new AbortController()
    calls
      .runs(
        {
          status: status || undefined,
          task_id: taskId ? Number(taskId) : undefined,
          server_id: serverId ? Number(serverId) : undefined,
          since: sinceISO(period),
          limit: 100,
        },
        { signal: ctl.signal },
      )
      .then(
        (list) => {
          setRuns(list)
          setRunsErr('')
        },
        (err: unknown) => {
          if (!ctl.signal.aborted) setRunsErr(asApiError(err).message)
        },
      )
    return () => ctl.abort()
  }, [calls, tab, status, taskId, serverId, period])

  useEffect(() => {
    if (tab !== 'changes') return
    const ctl = new AbortController()
    calls.events(200, { signal: ctl.signal }).then(
      (list) => {
        setEvents(list)
        setEventsErr('')
      },
      (err: unknown) => {
        if (!ctl.signal.aborted) setEventsErr(asApiError(err).message)
      },
    )
    return () => ctl.abort()
  }, [calls, tab])

  if (!meta) return <Waiting title="History" error={metaErr} onRetry={() => setMetaAttempt((n) => n + 1)} what="history" />
  const { project, tasks, servers } = meta

  const taskNameById = new Map(tasks.map((t) => [t.id, t.name]))
  const q = search.trim().toLowerCase()
  const filteredRuns = (runs ?? []).filter((r) => {
    if (!q) return true
    const tname = r.task_id ? (taskNameById.get(r.task_id) ?? '') : ''
    return (
      r.playbook.toLowerCase().includes(q) ||
      tname.toLowerCase().includes(q) ||
      r.started_by.toLowerCase().includes(q) ||
      r.results.some((x) => x.server_name.toLowerCase().includes(q))
    )
  })
  const shownRun = filteredRuns.find((r) => r.id === selRun) ?? filteredRuns[0] ?? null

  const eq = eventSearch.trim().toLowerCase()
  const filteredEvents = (events ?? []).filter((ev) => {
    if (subjectType && ev.subject_type !== subjectType) return false
    if (!eq) return true
    return (
      ev.actor.toLowerCase().includes(eq) ||
      ev.subject_name.toLowerCase().includes(eq) ||
      ev.action.toLowerCase().includes(eq) ||
      (ACTION_WORDS[ev.action] ?? '').toLowerCase().includes(eq)
    )
  })

  return (
    <>
      <div className="title-row">
        <div>
          <h1>History</h1>
          <p className="sub">Past runs and setup changes in {project.name}.</p>
        </div>
      </div>
      <div className="tabs" role="tablist" aria-label="History">
        <button type="button" role="tab" aria-selected={tab === 'runs'} onClick={() => setTab('runs')}>
          Runs{runs ? <span className="n">{filteredRuns.length}</span> : null}
        </button>
        <button type="button" role="tab" aria-selected={tab === 'changes'} onClick={() => setTab('changes')}>
          Changes{events ? <span className="n">{filteredEvents.length}</span> : null}
        </button>
      </div>

      {tab === 'runs' ? (
        <>
          <Problem message={runsErr} />
          <div className="with-panel">
            <section className="card" aria-label="Runs">
              <div className="toolbar">
                <div className="filters">
                  <label className="vh" htmlFor="hr-status">
                    Status
                  </label>
                  <select id="hr-status" className="f-sel" value={status} onChange={(e) => setFilter('status', e.target.value)}>
                    <option value="">Any status</option>
                    <option value="running">Running</option>
                    <option value="succeeded">Succeeded</option>
                    <option value="failed">Failed</option>
                    <option value="cancelled">Cancelled</option>
                    <option value="timed_out">Timed out</option>
                  </select>
                  <label className="vh" htmlFor="hr-task">
                    Task
                  </label>
                  <select id="hr-task" className="f-sel" value={taskId} onChange={(e) => setFilter('task_id', e.target.value)}>
                    <option value="">Any task</option>
                    {tasks.map((t) => (
                      <option key={t.id} value={t.id}>
                        {t.name}
                      </option>
                    ))}
                  </select>
                  <label className="vh" htmlFor="hr-srv">
                    Server
                  </label>
                  <select id="hr-srv" className="f-sel" value={serverId} onChange={(e) => setFilter('server_id', e.target.value)}>
                    <option value="">Any server</option>
                    {servers.map((s) => (
                      <option key={s.id} value={s.id}>
                        {s.name}
                      </option>
                    ))}
                  </select>
                  <label className="vh" htmlFor="hr-period">
                    Period
                  </label>
                  <select id="hr-period" className="f-sel" value={period} onChange={(e) => setFilter('period', e.target.value)}>
                    <option value="">Any time</option>
                    <option value="24h">Last 24 hours</option>
                    <option value="7d">Last 7 days</option>
                    <option value="30d">Last 30 days</option>
                  </select>
                  <label className="vh" htmlFor="hr-q">
                    Filter runs
                  </label>
                  <input id="hr-q" className="f-search" type="search" value={search} placeholder="Search…" onChange={(e) => setSearch(e.target.value)} />
                </div>
              </div>
              {runs === null ? (
                <p className="muted">Loading runs…</p>
              ) : filteredRuns.length === 0 ? (
                <p className="empty">No runs match these filters.</p>
              ) : (
                <div className="table-wrap">
                  <table className="stack-sm calm">
                    <thead>
                      <tr>
                        <th>Run</th>
                        <th>Status</th>
                        <th>Servers</th>
                        <th>Started by</th>
                        <th>When</th>
                      </tr>
                    </thead>
                    <tbody>
                      {filteredRuns.map((r) => {
                        const title = (r.task_id ? taskNameById.get(r.task_id) : undefined) ?? r.playbook
                        return (
                          <tr
                            key={r.id}
                            className={['click', r === shownRun ? 'sel' : ''].filter(Boolean).join(' ')}
                            tabIndex={0}
                            data-run={r.id}
                            aria-label={`Show run ${r.id}`}
                            onClick={() => setSelRun(r.id)}
                            onKeyDown={(e) => {
                              if (e.target === e.currentTarget && (e.key === 'Enter' || e.key === ' ')) {
                                e.preventDefault()
                                setSelRun(r.id)
                              }
                            }}
                          >
                            <td className="k1">
                              <Link className="name-link" to={runPath(project.id, r.id)} tabIndex={-1} onClick={(e) => e.stopPropagation()}>
                                {title}
                              </Link>
                              {r.dry_run && <span className="pill">Dry run</span>}
                            </td>
                            <td className="k2 nowrap">
                              <span className={`state ${runTone(r.status)}`}>
                                <i className="dot" />
                                {RUN_WORDS[r.status] ?? r.status}
                              </span>
                            </td>
                            <td className="l2 muted num">{r.results.length}</td>
                            <td className="l2 muted">{r.started_by}</td>
                            <td className="l2 muted nowrap">{when(r.started_at)}</td>
                          </tr>
                        )
                      })}
                    </tbody>
                  </table>
                </div>
              )}
            </section>
            <aside className="rail" aria-label="The selected run">
              {shownRun && <RunPanel key={shownRun.id} run={shownRun} projectId={project.id} servers={meta?.servers ?? []} tasks={meta?.tasks ?? []} role={project.role} />}
            </aside>
          </div>
        </>
      ) : (
        <>
          <Problem message={eventsErr} />
          <section className="card" aria-label="Setup changes">
            <div className="toolbar">
              <div className="filters">
                <label className="vh" htmlFor="ev-subj">
                  Subject
                </label>
                <select id="ev-subj" className="f-sel" value={subjectType} onChange={(e) => setSubjectType(e.target.value)}>
                  <option value="">Any subject</option>
                  <option value="task">Tasks</option>
                  <option value="server">Servers</option>
                  <option value="repository">Repositories</option>
                  <option value="credential">Credentials</option>
                  <option value="file">Playbooks</option>
                  <option value="inventory_source">Followed files</option>
                  <option value="environment">Environments</option>
                  <option value="member">Members</option>
                  <option value="group">Groups</option>
                  <option value="project">Project</option>
                </select>
                <label className="vh" htmlFor="ev-q">
                  Filter changes
                </label>
                <input id="ev-q" className="f-search" type="search" value={eventSearch} placeholder="Search…" onChange={(e) => setEventSearch(e.target.value)} />
              </div>
            </div>
            {events === null ? (
              <p className="muted">Loading changes…</p>
            ) : filteredEvents.length === 0 ? (
              <p className="empty">No changes match these filters.</p>
            ) : (
              <div className="table-wrap">
                <table className="stack-sm calm">
                  <thead>
                    <tr>
                      <th>When</th>
                      <th>Who</th>
                      <th>Change</th>
                      <th>What</th>
                      <th>Details</th>
                    </tr>
                  </thead>
                  <tbody>
                    {filteredEvents.map((ev) => (
                      <tr key={ev.id}>
                        <td className="l2 muted nowrap">{when(ev.at)}</td>
                        <td className="k2">{ev.actor}</td>
                        <td className="k1">{ACTION_WORDS[ev.action] ?? ev.action}</td>
                        <td className="l2">
                          <span className="strong">{ev.subject_name}</span>
                          <span className="faint small"> {ev.subject_type}</span>
                        </td>
                        <td className="l2 muted mono small">{formatChanges(ev.changes)}</td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
            )}
          </section>
        </>
      )}
    </>
  )
}

function formatChanges(changes: Record<string, [unknown, unknown]> | undefined): string {
  if (!changes) return ''
  const entries = Object.entries(changes)
  if (entries.length === 0) return '—'
  return entries
    .map(([field, pair]) => `${field}: ${formatVal(pair[0])} → ${formatVal(pair[1])}`)
    .join(', ')
}

function formatVal(v: unknown): string {
  if (v === null || v === undefined || v === '') return '(empty)'
  if (typeof v === 'string') return v
  return JSON.stringify(v)
}

/** RunPanel is a run's panel: titled by its task, Open the run, and its servers in words. */
function RunPanel({ run: r, projectId, servers, tasks, role }: { run: TaskRun; projectId: number; servers: Server[]; tasks: Task[]; role: Role }) {
  const name = r.task_name || tasks.find((t) => t.id === r.task_id)?.name || ''
  const title = name || `Custom run ${r.playbook}`
  const word = (st: string) => RUN_WORDS[st] ?? st
  const fine = r.results.filter((x) => x.status === 'ok' || x.status === 'changed').length
  const n = r.results.length
  const failed = r.status === 'failed' || r.status === 'timed_out' || r.status === 'cancelled'
  const changedKey = r.results.find((x) => {
    const sv = servers.find((s) => s.id === x.server_id)
    return sv && x.status !== 'ok' && x.status !== 'changed' && sv.connection === 'ssh' && keyStateOf(sv) === 'changed'
  })
  const admin = role === 'admin'
  const byWord = new Map<string, string[]>()
  for (const x of r.results) byWord.set(word(x.status).toLowerCase(), [...(byWord.get(word(x.status).toLowerCase()) ?? []), x.server_name])
  const serversSum = n
    ? `${plural(n, 'server')}: ${[...byWord].map(([w, list]) => `${list.length === 1 ? list[0] : list.length} ${w}`).join('; ')}`
    : 'No server'
  return (
    <Panel
      kind="run"
      id={r.id}
      name={title}
      status={{ word: word(r.status), tone: runTone(r.status) }}
      line={`Run ${r.id}${r.dry_run ? ', a dry run' : ''}. ${r.status === 'running' ? 'Running now.' : failed ? `${fine} of ${plural(n, 'server')} finished; ${n - fine} did not.` : `Finished on ${plural(n, 'server')}.`}`}
      needs={
        changedKey
          ? {
              tone: 'negative',
              text: `The host key of ${changedKey.server_name} changed, so it was not run there. ${admin ? 'Review the new key, then run it again on that server.' : 'A project admin reviews the key.'}`,
              action: admin
                ? { icon: 'key', text: `Review the key of ${changedKey.server_name}`, label: `Review the key of ${changedKey.server_name}`, to: hostKeyPath(projectId, changedKey.server_id), state: { dialog: true } }
                : null,
            }
          : null
      }
      main={{ icon: 'file', text: 'Open the run', label: `Open run ${r.id}`, to: runPath(projectId, r.id) }}
      icons={[role !== 'viewer' && r.task_id ? { icon: 'sync', label: `Run ${title} again`, to: tasksPath(projectId, r.task_id, '/run') } : null]}
      groups={[
        {
          id: 'run',
          title: 'The run',
          summary: `${name ? `${name}${r.task_version !== null ? ` version ${r.task_version}` : ''}` : r.playbook}; ${r.dry_run ? 'a dry run' : 'a real run'} started by ${r.started_by}, ${at(r.started_at)}${r.finished_at ? `; took ${took(r.started_at, r.finished_at)}` : ''}`,
          body: (
            <Pairs>
              <Pair label="Task" wide>
                {r.task_id ? (
                  <Link className="ulink" to={tasksPath(projectId, r.task_id)}>
                    {name || `Task ${r.task_id}`}
                  </Link>
                ) : (
                  'None: a custom run'
                )}
                {r.task_version !== null && `, version ${r.task_version}`}
              </Pair>
              <LongValue label="Playbook" value={r.playbook} copy={`Copy the path of ${r.playbook}`} />
              <Pair label="Mode">{r.dry_run ? 'Dry run, changed nothing' : 'Real run'}</Pair>
              <Pair label="Started by">{r.started_by}</Pair>
              <Pair label="Started">{at(r.started_at)}</Pair>
              {r.finished_at && <Pair label="Took">{took(r.started_at, r.finished_at)}</Pair>}
            </Pairs>
          ),
        },
        {
          id: 'srv',
          title: 'Servers',
          open: failed,
          summary: serversSum,
          body: n ? (
            <PanelList
              items={r.results.map((x) => ({
                key: x.server_id,
                mark: resultMark(x.status),
                title: <Link to={`/projects/${projectId}/servers/${x.server_id}`}>{x.server_name}</Link>,
                line: word(x.status),
              }))}
            />
          ) : (
            <Say>No server.</Say>
          ),
        },
      ]}
    />
  )
}

/** took says how long a run took: "58 s", "1 min 12 s". */
function took(from: string, to: string): string {
  const sec = Math.max(0, Math.round((Date.parse(to) - Date.parse(from)) / 1000))
  if (sec < 60) return `${sec} s`
  const m = Math.floor(sec / 60)
  return sec % 60 ? `${m} min ${sec % 60} s` : `${m} min`
}
