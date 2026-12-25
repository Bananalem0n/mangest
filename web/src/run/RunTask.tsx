// Running a task: the page opens filled from
// the person's latest run of the task in the last 7 days, offers only the
// servers the playbook targets, and shows the exact list right above Start.
// A from_run link fills it from that one run of the person's instead, or,
// when it cannot, from nothing but the task's defaults.
// Filling in only fills in: nothing starts until Start, and the tick for a
// protected environment is never filled in.

import { useEffect, useMemo, useState, type FormEvent } from 'react'
import { Link, useLocation, useNavigate } from 'react-router'
import { asApiError, type ApiError } from '../api/client.ts'
import { projectCalls } from '../api/project-calls.ts'
import type { Credential, Preset, RecentRun, Server, Targets, Task, TaskField } from '../api/types.ts'
import { useClient } from '../app/client-context.ts'
import { useFrameData } from '../app/frame-data.ts'
import { parseId } from '../app/paths.ts'
import { RefusedHostKeys } from '../servers/HostKey.tsx'
import { isHostKeyRefusal } from '../servers/hostkey-words.ts'
import { Problem } from '../servers/parts.tsx'
import { Waiting } from '../tasks/TasksPage.tsx'
import { tasksPath, when } from '../tasks/words.ts'
import { CheckStep, ServerPicker, StartBar, ValueField } from './parts.tsx'
import { Presets } from './Presets.tsx'
import { approvalWords, checkedValue, omitted, policyWords, presetWords, runGate, runPath, sentValues, type Policy } from './words.ts'

type Loaded = { task: Task; servers: Server[]; recent: RecentRun[]; targets: Targets; credentials: Credential[]; presets: Preset[] | null }

/** defaults is the form as the task gives it, before any past run. */
const defaults = (t: Task) =>
  Object.fromEntries(t.fields.map((f) => [f.variable, f.kind === 'credential' ? (f.credential_id ?? null) : f.default]))

/**
 * fits is whether a value has the type the field's kind takes now, as the
 * server checks it: a field's kind can change after a run used it.
 */
function fits(f: TaskField, v: unknown): boolean {
  switch (f.kind) {
    case 'text':
      return typeof v === 'string'
    case 'number':
      return typeof v === 'number' && Number.isFinite(v)
    case 'yes_no':
      return typeof v === 'boolean'
    case 'choice':
      return f.choices.some((c) => c === v)
    default:
      return false
  }
}

/**
 * stale is whether a run's value no longer fits its field: a choice the form no longer offers, or
 * a value of another type than the field takes now.
 */
const stale = (f: TaskField, v: unknown) => !omitted(v) && !fits(f, v)

/** staleWords says why a remembered value was left out. */
const staleWords = (f: TaskField, v: unknown) =>
  `${typeof v === 'object' ? JSON.stringify(v) : String(v)} for ${f.label}, ${f.kind === 'choice' ? 'no longer a choice' : 'no longer fits the field'}`

/**
 * runValues are a past run's values for the form's fields now. A credential
 * is never taken from a run, and a choice no longer offered is left to the
 * default rather than kept out of sight.
 */
const runValues = (t: Task, r: RecentRun | Preset) =>
  Object.fromEntries(
    t.fields.filter((f) => f.kind !== 'credential' && f.variable in r.values && !stale(f, r.values[f.variable])).map((f) => [f.variable, r.values[f.variable]]),
  )

/**
 * Entry is how the page was opened: plainly, with task defaults, from a server (server_id), from
 * one of the person's runs (from_run), or by a link it does not use: a
 * from_run or a server_id it cannot read as one id, or both at once.
 */
type Entry =
  | { kind: 'plain' }
  | { kind: 'defaults' }
  | { kind: 'server'; id: number }
  | { kind: 'run'; id: number }
  | { kind: 'refused'; why: 'both' | 'run' | 'servers' | 'server' }

