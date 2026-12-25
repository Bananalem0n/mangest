import { useCallback, useEffect, useMemo, useState, type KeyboardEvent } from 'react'
import { Link, useLocation, useNavigate } from 'react-router'
import { asApiError } from '../api/client.ts'
import { projectCalls, type ProjectCalls } from '../api/project-calls.ts'
import type { Project, Repository, Server, Tag, TagEntry, Targets, Task, TaskRun } from '../api/types.ts'
import { useClient } from '../app/client-context.ts'
import { useFolded } from '../app/fold.ts'
import { FoldAll, Group } from '../app/groups.tsx'
import { ActionIcon } from '../app/icons.tsx'
import { parseId } from '../app/paths.ts'
import { TagFilter } from '../app/TagFilter.tsx'
import { matchTagFilter, replaceTagEntries } from '../app/tag-filter.ts'
import { LongValue, Pair, Pairs, Panel, PanelList, Say } from '../app/panel.tsx'
import { lc1, plural } from '../app/panel-words.ts'
import { at } from '../app/time.ts'
import { RUN_WORDS, runPath } from '../run/words.ts'
import { IconButton, Problem, Toast } from '../servers/parts.tsx'
import { ago, canOf, type Can, type Flash } from '../servers/words.ts'
import { TagChips, TagsBlock } from './TagsBlock.tsx'
import { Star, useFavorites } from './favorites.tsx'
import { fieldAsks, hostsWord, minutesWord, tagWord, tagsByID, tasksPath, whoRuns } from './words.ts'

type Loaded = {
  project: Project
  tasks: Task[]
  repos: Repository[]
  tagEntries: TagEntry[]
  tags: Map<number, Tag[]>
  server?: Server | null
  targetedTaskIds?: ReadonlySet<number> | null
}

function useTasksData(calls: ProjectCalls, serverIdFilter: number | null, tagFilter: string) {
  const [data, setData] = useState<Loaded | null>(null)
  const [loadError, setLoadError] = useState('')
  const [attempt, setAttempt] = useState(0)
  useEffect(() => {
    const ctl = new AbortController()
    const o = { signal: ctl.signal }
    Promise.all([calls.project(o), calls.tasks({ ...o, tag: tagFilter || undefined }), calls.repositories(o), calls.tags('task', o)]).then(
      async ([project, tasks, repos, tagEntries]) => {
        let server: Server | null | undefined
        let targetedTaskIds: ReadonlySet<number> | null | undefined
        if (serverIdFilter !== null) {
          const [servers, targetResults] = await Promise.all([
            calls.servers(o),
            Promise.all(
              tasks.map((t) =>
                calls.targets(t.id, o).then(
                  (tg: Targets) => [t.id, tg.servers.some((s) => s.id === serverIdFilter && s.targeted !== false)] as const,
                  () => [t.id, false] as const,
                ),
              ),
            ),
          ])
          server = servers.find((s) => s.id === serverIdFilter) ?? null
          targetedTaskIds = new Set(targetResults.filter(([, ok]) => ok).map(([id]) => id))
        }
        setData({ project, tasks, repos, tagEntries, tags: tagsByID(tagEntries), server, targetedTaskIds })
        setLoadError('')
      },
      (err: unknown) => {
        if (!ctl.signal.aborted) setLoadError(asApiError(err).message)
      },
    )
    return () => ctl.abort()
  }, [calls, attempt, serverIdFilter, tagFilter])
  return { data, setData, loadError, retry: () => setAttempt((n) => n + 1) }
}

/** Loading or failed, said the same way on every task page. */
export function Waiting({ title, error, onRetry, what }: { title: string; error: string; onRetry: () => void; what: string }) {
  return (
    <>
      <div className="title-row">
        <h1>{title}</h1>
      </div>
      {error ? (
        <div className="failure">
          <Problem message={error} />
          <button className="btn" type="button" onClick={onRetry}>
            Try again
          </button>
        </div>
      ) : (
        <p className="muted" role="status">
          Loading {what}…
        </p>
      )}
    </>
  )
}

