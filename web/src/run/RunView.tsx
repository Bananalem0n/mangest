// One run: its status, what it ran and with what, each server's result,
// the files it made to download, and its output. While it runs, the page
// asks again every second; the person who started it, or an operator,
// can cancel it.

import { useEffect, useMemo, useRef, useState } from 'react'
import { Link } from 'react-router'
import { asApiError } from '../api/client.ts'
import { projectCalls } from '../api/project-calls.ts'
import type { Artifact, Project, RunDetail } from '../api/types.ts'
import { useClient } from '../app/client-context.ts'
import { useFrameData } from '../app/frame-data.ts'
import { ActionIcon } from '../app/icons.tsx'
import { Confirm, Problem } from '../servers/parts.tsx'
import { canOf } from '../servers/words.ts'
import { Waiting } from '../tasks/TasksPage.tsx'
import { minutesWord, shortCommit, tasksPath, when } from '../tasks/words.ts'
import { Evidence } from './Evidence.tsx'
import { RUN_WORDS, runTone } from './words.ts'
import './run-detail.css'

/** How often a running run's record is asked for again. Its output comes by the event stream. */
const POLL_MS = 1000

function took(r: RunDetail, now: number): string {
  const end = r.finished_at ? Date.parse(r.finished_at) : now
  const s = Math.max(0, Math.round((end - Date.parse(r.started_at)) / 1000))
  return s >= 60 ? `${Math.floor(s / 60)} m ${String(s % 60).padStart(2, '0')} s` : `${s} s`
}

const size = (n: number) => (n >= 1 << 20 ? `${(n / (1 << 20)).toFixed(1)} MB` : n >= 1024 ? `${Math.round(n / 1024)} KB` : `${n} B`)

const NO_RESULTS = 'You can see this run’s status, but not its output or files. Ask a project admin for the operator role, or to hand you the run’s task.'

