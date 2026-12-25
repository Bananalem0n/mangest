// The schedule dialog (#tasks/3/schedules/new, …/7/edit,
// …/6/copy): name; a repeat picker with the cron it writes under it; the
// time zone, starting at the person's own; the next three starts, worked out
// as the person types; servers by environment, a two-person one marked; the
// task's values; dry run and show changes under "More options". Ticking a
// server of a two-person environment turns the button into "Save and ask
// for approval" and says why (D2, with D7, D11 and D12's words).

import { useState } from 'react'
import { asApiError } from '../api/client.ts'
import type { ProjectCalls } from '../api/project-calls.ts'
import type { Credential, Environment, Server, Task, TaskSchedule, TaskScheduleChange } from '../api/types.ts'
import { at } from '../app/time.ts'
import { ValueField } from '../run/parts.tsx'
import { Dialog, Problem } from '../servers/parts.tsx'
import { next } from './cron.ts'
import { twoPeople } from './facts-words.ts'
import { repeatCron, repeatKinds, sameRepeat, toRepeat, weekDays, type Repeat, type RepeatKind } from './repeat.ts'
import { ownZone, zoneChoices, zoneName, zoneShort } from './schedule-words.ts'

export type ScheduleMode = 'new' | 'edit' | 'copy'

const sameJSON = (a: unknown, b: unknown) => JSON.stringify(a) === JSON.stringify(b)
const sorted = (ids: number[]) => [...ids].sort((a, b) => a - b)

/** defaults is what a new schedule asks for: the task's defaults. */
function defaults(t: Task): Record<string, unknown> {
  const out: Record<string, unknown> = {}
  for (const f of t.fields) {
    if (f.kind === 'credential') out[f.variable] = f.credential_id ?? null
    else if (f.default !== null && f.default !== undefined) out[f.variable] = f.default
  }
  return out
}

