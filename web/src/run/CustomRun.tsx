// The custom run of a playbook: chosen
// servers and free JSON arguments, steps to run or skip and a time limit,
// for operators and admins. The same check step sits above Start. mangest
// refuses it to an operator outside the groups every task on the playbook
// is kept for (kept_for_groups), and says so in its own words.

import { useEffect, useMemo, useState, type FormEvent } from 'react'
import { Link, useNavigate } from 'react-router'
import { asApiError, type ApiError } from '../api/client.ts'
import { projectCalls } from '../api/project-calls.ts'
import type { ProjectAccess, Repository, Server } from '../api/types.ts'
import { useClient } from '../app/client-context.ts'
import { useFrameData } from '../app/frame-data.ts'
import { ActionIcon } from '../app/icons.tsx'
import { RefusedHostKeys } from '../servers/HostKey.tsx'
import { isHostKeyRefusal } from '../servers/hostkey-words.ts'
import { Problem } from '../servers/parts.tsx'
import { canOf } from '../servers/words.ts'
import { Waiting } from '../tasks/TasksPage.tsx'
import { minutesWord, tasksPath } from '../tasks/words.ts'
import { CheckStep, ServerPicker, StartBar } from './parts.tsx'
import { readArguments, runGate, runPath } from './words.ts'

const LIMITS = [600, 1800, 3600, 4 * 3600]
const STEP = /^[A-Za-z0-9_.-]+$/

const steps = (text: string) => text.split(/[\s,]+/).filter(Boolean)