export function TasksPage({ projectId }: { projectId: number }) {
  const client = useClient()
  const calls = useMemo(() => projectCalls(client, projectId), [client, projectId])
  const location = useLocation()
  const navigate = useNavigate()
  const searchParams = useMemo(() => new URLSearchParams(location.search), [location.search])
  const serverIdFilter = useMemo(() => parseId(searchParams.get('server_id') ?? undefined), [searchParams])
  const tag = searchParams.get('tag') ?? ''
  const { data, setData, loadError, retry } = useTasksData(calls, serverIdFilter, tag)
  const [toast, setToast] = useState((location.state as Flash | null)?.toast ?? '')
  useEffect(() => {
    if ((location.state as Flash | null)?.toast) navigate({ pathname: location.pathname, search: location.search }, { replace: true, state: null })
  }, [location, navigate])
  const clearToast = useCallback(() => setToast(''), [])
  const [q, setQ] = useState('')
  const [repo, setRepo] = useState('')
  const setTag = (val: string) => {
    const next = new URLSearchParams(location.search)
    if (val) next.set('tag', val)
    else next.delete('tag')
    const qs = next.toString()
    navigate({ pathname: location.pathname, search: qs ? `?${qs}` : '' }, { replace: true })
  }
  const [taskId, setTaskId] = useState<number | null>(null)
  const fold = useFolded(`mangest.folded.tasks.${projectId}`)
  const favorites = useFavorites(calls)

  if (!data) return <Waiting title="Tasks" error={loadError} onRetry={retry} what="the tasks" />
  const { project, tasks, repos, tagEntries, tags, server: filteredServer, targetedTaskIds } = data
  const can = canOf(project.role)
  const repoName = (id: number) => repos.find((r) => r.id === id)?.name ?? `repository ${id}`
  const tagsOf = (t: Task) => tags.get(t.id) ?? []

  const newBtn = can.admin ? (
    <div className="side">
      <Link className="btn primary" to={tasksPath(project.id, undefined, '/new')}>
        <ActionIcon name="plus" />
        New task
      </Link>
    </div>
  ) : null

  if (!tag && serverIdFilter === null && tasks.length === 0) {
    return (
      <>
        <div className="title-row">
          <div>
            <h1>Tasks</h1>
          </div>
          {newBtn}
        </div>
        <section className="card">
          <p className="empty">
            No tasks yet. A task is a playbook with a plain name and a form, so anyone on the team can run it.{' '}
            {can.admin
              ? repos.length
                ? 'Make the first one with New task.'
                : 'Connect a repository first: tasks are made from its playbooks.'
              : 'A project admin can make one.'}
          </p>
        </section>
        {toast && <Toast message={toast} onDone={clearToast} />}
      </>
    )
  }

  const needle = q.trim().toLowerCase()
  const runSuffix = serverIdFilter ? `?server_id=${serverIdFilter}` : ''
  const rows = tasks.filter(
    (t) =>
      (!targetedTaskIds || targetedTaskIds.has(t.id)) &&
      (!repo || String(t.repository_id) === repo) &&
      matchTagFilter(tagsOf(t), tag) &&
      (!needle || `${t.name} ${t.summary} ${t.guidance} ${t.playbook} ${repoName(t.repository_id)} ${tagsOf(t).map(tagWord).join(' ')}`.toLowerCase().includes(needle)),
  )
  const pick = (t: Task) => setTaskId(t.id)
  const rowKey = (e: KeyboardEvent<HTMLTableRowElement>, t: Task) => {
    if (e.target !== e.currentTarget) return
    if (e.key === 'Enter' || e.key === ' ') {
      e.preventDefault()
      pick(t)
    }
  }
  const usedRepos = repos.filter((r) => tasks.some((t) => t.repository_id === r.id))
  // The task list is grouped by repository, in the repositories' order; a
  // task of a repository the list no longer has goes last.
  const groups = [...repos, ...[...new Set(rows.map((t) => t.repository_id))].filter((id) => !repos.some((r) => r.id === id)).map((id) => ({ id, name: repoName(id) }))]
    .map((r) => ({ repo: r, list: rows.filter((t) => t.repository_id === r.id) }))
    .filter((g) => g.list.length > 0)
  const visible = groups.flatMap(({ repo, list }) => fold.folded.has(`repo-${repo.id}`) ? [] : list)
  const picked = visible.find((t) => t.id === taskId)
  const shown = picked ?? visible[0]
  const saveTags = async (t: Task, list: Tag[]) => {
    const kept = await calls.setTaskTags(t.id, list)
    setData((d) => {
      if (!d) return d
      const nextEntries = replaceTagEntries(d.tagEntries, 'task', t.id, kept)
      return { ...d, tagEntries: nextEntries, tags: new Map(d.tags).set(t.id, kept) }
    })
    setToast(kept.length ? `Tags of ${t.name}: ${kept.map(tagWord).join(', ')}.` : `${t.name} has no tags now.`)
    return kept
  }

  return (
    <>
      <div className="title-row">
        <div>
          <h1>
            Tasks <span className="count">({tasks.length})</span>
          </h1>
          {serverIdFilter !== null && (
            <p className="sub">
              Tasks targeting {filteredServer ? filteredServer.name : `server #${serverIdFilter}`}.{' '}
              <Link className="ulink" to={tasksPath(project.id)}>
                Show all tasks
              </Link>
            </p>
          )}
        </div>
        {newBtn}
      </div>
      <div className="with-panel task-catalog">
        <section className="card" aria-label="Tasks">
          <div className="toolbar">
            <div className="filters">
              <input type="search" placeholder="Find a task" aria-label="Find a task by name, description, playbook, repository or tag" value={q} onChange={(e) => setQ(e.target.value)} />
              {usedRepos.length > 1 && (
                <>
                  <label className="vh" htmlFor="task-repo">
                    Repository
                  </label>
                  <select id="task-repo" className="f-sel" value={repo} onChange={(e) => setRepo(e.target.value)}>
                    <option value="">All repositories</option>
                    {usedRepos.map((r) => (
                      <option key={r.id} value={String(r.id)}>
                        {r.name}
                      </option>
                    ))}
                  </select>
                </>
              )}
              <TagFilter id="task-tag" entries={tagEntries} value={tag} onChange={setTag} />
            </div>
            <div className="toolbar-end">
              {rows.length !== tasks.length && (
                <span className="meta num">
                  {rows.length} of {tasks.length}
                </span>
              )}
              <FoldAll keys={groups.map((g) => `repo-${g.repo.id}`)} folded={fold.folded} onFold={() => fold.foldAll(groups.map((g) => `repo-${g.repo.id}`))} onOpen={fold.openAll} />
            </div>
          </div>
          {rows.length ? (
            groups.map(({ repo: r, list }) => (
              <Group key={r.id} id={`repo-${r.id}`} title={r.name} count={list.length} open={!fold.folded.has(`repo-${r.id}`)} onToggle={() => fold.toggle(`repo-${r.id}`)}>
                <div className="table-wrap">
                  <table className="calm">
                    <thead className="vh">
                      <tr>
                        <th>Favorite</th>
                        <th>Task</th>
                        <th>Last run</th>
                        <th>Actions</th>
                      </tr>
                    </thead>
                    <tbody>
                      {list.map((t) => (
                        <tr
                          key={t.id}
                          className={['click', t === shown ? 'sel' : ''].filter(Boolean).join(' ')}
                          tabIndex={0}
                          aria-label={`Show ${t.name}`}
                          aria-current={t === shown ? 'true' : undefined}
                          data-task={t.id}
                          onClick={() => pick(t)}
                          onKeyDown={(e) => rowKey(e, t)}
                        >
                          <td className="favorite">
                            <Star favorites={favorites} taskId={t.id} name={t.name} onError={setToast} />
                          </td>
                          <td className="k1">
                            <Link className="name-link" to={tasksPath(project.id, t.id)} tabIndex={-1} onClick={(e) => e.stopPropagation()}>
                              {t.name}
                            </Link>
                            <TagChips tags={tagsOf(t)} />
                            {t.playbook_status !== 'present' && <span className="state negative small"> playbook {t.playbook_status}</span>}
                          </td>
                          <td className="last-run muted">
                            <LastRun run={t.last_run} />
                          </td>
                          <td className="act"><RowActions task={t} can={can} projectId={project.id} runSuffix={runSuffix} /></td>
                        </tr>
                      ))}
                    </tbody>
                  </table>
                </div>
              </Group>
            ))
          ) : (
            <p className="empty">No task matches these filters.</p>
          )}
        </section>
        <aside className={picked ? 'rail' : 'rail auto'} aria-label="The selected row">
          {shown && (
            <TaskPanel
              key={shown.id}
              task={shown}
              tags={tagsOf(shown)}
              repoName={repoName(shown.repository_id)}
              can={can}
              calls={calls}
              projectId={project.id}
              runSuffix={runSuffix}
              onSaveTags={(l) => saveTags(shown, l)}
            />
          )}
        </aside>
      </div>
      {toast && <Toast message={toast} onDone={clearToast} />}
    </>
  )
}