function entryOf(search: string): Entry {
  const q = new URLSearchParams(search)
  const runs = q.getAll('from_run')
  const servers = q.getAll('server_id')
  if (runs.length === 0) {
    if (servers.length === 0) return q.get('fill') === 'defaults' ? { kind: 'defaults' } : { kind: 'plain' }
    // A repeated server_id is ambiguous even when it repeats one id: neither the first stands in.
    if (servers.length > 1) return { kind: 'refused', why: 'servers' }
    const id = parseId(servers[0])
    return id === null ? { kind: 'refused', why: 'server' } : { kind: 'server', id }
  }
  if (servers.length > 0) return { kind: 'refused', why: 'both' }
  const id = runs.length === 1 ? parseId(runs[0]) : null
  return id === null ? { kind: 'refused', why: 'run' } : { kind: 'run', id }
}

const countOf = (n: number, what: string) => (n === 1 ? `1 ${what}` : `${n} ${what}s`)

/**
 * leftOut names what a run held that its fill did not take, so nothing is
 * dropped out of sight: servers gone or no longer targeted, servers the
 * person may not run on now (counted, never named), and values no longer on
 * the form or no longer a choice.
 */
function leftOut(t: Task, r: RecentRun | Preset, live: Server[], targeted: ReadonlyMap<number, boolean | null>, pickable: (id: number) => boolean): string[] {
  const gone = new Set(r.dropped_servers.map((s) => s.id))
  const notTargeted: string[] = []
  let barred = 0
  let missing = 0
  for (const id of r.server_ids ?? []) {
    if (pickable(id)) continue
    const s = live.find((x) => x.id === id)
    if (s && targeted.get(id) === false) notTargeted.push(s.name)
    else if (s) barred++
    else if (!gone.has(id)) missing++
  }
  return [
    r.dropped_servers.length ? `${r.dropped_servers.map((s) => s.name).join(', ')}, no longer offered` : '',
    missing ? `${countOf(missing, 'other server')}, no longer offered` : '',
    notTargeted.length ? `${notTargeted.join(', ')}, not targeted by the playbook now` : '',
    barred ? `${countOf(barred, 'server')} you may not run on now` : '',
    r.dropped_values.length ? `${r.dropped_values.join(', ')}, no longer on the form` : '',
    ...t.fields.filter((f) => f.kind !== 'credential' && f.variable in r.values && stale(f, r.values[f.variable])).map((f) => staleWords(f, r.values[f.variable])),
  ].filter(Boolean)
}

const EMPTY = 'It shows the task’s current defaults and no servers.'
const ONLY = 'Only your own runs of this task from the last 7 days, the latest 20, can fill it.'

/**
 * linkWords says what a from_run link filled in, or why it filled in
 * nothing. A run that is not found is never said to be someone else's: the
 * page cannot tell, and would not say.
 */
function linkWords(entry: Entry, found: RecentRun | null): string {
  if (entry.kind === 'refused') {
    if (entry.why === 'both') return `The link names both a run and a server, so this form is filled from neither. ${EMPTY}`
    if (entry.why === 'servers') return `The link names more than one server, so no server is picked from it. ${EMPTY}`
    if (entry.why === 'server') return `The link names a server this form cannot read, so no server is picked from it. ${EMPTY}`
    return `This form cannot be filled from the run the link names. ${ONLY} ${EMPTY}`
  }
  if (entry.kind !== 'run') return ''
  if (!found) return `This form cannot be filled from run ${entry.id}. ${ONLY} ${EMPTY}`
  return `Filled from your run ${found.run_id} with what still applies. The task as it is now and your access now decide what runs, so this is not an exact replay. Nothing starts until you press Start.`
}

