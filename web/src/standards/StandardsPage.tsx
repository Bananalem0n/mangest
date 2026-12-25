// The Standards page (docs/api-slice-8.md, "Standards"): a grid of servers
// down and standards across, one named word and a mark per cell, read from
// the runs mangest keeps. A chosen cell or standard opens the rail on the
// right. Checking and bringing to standard are the task's existing run call.
// Addresses: …/standards/3 a standard, …/3/2 a cell, …/3/bring and …/3/2/bring
// the dialog that lists the servers before a real run. At phone width the
// grid shows one standard at a time.

import { useEffect, useMemo, useState } from 'react'
import { Link, useNavigate } from 'react-router'
import { asApiError, type ApiError } from '../api/client.ts'
import { projectCalls } from '../api/project-calls.ts'
import type { Standard, StandardServer, StandardsGrid } from '../api/types.ts'
import { useClient } from '../app/client-context.ts'
import { useFrameData } from '../app/frame-data.ts'
import { usePicked } from '../app/picked.ts'
import { runPath } from '../run/words.ts'
import { Dialog } from '../servers/parts.tsx'
import { canOf } from '../servers/words.ts'
import { Empty, ListFailed, ListLoading } from '../tasks/facts.tsx'
import { tasksPath } from '../tasks/words.ts'
import { CellPanel, StandardPanel } from './StandardRail.tsx'
import { canBring, cellLabel, standardsPath, stateMark, stateWord } from './words.ts'

type Start = { task: number; servers: number[]; dry: boolean; confirm: boolean; back: string }