function LastRun({ run }: { run: Task['last_run'] }) {
  if (run === undefined) return 'Unavailable'
  if (run === null) return 'Never run'
  return <>{RUN_WORDS[run.status] ?? run.status}, <time dateTime={run.started_at} title={at(run.started_at)}>{ago(run.started_at)}</time></>
}

function canRun(t: Task, can: Can) {
  return can.run && t.may_run && t.playbook_status === 'present' && !t.archived_at
}

function RowActions({ task: t, can, projectId, runSuffix }: { task: Task; can: Can; projectId: number; runSuffix: string }) {
  const navigate = useNavigate()
  return (
    <>
      {canRun(t, can) ? (
        <IconButton icon="run" label={`Run ${t.name}`} onClick={() => navigate(`${tasksPath(projectId, t.id, '/run')}${runSuffix}`)} />
      ) : (
        <span className="ib-gap" aria-hidden="true" />
      )}
      <IconButton icon="history" label={`Runs of ${t.name}`} onClick={() => navigate(tasksPath(projectId, t.id, '/runs'))} />
      {can.admin ? (
        <IconButton icon="edit" label={`Edit ${t.name}`} onClick={() => navigate(tasksPath(projectId, t.id, '/edit'))} />
      ) : (
        <span className="ib-gap" aria-hidden="true" />
      )}
    </>
  )
}

