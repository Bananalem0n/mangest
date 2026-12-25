// The Overview: alerts and approvals, recent runs and the next
// starts, read from calls that already exist. Each call has its
// own state, so one that fails says so in its place and the rest still show.

import { useEffect, useMemo, useState } from 'react'
import { Link } from 'react-router'
import { asApiError, type ApiError } from '../api/client.ts'
import { projectCalls } from '../api/project-calls.ts'
import type { Project } from '../api/types.ts'
import { useClient } from '../app/client-context.ts'
import { at } from '../app/time.ts'
import { RUN_WORDS, runPath, runTone } from '../run/words.ts'
import { canOf } from '../servers/words.ts'
import { Empty, ListFailed, ListLoading } from '../tasks/facts.tsx'
import { Star, useFavorites, type Favorites } from '../tasks/favorites.tsx'
import { tasksPath } from '../tasks/words.ts'
import { IconButton, Problem } from '../servers/parts.tsx'
import { comingUp, latelyCount, needsYou, recentMs, runName, type Sources } from './words.ts'
import { RecentResults } from './RecentResults.tsx'
import './overview.css'

type Source<T> = { data: T | null; error: ApiError | null; retry: () => void }

function useSource<T>(load: (signal: AbortSignal) => Promise<T>): Source<T> {
  const [data, setData] = useState<T | null>(null)
  const [error, setError] = useState<ApiError | null>(null)
  const [attempt, setAttempt] = useState(0)
  useEffect(() => {
    const ctl = new AbortController()
    load(ctl.signal).then(
      (d) => {
        setData(d)
        setError(null)
      },
      (err: unknown) => {
        if (!ctl.signal.aborted) setError(asApiError(err))
      },
    )
    return () => ctl.abort()
  }, [load, attempt])
  return {
    data,
    error,
    retry: () => {
      setError(null)
      setAttempt((n) => n + 1)
    },
  }
}

const sinceParam = (ms: number) => new Date(ms).toISOString().replace(/\.\d{3}Z$/, 'Z')

