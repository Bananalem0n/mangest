// One task's page: About, Runs and History. History lists the
// versions; picking one shows what changed and the task as it was, and an
// admin restores an app task's old version as a new one.

import { useCallback, useEffect, useMemo, useState } from 'react'
import { Link, useLocation, useNavigate } from 'react-router'
import { asApiError } from '../api/client.ts'
import { projectCalls, type ProjectCalls } from '../api/project-calls.ts'
import type { Project, Repository, Tag, Task, TaskRun, TaskVersion, TaskVersionDetail } from '../api/types.ts'
import { useClient } from '../app/client-context.ts'
import { ActionBar, Folds, LongValue, Pair, Pairs } from '../app/panel.tsx'
import { lc1, plural } from '../app/panel-words.ts'
import { Confirm, Problem, Toast } from '../servers/parts.tsx'
import { canOf, type Can, type Flash } from '../servers/words.ts'
import { customRunPath } from '../run/paths.ts'
import { RUN_WORDS } from '../run/words.ts'
import { TagsBlock } from './TagsBlock.tsx'
import { Star, useFavorites } from './favorites.tsx'
import { TaskSchedules } from './TaskSchedules.tsx'
import { AsksList, KeptIn, SourceNote, Waiting } from './TasksPage.tsx'
import { changeWords, hostsWord, minutesWord, shortCommit, tagWord, tasksPath, when, whoRuns } from './words.ts'

export type TaskTab = 'about' | 'runs' | 'schedules' | 'history'

type Loaded = { project: Project; task: Task; repo: Repository | null; tags: Tag[] }

function useTask(calls: ProjectCalls, taskId: number) {
  const [data, setData] = useState<Loaded | null>(null)
  const [loadError, setLoadError] = useState('')
  const [attempt, setAttempt] = useState(0)
  useEffect(() => {
    const ctl = new AbortController()
    const o = { signal: ctl.signal }
    Promise.all([calls.project(o), calls.task(taskId, o), calls.repositories(o), calls.tags('task', o)]).then(
      ([project, task, repos, tags]) => {
        setData({
          project,
          task,
          repo: repos.find((r) => r.id === task.repository_id) ?? null,
          tags: tags.filter((e) => e.id === taskId).map(({ key, value }) => ({ key, value })),
        })
        setLoadError('')
      },
      (err: unknown) => {
        if (!ctl.signal.aborted) setLoadError(asApiError(err).message)
      },
    )
    return () => ctl.abort()
  }, [calls, taskId, attempt])
  return { data, setData, loadError, retry: () => setAttempt((n) => n + 1) }
}

