// The Schedules tab of a task: a quiet list of the task's
// schedules, with only the exceptions named on a line under the name, the
// cron faint under the repeat, and the chosen schedule's details in the
// rail on the right. The chosen row and an open dialog have their own
// address: …/schedules/6, …/schedules/new, …/7/edit, …/6/copy, …/7/delete.

import { useEffect, useState } from 'react'
import { Link } from 'react-router'
import { asApiError, type ApiError } from '../api/client.ts'
import type { ProjectCalls } from '../api/project-calls.ts'
import type { Credential, Environment, Server, Task, TaskRun, TaskSchedule } from '../api/types.ts'
import { useFrameData } from '../app/frame-data.ts'
import { ActionIcon } from '../app/icons.tsx'
import { pickRow, usePicked } from '../app/picked.ts'
import { runPath } from '../run/words.ts'
import { HostKeyLinks } from '../servers/HostKey.tsx'
import { hostKeyPath, keyStateOf, needsKey } from '../servers/hostkey-words.ts'
import { Pair, Pairs, Panel, type GroupSpec, type Needs } from '../app/panel.tsx'
import { lc1, listWords, plural } from '../app/panel-words.ts'
import { Dialog, IconButton, Problem } from '../servers/parts.tsx'
import type { Can } from '../servers/words.ts'
import { EnvList, ListFailed, ListLoading, Empty, ValuesList } from './facts.tsx'
import { byEnv } from './facts-words.ts'
import { repeatWords } from './repeat.ts'
import { ScheduleDialog, type ScheduleMode } from './ScheduleDialog.tsx'
import { city, inZone, ownZone, stateOf, zoneName, zoneShort } from './schedule-words.ts'
import { tasksPath, when } from './words.ts'

const approvalPath = (projectId: number, id: number) => `/projects/${projectId}/approvals/${id}`