/** SourceNote says that a task file could not be read, and what stays in use. */
export function SourceNote({ task: t }: { task: Task }) {
  if (!t.source_error) return null
  return (
    <p className="notice bad">
      <b>The task file could not be read.</b> {t.source_error} Version {t.version} stays in use until the file is fixed in git.
    </p>
  )
}

export function KeptIn({ task: t, projectId }: { task: Task; projectId: number }) {
  if (t.origin === 'file')
    return (
      <>
        <span className="mono">{t.source_path}</span> <span className="faint">in git, version {t.version}</span>
      </>
    )
  return (
    <>
      mangest,{' '}
      <Link className="ulink" to={tasksPath(projectId, t.id, '/history')}>
        version {t.version}
      </Link>
    </>
  )
}

function TaskPanel({
  task: t,
  tags,
  repoName,
  can,
  calls,
  projectId,
  runSuffix,
  onSaveTags,
}: {
  task: Task
  tags: Tag[]
  repoName: string
  can: Can
  calls: ProjectCalls
  projectId: number
  runSuffix: string
  onSaveTags: (list: Tag[]) => Promise<Tag[]>
}) {
  const [runs, setRuns] = useState<TaskRun[] | null>(null)
  const [editingTags, setEditingTags] = useState(false)
  useEffect(() => {
    const ctl = new AbortController()
    calls.runsOfTask(t.id, 3, { signal: ctl.signal }).then(setRuns, () => {
      if (!ctl.signal.aborted) setRuns([])
    })
    return () => ctl.abort()
  }, [calls, t.id])
  const word = (st: string) => RUN_WORDS[st] ?? st
  return (
    <Panel
      kind="task"
      id={t.id}
      name={t.name}
      line={[t.summary, t.guidance].filter(Boolean).join('\n') || 'No description yet.'}
      needs={t.source_error ? { tone: 'negative', text: `The task file could not be read. ${t.source_error} Version ${t.version} stays in use until the file is fixed in git.` } : null}
      main={canRun(t, can) ? { icon: 'run', text: 'Run', label: `Run ${t.name}`, to: `${tasksPath(projectId, t.id, '/run')}${runSuffix}` } : null}
      icons={[
        { icon: 'history', label: `Runs of ${t.name}`, to: tasksPath(projectId, t.id, '/runs') },
        { icon: 'file', label: `Open ${t.name}`, to: tasksPath(projectId, t.id) },
        can.admin ? { icon: 'edit', label: `Edit ${t.name}`, to: tasksPath(projectId, t.id, '/edit') } : null,
      ]}
      groups={[
        {
          id: 'does',
          title: 'What it does',
          summary: `Runs on ${hostsWord(t)}; ${t.changes_servers ? 'changes the server' : 'only reads'}; asks for ${t.fields.length ? t.fields.map((f) => f.label).join(', ').toLowerCase() : 'nothing'}; stops after ${minutesWord(t.timeout_seconds)}; ${lc1(whoRuns(t))} may run it`,
          body: (
            <Pairs>
              <Pair label="Runs on">{hostsWord(t)}</Pair>
              <Pair label="Changes the server">{t.changes_servers ? 'Yes' : t.changes_servers === false ? 'No, it only reads' : 'Unknown'}</Pair>
              <Pair label="Asks for" wide>
                {t.fields.length ? t.fields.map((f) => f.label).join(', ') : 'Nothing'}
              </Pair>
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
              Playbook <code>{t.playbook}</code> in {repoName}; {t.origin === 'file' ? `kept in ${t.source_path}, version ${t.version}` : `kept in mangest, version ${t.version}`}
            </>
          ),
          body: (
            <Pairs>
              <LongValue label="Playbook" value={`${repoName} / ${t.playbook}`} copy={`Copy the path of ${t.playbook}`} />
              <Pair label="Kept in" wide>
                <KeptIn task={t} projectId={projectId} />
              </Pair>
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
        {
          id: 'runs',
          title: 'Last runs',
          summary: runs === null ? 'Loading…' : runs.length ? `${plural(runs.length, 'run')}; last run ${runs[0]!.id} ${word(runs[0]!.status).toLowerCase()}, ${at(runs[0]!.started_at)}` : 'Not run yet',
          body:
            runs === null ? (
              <Say>Loading…</Say>
            ) : runs.length ? (
              <PanelList
                items={runs.map((r) => ({
                  key: r.id,
                  mark: r.status === 'succeeded' ? 'ok' : r.status === 'running' ? 'running' : 'failed',
                  title: (
                    <Link to={runPath(projectId, r.id)}>
                      Run {r.id}
                      {r.dry_run && <span className="faint"> dry run</span>}
                    </Link>
                  ),
                  time: at(r.started_at),
                  line: word(r.status),
                }))}
              />
            ) : (
              <Say>Not run yet.</Say>
            ),
        },
      ]}
    />
  )
}

/** asksList is the About tab's "What it asks you for". */
export function AsksList({ task: t }: { task: Task }) {
  if (!t.fields.length) return <p>Nothing. It runs as it is.</p>
  return (
    <ul className="asks">
      {t.fields.map((f) => (
        <li key={f.variable}>
          <span className="strong">{f.label}</span>
          <span className="muted">{fieldAsks(f)}</span>
        </li>
      ))}
    </ul>
  )
}