export function StandardsPage({ projectId }: { projectId: number }) {
  const client = useClient()
  const calls = useMemo(() => projectCalls(client, projectId), [client, projectId])
  const { projects, current } = useFrameData()
  const stop = current.project?.emergency_stop
  const [policy, setPolicy] = useState<{ stop: typeof stop; approval: Set<number> } | null>(null)
  useEffect(() => {
    if (!stop) return
    const ctl = new AbortController()
    calls.environments({ signal: ctl.signal }).then(envs => {
      if (!ctl.signal.aborted) setPolicy({ stop, approval: new Set(envs.filter(e => e.require_approval).map(e => e.id)) })
    }, () => {
      if (!ctl.signal.aborted) setPolicy(null)
    })
    return () => ctl.abort()
  }, [calls, stop])
  const admin = canOf(projects.find((p) => p.id === projectId)?.role ?? 'viewer').admin
  const navigate = useNavigate()
  const nav = usePicked(standardsPath(projectId))
  const [grid, setGrid] = useState<StandardsGrid | null>(null)
  const [loadError, setLoadError] = useState<ApiError | null>(null)
  const [attempt, setAttempt] = useState(0)
  const [onlyReview, setOnlyReview] = useState(false)
  const [phoneCol, setPhoneCol] = useState<number | null>(null)
  const [busy, setBusy] = useState(false)
  const [tick, setTick] = useState(false)
  // A refusal belongs to the panel it was made from.
  const [problem, setProblem] = useState<{ at: string; error: ApiError } | null>(null)

  useEffect(() => {
    const ctl = new AbortController()
    calls.standards({ signal: ctl.signal }).then(
      (g) => {
        if (ctl.signal.aborted) return
        setGrid(g)
        setLoadError(null)
      },
      (err: unknown) => {
        if (!ctl.signal.aborted) setLoadError(asApiError(err))
      },
    )
    return () => ctl.abort()
  }, [calls, attempt])

  const head = (
    <div className="title-row">
      <div>
        <h1>Standards</h1>
        <p className="sub">Tasks an admin marked as what their pinned servers should always meet. Each cell is the last finished run of that task on that server.</p>
      </div>
    </div>
  )

  if (grid === null)
    return (
      <>
        {head}
        <section className="card">{loadError ? <ListFailed what="the standards" error={loadError} onRetry={() => setAttempt((n) => n + 1)} /> : <ListLoading what="standards" />}</section>
      </>
    )

  if (grid.standards.length === 0)
    return (
      <>
        {head}
        <section className="card">
          <Empty>
            No standard yet. A standard is a task every server it pins should always meet. Open a task that has pinned servers, choose Edit, and switch on “This is a
            standard”.{' '}
            <Link className="ulink" to={tasksPath(projectId)}>
              Go to Tasks
            </Link>
          </Empty>
        </section>
      </>
    )

  const [r0, r1, r2] = nav.rest
  const std = grid.standards.find((s) => String(s.task_id) === r0) ?? null
  const srv = std && r1 !== undefined && r1 !== 'bring' ? (grid.servers.find((s) => String(s.id) === r1) ?? null) : null
  const cellOf = (t: number, s: number) => grid.cells.find((c) => c.task_id === t && c.server_id === s) ?? null
  const sel = std && srv ? cellOf(std.task_id, srv.id) : null
  const shownStd = std ?? grid.standards[0]!
  const eligible = new Set(grid.cells.filter((c) => canBring(shownStd, c)).map((c) => c.server_id))
  const list = grid.servers.filter((s) => eligible.has(s.id) && (!sel || s.id === sel.server_id))
  const bring = std !== null && list.length > 0 && (srv && sel ? r2 === 'bring' : r1 === 'bring')
  const partial = list.some((s) => (cellOf(shownStd.task_id, s.id)?.untested_steps ?? 0) > 0)
  const here = std ? `/${std.task_id}${sel && srv ? `/${srv.id}` : ''}` : ''
  const shownProblem = problem && problem.at === here ? problem.error : null
  const phoneId = phoneCol !== null && grid.standards.some((s) => s.task_id === phoneCol) ? phoneCol : (std?.task_id ?? grid.standards[0]!.task_id)
  const col = (s: Standard) => (s.task_id === phoneId ? 'col on' : 'col')
  const review = new Set(grid.cells.filter((c) => c.state !== 'meets' || c.stale || c.untested_steps > 0 || (c.dry_run === false && c.changes > 0)).map((c) => c.server_id))
  const rows = onlyReview ? grid.servers.filter((s) => review.has(s.id)) : grid.servers
  const serverOf = (id: number) => grid.servers.find((s) => s.id === id) ?? null
  // A full check and a repair of only the differing servers can have different approval requirements.
  const blocked = (ids: number[]) => {
    if (current.status !== 'ready' || current.project?.id !== projectId) return true
    if (!stop) return false
    if (policy?.stop !== stop) return true
    return !ids.some(id => {
      const server = serverOf(id)
      return server && policy.approval.has(server.environment.id)
    })
  }
  const bringIds = list.map(s => s.id)

  const start = async ({ task, servers, dry, confirm, back }: Start) => {
    if (busy || blocked(servers)) return
    setBusy(true)
    setProblem(null)
    try {
      const run = await calls.runTask(task, { values: {}, server_ids: servers, dry_run: dry, show_diff: false, confirm_protected: confirm, use_last_commit: false })
      navigate(runPath(projectId, run.id))
    } catch (err) {
      const ae = asApiError(err)
      const id = ae.code === 'approval_required' && typeof ae.details.approval_id === 'number' ? ae.details.approval_id : null
      if (id !== null) {
        navigate(`/projects/${projectId}/approvals/${id}/sent`)
        return
      }
      setProblem({ at: back, error: ae })
      if (back !== here || bring) nav.done(back.slice(1))
    } finally {
      setBusy(false)
    }
  }
  const openBring = (sub: string) => {
    setTick(false)
    nav.open(sub)
  }

  let dialog = null
  if (bring && std) {
    const mustTick = std.changes_servers && list.some((s) => s.environment.protected)
    const prot = [...new Set(list.filter((s) => s.environment.protected).map((s) => s.environment.name))]
    const who = list.length === 1 ? list[0]!.name : `${list.length} servers`
    dialog = (
      <Dialog
        small
        title={`Bring ${who} to ${std.name}?`}
        sub={`This runs the task for real on the listed servers. ${partial ? 'Some steps were not tested and may make additional changes.' : 'Check again afterward to verify the result.'}`}
        onClose={nav.close}
        foot={
          <>
            <button className="btn" type="button" onClick={nav.close} disabled={busy}>
              Cancel
            </button>
            <button
              className="btn primary"
              type="button"
              disabled={busy || blocked(bringIds) || list.length === 0 || (mustTick && !tick)}
              onClick={() => void start({ task: std.task_id, servers: bringIds, dry: false, confirm: mustTick && tick, back: here })}
            >
              {busy ? 'Starting…' : 'Bring to standard'}
            </button>
          </>
        }
      >
        <ul className="std-list" aria-label="Servers this run changes">
          {list.map((s) => (
            <li key={s.id}>
              <span className="strong">{s.name}</span> <span className="faint">{s.environment.name}</span>
            </li>
          ))}
        </ul>
        {mustTick && (
          <label className="check">
            <input type="checkbox" id="std-tick" checked={tick} onChange={(e) => setTick(e.target.checked)} /> I checked the list. {prot.join(' and ')}{' '}
            {prot.length === 1 ? 'is a protected environment' : 'are protected environments'}.
          </label>
        )}
      </Dialog>
    )
  }

  let panel = null
  if (std && srv && sel) {
    panel = (
      <CellPanel
        projectId={projectId}
        std={std}
        srv={srv}
        c={sel}
        days={grid.stale_after_days}
        busy={busy || blocked([srv.id])}
        problem={shownProblem}
        admin={admin}
        servers={grid.servers}
        onChanged={() => setAttempt((n) => n + 1)}
        onCheck={() => void start({ task: std.task_id, servers: [srv.id], dry: true, confirm: false, back: here })}
        onBring={() => openBring(`${std.task_id}/${srv.id}/bring`)}
      />
    )
  } else {
    panel = (
      <StandardPanel
        projectId={projectId}
        std={shownStd}
        eligibleCount={list.length}
        admin={admin}
        servers={shownStd.server_ids.map(serverOf).filter((s): s is StandardServer => s !== null)}
        busy={busy || blocked(shownStd.server_ids)}
        bringBlocked={busy || blocked(bringIds)}
        problem={std ? shownProblem : null}
        onCheck={() => void start({ task: shownStd.task_id, servers: shownStd.server_ids, dry: true, confirm: false, back: `/${shownStd.task_id}` })}
        onBring={() => openBring(`${shownStd.task_id}/bring`)}
      />
    )
  }

  const filter = (
    <div className="toolbar">
      <label className="check">
        <input type="checkbox" id="std-review" checked={onlyReview} onChange={(e) => setOnlyReview(e.target.checked)} /> Needs review (any standard)
      </label>
      <label className="std-pick-row">
        <span>Standard</span>
        <select id="std-pick" value={phoneId} onChange={(e) => setPhoneCol(Number(e.target.value))}>
          {grid.standards.map((s) => (
            <option key={s.task_id} value={s.task_id}>
              {s.name}
            </option>
          ))}
        </select>
      </label>
    </div>
  )

  let body
  if (grid.servers.length === 0)
    body = <Empty>No server matches the pinned groups of any standard. Add servers to those groups, or pin the standards to a group that has servers.</Empty>
  else if (rows.length === 0) body = <Empty>No checks need review in this grid. Open individual reports for exceptions and untested controls.</Empty>
  else
    body = (
      <div className="table-wrap">
        <table className="std-grid calm">
          <thead>
            <tr>
              <th scope="col">Server</th>
              {grid.standards.map((s) => (
                <th scope="col" key={s.task_id} className={col(s)}>
                  <button className="std-h" type="button" aria-current={std?.task_id === s.task_id && !sel ? 'true' : undefined} onClick={() => navigate(standardsPath(projectId, `/${s.task_id}`))}>
                    {s.name}
                  </button>
                </th>
              ))}
            </tr>
          </thead>
          <tbody>
            {rows.map((r) => (
              <tr key={r.id}>
                <th scope="row">
                  <span className="strong">{r.name}</span> <span className="faint">{r.environment.name}</span>
                </th>
                {grid.standards.map((s) => {
                  const c = cellOf(s.task_id, r.id)
                  return (
                    <td key={s.task_id} className={col(s)}>
                      {c ? (
                        <button
                          className={sel === c ? 'std-cell sel' : 'std-cell'}
                          type="button"
                          aria-label={cellLabel(s.name, r.name, c)}
                          aria-current={sel === c ? 'true' : undefined}
                          onClick={() => navigate(standardsPath(projectId, `/${s.task_id}/${r.id}`))}
                        >
                          <i className={`mark ${stateMark[c.state]}`} aria-hidden="true" />
                          {stateWord[c.state]}
                          {c.state === 'differs' && <span className="n"> {c.changes}</span>}
                          {c.stale && <span className="std-old"> Old check</span>}
                        </button>
                      ) : (
                        <span className="std-na">
                          <span className="vh">Does not apply</span>
                        </span>
                      )}
                    </td>
                  )
                })}
              </tr>
            ))}
          </tbody>
        </table>
      </div>
    )

  return (
    <>
      {head}
      <div className="with-panel">
        <section className="card" aria-label="Standards and servers">
          {filter}
          {body}
          <p className="std-honest meta">“Meets” describes the last task result, not full compliance. Open the run for exceptions and untested checks.</p>
        </section>
        <aside className={std ? 'rail' : 'rail auto'} aria-label={sel ? 'The selected check' : 'The selected standard'}>
          {panel}
        </aside>
      </div>
      {dialog}
    </>
  )
}