export function TaskSchedules({
  calls,
  task: t,
  can,
  projectId,
  onToast,
  onCount,
}: {
  calls: ProjectCalls
  task: Task
  can: Can
  projectId: number
  onToast: (msg: string) => void
  onCount?: (n: number) => void
}) {
  const { me } = useFrameData()
  const [schedules, setSchedules] = useState<TaskSchedule[] | null>(null)
  const [loadError, setLoadError] = useState<ApiError | null>(null)
  const [attempt, setAttempt] = useState(0)
  const [servers, setServers] = useState<Server[]>([])
  const [envs, setEnvs] = useState<Environment[]>([])
  const [credentials, setCredentials] = useState<Credential[]>([])
  // How each schedule's last start ended, from the task's runs.
  const [results, setResults] = useState<Map<number, string>>(new Map())
  const [busy, setBusy] = useState(false)
  const [problem, setProblem] = useState('')
  const nav = usePicked(tasksPath(projectId, t.id, '/schedules'))

  useEffect(() => {
    const ctl = new AbortController()
    const o = { signal: ctl.signal }
    calls.taskSchedules(t.id, o).then(
      (sch) => {
        if (ctl.signal.aborted) return
        setSchedules(sch)
        setLoadError(null)
      },
      (err: unknown) => {
        if (!ctl.signal.aborted) setLoadError(asApiError(err))
      },
    )
    Promise.all([
      calls.servers(o).catch(() => [] as Server[]),
      calls.environments(o).catch(() => [] as Environment[]),
      calls.credentials(o).catch(() => [] as Credential[]),
      calls.runsOfTask(t.id, 100, o).catch(() => [] as TaskRun[]),
    ]).then(([srvs, ens, creds, runs]) => {
      if (ctl.signal.aborted) return
      setServers(srvs)
      setEnvs(ens)
      setCredentials(creds)
      setResults(new Map(runs.map((r) => [r.id, r.status])))
    })
    return () => ctl.abort()
  }, [calls, t.id, attempt])

  useEffect(() => {
    if (schedules) onCount?.(schedules.length)
  }, [schedules, onCount])

  const own = ownZone()
  const mayChange = can.admin && !t.archived_at
  const replace = (u: TaskSchedule) => setSchedules((prev) => (prev ?? []).map((x) => (x.id === u.id ? u : x)))

  const change = async (sch: TaskSchedule, enabled: boolean, said: (u: TaskSchedule) => string) => {
    if (busy) return
    setBusy(true)
    setProblem('')
    try {
      const updated = await calls.updateSchedule(sch.id, { enabled })
      replace(updated)
      onToast(said(updated))
    } catch (err) {
      setProblem(asApiError(err).message)
    } finally {
      setBusy(false)
    }
  }
  const pause = (sch: TaskSchedule) => void change(sch, false, (u) => `Paused ${u.name}. It does not start until someone turns it on.`)
  const turnOn = (sch: TaskSchedule) =>
    void change(sch, true, (u) =>
      u.next_run_at ? `Turned on ${u.name}. It next starts ${when(u.next_run_at)}.` : `Turned on ${u.name}. It waits for a second person before it starts.`,
    )
  // docs/api-slice-7.md: turning on a schedule whose approval was refused or expired makes a new request.
  const askAgain = (sch: TaskSchedule) => void change(sch, true, (u) => `Asked again. ${u.name} starts once someone other than you approves it.`)
  // docs/api-execution.md, 8.5: a held schedule starts again only after a fresh review; nothing asks by itself.
  const requestReview = async (sch: TaskSchedule) => {
    if (busy) return
    setBusy(true)
    setProblem('')
    try {
      const updated = await calls.requestScheduleReview(sch.id)
      replace(updated)
      onToast(`Asked for a fresh review of ${updated.name}. It starts again once someone who may approve it does.`)
    } catch (err) {
      setProblem(asApiError(err).message)
    } finally {
      setBusy(false)
    }
  }

  const toolbar = (
    <div className="toolbar">
      <p className="meta">Times are in your time zone, {zoneName(own)}.</p>
      {mayChange && (
        <button className="btn small" type="button" onClick={() => nav.open('new')}>
          <ActionIcon name="plus" />
          Add schedule
        </button>
      )}
    </div>
  )

  if (schedules === null) {
    return (
      <section className="card" aria-label="Schedules">
        {toolbar}
        {loadError ? <ListFailed what="the schedules of this task" error={loadError} onRetry={() => setAttempt((n) => n + 1)} /> : <ListLoading what="schedules" />}
      </section>
    )
  }

  const [r0, r1] = nav.rest
  const sel = nav.id !== null ? (schedules.find((s) => s.id === nav.id) ?? null) : null
  const shown = sel ?? schedules[0] ?? null
  let mode: ScheduleMode | 'delete' | null = null
  // …/schedules/new/daily-check is the form the Standards page links to (docs/api-slice-8.md).
  const dailyCheck = r0 === 'new' && r1 === 'daily-check'
  if (mayChange) {
    if (r0 === 'new') mode = 'new'
    else if (sel && (r1 === 'edit' || r1 === 'copy' || r1 === 'delete')) mode = r1
  }

  const saved = (s: TaskSchedule, created: boolean) => {
    setSchedules((prev) => (created ? [...(prev ?? []), s] : (prev ?? []).map((x) => (x.id === s.id ? s : x))))
    onToast(
      s.approval?.status === 'pending'
        ? `Saved ${s.name}. It starts once someone other than you approves it in Approvals.`
        : s.next_run_at
          ? `Saved ${s.name}. It first starts ${when(s.next_run_at)}.`
          : `Saved ${s.name}.`,
    )
    nav.done(String(s.id))
  }

  const remove = async (sch: TaskSchedule) => {
    if (busy) return
    setBusy(true)
    setProblem('')
    try {
      await calls.deleteSchedule(sch.id)
      setSchedules((prev) => (prev ?? []).filter((x) => x.id !== sch.id))
      onToast(`Deleted ${sch.name}. Its past runs stay in History.`)
      nav.done()
    } catch (err) {
      setProblem(asApiError(err).message)
      nav.close()
    } finally {
      setBusy(false)
    }
  }

  const dialog =
    mode === 'delete' && sel ? (
      <Dialog
        small
        title={`Delete ${sel.name}?`}
        onClose={nav.close}
        onSubmit={() => void remove(sel)}
        foot={
          <>
            <button className="btn" type="button" onClick={nav.close} disabled={busy}>
              Cancel
            </button>
            <button className="btn danger-primary" type="submit" disabled={busy}>
              {busy ? 'Deleting…' : 'Delete schedule'}
            </button>
          </>
        }
      >
        <p>
          It stops starting. Its past runs stay in History{sel.approval?.status === 'pending' ? ', and its waiting request is withdrawn' : ''}.
        </p>
      </Dialog>
    ) : mode && mode !== 'delete' ? (
      <ScheduleDialog
        key={`${mode}-${sel?.id ?? 'new'}${dailyCheck ? '-daily' : ''}`}
        mode={mode}
        dailyCheck={dailyCheck}
        schedule={mode === 'new' ? null : sel}
        task={t}
        calls={calls}
        servers={servers}
        envs={envs}
        credentials={credentials}
        zones={schedules.map((s) => s.time_zone)}
        me={me.user.display_name}
        onClose={nav.close}
        onSaved={saved}
      />
    ) : null

  if (schedules.length === 0) {
    return (
      <>
        <section className="card" aria-label="Schedules">
          {toolbar}
          <Problem message={problem} />
          <Empty>{can.admin ? 'No schedules yet. Add one to run this task at set times, in your own time zone.' : 'This task has no schedules. A project admin can add one.'}</Empty>
        </section>
        {dialog}
      </>
    )
  }

  return (
    <>
      <div className="with-panel">
        <section className="card" aria-label="Schedules">
          {toolbar}
          <Problem message={problem} />
          <div className="table-wrap">
            <table className="stack-sm calm">
              <thead>
                <tr>
                  <th>Schedule</th>
                  <th>Repeats</th>
                  <th>Next start</th>
                  <th>Last start</th>
                  {can.admin && (
                    <th className="act">
                      <span className="vh">Actions</span>
                    </th>
                  )}
                </tr>
              </thead>
              <tbody>
                {schedules.map((sch) => {
                  const state = stateOf(sch)
                  const said = repeatWords(sch.cron_expr)
                  return (
                    <tr key={sch.id} {...pickRow(`Show ${sch.name}`, sch === sel, () => nav.pick(sch.id), sch.enabled ? '' : 'off')}>
                      <td className="k1">
                        <span className="strong">{sch.name}</span>
                        {sch.dry_run && <span className="tagq">Dry run</span>}
                        {state && (
                          <span className="row-state">
                            <span className={`state ${state.tone}`}>
                              <i className="dot" aria-hidden="true" />
                              {state.word}
                            </span>
                          </span>
                        )}
                      </td>
                      <td className="l2">
                        {said ?? <code>{sch.cron_expr}</code>}
                        {sch.time_zone !== own && <span className="faint"> {city(sch.time_zone)} time</span>}
                        {said && <span className="sub2 mono">{sch.cron_expr}</span>}
                      </td>
                      <td className="k2 num nowrap">{sch.next_runs && sch.next_runs.length > 0 ? inZone(sch.next_runs[0]!, own) : <span className="faint">—</span>}</td>
                      <td className="l2">
                        {sch.last_run_id ? (
                          <>
                            <Link className="ulink" to={runPath(projectId, sch.last_run_id)} onClick={(e) => e.stopPropagation()}>
                              Run #{sch.last_run_id}
                            </Link>
                            {sch.last_run_at && <span className="sub2 nowrap">{inZone(sch.last_run_at, own)}</span>}
                          </>
                        ) : (
                          <span className="muted">Never</span>
                        )}
                      </td>
                      {can.admin && (
                        <td className="act">
                          {mayChange ? (
                            <>
                              <IconButton icon="edit" label={`Edit ${sch.name}`} disabled={busy} onClick={() => nav.open(`${sch.id}/edit`)} />
                              {sch.paused_reason ? (
                                <IconButton icon="copy" label={`Make a copy of ${sch.name} that runs as you`} disabled={busy} onClick={() => nav.open(`${sch.id}/copy`)} />
                              ) : sch.enabled ? (
                                <IconButton icon="pause" label={`Pause ${sch.name}`} disabled={busy} onClick={() => pause(sch)} />
                              ) : (
                                <IconButton icon="run" label={`Turn on ${sch.name}`} disabled={busy} onClick={() => turnOn(sch)} />
                              )}
                              <IconButton icon="trash" label={`Delete ${sch.name}`} disabled={busy} onClick={() => nav.open(`${sch.id}/delete`)} />
                            </>
                          ) : (
                            <span className="ib-gap" aria-hidden="true" />
                          )}
                        </td>
                      )}
                    </tr>
                  )
                })}
              </tbody>
            </table>
          </div>
        </section>
        {shown && (
          <aside className={sel ? 'rail' : 'rail auto'} aria-label="The selected schedule">
            <SchedulePanel
              key={shown.id}
              schedule={shown}
              task={t}
              servers={servers}
              envs={envs}
              credentials={credentials}
              result={shown.last_run_id !== null ? results.get(shown.last_run_id) : undefined}
              can={can}
              mayChange={mayChange}
              busy={busy}
              projectId={projectId}
              onEdit={() => nav.open(`${shown.id}/edit`)}
              onCopy={() => nav.open(`${shown.id}/copy`)}
              onDelete={() => nav.open(`${shown.id}/delete`)}
              onPause={() => pause(shown)}
              onTurnOn={() => turnOn(shown)}
              onAskAgain={() => askAgain(shown)}
              onRequestReview={() => void requestReview(shown)}
            />
          </aside>
        )}
      </div>
      {dialog}
    </>
  )
}

