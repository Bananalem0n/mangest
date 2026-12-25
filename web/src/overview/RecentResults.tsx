// Recent results: what the latest finished runs produced, read from
// the runs Recent runs already loaded. Only runs the person may see the
// results of are asked about, five at most, and a list that cannot be read
// leaves its row pointing at the run, never an error for the page.

import { useEffect, useMemo, useState } from 'react'
import { Link } from 'react-router'
import { projectCalls } from '../api/project-calls.ts'
import type { Artifact, TaskRun } from '../api/types.ts'
import { useClient } from '../app/client-context.ts'
import { at } from '../app/time.ts'
import { RUN_WORDS, runPath, runTone } from '../run/words.ts'
import { ListLoading } from '../tasks/facts.tsx'
import { runName } from './words.ts'

const resultsAsked = 5
const filesShown = 3

type Files = Artifact[] | 'unread'

export function RecentResults({ projectId, runs }: { projectId: number; runs: TaskRun[] | null }) {
  const client = useClient()
  const calls = useMemo(() => projectCalls(client, projectId), [client, projectId])
  // The run list has no field saying a run made files, so each candidate's list is asked for.
  const asked = useMemo(() => (runs ?? []).filter((r) => r.status !== 'running' && r.may_see_results === true).slice(0, resultsAsked), [runs])
  const [files, setFiles] = useState<Map<number, Files>>(new Map())

  useEffect(() => {
    const ctl = new AbortController()
    // Entries are looked up by run id, so lists of runs no longer asked about are simply unused.
    for (const r of asked)
      calls.artifacts(r.id, { signal: ctl.signal }).then(
        (list) => setFiles((m) => new Map(m).set(r.id, list)),
        () => {
          if (!ctl.signal.aborted) setFiles((m) => new Map(m).set(r.id, 'unread'))
        },
      )
    return () => ctl.abort()
  }, [calls, asked])

  if (runs === null) return <p className="muted">Results show once the runs load.</p>
  const shown = asked.filter((r) => {
    const f = files.get(r.id)
    return f === 'unread' || (f !== undefined && f.length > 0)
  })
  if (shown.length === 0)
    return asked.some((r) => !files.has(r.id)) ? <ListLoading what="results" /> : <p className="muted">Results of runs that produce files appear here.</p>
  return (
    <ul className="ov-rows ov-results-list">
      {shown.map((r) => {
        const f = files.get(r.id)!
        const to = runPath(projectId, r.id)
        return (
          <li key={r.id}>
            <span className="ov-name">{runName(r)}</span>
            <span className={`state ${runTone(r.status)}`}>
              <i className="dot" />
              {RUN_WORDS[r.status] ?? r.status}
            </span>
            <time className="muted" dateTime={r.finished_at ?? r.started_at}>
              {at(r.finished_at ?? r.started_at)}
            </time>
            <span className="ov-files">
              {f === 'unread' ? (
                <>
                  <span className="muted">Its files could not be listed.</span>{' '}
                  <Link className="ulink" to={to}>
                    Open run #{r.id}
                  </Link>
                </>
              ) : (
                <>
                  {f.slice(0, filesShown).map((a) => (
                    <a key={a.path} className="ulink mono" href={calls.artifactUrl(r.id, a.path)} download>
                      {a.path}
                    </a>
                  ))}
                  {f.length > filesShown && (
                    <Link className="ulink" to={to}>
                      and {f.length - filesShown} more
                    </Link>
                  )}
                </>
              )}
            </span>
          </li>
        )
      })}
    </ul>
  )
}