export function RunView({ projectId, runId }: { projectId: number; runId: number }) {
  const client = useClient()
  const calls = useMemo(() => projectCalls(client, projectId), [client, projectId])
  const { me } = useFrameData()
  const [project, setProject] = useState<Project | null>(null)
  const [run, setRun] = useState<RunDetail | null>(null)
  const [output, setOutput] = useState('')
  const [files, setFiles] = useState<Artifact[]>([])
  const [loadError, setLoadError] = useState('')
  const [problem, setProblem] = useState('')
  const [attempt, setAttempt] = useState(0)
  const [cancelling, setCancelling] = useState(false)
  const [busy, setBusy] = useState(false)
  const [tickNow, setTickNow] = useState(() => Date.now())
  const out = useRef<HTMLPreElement>(null)

  const running = run?.status === 'running'
  useEffect(() => {
    const ctl = new AbortController()
    const o = { signal: ctl.signal }
    let timer: ReturnType<typeof setTimeout> | undefined
    // While a run goes on, its output comes line by line over the event
    // stream (docs/api.md, "Live output"), which sends every line from the
    // first; the whole text is asked for only when there is no stream.
    let stream: EventSource | null = null
    let streamFailed = typeof EventSource === 'undefined'
    const lines: string[] = []
    const openStream = () => {
      stream = new EventSource(calls.runOutputStream(runId))
      stream.addEventListener('line', (ev) => {
        const d = JSON.parse((ev as MessageEvent<string>).data) as { n: number; text: string }
        lines[d.n - 1] = d.text
        setOutput(lines.join('\n'))
      })
      stream.addEventListener('end', () => {
        stream?.close()
        stream = null
      })
      // A dropped stream is not retried: the page asks for the text instead.
      stream.onerror = () => {
        stream?.close()
        stream = null
        streamFailed = true
      }
    }
    const load = () => {
      const streaming = stream !== null
      const results = async (r: RunDetail): Promise<[string | null, Artifact[]]> =>
        // A caller who may not see the results is not sent to ask for them
        // (docs/api-workspace.md, "Run results").
        r.may_see_results === false ? ['', []] : Promise.all([streaming ? null : calls.runOutput(runId, o), calls.artifacts(runId, o)])
      return Promise.all([calls.project(o), calls.run(runId, o)])
        .then(async ([p, r]) => [p, r, ...(await results(r))] as const)
        .then(
        ([p, r, text, arts]) => {
          setProject(p)
          setRun(r)
          if (text !== null) setOutput(text)
          setFiles(arts)
          setTickNow(Date.now())
          setLoadError('')
          const results = r.may_see_results !== false
          if (r.status === 'running') {
            if (results && !stream && !streamFailed) openStream()
            timer = setTimeout(() => void load(), POLL_MS)
          } else if (streaming) {
            // The run ended: take the whole output once, so nothing the stream missed is lost.
            stream?.close()
            stream = null
            void calls.runOutput(runId, o).then(setOutput, () => {})
          }
        },
        (err: unknown) => {
          if (!ctl.signal.aborted) setLoadError(asApiError(err).message)
        },
      )
    }
    void load()
    return () => {
      ctl.abort()
      clearTimeout(timer)
      stream?.close()
    }
  }, [calls, runId, attempt])

  // Keep the newest output line in view while the run goes on.
  useEffect(() => {
    if (running && out.current) out.current.scrollTop = out.current.scrollHeight
  }, [output, running])

  if (!project || !run) return <Waiting title={`Run ${runId}`} error={loadError} onRetry={() => setAttempt((n) => n + 1)} what="the run" />
  const can = canOf(project.role)
  const mayCancel = running && (can.run || run.started_by_user_id === me.user.id)
  const name = run.task_name || `Custom run of ${run.playbook}`
  const lines = output === '' ? [] : output.replace(/\n$/, '').split('\n')
  const noResults = run.may_see_results === false

  const cancel = async () => {
    setBusy(true)
    setProblem('')
    try {
      setRun(await calls.cancelRun(run.id))
      setAttempt((n) => n + 1)
    } catch (err) {
      setProblem(asApiError(err).message)
    } finally {
      setBusy(false)
      setCancelling(false)
    }
  }

  return (
    <>
      <nav className="crumbs" aria-label="Breadcrumb">
        {run.task_id ? <Link to={tasksPath(project.id, run.task_id, '/runs')}>{run.task_name}</Link> : <Link to={tasksPath(project.id)}>Tasks</Link>}
        <span aria-hidden="true">/</span>
        <span>Run {run.id}</span>
      </nav>
      <div className="title-row">
        <div>
          <h1>
            {name} <span className="count">· run {run.id}</span>{' '}
            <span className={`pill pill-${runTone(run.status)}`} id="run-status">
              {RUN_WORDS[run.status] ?? run.status}
            </span>
          </h1>
          <p className="sub" aria-live="polite">
            {running ? `Working on ${run.server_ids.length === 1 ? '1 server' : `${run.server_ids.length} servers`}. ${took(run, tickNow)} so far.` : run.message}
          </p>
        </div>
        <div className="side">
          {mayCancel && (
            <button className="btn danger" type="button" onClick={() => setCancelling(true)}>
              <ActionIcon name="stop" />
              Cancel run
            </button>
          )}
          {/* Not a replay: the form opens with the task and access as they are now. Only the
              starter's own run can fill it (from_run); anyone else gets the task's plain form. */}
          {!running && run.task_id && (
            <Link
              className="btn primary"
              title={run.started_by_user_id === me.user.id ? 'Opens the run form filled from this run. Nothing starts until you press Start.' : 'Opens the task’s run form. Nothing starts until you press Start.'}
              to={tasksPath(project.id, run.task_id, run.started_by_user_id === me.user.id ? `/run?from_run=${run.id}` : '/run')}
            >
              <ActionIcon name="run" />
              Run again
            </Link>
          )}
        </div>
      </div>
      <Problem message={problem} />
      {run.notes.map((n) => (
        <p key={n} className="notice">
          {n}
        </p>
      ))}
      <section className="card run-detail">
        <dl className="facts run-meta">
          <dt>Started by</dt><dd>{run.started_by}</dd>
          <dt>Started</dt><dd className="num">{when(run.started_at)}</dd>
          <dt>Duration</dt><dd className="num">{took(run, tickNow)}{running ? ' so far' : ''}</dd>
          <dt>Timeout</dt><dd>{minutesWord(run.timeout_seconds)}</dd>
          <dt>Mode</dt><dd>{run.dry_run ? 'Dry run' : 'Real run'}</dd>
          <div className="wide"><dt>Task</dt><dd>{run.task_id ? <Link className="ulink" to={tasksPath(project.id, run.task_id, `/history/${run.task_version ?? ''}`)}>{run.task_name}, version {run.task_version}</Link> : <>None: a custom run of <span className="mono">{run.playbook}</span></>}</dd></div>
          <div className="wide"><dt>Revision</dt><dd><span className="mono">{run.playbook}</span> at <code title={run.commit}>{shortCommit(run.commit)}</code>{run.used_last_commit && <span className="faint small"> last good copy</span>}</dd></div>
          <div className="wide"><dt>Parameters</dt><dd>{Object.keys(run.arguments).length ? <span className="args">{Object.entries(run.arguments).map(([k, v]) => <code key={k}>{k}={typeof v === 'object' ? JSON.stringify(v) : String(v)}</code>)}</span> : <span className="faint">None</span>} <span className="faint small">{run.task_id ? 'includes task defaults' : 'as sent'}</span></dd></div>
        </dl>
      </section>
      <section className="card split2 run-detail" aria-label="Result per server and files">
        <div>
          <div className="card-head">
            <h2>
              Servers <span className="count">{run.server_ids.length}</span>
            </h2>
          </div>
          {run.results.length ? (
            <ul className="results">
              {run.results.map((r) => (
                <li key={r.server_id} data-result={r.server_name}>
                  <i className={`mark mark-${r.status}`} aria-hidden="true" />
                  <span className="strong">{r.server_name}</span>
                  <span className={`state ${runTone(r.status)}`}>{RUN_WORDS[r.status] ?? r.status}</span>
                </li>
              ))}
            </ul>
          ) : (
            <p className="muted small">{running ? 'Each server’s result shows when the run ends.' : 'No result was recorded.'}</p>
          )}
        </div>
        <div>
          <div className="card-head">
            <h2>Files</h2>
          </div>
          {noResults ? (
            <p className="muted small">{NO_RESULTS}</p>
          ) : files.length ? (
            <ul className="mini">
              {files.map((f) => (
                <li key={f.path}>
                  <a className="ulink mono" href={calls.artifactUrl(run.id, f.path)} download>
                    {f.path}
                  </a>
                  <span className="muted num">{size(f.size)}</span>
                </li>
              ))}
            </ul>
          ) : (
            <p className="muted small">{running ? 'Files the run makes show here.' : 'This run made no files.'}</p>
          )}
        </div>
      </section>
      <section className="card run-detail" aria-labelledby="out-h">
        <div className="card-head">
          <h2 id="out-h">Terminal output</h2>
          <span className="muted small num">
            {lines.length === 1 ? '1 line' : `${lines.length} lines`}
            {running ? ', live' : ''}
          </span>
        </div>
        {noResults ? (
          <p className="muted small" id="out-hidden">{NO_RESULTS}</p>
        ) : (
          <pre className="output" id="out" ref={out} tabIndex={0} aria-label="Run output">
            {output}
          </pre>
        )}
      </section>
      <Evidence calls={calls} runId={run.id} projectId={project.id} ended={!running} />
      {cancelling && (
        <Confirm title={`Cancel run ${run.id}?`} action="Cancel run" icon="stop" busy={busy} onCancel={() => setCancelling(false)} onConfirm={() => void cancel()}>
          <p>Servers may be left part-way through.</p>
        </Confirm>
      )}
    </>
  )
}
