// The Approvals page: requests for a second person, with
// Waiting and Decided tabs and their counts, and the chosen request's
// details in the rail on the right. Approve and refuse show only to a person
// who may decide the request now (may_decide); the asker sees their own as
// "Yours" and may withdraw it. A chosen request and an open dialog have
// their own address: …/approvals/7, …/approvals/7/approve, …/7/refuse,
// …/7/withdraw; a request just made from the run page opens at
// …/approvals/10/sent (…/sent/again when it already existed).

import { useCallback, useMemo, useState } from 'react'
import { Link } from 'react-router'
import { asApiError } from '../api/client.ts'
import { projectCalls } from '../api/project-calls.ts'
import type { ReviewQueueItem, RunApproval } from '../api/types.ts'
import { useClient } from '../app/client-context.ts'
import { useFrameData } from '../app/frame-data.ts'
import { ActionIcon } from '../app/icons.tsx'
import { listWords } from '../app/panel-words.ts'
import { pickRow, usePicked } from '../app/picked.ts'
import { left } from '../app/time.ts'
import { Dialog, IconButton, Problem, Toast } from '../servers/parts.tsx'
import { ListFailed, ListLoading } from '../tasks/facts.tsx'
import { byEnv, twoPeople } from '../tasks/facts-words.ts'
import { tasksPath, when } from '../tasks/words.ts'
import { changedSince } from './words.ts'
import { outcome, type Verb, type ReviewAnswer, title } from './approvalLabels.ts'
import { State } from './State.tsx'
import { HeldList } from './HeldList.tsx'
import { ApprovalPanel } from './ApprovalPanel.tsx'
import { ApproveDialog, RevokeDialog, RefuseDialog, WithdrawDialog } from './DecisionDialogs.tsx'
import { useApprovalsData } from './useApprovalsData.ts'

export type ApprovalsTab = 'waiting' | 'decided' | 'held'