export function ScheduleDialog({
  mode,
  schedule: s,
  task: t,
  calls,
  servers,
  envs,
  credentials,
  zones,
  me,
  onClose,
  onSaved,
  dailyCheck = false,
}: {
  mode: ScheduleMode
  schedule: TaskSchedule | null
  task: Task
  calls: ProjectCalls
  servers: Server[]
  envs: Environment[]
  credentials: Credential[]
  zones: string[]
  me: string
  onClose: () => void
  onSaved: (saved: TaskSchedule, created: boolean) => void
  /** A new schedule that checks a standard: daily at 06:00, a dry run. */
  dailyCheck?: boolean
}) {
  const offered = servers.filter((x) => x.in_inventory)
  const own = ownZone()
  const [name, setName] = useState(s ? s.name : dailyCheck ? 'Check every day' : '')
  const [repeat, setRepeat] = useState<Repeat>(() => toRepeat(s ? s.cron_expr : dailyCheck ? '0 6 * * *' : '0 2 * * *'))
  const [zone, setZone] = useState(s ? s.time_zone : own)
  const [serverIds, setServerIds] = useState<number[]>(() =>
    s ? [...s.server_ids] : t.pinned_server_ids?.length ? [...t.pinned_server_ids] : offered.length === 1 ? [offered[0]!.id] : [],
  )
  const [values, setValues] = useState<Record<string, unknown>>(() => (s ? { ...s.values } : defaults(t)))
  const [dryRun, setDryRun] = useState(s ? s.dry_run : dailyCheck)
  const [showDiff, setShowDiff] = useState(s ? s.show_diff : false)
  const [nameErr, setNameErr] = useState('')
  const [srvErr, setSrvErr] = useState('')
  const [problem, setProblem] = useState('')
  const [busy, setBusy] = useState(false)
  // The next starts are counted from when the dialog opened.
  const [now] = useState(() => Date.now())

  // Choosing "a cron expression" starts from the expression the picker wrote, so the person edits it rather than starting over.
  const chooseKind = (kind: RepeatKind) =>
    setRepeat((r) => {
      if (kind !== 'cron' || r.kind === 'cron') return { ...r, kind }
      const out = repeatCron(r)
      const kept = s && sameRepeat(r, toRepeat(s.cron_expr)) ? s.cron_expr : null
      return { ...r, kind, cron: kept ?? ('cron' in out ? out.cron : r.cron) }
    })

  // What the picker writes, and the next three starts it gives, as the person types.
  const written = repeatCron(repeat)
  const cron = 'cron' in written ? (s && repeat.kind !== 'cron' && sameRepeat(repeat, toRepeat(s.cron_expr)) ? s.cron_expr : written.cron) : ''
  let starts: number[] = []
  let cronErr = 'problem' in written ? written.problem : ''
  if (!cronErr) {
    try {
      starts = next(cron, zone, now, 3)
    } catch (e) {
      cronErr = (e as Error).message
    }
  }

  const envOf = (srv: Server) => envs.find((e) => e.id === srv.environment.id) ?? srv.environment
  const guarded = serverIds.map((id) => offered.find((x) => x.id === id)).filter((x): x is Server => !!x && twoPeople(envOf(x)))
  const need = guarded.length > 0
  const guardedEnvs = [...new Set(guarded.map((x) => envOf(x).name))]
  const keepsApproval = mode === 'edit' && s?.approval?.status === 'approved'

  // Servers by environment, in the project's order of environments.
  const groups: { env: Environment; list: Server[] }[] = []
  for (const srv of offered) {
    const env = envOf(srv)
    const g = groups.find((x) => x.env.id === env.id)
    if (g) g.list.push(srv)
    else groups.push({ env, list: [srv] })
  }
  const pos = (e: Environment) => {
    const i = envs.findIndex((x) => x.id === e.id)
    return i < 0 ? envs.length : i
  }
  groups.sort((a, b) => pos(a.env) - pos(b.env))

  const toggle = (id: number) => setServerIds((prev) => (prev.includes(id) ? prev.filter((x) => x !== id) : [...prev, id]))

  const save = async () => {
    if (busy) return
    setProblem('')
    const nErr = name.trim() ? '' : 'Give the schedule a name, so people know it in History.'
    const sErr = serverIds.length ? '' : 'Pick at least one server.'
    setNameErr(nErr)
    setSrvErr(sErr)
    if (nErr || sErr || cronErr) return
    const clean: Record<string, unknown> = {}
    for (const [k, v] of Object.entries(values)) if (v !== null && v !== undefined && v !== '') clean[k] = v
    setBusy(true)
    try {
      if (mode !== 'edit' || !s) {
        const made = await calls.createSchedule(t.id, {
          name: name.trim(),
          cron_expr: cron,
          time_zone: zone,
          server_ids: serverIds,
          values: clean,
          dry_run: dryRun,
          show_diff: showDiff,
          ...(mode === 'copy' && s ? { use_last_commit: s.use_last_commit } : {}),
        })
        onSaved(made, true)
        return
      }
      // Only what changed is sent: a change to anything but the name asks for approval again (D2).
      const change: TaskScheduleChange = {}
      if (name.trim() !== s.name) change.name = name.trim()
      if (cron !== s.cron_expr) change.cron_expr = cron
      if (zone !== s.time_zone) change.time_zone = zone
      if (!sameJSON(sorted(serverIds), sorted(s.server_ids))) change.server_ids = serverIds
      if (!sameJSON(clean, s.values)) change.values = clean
      if (dryRun !== s.dry_run) change.dry_run = dryRun
      if (showDiff !== s.show_diff) change.show_diff = showDiff
      if (Object.keys(change).length === 0) {
        onSaved(s, false)
        return
      }
      onSaved(await calls.updateSchedule(s.id, change), false)
    } catch (err) {
      setProblem(asApiError(err).message)
    } finally {
      setBusy(false)
    }
  }

  const title = mode === 'edit' && s ? `Edit ${s.name}` : mode === 'copy' && s ? `Copy ${s.name}` : 'Add a schedule'
  const runsAs = mode === 'edit' && s ? `${s.run_as_name || 'nobody'}, whose rights are checked at every start` : `you, ${me}; your rights are checked at every start`
  const zoneList = zoneChoices(zone, ...zones)

  return (
    <Dialog
      title={title}
      sub={`${t.name}, version ${t.version}. It runs as ${runsAs}.`}
      onClose={onClose}
      onSubmit={() => void save()}
      foot={
        <>
          <button className="btn" type="button" onClick={onClose} disabled={busy}>
            Cancel
          </button>
          <button className="btn primary" type="submit" id="sch-save" disabled={busy || offered.length === 0}>
            {busy ? 'Saving…' : need ? 'Save and ask for approval' : 'Save schedule'}
          </button>
        </>
      }
    >
      {mode === 'copy' && s && (
        <p className="notice calm">
          A copy of {s.name}, which ran as {s.run_as_name || 'someone who is gone'}. The copy runs as you; the paused schedule stays until you delete it.
        </p>
      )}
      <div className="field">
        <label htmlFor="sch-name">Name</label>
        <input
          id="sch-name"
          type="text"
          maxLength={120}
          value={name}
          placeholder="Nightly restart"
          autoComplete="off"
          aria-describedby="sch-name-e"
          aria-invalid={nameErr ? true : undefined}
          onChange={(e) => setName(e.target.value)}
        />
        <span className="field-err" id="sch-name-e" role="alert">
          {nameErr}
        </span>
      </div>
      <fieldset className="plain">
        <legend>Repeats</legend>
        <div className="repeat-row">
          <label className="vh" htmlFor="sch-kind">
            How often
          </label>
          <select id="sch-kind" value={repeat.kind} onChange={(e) => chooseKind(e.target.value as RepeatKind)}>
            {repeatKinds.map(([k, label]) => (
              <option key={k} value={k}>
                {label}
              </option>
            ))}
          </select>
          {repeat.kind === 'weekly' && (
            <>
              <span className="w">on</span>
              <label className="vh" htmlFor="sch-dow">
                Day of the week
              </label>
              <select id="sch-dow" value={repeat.dow} onChange={(e) => setRepeat((r) => ({ ...r, dow: e.target.value }))}>
                {weekDays.map((d, i) => (
                  <option key={d} value={String(i)}>
                    {d}
                  </option>
                ))}
              </select>
            </>
          )}
          {repeat.kind === 'monthly' && (
            <>
              <span className="w">on day</span>
              <label className="vh" htmlFor="sch-dom">
                Day of the month
              </label>
              <input id="sch-dom" type="number" min={1} max={31} value={repeat.dom} onChange={(e) => setRepeat((r) => ({ ...r, dom: e.target.value }))} />
            </>
          )}
          {repeat.kind === 'hourly' && (
            <>
              <span className="w">at minute</span>
              <label className="vh" htmlFor="sch-minute">
                Minute past the hour
              </label>
              <input id="sch-minute" type="number" min={0} max={59} value={repeat.minute} onChange={(e) => setRepeat((r) => ({ ...r, minute: e.target.value }))} />
            </>
          )}
          {repeat.kind !== 'hourly' && repeat.kind !== 'cron' && (
            <>
              <span className="w">at</span>
              <label className="vh" htmlFor="sch-at">
                Time
              </label>
              <input id="sch-at" type="time" value={repeat.at} onChange={(e) => setRepeat((r) => ({ ...r, at: e.target.value }))} />
            </>
          )}
          {repeat.kind === 'cron' && (
            <>
              <label className="vh" htmlFor="sch-cron">
                Cron expression
              </label>
              <input
                id="sch-cron"
                type="text"
                className="mono"
                value={repeat.cron}
                placeholder="0 2 * * *"
                autoComplete="off"
                aria-describedby="sch-cron-h sch-cron-e"
                aria-invalid={cronErr ? true : undefined}
                onChange={(e) => setRepeat((r) => ({ ...r, cron: e.target.value }))}
              />
            </>
          )}
        </div>
        <p className="cron-line" id="sch-cron-h">
          {repeat.kind === 'cron' ? (
            'Five parts: minute, hour, day of month, month, day of week. Or @hourly, @daily, @weekly, @monthly.'
          ) : (
            <>
              As cron: <code>{cron || '…'}</code>
            </>
          )}
        </p>
        <span className="field-err" id="sch-cron-e" role="alert">
          {cronErr}
        </span>
      </fieldset>
      <div className="field">
        <label htmlFor="sch-tz">Time zone</label>
        <select id="sch-tz" value={zone} onChange={(e) => setZone(e.target.value)}>
          {zoneList.map(([z, label]) => (
            <option key={z} value={z}>
              {label}
            </option>
          ))}
        </select>
        <small>The time above is read in this zone. Yours is {zoneName(own)}.</small>
      </div>
      <div className="preview" aria-live="polite">
        <h3>Next three starts</h3>
        <ul className="starts" id="sch-starts">
          {starts.length === 0 ? (
            <li className="muted">None until the time above is fixed.</li>
          ) : (
            starts.map((x) => (
              <li key={x}>
                <b className="strong">{at(x, zone)}</b> <span className="muted">{zoneShort(zone, x)}</span>
                {zone !== own && <span className="alt">{at(x, own)} your time</span>}
              </li>
            ))
          )}
        </ul>
      </div>
      <fieldset className="plain">
        <legend>Servers</legend>
        {offered.length === 0 ? (
          <p className="help">Add servers to this project before scheduling runs.</p>
        ) : (
          <div className="env-pick">
            {groups.map((g) => (
              <div key={g.env.id}>
                <p className={g.env.protected ? 'env-h prod' : 'env-h'}>
                  {g.env.name}
                  {twoPeople(g.env) && <span className="why">A second person approves every run on these</span>}
                </p>
                <div className="chips">
                  {g.list.map((x) => (
                    <label key={x.id} className="chip">
                      <input type="checkbox" name="srv" value={x.id} checked={serverIds.includes(x.id)} onChange={() => toggle(x.id)} />
                      <span>{x.name}</span>
                    </label>
                  ))}
                </div>
              </div>
            ))}
          </div>
        )}
        <span className="field-err" id="sch-srv-e" role="alert">
          {srvErr}
        </span>
      </fieldset>
      {t.fields.length > 0 && (
        <fieldset className="plain">
          <legend>Values</legend>
          <div className="form">
            {t.fields.map((f) => (
              <ValueField key={f.variable} field={f} value={values[f.variable]} credentials={credentials} onChange={(v) => setValues((p) => ({ ...p, [f.variable]: v }))} />
            ))}
          </div>
        </fieldset>
      )}
      <details className="more" open={s ? s.dry_run || s.show_diff : dailyCheck || undefined}>
        <summary>More options</summary>
        <div className="checks-row">
          <label className="check">
            <input type="checkbox" id="sch-dry" checked={dryRun} onChange={(e) => setDryRun(e.target.checked)} /> Dry run: show what would change, change nothing
          </label>
          <label className="check">
            <input type="checkbox" id="sch-diff" checked={showDiff} onChange={(e) => setShowDiff(e.target.checked)} /> Show the changes in the output
          </label>
        </div>
      </details>
      {need && (
        <p className="notice" id="sch-appr">
          {guarded.map((x) => x.name).join(', ')} {guarded.length > 1 ? 'are' : 'is'} in {guardedEnvs.join(', ')}, where a second person approves every run, a dry
          run too. Saving sends a request, and the schedule starts only after someone other than you, and other than the person who saved this version of the task,
          approves it.{keepsApproval ? ' Changing only the name keeps the approval it has.' : ''}
        </p>
      )}
      <Problem message={problem} />
    </Dialog>
  )
}