export function CustomRun({ projectId, repositoryId, playbook }: { projectId: number; repositoryId: number; playbook: string }) {
  const client = useClient()
  const calls = useMemo(() => projectCalls(client, projectId), [client, projectId])
  const navigate = useNavigate()
  const { me, current } = useFrameData()
  const [data, setData] = useState<{ repo: Repository | null; found: boolean; servers: Server[]; access: ProjectAccess | null } | null>(null)
  const [loadError, setLoadError] = useState('')
  const [attempt, setAttempt] = useState(0)
  const [args, setArgs] = useState('')
  const [only, setOnly] = useState('')
  const [skip, setSkip] = useState('')
  const [limit, setLimit] = useState(1800)
  const [picked, setPicked] = useState<ReadonlySet<number>>(new Set())
  const [dry, setDry] = useState(false)
  const [diff, setDiff] = useState(false)
  const [tick, setTick] = useState(false)
  const [useLast, setUseLast] = useState(false)
  const [problem, setProblem] = useState<ApiError | null>(null)
  const [busy, setBusy] = useState(false)

  useEffect(() => {
    const ctl = new AbortController()
    const o = { signal: ctl.signal }
    Promise.all([calls.repositories(o), calls.repoScan(repositoryId, o), calls.servers(o), calls.access(o).catch(() => null)]).then(
      ([repos, scan, servers, access]) => {
        setData({ repo: repos.find((r) => r.id === repositoryId) ?? null, found: scan.playbooks.some((p) => p.path === playbook), servers, access })
        setLoadError('')
      },
      (err: unknown) => {
        if (!ctl.signal.aborted) setLoadError(asApiError(err).message)
      },
    )
    return () => ctl.abort()
  }, [calls, repositoryId, playbook, attempt])

  const { project } = current
  if (!data || project?.id !== projectId) return <Waiting title="Custom run" error={loadError} onRetry={() => setAttempt((n) => n + 1)} what="the playbook and the servers" />
  const { repo, found, servers, access } = data
  const blocked = current.status !== 'ready' || !!project.emergency_stop
  const head = (
    <>
      <nav className="crumbs" aria-label="Breadcrumb">
        <Link to={tasksPath(project.id)}>Tasks</Link>
        <span aria-hidden="true">/</span>
        <span>Custom run</span>
      </nav>
      <div className="title-row">
        <div>
          <h1>
            Custom run: <span className="mono">{playbook}</span>
          </h1>
          <p className="sub">
            {repo?.name ?? `Repository ${repositoryId}`}. Arguments are saved in run history as sent, so never put a password in them.
          </p>
        </div>
      </div>
    </>
  )
  if (!canOf(project.role).run)
    return (
      <>
        {head}
        <p className="empty">You can read this project but not start a custom run. Operators and admins can.</p>
      </>
    )
  if (!found)
    return (
      <>
        {head}
        <p className="empty">This is not a playbook in the repository's scan. Sync the repository and look again.</p>
      </>
    )

  const parsed = readArguments(args)
  const badStep = [...steps(only), ...steps(skip)].find((s) => !STEP.test(s))
  const mayProtected = project.role === 'admin' || (access?.people.find((p) => p.user.id === me.user.id)?.may_run_protected ?? true)
  const offered = servers.filter((s) => s.in_inventory)
  const blockedIds = new Set(offered.filter((s) => s.environment.protected && !mayProtected).map((s) => s.id))
  const chosen = offered.filter((s) => picked.has(s.id) && !blockedIds.has(s.id))
  // A custom run's playbook is not known to only read, so it is treated as changing. No policy is
  // read: a custom run into a two-person environment is refused, never asked for (D1, D11).
  const gate = runGate(chosen, true, dry)
  const mustTick = gate.tick
  const pick = (ids: number[], on: boolean) => {
    setPicked((p) => {
      const n = new Set(p)
      for (const id of ids) if (on) n.add(id)
      else n.delete(id)
      return n
    })
    setTick(false)
  }
  let summary = chosen.length ? `${chosen.length} picked: ${chosen.map((s) => s.name).join(', ')}` : 'No server picked yet.'
  if ('error' in parsed) summary = 'Fix the arguments first.'
  else if (mustTick && !tick && chosen.length) summary = 'Tick the box above once you have checked the list.'

  const start = async (e: FormEvent) => {
    e.preventDefault()
    if (blocked || 'error' in parsed || badStep) return
    setBusy(true)
    setProblem(null)
    try {
      const run = await calls.customRun({
        repository_id: repositoryId,
        playbook,
        arguments: parsed.value,
        tags: steps(only),
        skip_tags: steps(skip),
        timeout_seconds: limit,
        server_ids: chosen.map((s) => s.id),
        dry_run: dry,
        show_diff: diff,
        confirm_protected: mustTick && tick,
        use_last_commit: useLast,
      })
      navigate(runPath(project.id, run.id))
    } catch (err) {
      setProblem(asApiError(err))
    } finally {
      setBusy(false)
    }
  }

  return (
    <>
      {head}
      <form className="card runform" id="run-form" noValidate onSubmit={(e) => void start(e)}>
        <div className="section-title">
          <h2>Arguments</h2>
        </div>
        <div className="form">
          <div className="field">
            <label htmlFor="o-args">Arguments</label>
            <textarea
              id="o-args"
              rows={3}
              value={args}
              placeholder='{"release": "2026.12.1"}'
              aria-describedby="o-args-h o-args-e"
              aria-invalid={'error' in parsed ? true : undefined}
              onChange={(e) => setArgs(e.target.value)}
            />
            <small id="o-args-h">JSON, sent to the playbook as extra variables.</small>
            <span className="error-text" id="o-args-e" role="alert">
              {'error' in parsed ? parsed.error : ''}
            </span>
          </div>
          <div className="pair">
            <div className="field">
              <label htmlFor="o-only">Only steps tagged</label>
              <input id="o-only" type="text" value={only} placeholder="Every step" onChange={(e) => setOnly(e.target.value)} />
            </div>
            <div className="field">
              <label htmlFor="o-skip">Skip steps tagged</label>
              <input id="o-skip" type="text" value={skip} placeholder="None" onChange={(e) => setSkip(e.target.value)} />
            </div>
            <div className="field">
              <label htmlFor="o-limit">Stop after</label>
              <select id="o-limit" value={limit} onChange={(e) => setLimit(Number(e.target.value))}>
                {LIMITS.map((s) => (
                  <option key={s} value={s}>
                    {minutesWord(s)}
                  </option>
                ))}
              </select>
            </div>
          </div>
          {badStep && <p className="error-text">“{badStep}” is not a step tag: use letters, digits and . _ -.</p>}
        </div>
        <ServerPicker offered={offered} notOffered={[]} picked={picked} blockedIds={blockedIds} onPick={pick} notes={[]} />
        <CheckStep
          servers={chosen}
          values={[
            ...('value' in parsed ? Object.entries(parsed.value) : []),
            ...(steps(only).length ? [['Only steps tagged', steps(only).join(', ')] as [string, unknown]] : []),
            ...(steps(skip).length ? [['Skip steps tagged', steps(skip).join(', ')] as [string, unknown]] : []),
          ]}
          what={`${playbook} from ${repo?.name ?? 'the repository'}, no task, stopping after ${minutesWord(limit)}`}
          who={`${me.user.display_name}, in ${project.name}`}
          changes
          dry={dry}
          gate={gate}
          tick={tick}
          onTick={setTick}
        />
        {problem && (
          <>
            {!isHostKeyRefusal(problem) && <Problem message={problem.message} />}
            <RefusedHostKeys projectId={project.id} error={problem} admin={project.role === 'admin'} />
            {problem.code === 'approval_required' && canOf(project.role).admin && (
              // D1, D11: a custom run into a two-person environment is refused, a dry run too; saved as a task, it can be approved.
              <div>
                <Link className="btn small" to={`${tasksPath(project.id, undefined, '/new')}?repository=${repositoryId}&playbook=${encodeURIComponent(playbook)}`}>
                  <ActionIcon name="plus" />
                  Make a task from this playbook
                </Link>
              </div>
            )}
            {problem.code === 'sync_failed' && (
              <label className="check">
                <input type="checkbox" id="use-last" checked={useLast} onChange={(e) => setUseLast(e.target.checked)} /> Run with the copy mangest already has
              </label>
            )}
          </>
        )}
        <StartBar
          dry={dry}
          diff={diff}
          onDry={(v) => {
            setDry(v)
            setTick(false)
          }}
          onDiff={setDiff}
          summary={summary}
          disabled={blocked || chosen.length === 0 || 'error' in parsed || !!badStep || (mustTick && !tick)}
          busy={busy}
          count={chosen.length}
        />
      </form>
    </>
  )
}