export function TaskPage({ projectId, taskId, tab, version }: { projectId: number; taskId: number; tab: TaskTab; version: number | null }) {
  const client = useClient()
  const calls = useMemo(() => projectCalls(client, projectId), [client, projectId])
  const { data, setData, loadError, retry } = useTask(calls, taskId)
  const location = useLocation()
  const navigate = useNavigate()
  const [toast, setToast] = useState((location.state as Flash | null)?.toast ?? '')
  useEffect(() => {
    if ((location.state as Flash | null)?.toast) navigate(location.pathname, { replace: true, state: null })
  }, [location, navigate])
  const clearToast = useCallback(() => setToast(''), [])
  const [problem, setProblem] = useState('')
  const [archiving, setArchiving] = useState(false)
  const [busy, setBusy] = useState(false)
  // The count beside the Schedules tab.
  const [scheduleCount, setScheduleCount] = useState<number | null>(null)
  const favorites = useFavorites(calls)
  useEffect(() => {
    const ctl = new AbortController()
    calls.taskSchedules(taskId, { signal: ctl.signal }).then(
      (l) => setScheduleCount(l.length),
      () => {},
    )
    return () => ctl.abort()
  }, [calls, taskId])

  if (!data) return <Waiting title="Task" error={loadError} onRetry={retry} what="the task" />
  const { project, task: t, repo, tags } = data
  const can = canOf(project.role)
  const setTask = (task: Task) => setData((d) => d && { ...d, task })

  const copy = async () => {
    setProblem('')
    try {
      const made = await calls.copyTask(t.id)
      navigate(tasksPath(project.id, made.id, '/edit'), { state: { toast: `Made ${made.name}. It is kept in mangest, so you can change it here.` } })
    } catch (err) {
      setProblem(asApiError(err).message)
    }
  }
  const archive = async () => {
    setBusy(true)
    setProblem('')
    try {
      const after = await calls.archiveTask(t.id, !t.archived_at)
      setTask(after)
      setToast(after.archived_at ? `Archived ${after.name}. Its versions and runs are kept.` : `${after.name} is back in the task list.`)
    } catch (err) {
      setProblem(asApiError(err).message)
    } finally {
      setBusy(false)
      setArchiving(false)
    }
  }
  const saveTags = async (list: Tag[]) => {
    const kept = await calls.setTaskTags(t.id, list)
    setData((d) => d && { ...d, tags: kept })
    setToast(kept.length ? `Tags saved: ${kept.map(tagWord).join(', ')}.` : 'Tags removed.')
    return kept
  }

  const tabs: [TaskTab, string][] = [
    ['about', 'About'],
    ['runs', 'Runs'],
    ['schedules', 'Schedules'],
    ['history', 'History'],
  ]
  const path = (k: TaskTab) => tasksPath(project.id, t.id, k === 'about' ? '' : `/${k}`)

  return (
    <>
      <nav className="crumbs" aria-label="Breadcrumb">
        <Link to={tasksPath(project.id)}>Tasks</Link>
        <span aria-hidden="true">/</span>
        <span>{t.name}</span>
      </nav>
      <div className="title-row">
        <div>
          <h1>
            {t.name}
            {t.archived_at && <span className="pill pill-neutral"> Archived</span>}
            {!t.archived_at && (
              <>
                {' '}
                <Star favorites={favorites} taskId={t.id} name={t.name} onError={setProblem} />
              </>
            )}
          </h1>
          {t.summary && <p className="sub">{t.summary}</p>}
        </div>
        <div className="side">
          <ActionBar
            name={t.name}
            main={t.may_run && can.run && t.playbook_status === 'present' && !t.archived_at ? { icon: 'run', text: 'Run', label: `Run ${t.name}`, to: tasksPath(project.id, t.id, '/run') } : null}
            icons={[
              { icon: 'download', label: `Download ${t.name} as a task file`, href: calls.taskFileUrl(t.id), download: `${t.slug}.yml` },
              can.admin && t.origin === 'file' ? { icon: 'copy', label: `Make an editable copy of ${t.name}`, onClick: () => void copy() } : null,
              can.admin ? { icon: 'edit', label: `Edit ${t.name}`, to: tasksPath(project.id, t.id, '/edit') } : null,
            ]}
            danger={can.admin && t.origin === 'app' ? { icon: 'archive', label: `${t.archived_at ? 'Restore' : 'Archive'} ${t.name}`, onClick: () => setArchiving(true) } : null}
          />
        </div>
      </div>
      <SourceNote task={t} />
      <Problem message={problem} />
      <div className="tabs" role="tablist" aria-label="Task">
        {tabs.map(([k, label]) => (
          <Link key={k} role="tab" to={path(k)} aria-selected={k === tab}>
            {label}
            {k === 'schedules' && scheduleCount !== null && <span className="n">{scheduleCount}</span>}
            {k === 'history' && <span className="n">{t.version}</span>}
          </Link>
        ))}
      </div>
      {tab === 'about' && <About task={t} repo={repo} tags={tags} can={can} projectId={project.id} onSaveTags={saveTags} />}
      {tab === 'runs' && <Runs calls={calls} task={t} />}
      {tab === 'schedules' && <TaskSchedules calls={calls} task={t} can={can} projectId={project.id} onToast={setToast} onCount={setScheduleCount} />}
      {tab === 'history' && (
        <History
          key={t.version}
          calls={calls}
          task={t}
          can={can}
          version={version}
          projectId={project.id}
          onRestored={(after, from) => {
            setTask(after)
            setToast(`Saved version ${after.version}, a copy of version ${from}. Nothing was overwritten.`)
            navigate(tasksPath(project.id, t.id, `/history/${after.version}`))
          }}
          onProblem={setProblem}
        />
      )}
      {archiving && (
        <Confirm
          title={t.archived_at ? `Restore ${t.name}?` : `Archive ${t.name}?`}
          action={t.archived_at ? 'Restore' : 'Archive'}
          icon="archive"
          busy={busy}
          onCancel={() => setArchiving(false)}
          onConfirm={() => void archive()}
        >
          <p>
            {t.archived_at ? 'It returns to the task list.' : 'It leaves the task list and cannot run. Its history is kept.'}
          </p>
        </Confirm>
      )}
      {toast && <Toast message={toast} onDone={clearToast} />}
    </>
  )
}