export function ApprovalsPage({ projectId }: { projectId: number }) {
  const client = useClient()
  const { me, current } = useFrameData()
  const isAdmin = me.projects.find((p) => p.id === projectId)?.role === 'admin'
  const calls = useMemo(() => projectCalls(client, projectId), [client, projectId])
  const blocked = (a: RunApproval) => a.kind === 'run' && (current.project?.id !== projectId || current.status !== 'ready' || !!current.project.emergency_stop)
  const nav = usePicked(`/projects/${projectId}/approvals`)
  const { list, setList, loadError, setAttempt, servers, envs, tasks, schedules, queue, now } = useApprovalsData(calls)
  const [note, setNote] = useState('')
  const [busy, setBusy] = useState(false)
  const [problem, setProblem] = useState('')
  const [toast, setToast] = useState('')
  const clearToast = useCallback(() => setToast(''), [])

  const [r0, r1, r2] = nav.rest
  const sel = nav.id !== null && list ? (list.find((a) => a.id === nav.id) ?? null) : null
  const tab: ApprovalsTab = sel ? (sel.status === 'pending' ? 'waiting' : 'decided') : r0 === 'decided' ? 'decided' : r0 === 'held' ? 'held' : 'waiting'
  const waiting = (list ?? []).filter((a) => a.status === 'pending')
  const decided = (list ?? []).filter((a) => a.status !== 'pending')
  const held = queue.filter((i) => i.kind === 'held_schedule')
  const shownList = tab === 'waiting' ? waiting : tab === 'decided' ? decided : []
  const shown = sel && shownList.includes(sel) ? sel : (shownList[0] ?? null)
  const mine = (a: RunApproval) => a.requested_by === me.user.id
  const taskOf = (a: RunApproval) => tasks.find((t) => t.id === a.task_id) ?? null
  const groupsOf = (a: RunApproval) => byEnv(a.server_ids, servers, envs, a.server_names)
  const guardedEnvs = (a: RunApproval) => {
    const names = groupsOf(a)
      .filter((g) => twoPeople(g.env))
      .map((g) => g.env!.name)
    return names.length ? names.join(', ') : 'these servers'
  }
  const twoPersonEnvs = envs.filter((e) => e.protected && e.require_approval).map((e) => e.name)

  const sentence = r1 === 'sent' && sel
  const head = (
    <>
      <div className="title-row">
        <div>
          <h1>Approvals</h1>
          <p className="sub">
            A run on servers in {twoPersonEnvs.length ? twoPersonEnvs.join(' and ') : 'an environment that needs two people'}, a dry run too, waits here until a second
            person approves it. A request expires 24 hours after it is made.
          </p>
        </div>
      </div>
      {sentence && (
        <p className="notice health-warn" role="status">
          {r2 === 'again'
            ? 'You had already asked for this run, so no second request was made. It is below.'
            : `${guardedEnvs(sel)} needs a second person, so the run has not started. Your request is below; a project admin, or an operator who may run there, can approve it.`}
        </p>
      )}
      <div className="tabs" role="tablist" aria-label="Approvals">
        <Link role="tab" to={`/projects/${projectId}/approvals`} aria-selected={tab === 'waiting'}>
          Waiting
          {list && <span className="n">{waiting.length}</span>}
        </Link>
        <Link role="tab" to={`/projects/${projectId}/approvals/decided`} aria-selected={tab === 'decided'}>
          Decided
          {list && <span className="n">{decided.length}</span>}
        </Link>
        {(held.length > 0 || tab === 'held') && (
          <Link role="tab" to={`/projects/${projectId}/approvals/held`} aria-selected={tab === 'held'}>
            Held
            <span className="n">{held.length}</span>
          </Link>
        )}
      </div>
    </>
  )

  if (list === null)
    return (
      <>
        {head}
        <section className="card">{loadError ? <ListFailed what="the requests" error={loadError} onRetry={() => setAttempt((n) => n + 1)} /> : <ListLoading what="requests" />}</section>
      </>
    )

  const swap = (u: RunApproval) => setList((prev) => (prev ?? []).map((x) => (x.id === u.id ? u : x)))
  const open = (a: RunApproval, verb: Verb) => {
    setNote('')
    setProblem('')
    nav.open(`${a.id}/${verb}`)
  }
  const decide = async (a: RunApproval, verb: Verb, review?: ReviewAnswer) => {
    if (busy || (verb === 'approve' && blocked(a))) return
    setBusy(true)
    setProblem('')
    try {
      if (verb === 'approve') {
        // docs/api-execution.md, 8.2: only with the token of the review this person opened.
        if (!review) throw new Error('Open the review first, then approve.')
        const out = await calls.approveRun(a.id, review, note.trim())
        swap(out.approval)
        setToast(
          a.kind === 'run' && out.run
            ? `Approved. Run #${out.run.id} started, recorded as started by ${a.requester_name}.`
            : `Approved. ${a.schedule_name || a.task_name} starts on its own from its next start time.`,
        )
      } else if (verb === 'revoke') {
        const out = await calls.revokeApproval(a.id, note.trim())
        swap(out.approval)
        const started = out.started_runs.map((r) => `#${r.run_id}`)
        setToast(
          started.length
            ? `Revoked. Nothing new starts under it. Run ${listWords(started)} had already started and keeps running; cancel it from its page if it must stop.`
            : 'Revoked. Nothing new starts under it; someone has to ask for a fresh review.',
        )
      } else {
        swap(await calls.rejectApproval(a.id, note.trim()))
        setToast(verb === 'withdraw' ? 'Withdrawn. Nothing ran.' : `Refused. ${a.requester_name} sees it, with your note, in Approvals.`)
      }
      nav.done(String(a.id))
    } catch (err) {
      const e = asApiError(err)
      // A stale review is never sent again by itself: the person looks again.
      setProblem(e.code === 'review_stale' ? 'What you reviewed changed, or your review is too old. Open the request again, look at it, then decide.' : e.message)
      nav.done(String(a.id))
    } finally {
      setBusy(false)
    }
  }

  // docs/api-execution.md, 8.5: an admin asks for a fresh request for a held schedule; it then waits under Waiting like any other.
  const ask = async (i: ReviewQueueItem) => {
    if (busy || i.schedule_id === null) return
    setBusy(true)
    setProblem('')
    try {
      await calls.requestScheduleReview(i.schedule_id)
      setToast(`Asked for a fresh review of ${i.task_name}. The request waits under Waiting for someone who may approve it.`)
      setAttempt((n) => n + 1)
    } catch (err) {
      setProblem(asApiError(err).message)
    } finally {
      setBusy(false)
    }
  }

  let dialog = null
  if (sel && (r1 === 'approve' || r1 === 'refuse' || r1 === 'withdraw' || r1 === 'revoke')) {
    const props = { a: sel, busy, note, setNote, onClose: nav.close, task: taskOf(sel), groups: groupsOf(sel) }
    const info = (heading: string, body: string) => (
      <Dialog small title={heading} onClose={nav.close} foot={<button className="btn" type="button" onClick={nav.close}>Close</button>}>
        <p>{body}</p>
      </Dialog>
    )
    if (r1 === 'revoke')
      dialog =
        sel.status !== 'approved'
          ? info('This approval cannot be revoked', 'Only an approved request can be revoked. A waiting one is refused instead.')
          : !isAdmin
            ? info('You cannot revoke this approval', 'Only a project admin can revoke an approval.')
            : <RevokeDialog {...props} onConfirm={() => void decide(sel, 'revoke')} />
    else if (sel.status !== 'pending') dialog = info('This request is no longer waiting', 'Someone decided it, or it expired. Its outcome is under Decided.')
    else if (r1 === 'withdraw' || (r1 === 'refuse' && mine(sel)))
      dialog = mine(sel) ? <WithdrawDialog {...props} onConfirm={() => void decide(sel, 'withdraw')} /> : info('You cannot withdraw this request', 'Only the person who asked for it can withdraw it.')
    else if (!sel.may_decide)
      dialog = info(
        r1 === 'approve' ? 'You cannot approve this request' : 'You cannot refuse this request',
        mine(sel)
          ? 'It is your own request; someone else must approve it.'
          : 'Only project admins, and operators who may run on these servers, decide it, and not the person who asked or who saved the task version it is for.',
      )
    else if (r1 === 'refuse') dialog = <RefuseDialog {...props} onConfirm={() => void decide(sel, 'refuse')} />
    else if (blocked(sel)) dialog = current.project?.emergency_stop
      ? info('You cannot approve while emergency stop is on', 'Release the emergency stop before accepting a run.')
      : info('Run approval unavailable', 'Wait for the emergency stop check to finish or retry it.')
    else
      dialog = (
        <ApproveDialog
          {...props}
          mine={mine(sel)}
          calls={calls}
          schedule={sel.schedule_id !== null ? (schedules.get(sel.schedule_id) ?? null) : null}
          onRefuse={() => nav.done(`${sel.id}/${mine(sel) ? 'withdraw' : 'refuse'}`)}
          onApprove={(review) => void decide(sel, 'approve', review)}
        />
      )
  }

  return (
    <>
      {head}
      <Problem message={problem} />
      {tab === 'held' ? (
        <HeldList items={held} isAdmin={isAdmin} busy={busy} onAsk={(i) => void ask(i)} />
      ) : shownList.length === 0 ? (
        <section className="card" aria-label={tab === 'waiting' ? 'Waiting requests' : 'Decided requests'}>
          <p className="empty">
            {tab === 'waiting'
              ? 'Nothing is waiting. When a run needs a second person, the request shows here and its count shows in the menu.'
              : 'No request has been decided yet.'}
          </p>
        </section>
      ) : (
        <div className="with-panel">
          <section className="card" aria-label={tab === 'waiting' ? 'Waiting requests' : 'Decided requests'}>
            <div className="table-wrap">
              <table className="stack-sm calm">
                <thead>
                  <tr>
                    <th>Request</th>
                    <th>Servers</th>
                    <th>Asked by</th>
                    <th>{tab === 'waiting' ? 'Expires' : 'Outcome'}</th>
                    <th className="act">
                      <span className="vh">Actions</span>
                    </th>
                  </tr>
                </thead>
                <tbody>
                  {shownList.map((a) => {
                    const changed = a.status === 'pending' && changedSince(a)
                    const soon = Date.parse(a.expires_at) - now < 3 * 3600e3
                    return (
                      <tr key={a.id} {...pickRow(`Show request ${a.id}, ${title(a)}`, a === sel, () => nav.pick(a.id))}>
                        <td className="k1">
                          <span className="strong">{a.task_name}</span>
                          {a.status === 'pending' && mine(a) && <span className="tagq">Yours</span>}
                          {a.dry_run && <span className="tagq">Dry run</span>}
                          {a.role === 'candidate' && <span className="tagq">Newer content</span>}
                          {a.kind === 'schedule' && <span className="sub2">Schedule: {a.schedule_name}</span>}
                          {changed && (
                            <span className="row-state">
                              <State word="Task changed since" tone="warning" />
                            </span>
                          )}
                        </td>
                        <td className="l2">
                          {groupsOf(a).map((g, i) => (
                            <span key={g.env?.id ?? `n${i}`}>
                              {i > 0 && '; '}
                              {g.names.join(', ')} {g.env && <span className="faint">{g.env.name}</span>}
                            </span>
                          ))}
                        </td>
                        <td className="l2">
                          <span className="nowrap">{a.requester_name}</span>
                          <span className="sub2 nowrap">{when(a.created_at)}</span>
                        </td>
                        <td className="k2 nowrap">
                          {a.status === 'pending' ? (
                            soon ? (
                              <State word={`${left(a.expires_at, now)} left`} tone="warning" />
                            ) : (
                              <span className="muted">{left(a.expires_at, now)} left</span>
                            )
                          ) : (
                            <State {...outcome[a.status]} />
                          )}
                        </td>
                        <td className="act">
                          {a.status === 'pending' && mine(a) && a.may_decide && !changed && (
                            <IconButton icon="check" label={`Approve your own request for ${title(a)} as a self-review`} disabled={busy || blocked(a)} onClick={() => open(a, 'approve')} />
                          )}
                          {a.status === 'pending' && mine(a) && (
                            <IconButton icon="undo" label={`Withdraw your request for ${title(a)}`} disabled={busy} onClick={() => open(a, 'withdraw')} />
                          )}
                          {a.status === 'pending' && !mine(a) && a.may_decide && (
                            <>
                              {changed ? (
                                <span className="ib-gap" aria-hidden="true" />
                              ) : (
                                <IconButton
                                  icon="check"
                                  label={a.kind === 'schedule' ? `Approve the schedule ${a.schedule_name}` : `Approve and start ${a.task_name}`}
                                  disabled={busy || blocked(a)}
                                  onClick={() => open(a, 'approve')}
                                />
                              )}
                              <IconButton icon="stop" label={`Refuse ${a.requester_name}'s request for ${title(a)}`} disabled={busy} onClick={() => open(a, 'refuse')} />
                            </>
                          )}
                          {mine(a) && a.kind === 'run' && (a.status === 'rejected' || a.status === 'expired') && (
                            <Link className="ib" to={tasksPath(projectId, a.task_id, '/run')} title={`Start ${a.task_name} again`} aria-label={`Start ${a.task_name} again`} onClick={(e) => e.stopPropagation()}>
                              <ActionIcon name="run" />
                            </Link>
                          )}
                        </td>
                      </tr>
                    )
                  })}
                </tbody>
              </table>
            </div>
          </section>
          {shown && (
            <aside className={sel ? 'rail' : 'rail auto'} aria-label="The selected request">
              <ApprovalPanel
                key={shown.id}
                a={shown}
                mine={mine(shown)}
                approvalBlocked={blocked(shown)}
                busy={busy}
                projectId={projectId}
                task={taskOf(shown)}
                groups={groupsOf(shown)}
                envWords={guardedEnvs(shown)}
                isAdmin={isAdmin}
                schedule={shown.schedule_id !== null ? (schedules.get(shown.schedule_id) ?? null) : null}
                onDecide={(verb) => open(shown, verb)}
              />
            </aside>
          )}
        </div>
      )}
      {dialog}
      {toast && <Toast message={toast} onDone={clearToast} />}
    </>
  )
}