export function OverviewPage({ project }: { project: Project }) {
  const client = useClient()
  const projectId = project.id
  const admin = canOf(project.role).admin
  const load = useMemo(() => {
    const calls = projectCalls(client, projectId)
    return {
      approvals: (signal: AbortSignal) => calls.approvals('pending', { signal }),
      // The most the list gives, so a busy day's failures are not cut off by its successes.
      recent: (signal: AbortSignal) => calls.runs({ since: sinceParam(Date.now() - recentMs), limit: 500 }, { signal }),
      lately: (signal: AbortSignal) => calls.runs({ limit: latelyCount }, { signal }),
      schedules: (signal: AbortSignal) => calls.schedules({ signal }),
      servers: (signal: AbortSignal) => calls.servers({ signal }),
      webhooks: (signal: AbortSignal) => calls.webhooks({ signal }),
      standards: (signal: AbortSignal) => calls.standards({ signal }),
    }
  }, [client, projectId])

  const approvals = useSource(load.approvals)
  const recent = useSource(load.recent)
  const lately = useSource(load.lately)
  const schedules = useSource(load.schedules)
  const servers = useSource(load.servers)
  const webhooks = useSource(load.webhooks)
  const standards = useSource(load.standards)
  const favorites = useFavorites(useMemo(() => projectCalls(client, projectId), [client, projectId]), true)

  const needSources: [string, Source<unknown>][] = [
    ['the approvals', approvals],
    ['the runs of the last 24 hours', recent],
    ['the servers', servers],
    ['the schedules', schedules],
    ['the webhooks', webhooks],
    ['the standards', standards],
  ]
  const settled = needSources.every(([, s]) => s.data !== null || s.error !== null)
  const failed = needSources.filter(([, s]) => s.error !== null)
  const src: Sources = {
    approvals: approvals.data ?? undefined,
    runs: recent.data ?? undefined,
    servers: servers.data ?? undefined,
    schedules: schedules.data ?? undefined,
    webhooks: webhooks.data ?? undefined,
    standards: standards.data ?? undefined,
  }
  const items = settled ? needsYou(src, { projectId, admin }) : []

  return (
    <div className="ov-page">
      <div className="title-row">
        <div>
          <h1>Overview</h1>
          <p className="sub">{project.name}</p>
        </div>
      </div>
      <div className="ov-layout">
        <section className="card ov-quick" aria-labelledby="ov-quick-h">
          <div className="card-head">
            <h2 id="ov-quick-h">Quick operations</h2>
          </div>
          <QuickOps projectId={projectId} favorites={favorites} />
        </section>
        <section className="card ov-needs" aria-labelledby="ov-needs-h">
          <div className="card-head">
            <h2 id="ov-needs-h">Alerts and approvals</h2>
          </div>
          {!settled ? (
            <ListLoading what="alerts" />
          ) : (
            <>
              {items.length > 0 && (
                <ul className="ov-list">
                  {items.map((it) => (
                    <li className="ov-item" key={it.key}>
                      <span className={`state ${it.tone}`}>
                        <i className="dot" />
                        {it.word}
                      </span>
                      {it.meta !== undefined ? (
                        <p className="ov-run-alert">
                          <span className="ov-alert-name">{it.text}</span>
                          <span className="muted ov-alert-meta">{it.meta}</span>
                          <Link className="ulink" to={it.to}>
                            {it.link}
                          </Link>
                        </p>
                      ) : (
                        <p>
                          {it.text}{' '}
                          <Link className="ulink" to={it.to}>
                            {it.link}
                          </Link>
                        </p>
                      )}
                    </li>
                  ))}
                </ul>
              )}
              {failed.map(([what, s]) => (
                <ListFailed key={what} what={what} error={s.error!} onRetry={s.retry} />
              ))}
              {items.length === 0 &&
                (failed.length === 0 ? (
                  <p className="ov-clear">No alerts or approvals.</p>
                ) : (
                  <p className="muted list-msg">No other alerts in what mangest could read.</p>
                ))}
            </>
          )}
        </section>
        <section className="card ov-results" aria-labelledby="ov-results-h">
          <div className="card-head">
            <h2 id="ov-results-h">Recent results</h2>
          </div>
          <RecentResults projectId={projectId} runs={lately.data} />
        </section>
        <section className="card ov-recent" aria-labelledby="ov-lately-h">
          <div className="card-head">
            <h2 id="ov-lately-h">Recent runs</h2>
            <Link className="ulink small" to={`/projects/${projectId}/history`}>
              All runs
            </Link>
          </div>
          <Lately projectId={projectId} source={lately} />
        </section>
        <section className="card ov-upcoming" aria-labelledby="ov-coming-h">
          <div className="card-head">
            <h2 id="ov-coming-h">Upcoming runs</h2>
          </div>
          <ComingUp projectId={projectId} source={schedules} />
        </section>
      </div>
    </div>
  )
}