function About({
  task: t,
  repo,
  tags,
  can,
  projectId,
  onSaveTags,
}: {
  task: Task
  repo: Repository | null
  tags: Tag[]
  can: Can
  projectId: number
  onSaveTags: (l: Tag[]) => Promise<Tag[]>
}) {
  const [editingTags, setEditingTags] = useState(false)
  return (
    <>
      <div className="grid g-8-4">
        <section className="card prose">
          <h2>When to use it</h2>
          <p>{t.guidance || t.summary || 'Nobody has written this yet.'}</p>
          <h2>What it asks you for</h2>
          <AsksList task={t} />
        </section>
        <aside className="pnl facts" aria-label="Facts">
          <Folds
            kind="task-facts"
            name={t.name}
            groups={[
              {
                id: 'does',
                title: 'What it does',
                summary: `Runs on ${hostsWord(t)}; ${t.changes_servers ? 'changes the server' : 'only reads'}; stops after ${minutesWord(t.timeout_seconds)}; ${lc1(whoRuns(t))} may run it`,
                body: (
                  <Pairs>
                    <Pair label="Runs on">{hostsWord(t)}</Pair>
                    <Pair label="Changes the server">{t.changes_servers ? 'Yes' : 'No, it only reads'}</Pair>
                    <Pair label="Stops after">{minutesWord(t.timeout_seconds)}</Pair>
                    <Pair label="Who can run it" wide>
                      {whoRuns(t)}
                    </Pair>
                  </Pairs>
                ),
              },
              {
                id: 'kept',
                title: 'Where it is kept',
                summary: (
                  <>
                    Playbook <code>{t.playbook}</code> in {repo?.name ?? `repository ${t.repository_id}`}
                    {t.playbook_status !== 'present' ? ` (${playbookWords[t.playbook_status]})` : ''}; {t.origin === 'file' ? `kept in ${t.source_path}` : 'kept in mangest'}, version {t.version}
                  </>
                ),
                body: (
                  <Pairs>
                    <LongValue
                      label="Playbook"
                      value={`${repo?.name ?? `repository ${t.repository_id}`} / ${t.playbook}`}
                      copy={`Copy the path of ${t.playbook}`}
                      after={t.playbook_status !== 'present' ? <span className="state negative">{playbookWords[t.playbook_status]}</span> : undefined}
                    />
                    <Pair label="Kept in" wide>
                      <KeptIn task={t} projectId={projectId} />
                    </Pair>
                    {can.run && t.playbook_status === 'present' && (
                      <Pair label="Run it differently" wide>
                        <Link className="ulink" to={customRunPath(projectId, t.repository_id, t.playbook)}>
                          Custom run of {t.playbook}
                        </Link>
                      </Pair>
                    )}
                  </Pairs>
                ),
              },
              {
                id: 'tags',
                title: 'Tags',
                open: editingTags,
                act: can.admin ? { icon: 'tag', label: `Edit the tags of ${t.name}`, onClick: () => setEditingTags(true) } : null,
                summary: tags.length ? `${plural(tags.length, 'tag')}: ${tags.map(tagWord).join(', ')}` : 'No tags',
                body: <TagsBlock key={editingTags ? 'edit' : 'view'} tags={tags} canEdit={can.admin} onSave={onSaveTags} editing={editingTags} onEditing={setEditingTags} />,
              },
            ]}
          />
        </aside>
      </div>
    </>
  )
}