export function RunTask({ projectId, taskId }: { projectId: number; taskId: number }) {
  const client = useClient()
  const calls = useMemo(() => projectCalls(client, projectId), [client, projectId])
  const location = useLocation()
  const navigate = useNavigate()
  const { me, current } = useFrameData()
  const entry = useMemo(() => entryOf(location.search), [location.search])
  const preServerId = entry.kind === 'server' ? entry.id : null
  const [linkNote, setLinkNote] = useState('')
  const [data, setData] = useState<Loaded | null>(null)
  const [loadError, setLoadError] = useState('')
  const [attempt, setAttempt] = useState(0)
  const [from, setFrom] = useState<number | null>(null)
  const [presetId, setPresetId] = useState<number | null>(null)
  // Untied: a deleted preset still shows in the form, so its servers are not the pins'.
  const [untied, setUntied] = useState(false)
  const [values, setValues] = useState<Record<string, unknown>>({})
  const [picked, setPicked] = useState<ReadonlySet<number>>(new Set())
  const [dry, setDry] = useState(false)
  const [diff, setDiff] = useState(false)
  const [tick, setTick] = useState(false)
  const [useLast, setUseLast] = useState(false)
  const [problem, setProblem] = useState<ApiError | null>(null)
  const [busy, setBusy] = useState(false)
  const [policy, setPolicy] = useState<Policy>({ state: 'loading' })
  const [policyAttempt, setPolicyAttempt] = useState(0)

  // The environments' policy, read once for the project: whether a second person approves
  // runs there is known only by environment id, not from a server's own summary.
  useEffect(() => {
    const ctl = new AbortController()
    calls.environments({ signal: ctl.signal }).then(
      (envs) => setPolicy({ state: 'ready', byId: new Map(envs.map((e) => [e.id, e])) }),
      (err: unknown) => {
        if (!ctl.signal.aborted) setPolicy({ state: 'failed', message: asApiError(err).message })
      },
    )
    return () => ctl.abort()
  }, [calls, policyAttempt])
  const readPolicyAgain = () => {
    setPolicy({ state: 'loading' })
    setTick(false)
    setPolicyAttempt((n) => n + 1)
  }

  useEffect(() => {
    const ctl = new AbortController()
    const o = { signal: ctl.signal }
    Promise.all([
      calls.task(taskId, o),
      calls.servers(o),
      calls.recentRuns(taskId, o),
      calls.targets(taskId, o),
      calls.credentials(o).catch(() => [] as Credential[]),
      // Presets only fill the form: when they cannot load, the form opens and runs without them.
      calls.presets(taskId, o).catch(() => null),
    ]).then(
      ([task, servers, recent, targets, credentials, presets]) => {
        setData({ task, servers, recent, targets, credentials, presets })
        // A from_run link fills from that run alone, found by id in this person's own recent runs:
        // never from the latest instead, nor from the pins. Not found, it fills nothing but the defaults.
        const named = entry.kind === 'run' ? recent.filter((r) => r.run_id === entry.id) : []
        const linked = named.length === 1 ? named[0] : null
        const byLink = entry.kind === 'run' || entry.kind === 'refused'
        const last = entry.kind === 'plain' || entry.kind === 'server' ? (recent[0] ?? null) : linked
        setLinkNote(linkWords(entry, linked))
        setFrom(last?.run_id ?? null)
        setValues(last ? { ...defaults(task), ...runValues(task, last) } : defaults(task))
        const targetedMap = new Map(targets.servers.map((s) => [s.id, s.targeted]))
        const blockedSet = new Set(targets.servers.filter((s) => s.may_run === false).map((s) => s.id))
        const pickable = (id: number) => !blockedSet.has(id) && servers.some((s) => s.id === id && s.in_inventory && targetedMap.get(s.id) !== false)
        const pinnedIds = (targets.pinned_server_ids ?? task.pinned_server_ids ?? []).filter(
          (id) => !blockedSet.has(id) && targetedMap.get(id) !== false,
        )
        const preOffered = preServerId !== null && pickable(preServerId)
        setPicked(
          preOffered ? new Set([preServerId]) : last ? new Set((last.server_ids ?? []).filter(pickable)) : byLink ? new Set<number>() : new Set(pinnedIds),
        )
        setDry(last?.dry_run ?? false)
        setDiff(last?.show_diff ?? false)
        setLoadError('')
      },
      (err: unknown) => {
        if (!ctl.signal.aborted) setLoadError(asApiError(err).message)
      },
    )
    return () => ctl.abort()
  }, [calls, taskId, attempt, entry, preServerId])

  const { project } = current
  if (!data || project?.id !== projectId) return <Waiting title="Run" error={loadError} onRetry={() => setAttempt((n) => n + 1)} what="the task and its servers" />
  const { task: t, servers, recent, targets, credentials, presets } = data
  const targeted = new Map(targets.servers.map((s) => [s.id, s.targeted]))
  const blockedIds = new Set(targets.servers.filter((s) => s.may_run === false).map((s) => s.id))
  const live = servers.filter((s) => s.in_inventory)
  const offered = live.filter((s) => targeted.get(s.id) !== false)
  const notOffered = live.filter((s) => targeted.get(s.id) === false)
  const chosen = offered.filter((s) => picked.has(s.id) && !blockedIds.has(s.id))
  const fromRun = recent.find((r) => r.run_id === from) ?? null
  const fromPreset = presets?.find((p) => p.id === presetId) ?? null
  const source = fromRun ?? fromPreset
  const gate = runGate(chosen, t.changes_servers, dry, policy)
  const mustTick = gate.tick
  const asks = gate.approval.length > 0 && gate.unknown.length === 0
  const keepPreServer = preServerId !== null && offered.some((s) => s.id === preServerId)
  const pinnedIds = (targets.pinned_server_ids ?? t.pinned_server_ids ?? []).filter((id) => !blockedIds.has(id) && targeted.get(id) !== false)
  const usedPins = !source && !untied && !linkNote && preServerId === null && pinnedIds.length > 0
  const pickable = (id: number) => offered.some((s) => s.id === id) && !blockedIds.has(id)
  const left = source ? leftOut(t, source, live, targeted, pickable) : []

  // A fill takes the run's or preset's values, options and still-pickable servers. The tick, the
  // copy of the last commit and any approval are never taken from either.
  const fill = (r: RecentRun | Preset | null) => {
    setFrom(r && 'run_id' in r ? r.run_id : null)
    setPresetId(r && 'id' in r ? r.id : null)
    setUntied(false)
    setLinkNote('')
    setValues(r ? { ...defaults(t), ...runValues(t, r) } : defaults(t))
    const next = new Set(r ? (r.server_ids ?? []).filter(pickable) : pinnedIds)
    if (keepPreServer) next.add(preServerId)
    setPicked(next)
    setDry(r?.dry_run ?? false)
    setDiff(r?.show_diff ?? false)
    setTick(false)
    setUseLast(false)
  }
  const pick = (ids: number[], on: boolean) => {
    setPicked((p) => {
      const n = new Set(p)
      for (const id of ids) if (on) n.add(id)
      else n.delete(id)
      return n
    })
    setTick(false)
  }
  const missing = t.fields.filter((f) => f.required && omitted(values[f.variable]))
  let summary = chosen.length ? `${chosen.length} picked: ${chosen.map((s) => s.name).join(', ')}` : 'No server picked yet.'
  const waitNote = policyWords(gate, policy)
  if (missing.length) summary = `Fill in ${missing.map((f) => f.label).join(', ')}.`
  else if (waitNote) summary = policy.state === 'loading' ? waitNote : 'Start waits until mangest knows whether a second person must approve.'
  else if (mustTick && !tick && chosen.length) summary = 'Tick the box above once you have checked the list.'
  // One answer for the button and for the form's own submit, Enter included.
  const ready = current.status === 'ready' && (!project.emergency_stop || asks) && t.may_run && chosen.length > 0 && missing.length === 0 && gate.unknown.length === 0 && !(mustTick && !tick)

  const start = async (e: FormEvent) => {
    e.preventDefault()
    if (!ready || busy) return
    setBusy(true)
    setProblem(null)
    // On servers that may need a second person, the waiting requests are read first, so a request
    // the answer names can be told apart: made now, or one this person already had.
    let waitingBefore: Set<number> | null = null
    if (gate.approval.length > 0 || chosen.some((s) => s.environment.protected)) {
      try {
        waitingBefore = new Set((await calls.approvals('pending')).map((a) => a.id))
      } catch {
        waitingBefore = null
      }
    }
    try {
      const run = await calls.runTask(t.id, {
        // A field left empty is sent as not set, so its default or nothing applies: the check step says which.
        values: sentValues(values),
        server_ids: chosen.map((s) => s.id),
        dry_run: dry,
        show_diff: diff,
        confirm_protected: mustTick && tick,
        use_last_commit: useLast,
      })
      navigate(runPath(project.id, run.id))
    } catch (err) {
      const ae = asApiError(err)
      if (ae.code === 'approval_required') {
        // The request is made, or one of this person's waiting requests is named (contract, "A task run"):
        // open it, and say which.
        const id = typeof ae.details.approval_id === 'number' ? ae.details.approval_id : null
        if (id === null) {
          setProblem(ae)
          return
        }
        const again = waitingBefore?.has(id) ?? false
        navigate(`/projects/${project.id}/approvals/${id}/sent${again ? '/again' : ''}`)
        return
      }
      setProblem(ae)
      // The policy read earlier is out of date: read it again so the tick shows, and let the
      // person tick and start again. Nothing is sent again by itself.
      if (ae.code === 'confirmation_needed') readPolicyAgain()
    } finally {
      setBusy(false)
    }
  }

  // What the last fill put in each field, and which of them came from the run, so a value says
  // where it comes from; a new fill starts this again.
  const fromRunValues = source ? runValues(t, source) : {}
  const filled = { ...defaults(t), ...fromRunValues }
  const sourceName = fromRun ? `your run ${fromRun.run_id}` : fromPreset ? `your preset “${fromPreset.name}”` : null
  const shown: [string, unknown, string?][] = t.fields.flatMap((f): [string, unknown, string?][] => {
    const v = values[f.variable]
    if (f.kind === 'credential') return omitted(v) ? [] : [[f.label, credentials.find((c) => c.id === v)?.name ?? 'Credential']]
    const c = checkedValue(f, v, filled[f.variable], f.variable in fromRunValues ? sourceName : null)
    return [[f.label, c.value, c.source]]
  })

  return (
    <>
      <nav className="crumbs" aria-label="Breadcrumb">
        <Link to={tasksPath(project.id)}>Tasks</Link>
        <span aria-hidden="true">/</span>
        <Link to={tasksPath(project.id, t.id)}>{t.name}</Link>
        <span aria-hidden="true">/</span>
        <span>Run</span>
      </nav>
      <div className="title-row">
        <div>
          <h1>Run: {t.name}</h1>
          {t.summary && <p className="sub">{t.summary}</p>}
        </div>
      </div>
      <form className="card runform" id="run-form" noValidate onSubmit={(e) => void start(e)}>
        {!t.may_run && (
          <p className="notice calm">
            {t.run_access === 'groups' ? 'Only some groups can run this task. Ask a project admin to add you.' : 'You can read this project but not run tasks. Ask a project admin to make you an operator.'}
          </p>
        )}
        <div className="fillbar">
          {recent.length || presets?.length ? (
            <>
              <label htmlFor="fill" className="strong">
                Filled from
              </label>
              <select
                id="fill"
                className="f-sel"
                value={from !== null ? String(from) : fromPreset ? `preset-${fromPreset.id}` : ''}
                onChange={(e) => fill(recent.find((r) => String(r.run_id) === e.target.value) ?? presets?.find((p) => `preset-${p.id}` === e.target.value) ?? null)}
              >
                {recent.map((r) => (
                  <option key={r.run_id} value={String(r.run_id)}>
                    {[
                      when(r.started_at),
                      r.server_ids.map((id) => servers.find((s) => s.id === id)?.name ?? `#${id}`).join(', '),
                      ...Object.entries(runValues(t, r)).map(([k, v]) => `${k}=${String(v)}`),
                      ...(r.dry_run ? ['dry run'] : []),
                    ].join(' · ')}
                  </option>
                ))}
                {presets?.length ? <optgroup label="Your presets">{presets.map((p) => <option key={p.id} value={`preset-${p.id}`}>{`Preset: ${p.name}`}</option>)}</optgroup> : null}
                <option value="">The task's own defaults</option>
              </select>
              <span className="muted small">{fromRun ? `Your run ${fromRun.run_id}. Change anything before you start.` : fromPreset ? presetWords(fromPreset.name) : 'Nothing filled in from a run.'}</span>
            </>
          ) : (
            <span className="muted small">
              {linkNote && !fromRun
                ? 'Filled with the task’s current defaults.'
                : pinnedIds.length > 0
                ? 'Filled with the task’s defaults and pinned server groups.'
                : 'Filled with the task’s defaults. Next time it opens filled from your last run of this task, for 7 days.'}
            </span>
          )}
        </div>
        <Presets
          calls={calls}
          taskId={t.id}
          list={presets}
          current={fromPreset}
          fields={t.fields}
          form={{ server_ids: chosen.map((s) => s.id), values, dry_run: dry, show_diff: diff }}
          onList={(l) => setData((d) => d && { ...d, presets: l })}
          onTie={(p) => {
            setFrom(null)
            setPresetId(p?.id ?? null)
            setUntied(!p)
          }}
        />
        {usedPins && <p className="pick-note">Pre-selected from this task’s pinned server groups. Adjust the list before starting if needed.</p>}
        {linkNote && (
          <p className="notice calm" id="from-run-note">
            {linkNote}
          </p>
        )}
        {source && left.length > 0 && (
          <p className="pick-note" id="from-run-dropped">
            Not filled in from {fromRun ? `run ${fromRun.run_id}` : `your preset “${fromPreset?.name}”`}: {left.join('; ')}.
          </p>
        )}
        {t.fields.length > 0 && (
          <>
            <div className="section-title">
              <h2>Details</h2>
            </div>
            <div className="form">
              {t.fields.map((f) => (
                <ValueField key={f.variable} field={f} value={values[f.variable]} credentials={credentials} onChange={(v) => setValues((x) => ({ ...x, [f.variable]: v }))} />
              ))}
            </div>
          </>
        )}
        <ServerPicker offered={offered} notOffered={notOffered} picked={picked} blockedIds={blockedIds} onPick={pick} notes={targets.notes} />
        <CheckStep
          servers={chosen}
          values={shown}
          what={`${t.name}, version ${t.version}, at commit ${targets.commit.slice(0, 8)}`}
          who={`${me.user.display_name}, in ${project.name}`}
          changes={t.changes_servers}
          dry={dry}
          gate={gate}
          note={approvalWords(gate, t.changes_servers, dry)}
          tick={tick}
          onTick={setTick}
        />
        {waitNote && policy.state !== 'loading' && (
          <div className="failure" id="policy-failed">
            <Problem message={waitNote} />
            <button className="btn" type="button" id="policy-retry" onClick={readPolicyAgain}>
              Try again
            </button>
          </div>
        )}
        {problem && (
          <>
            {!isHostKeyRefusal(problem) && <Problem message={problem.message} />}
            <RefusedHostKeys projectId={project.id} error={problem} admin={project.role === 'admin'} />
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
          disabled={!ready}
          busy={busy}
          count={chosen.length}
          asks={asks}
        />
      </form>
    </>
  )
}
