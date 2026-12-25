import { useEffect, useState } from 'react'
import { asApiError } from '../api/client.ts'
import type { ProjectCalls } from '../api/project-calls.ts'
import type { ApprovalReview, RunApproval, Task, TaskSchedule } from '../api/types.ts'
import { ActionIcon } from '../app/icons.tsx'
import { at } from '../app/time.ts'
import { Dialog } from '../servers/parts.tsx'
import { next } from '../tasks/cron.ts'
import { ValuesList } from '../tasks/facts.tsx'
import { twoPeople, type EnvGroup } from '../tasks/facts-words.ts'
import { ownZone, zoneShort } from '../tasks/schedule-words.ts'
import { when } from '../tasks/words.ts'
import { ReviewBody } from './Review.tsx'
import { changedSince, shortCommit } from './words.ts'
import { type ReviewAnswer, title, firstName } from './approvalLabels.ts'

type DecisionProps = {
  a: RunApproval
  busy: boolean
  note: string
  setNote: (s: string) => void
  onClose: () => void
  onConfirm: () => void
  task: Task | null
  groups: EnvGroup[]
}

/**
 * ApproveDialog: what is approved, server by server, with the line saying the run is recorded as the requester's, and for a schedule its next three
 * starts. It opens the request's review first (docs/api-execution.md, 8.1): approve sends that review's token, and is not offered until it is loaded; an
 * unknown part must be accepted.
 */
export function ApproveDialog({
  a,
  busy,
  note,
  setNote,
  onClose,
  onApprove,
  onRefuse,
  calls,
  mine,
  task,
  groups,
  schedule: s,
}: Omit<DecisionProps, 'onConfirm'> & {
  schedule: TaskSchedule | null
  onRefuse: () => void
  onApprove: (review: ReviewAnswer) => void
  calls: ProjectCalls
  mine: boolean
}) {
  const [now] = useState(() => Date.now())
  const [review, setReview] = useState<ApprovalReview | null>(null)
  const [reviewError, setReviewError] = useState('')
  const [accept, setAccept] = useState(false)
  useEffect(() => {
    const ctl = new AbortController()
    calls.approvalReview(a.id, { signal: ctl.signal }).then(
      (rv) => {
        if (!ctl.signal.aborted) setReview(rv)
      },
      (err: unknown) => {
        if (!ctl.signal.aborted) setReviewError(asApiError(err).message)
      },
    )
    return () => ctl.abort()
  }, [calls, a.id])
  const changed = changedSince(a)
  const asker = a.requester_name
  const unknown = review?.unknown ?? []
  const ready = review !== null && review.actual.binding_matches_candidate === true && (unknown.length === 0 || accept)
  const confirm = () => {
    if (review && ready) onApprove({ token: review.review_token, acceptUnknown: accept })
  }
  let starts: number[] = []
  if (s) {
    try {
      starts = next(s.cron_expr, s.time_zone, now, 3)
    } catch {
      starts = []
    }
  }
  return (
    <Dialog
      title={a.kind === 'schedule' ? `Approve the schedule ${a.schedule_name}?` : `Approve and start ${a.task_name}?`}
      sub={
        a.kind === 'schedule'
          ? `${asker} asked ${when(a.created_at)}. It then starts on its own at every start time, as ${s?.run_as_name || 'the person who made it'}, until someone changes it.`
          : `${asker} asked ${when(a.created_at)}. It starts now, recorded as started by ${asker}; you are recorded as the approver.`
      }
      onClose={onClose}
      onSubmit={changed ? undefined : confirm}
      foot={
        <>
          <button className="btn" type="button" onClick={onClose} disabled={busy}>
            Cancel
          </button>
          {changed ? (
            <button className="btn danger" type="button" onClick={onRefuse}>
              <ActionIcon name="stop" />
              {mine ? 'Withdraw instead' : 'Refuse instead'}
            </button>
          ) : (
            <button className="btn primary" type="submit" disabled={busy || !ready}>
              {busy ? 'Working…' : a.kind === 'schedule' ? 'Approve' : 'Approve and start'}
            </button>
          )}
        </>
      }
    >
      {changed && (
        <p className="notice">
          {a.task_name} changed since {firstName(asker)} asked: it is at version {a.current_task_version} now, and the request is for version {a.task_version}. It cannot
          be approved; refuse it, and {firstName(asker)} can ask again.
        </p>
      )}
      <div className="cf-list">
        {groups.map((g, i) => (
          <div key={g.env?.id ?? `n${i}`}>
            <h3 className={twoPeople(g.env) ? 'prod' : ''}>
              {g.env?.name ?? 'Other servers'} <span className="count">({g.names.length})</span>
            </h3>
            <ul>
              {g.names.map((n) => (
                <li key={n}>
                  <b className="strong">{n}</b>
                </li>
              ))}
            </ul>
          </div>
        ))}
      </div>
      <dl className="facts cf-facts">
        <dt>Task</dt>
        <dd>
          {a.task_name}, version {a.task_version}
        </dd>
        <dt>Values</dt>
        <dd>
          <ValuesList fields={task?.fields ?? null} values={a.values ?? {}} />
        </dd>
        <dt>Options</dt>
        <dd>
          {a.dry_run ? 'Dry run' : 'Real run'}
          {a.show_diff ? ', shows changes' : ''}
        </dd>
      </dl>
      {starts.length > 0 && s && (
        <div className="preview">
          <h3>Its next three starts</h3>
          <ul className="starts">
            {starts.map((x) => (
              <li key={x}>
                {at(x)}
                {s.time_zone !== ownZone() && (
                  <span className="alt">
                    {' '}
                    {at(x, s.time_zone)} {zoneShort(s.time_zone, x)}
                  </span>
                )}
              </li>
            ))}
          </ul>
        </div>
      )}
      <div className="preview" aria-label="Review">
        <h3>Review</h3>
        {review === null ? (
          reviewError ? (
            <p className="notice" role="alert">
              {reviewError}
            </p>
          ) : (
            <p className="muted">Opening the review…</p>
          )
        ) : (
          <ReviewBody review={review} mine={mine} accept={accept} onAccept={setAccept} />
        )}
      </div>
      <p className="help">
        {a.commit ? `mangest had commit ${shortCommit(a.commit)} when this was asked for. ` : ''}
        What the playbook does is checked where the repository lives, not here.
      </p>
      <div className="field">
        <label htmlFor="ap-note">
          Note for {firstName(asker)} <span className="faint">(optional)</span>
        </label>
        <textarea id="ap-note" rows={2} maxLength={500} value={note} onChange={(e) => setNote(e.target.value)} />
      </div>
    </Dialog>
  )
}