function Runs({ calls, task: t }: { calls: ProjectCalls; task: Task }) {
  const [runs, setRuns] = useState<TaskRun[] | null>(null)
  const [error, setError] = useState('')
  useEffect(() => {
    const ctl = new AbortController()
    calls.runsOfTask(t.id, 50, { signal: ctl.signal }).then(setRuns, (err: unknown) => {
      if (!ctl.signal.aborted) setError(asApiError(err).message)
    })
    return () => ctl.abort()
  }, [calls, t.id])
  if (error) return <Problem message={error} />
  if (!runs) return <p className="muted" role="status">Loading the runs…</p>
  if (!runs.length)
    return (
      <section className="card">
        <p className="empty">This task has not been run yet.</p>
      </section>
    )
  return (
    <section className="card">
      <div className="table-wrap">
        <table className="stack-sm calm">
          <thead>
            <tr>
              <th>Run</th>
              <th>Result</th>
              <th>Started</th>
              <th>Started by</th>
              <th>Version</th>
            </tr>
          </thead>
          <tbody>
            {runs.map((r) => (
              <tr key={r.id}>
                <td className="k1">
                  <span className="strong">Run {r.id}</span>
                  {r.dry_run && <span className="faint small"> dry run</span>}
                </td>
                <td className="k2">
                  <span className={r.status === 'succeeded' ? 'faint' : 'state negative'}>{RUN_WORDS[r.status] ?? r.status}</span>
                </td>
                <td className="l2 muted num">{when(r.started_at)}</td>
                <td className="l2 muted">{r.started_by}</td>
                <td className="l2 muted num">{r.task_version ?? ''}</td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>
    </section>
  )
}

function History({
  calls,
  task: t,
  can,
  version,
  projectId,
  onRestored,
  onProblem,
}: {
  calls: ProjectCalls
  task: Task
  can: Can
  version: number | null
  projectId: number
  onRestored: (after: Task, from: number) => void
  onProblem: (m: string) => void
}) {
  const [list, setList] = useState<TaskVersion[] | null>(null)
  // The detail is kept with the version it is of, so a newly picked version
  // shows as loading without clearing state in an effect.
  const [loaded, setLoaded] = useState<TaskVersionDetail | null>(null)
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)
  const sel = version ?? t.version
  useEffect(() => {
    const ctl = new AbortController()
    calls.versions(t.id, { signal: ctl.signal }).then(setList, (err: unknown) => {
      if (!ctl.signal.aborted) setError(asApiError(err).message)
    })
    return () => ctl.abort()
  }, [calls, t.id])
  useEffect(() => {
    const ctl = new AbortController()
    calls.version(t.id, sel, { signal: ctl.signal }).then(setLoaded, (err: unknown) => {
      if (!ctl.signal.aborted) setError(asApiError(err).message)
    })
    return () => ctl.abort()
  }, [calls, t.id, sel])

  const detail = loaded?.version === sel ? loaded : null
  if (error) return <Problem message={error} />
  if (!list) return <p className="muted" role="status">Loading the versions…</p>
  const fromFile = t.origin === 'file'
  const canRestore = can.admin && !fromFile && !t.archived_at && sel !== t.version
  const restore = async () => {
    setBusy(true)
    onProblem('')
    try {
      onRestored(await calls.restore(t.id, sel, t.version), sel)
    } catch (err) {
      onProblem(asApiError(err).message)
    } finally {
      setBusy(false)
    }
  }
  const who = (v: TaskVersion) => (fromFile ? `Read from commit ${shortCommit(v.source_commit)}` : v.saved_by)
  const d = detail?.definition
  return (
    <div className="grid g-4-8">
      <section className="card" aria-label="Versions">
        <ul className="vlist">
          {list.map((v) => (
            <li key={v.version} className={v.version === sel ? 'sel' : ''}>
              <Link to={tasksPath(projectId, t.id, `/history/${v.version}`)} aria-current={v.version === sel ? 'true' : undefined}>
                <span>
                  <span className="strong">Version {v.version}</span>
                  {v.version === t.version && <span className="faint small"> in use</span>}
                </span>
                <span className="muted small">
                  {who(v)}, {when(v.saved_at)}
                </span>
                {v.note && <span className="small">{v.note}</span>}
              </Link>
            </li>
          ))}
        </ul>
      </section>
      <section className="card" aria-labelledby="vh-h">
        <div className="card-head">
          <h2 id="vh-h">Version {sel}</h2>
          {canRestore && (
            <button className="btn small" type="button" onClick={() => void restore()} disabled={busy || !detail}>
              {busy ? 'Restoring…' : 'Restore this version'}
            </button>
          )}
        </div>
        {!detail || !d ? (
          <p className="muted" role="status">Loading version {sel}…</p>
        ) : (
          <>
            <p className="muted">
              {fromFile
                ? `Read from ${t.source_path} at commit ${shortCommit(detail.source_commit)}, ${when(detail.saved_at)}. To go back, revert that commit in git; mangest reads the file again at the next sync.`
                : `Saved by ${detail.saved_by}, ${when(detail.saved_at)}.${canRestore ? ' Restoring saves a new version that copies this one. Nothing is overwritten.' : ''}`}
            </p>
            <h3>{sel > 1 ? `What changed from version ${sel - 1}` : 'What changed'}</h3>
            <ul className="diff">
              {sel === 1 ? (
                <li>The first version.</li>
              ) : Object.keys(detail.changes).length === 0 ? (
                <li>Nothing in the task changed.</li>
              ) : (
                changeWords(detail.changes).map((c) => (
                  <li key={c.field}>
                    {c.field}: <del>{c.before}</del> <ins>{c.after}</ins>
                  </li>
                ))
              )}
            </ul>
            <h3>The task as it was</h3>
            <dl className="facts">
              <dt>Name</dt>
              <dd>{d.name}</dd>
              <dt>Description</dt>
              <dd>{d.summary || '(empty)'}</dd>
              <dt>Playbook</dt>
              <dd className="mono">{d.playbook}</dd>
              <dt>Changes the server</dt>
              <dd>{d.changes_servers ? 'Yes' : 'No, it only reads'}</dd>
              <dt>Stops after</dt>
              <dd>{minutesWord(d.timeout_seconds)}</dd>
              <dt>Asks for</dt>
              <dd>{d.fields.length ? d.fields.map((f) => `${f.label} (${f.variable})`).join(', ') : 'Nothing'}</dd>
            </dl>
            <p className="help">Who can run it and tags are not part of a version.</p>
          </>
        )}
      </section>
    </div>
  )
}

const playbookWords: Record<Task['playbook_status'], string> = { present: 'present', missing: 'not in the repository any more', unreadable: 'cannot be read' }