function noStartsWhy(s: TaskSchedule): string {
  if (!s.enabled) return 'None while it is paused'
  if (s.approval?.status === 'held') return s.hold_message || 'None until someone asks for a fresh review'
  if (s.approval?.status === 'pending') return 'None until it is approved'
  if (s.approval?.status === 'rejected') return 'None: the approval was refused'
  if (s.approval?.status === 'expired') return 'None: the approval expired'
  return 'None'
}

function SchedulePanel({
  schedule: s,
  task: t,
  servers,
  envs,
  credentials,
  result,
  can,
  mayChange,
  busy,
  projectId,
  onEdit,
  onCopy,
  onDelete,
  onPause,
  onTurnOn,
  onAskAgain,
  onRequestReview,
}: {
  schedule: TaskSchedule
  task: Task
  servers: Server[]
  envs: Environment[]
  credentials: Credential[]
  result: string | undefined
  can: Can
  mayChange: boolean
  busy: boolean
  projectId: number
  onEdit: () => void
  onCopy: () => void
  onDelete: () => void
  onPause: () => void
  onTurnOn: () => void
  onAskAgain: () => void
  onRequestReview: () => void
}) {
  const own = ownZone()
  const said = repeatWords(s.cron_expr)
  const a = s.approval
  const refusedOrExpired = s.enabled && (a?.status === 'rejected' || a?.status === 'expired')
  const mine = servers.filter((x) => s.server_ids.includes(x.id))
  const waiting = mine.filter(needsKey)
  const keyBlocked = s.enabled && !s.paused_reason && waiting.length > 0
  const next = s.next_runs && s.next_runs.length > 0 ? s.next_runs[0]! : null
  const state = keyBlocked ? { word: 'Next start blocked', tone: 'negative' as const } : stateOf(s)
  const repeat = said ?? s.cron_expr
  const zoneWords = s.time_zone !== own ? `, ${city(s.time_zone)} time` : ''

  let needs: Needs | null = null
  if (keyBlocked) {
    const first = waiting.find((x) => keyStateOf(x) === 'changed') ?? waiting[0]!
    const what = keyStateOf(first) === 'changed' ? 'changed' : 'is not confirmed'
    const more = waiting.length > 1 ? `, and ${plural(waiting.length - 1, 'other server')} wait for a key too` : ''
    needs = {
      tone: 'negative',
      text: `The next start will not begin: the host key of ${first.name} ${what}${more}. ${can.admin ? `Review the key, or take ${first.name} out of this schedule.` : 'A project admin reviews the key.'}`,
      action: can.admin ? { icon: 'key', text: `Review the key of ${first.name}`, label: `Review the key of ${first.name}`, to: hostKeyPath(projectId, first.id), state: { dialog: true } } : null,
    }
  } else if (!s.enabled && s.paused_reason) {
    needs = {
      tone: 'warning',
      text: `${s.paused_reason} A schedule always runs as the person who made it, so it stays paused. ${can.admin ? 'To keep it, make a copy: the copy runs as you.' : 'A project admin can make a copy that runs as them.'}`,
      action: mayChange ? { icon: 'copy', text: 'Make a copy that runs as you', label: `Make a copy of ${s.name} that runs as you`, onClick: onCopy, busy } : null,
    }
  } else if (!s.enabled) {
    needs = { tone: 'warning', text: 'Paused. It does not start until a project admin turns it on.', action: mayChange ? { icon: 'run', text: 'Turn on', label: `Turn on ${s.name}`, onClick: onTurnOn, busy } : null }
  } else if (a?.status === 'held') {
    // docs/api-execution.md, 9 and 13: a held schedule says why, and only a fresh review starts it again.
    needs = {
      tone: 'negative',
      text: `${s.hold_message || 'Held until someone asks for a fresh review.'} ${can.admin ? '' : 'A project admin asks for the review.'}`.trim(),
      action: mayChange ? { icon: 'sync', text: 'Ask for a fresh review', label: `Ask for a fresh review of ${s.name}`, onClick: onRequestReview, busy } : null,
    }
  } else if (s.revision?.running_fallback && s.revision.note) {
    needs = { tone: 'warning', text: s.revision.note }
  } else if (a?.status === 'approved' && s.revision?.candidate) {
    const cand = s.revision.candidate
    needs = {
      tone: 'warning',
      text: (
        <>
          Newer content waits for review in{' '}
          <Link className="ulink" to={approvalPath(projectId, cand.approval_id)}>
            Approvals
          </Link>
          . Until someone approves it, this schedule keeps running the approved revision
          {s.revision.in_force ? `, commit ${s.revision.in_force.commit.slice(0, 12)}` : ''}.
        </>
      ),
    }
  } else if (a?.status === 'pending') {
    needs = {
      tone: 'warning',
      text: (
        <>
          Waiting for a second person since {when(s.updated_at)}. Someone other than the person who saved it approves it in{' '}
          {a.approval_id ? (
            <Link className="ulink" to={approvalPath(projectId, a.approval_id)}>
              Approvals
            </Link>
          ) : (
            'Approvals'
          )}{' '}
          within 24 hours, or it expires.
        </>
      ),
    }
  } else if (refusedOrExpired) {
    needs = {
      tone: a?.status === 'rejected' ? 'negative' : 'warning',
      text:
        a?.status === 'rejected'
          ? `${a.decider_name || 'A second person'} refused it. ${can.admin ? 'Change the schedule and save it, or ask again as it is.' : 'A project admin can change it or ask again.'}`
          : `Nobody decided within 24 hours, so the request expired. ${can.admin ? 'Ask again, or change the schedule and save it.' : 'A project admin can ask again.'}`,
      action: mayChange ? { icon: 'sync', text: 'Ask again', label: `Ask again for ${s.name}`, onClick: onAskAgain, busy } : null,
    }
  } else if (s.last_error) {
    // A refusal is one sentence without server ids, so the links are to whichever of its servers still wait for a key.
    needs = {
      tone: 'negative',
      text: (
        <>
          The last start did not begin: {s.last_error} The next start tries again.
          {can.admin && <HostKeyLinks projectId={projectId} servers={waiting} />}
        </>
      ),
    }
  } else if (stateOf(s)?.word === 'Skipped a start' && s.last_skip_at) {
    // A start ran after the skip only when the last run is the later of the two; under suspend every start may be skipped.
    const ranSince = s.last_run_at != null && Date.parse(s.last_run_at) > Date.parse(s.last_skip_at)
    needs = {
      tone: 'warning',
      text: `The start of ${inZone(s.last_skip_at, s.time_zone)} ${zoneShort(s.time_zone)} was skipped: ${s.last_skip_reason} ${ranSince ? 'The next one ran as usual.' : 'The next start tries again.'}`,
    }
  }

  const envNames = [...new Set(mine.map((x) => x.environment.name))]
  const valued = Object.keys(s.values ?? {}).length > 0
  const approvalWords =
    a?.status === 'approved'
      ? `approved by ${a.decider_name || 'a second person'}`
      : a?.status === 'pending'
        ? 'waiting for approval'
        : a?.status === 'rejected'
          ? 'approval refused'
          : a?.status === 'expired'
            ? 'approval expired'
            : 'no approval needed'
  const groups: GroupSpec[] = [
    {
      id: 'when',
      title: 'When',
      summary: (
        <>
          {repeat}
          {zoneWords} (cron <code>{s.cron_expr}</code>); {next ? `next start ${inZone(next, own)}` : lc1(noStartsWhy(s))}
        </>
      ),
      body: (
        <Pairs>
          <Pair label="Repeats" sub={s.time_zone !== own ? `${city(s.time_zone)} time` : undefined}>
            {said ?? <code>{s.cron_expr}</code>}
          </Pair>
          <Pair label="As cron" wide>
            <code>{s.cron_expr}</code> <span className="faint">{s.time_zone}</span>
          </Pair>
          <Pair label="Next starts" wide>
            {s.next_runs && s.next_runs.length > 0 ? (
              <ul className="starts" aria-label={`Next starts of ${s.name}`}>
                {s.next_runs.map((n) => (
                  <li key={n}>
                    {inZone(n, own)}
                    {s.time_zone !== own && (
                      <span className="alt">
                        {' '}
                        {inZone(n, s.time_zone)} {zoneShort(s.time_zone, n)}
                      </span>
                    )}
                  </li>
                ))}
              </ul>
            ) : (
              <span className="muted">{noStartsWhy(s)}</span>
            )}
          </Pair>
        </Pairs>
      ),
    },
    {
      id: 'what',
      title: 'What it runs',
      summary: `${mine.length ? `${mine.length === 1 ? 'Server' : 'Servers'} ${listWords(mine.map((x) => x.name))}${envNames.length ? ` in ${listWords(envNames)}` : ''}` : plural(s.server_ids.length, 'server')}; ${valued ? 'values given' : 'no values asked'}; ${s.dry_run ? 'a dry run' : 'a real run'}`,
      body: (
        <Pairs>
          <Pair label="Servers" wide>
            <EnvList groups={byEnv(s.server_ids, servers, envs)} />
          </Pair>
          <Pair label="Values" wide>
            <ValuesList fields={t.fields} values={s.values ?? {}} credentials={credentials} />
          </Pair>
          <Pair label="Options" wide>
            {s.dry_run ? 'Dry run, changes nothing' : 'Real run'}
            {s.show_diff ? ', shows changes' : ''}
          </Pair>
        </Pairs>
      ),
    },
    {
      id: 'who',
      title: 'Who',
      summary: `Runs as ${s.run_as_name || 'nobody: the account is gone'}; ${approvalWords}; made ${when(s.created_at)}`,
      body: (
        <Pairs>
          <Pair label="Runs as" wide sub={s.run_as_name && s.paused_reason ? 'no longer in this project' : undefined}>
            {s.run_as_name || <span className="muted">Nobody: the account is gone</span>}
          </Pair>
          <Pair label="Approval" wide>
            {a?.status === 'approved' ? (
              `Approved by ${a.decider_name || 'a second person'}${a.decided_at ? `, ${when(a.decided_at)}` : ''}${a.task_version ? `, for version ${a.task_version}` : ''}`
            ) : a?.status === 'pending' || a?.status === 'rejected' || a?.status === 'expired' ? (
              a.approval_id ? (
                <Link className="ulink" to={approvalPath(projectId, a.approval_id)}>
                  {a.status === 'pending' ? 'Waiting' : a.status === 'rejected' ? 'Refused' : 'Expired'}, request #{a.approval_id}
                </Link>
              ) : a.status === 'pending' ? (
                'Waiting'
              ) : a.status === 'rejected' ? (
                'Refused'
              ) : (
                'Expired'
              )
            ) : (
              <>
                Not needed <span className="faint">(no server needs a second person)</span>
              </>
            )}
          </Pair>
          <Pair label="Made by" wide>
            {s.run_as_user_id !== null && s.run_as_user_id === s.created_by && s.run_as_name ? `${s.run_as_name}, ` : ''}
            {when(s.created_at)}
          </Pair>
        </Pairs>
      ),
    },
    {
      id: 'last',
      title: 'Last start',
      open: keyBlocked || !!s.last_error,
      summary: s.last_run_id
        ? `Run ${s.last_run_id}${s.last_run_at ? `, ${inZone(s.last_run_at, own)}` : ''}${result ? `: ${result === 'running' ? 'still running' : result.replace('_', ' ')}` : ''}`
        : s.last_error
          ? 'Did not begin'
          : 'Never',
      body: (
        <Pairs>
          <Pair label="Last start" wide sub={s.last_run_at ? inZone(s.last_run_at, own) : undefined}>
            {s.last_run_id ? (
              <>
                <Link className="ulink" to={runPath(projectId, s.last_run_id)}>
                  Run #{s.last_run_id}
                </Link>
                {result && `, ${result === 'running' ? 'still running' : result.replace('_', ' ')}`}
              </>
            ) : (
              <span className="muted">Never</span>
            )}
          </Pair>
          {s.last_skip_at && (
            <Pair label="Last skipped" wide sub={s.last_skip_reason || undefined}>
              {inZone(s.last_skip_at, own)}
            </Pair>
          )}
        </Pairs>
      ),
    },
  ]

  return (
    <Panel
      kind="schedule"
      id={s.id}
      name={s.name}
      status={state}
      line={`${repeat}${zoneWords}. ${next ? `Next start ${inZone(next, own)}.` : `${noStartsWhy(s)}.`}`}
      needs={needs}
      icons={
        mayChange
          ? [
              s.enabled ? { icon: 'pause', label: `Pause ${s.name}`, onClick: onPause, busy } : { icon: 'run', label: `Turn on ${s.name}`, onClick: onTurnOn, busy },
              { icon: 'edit', label: `Edit ${s.name}`, onClick: onEdit, busy },
              { icon: 'copy', label: `Make a copy of ${s.name}`, onClick: onCopy, busy },
            ]
          : []
      }
      danger={mayChange ? { icon: 'trash', label: `Delete ${s.name}`, onClick: onDelete, busy } : null}
      groups={groups}
    />
  )
}