/** RevokeDialog: an admin withdraws an approval, with a reason; runs already started keep running (docs/api-execution.md, 8.3). */
export function RevokeDialog({ a, busy, note, setNote, onClose, onConfirm }: DecisionProps) {
  const empty = note.trim() === ''
  return (
    <Dialog
      small
      title={`Revoke the approval of ${title(a)}?`}
      sub={
        a.kind === 'schedule'
          ? 'The schedule stops starting and is held until someone asks for a fresh review. A run already started keeps running; cancel it from its page if it must stop.'
          : 'Nothing new starts under it. A run already started keeps running; cancel it from its page if it must stop.'
      }
      onClose={onClose}
      onSubmit={empty ? undefined : onConfirm}
      foot={
        <>
          <button className="btn" type="button" onClick={onClose} disabled={busy}>
            Cancel
          </button>
          <button className="btn danger-primary" type="submit" disabled={busy || empty}>
            {busy ? 'Working…' : 'Revoke'}
          </button>
        </>
      }
    >
      <div className="field">
        <label htmlFor="rv-note">Why (required)</label>
        <textarea id="rv-note" rows={3} maxLength={500} value={note} onChange={(e) => setNote(e.target.value)} />
      </div>
    </Dialog>
  )
}

export function RefuseDialog({ a, busy, note, setNote, onClose, onConfirm }: DecisionProps) {
  return (
    <Dialog
      small
      title={`Refuse ${a.requester_name}'s request?`}
      sub={`${title(a)} on ${a.server_names.join(', ')}. Nothing runs.`}
      onClose={onClose}
      onSubmit={onConfirm}
      foot={
        <>
          <button className="btn" type="button" onClick={onClose} disabled={busy}>
            Cancel
          </button>
          <button className="btn danger-primary" type="submit" disabled={busy}>
            {busy ? 'Working…' : 'Refuse'}
          </button>
        </>
      }
    >
      <div className="field">
        <label htmlFor="rf-note">
          Why <span className="faint">({firstName(a.requester_name)} sees this)</span>
        </label>
        <textarea id="rf-note" rows={3} maxLength={500} placeholder="Not during office hours. Ask again after 18:00." value={note} onChange={(e) => setNote(e.target.value)} />
      </div>
    </Dialog>
  )
}

export function WithdrawDialog({ a, busy, onClose, onConfirm }: DecisionProps) {
  return (
    <Dialog
      small
      title="Withdraw your request?"
      sub={`${title(a)}. Nothing runs, and nobody can approve it after this.`}
      onClose={onClose}
      onSubmit={onConfirm}
      foot={
        <>
          <button className="btn" type="button" onClick={onClose} disabled={busy}>
            Keep waiting
          </button>
          <button className="btn danger-primary" type="submit" disabled={busy}>
            {busy ? 'Working…' : 'Withdraw'}
          </button>
        </>
      }
    >
      <p className="muted">{a.kind === 'run' ? 'You can start the run again from the task.' : 'The schedule waits until you save it again or turn it on.'}</p>
    </Dialog>
  )
}