function QuickOps({ projectId, favorites }: { projectId: number; favorites: Favorites }) {
  const [problem, setProblem] = useState('')
  const [busy, setBusy] = useState(false)
  const [said, setSaid] = useState('')
  const [dragFrom, setDragFrom] = useState<number | null>(null)
  const [over, setOver] = useState<number | null>(null)
  if (favorites.error) return <ListFailed what="your quick operations" error={favorites.error} onRetry={favorites.retry} />
  if (!favorites.list) return <ListLoading what="quick operations" />
  const list = favorites.list
  const move = async (from: number, to: number) => {
    if (busy || from === to || to < 0 || to >= list.length) return
    const name = list[from].name
    setBusy(true)
    setProblem('')
    try {
      await favorites.reorder(from, to)
      setSaid(`${name} moved to place ${to + 1} of ${list.length}.`)
    } catch (err) {
      setProblem(`The new order was not saved, so your quick operations are back as they were. ${asApiError(err).message}`)
    } finally {
      setBusy(false)
    }
  }
  const endDrag = () => {
    setDragFrom(null)
    setOver(null)
  }
  return (
    <>
      {problem && <Problem message={problem} />}
      <p className="vh" role="status">{said}</p>
      {list.length === 0 && <Empty>Star a task on the Tasks page or on its own page to keep it here, one click from its run form.</Empty>}
      {list.length > 0 && (
        <>
          <p id="ov-favs-how" className="vh">Drag a row, or press Alt with the up or down arrow, to change the order.</p>
          <ul className="ov-rows ov-favs">
            {list.map((f, i) => (
              <li
                key={f.task_id}
                draggable={!busy}
                className={over === i && dragFrom !== null && dragFrom !== i ? 'ov-drop' : undefined}
                onDragStart={(e) => {
                  setDragFrom(i)
                  e.dataTransfer?.setData('text/plain', f.name)
                  if (e.dataTransfer) e.dataTransfer.effectAllowed = 'move'
                }}
                onDragOver={(e) => {
                  if (dragFrom === null) return
                  e.preventDefault()
                  if (e.dataTransfer) e.dataTransfer.dropEffect = 'move'
                  setOver(i)
                }}
                onDrop={(e) => {
                  e.preventDefault()
                  const from = dragFrom
                  endDrag()
                  if (from !== null) void move(from, i)
                }}
                onDragEnd={endDrag}
                onKeyDown={(e) => {
                  if (!e.altKey || (e.key !== 'ArrowUp' && e.key !== 'ArrowDown')) return
                  e.preventDefault()
                  void move(i, e.key === 'ArrowUp' ? i - 1 : i + 1)
                }}
              >
                <Star favorites={favorites} taskId={f.task_id} name={f.name} onError={setProblem} />
                <Link className="name-link ov-name" to={tasksPath(projectId, f.task_id)} aria-describedby="ov-favs-how">
                  {f.name}
                </Link>
                <span className={f.changes_servers ? 'muted' : 'faint'}>{f.changes_servers ? 'Changes servers' : 'Only reads'}</span>
                <span className="ov-move">
                  <IconButton icon="up" label={`Move ${f.name} up`} disabled={busy || i === 0} onClick={() => void move(i, i - 1)} />
                  <IconButton icon="down" label={`Move ${f.name} down`} disabled={busy || i === list.length - 1} onClick={() => void move(i, i + 1)} />
                </span>
              </li>
            ))}
          </ul>
        </>
      )}
      {favorites.suggested.length > 0 && (
        <div className="ov-suggested">
          <h3>Suggested tasks</h3>
          <ul className="ov-rows">
            {favorites.suggested.map((s) => (
              <li key={s.id}>
                <Star favorites={favorites} taskId={s.id} name={s.name} onError={setProblem} />
                {/* The run form only opens: it starts nothing and fills in no earlier values. */}
                <Link className="name-link ov-name" to={tasksPath(projectId, s.id, '/run?fill=defaults')}>
                  {s.name}
                </Link>
              </li>
            ))}
          </ul>
        </div>
      )}
    </>
  )
}

function ComingUp({ projectId, source }: { projectId: number; source: Source<Sources['schedules']> }) {
  if (source.error) return <ListFailed what="the schedules" error={source.error} onRetry={source.retry} />
  if (!source.data) return <ListLoading what="schedules" />
  const starts = comingUp(source.data, projectId)
  if (starts.length === 0)
    return <p className="muted">No scheduled runs.</p>
  return (
    <ul className="ov-rows ov-coming">
      {starts.map((s) => (
        <li key={s.key}>
          <time dateTime={s.at}>{at(s.at)}</time>
          <span className="ov-what">
            <Link className="name-link" to={s.to}>
              {s.schedule.task_name}
            </Link>{' '}
            <span className="muted">
              {s.schedule.name}
              {s.schedule.dry_run ? ' · Dry run' : ''}
            </span>
          </span>
        </li>
      ))}
    </ul>
  )
}

function Lately({ projectId, source }: { projectId: number; source: Source<Sources['runs']> }) {
  if (source.error) return <ListFailed what="the runs" error={source.error} onRetry={source.retry} />
  if (!source.data) return <ListLoading what="runs" />
  if (source.data.length === 0) return <Empty>Nothing has run yet.</Empty>
  return (
    <ul className="ov-rows ov-lately">
      {source.data.map((r) => (
        <li key={r.id}>
          <Link className="name-link ov-name" to={runPath(projectId, r.id)}>
            {runName(r)}
          </Link>
          <span className="muted ov-num">#{r.id}</span>
          <span className={`state ${runTone(r.status)}`}>
            <i className="dot" />
            {RUN_WORDS[r.status] ?? r.status}
          </span>
          <span className="ov-dry">{r.dry_run && <span className="pill">Dry run</span>}</span>
          <time className="muted" dateTime={r.started_at}>
            {at(r.started_at)}
          </time>
        </li>
      ))}
    </ul>
  )
}