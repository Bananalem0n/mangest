import { Link } from 'react-router'
import type { RunApproval, Task, TaskSchedule } from '../api/types.ts'
import { Pair, Pairs, Panel, type Main, type Needs, type Tone } from '../app/panel.tsx'
import { listWords } from '../app/panel-words.ts'
import { left } from '../app/time.ts'
import { runPath } from '../run/words.ts'
import { EnvList, ValuesList } from '../tasks/facts.tsx'
import type { EnvGroup } from '../tasks/facts-words.ts'
import { repeatWords } from '../tasks/repeat.ts'
import { zoneShort } from '../tasks/schedule-words.ts'
import { tasksPath, when } from '../tasks/words.ts'
import { changedSince, shortCommit } from './words.ts'
import { outcome, type Verb, title, firstName } from './approvalLabels.ts'
import { State } from './State.tsx'

/** approvalMessage says where a request stands and what this person can do about it, in plain words, with D11's and D12's. */
export function ApprovalPanel({
  a,
  mine,
  approvalBlocked,
  busy,
  projectId,
  task,
  groups,
  envWords,
  isAdmin,
  schedule: sch,
  onDecide,
}: {
  a: RunApproval
  mine: boolean
  approvalBlocked: boolean
  busy: boolean
  projectId: number
  task: Task | null
  groups: EnvGroup[]
  envWords: string
  isAdmin: boolean
  schedule: TaskSchedule | null
  onDecide: (verb: Verb) => void
}) {
  const changed = a.status === 'pending' && changedSince(a)
  // An own request is decided only as a self-review, where every environment allows one (docs/api-execution.md, 19).
  const decides = a.status === 'pending' && a.may_decide
  const selfReview = decides && mine
  const asker = firstName(a.requester_name)
  const status =
    a.status !== 'pending'
      ? { word: outcome[a.status].word, tone: outcome[a.status].tone as Tone }
      : changed
        ? { word: 'Task changed since', tone: 'warning' as const }
        : decides
          ? { word: 'Waiting for you', tone: 'warning' as const }
          : { word: 'Waiting', tone: 'neutral' as const }
  const again: Main | null =
    mine && a.kind === 'run' && (a.status === 'rejected' || a.status === 'expired')
      ? { icon: 'run', text: 'Start it again', label: `Start ${a.task_name} again`, to: tasksPath(projectId, a.task_id, '/run') }
      : null
  let needs: Needs | null = null
  if (changed)
    needs = {
      tone: 'warning',
      text: `${a.task_name} changed since ${asker} asked: it is at version ${a.current_task_version} now, and the request is for version ${a.task_version ?? 'an older one'}. It cannot be approved; ${mine ? 'withdraw it and start the run again' : `refuse it, and ${asker} can ask again`}.`,
    }
  else if (a.status === 'rejected')
    needs = {
      tone: 'negative',
      text: `Refused by ${a.decider_name || 'a second person'}${a.note ? `: “${a.note}”` : '.'} ${mine ? (a.kind === 'run' ? 'Change what you asked for and start the run again.' : 'Change the schedule and save it to ask again.') : ''}`.trim(),
      action: again,
    }
  else if (a.status === 'expired')
    needs = {
      tone: 'warning',
      text: `Nobody decided within 24 hours, so it expired and nothing ran. ${mine ? (a.kind === 'run' ? 'Start the run again to ask again.' : 'Turn the schedule on again to ask again.') : ''}`.trim(),
      action: again,
    }
  // A candidate waits beside the revision in force, which keeps running (docs/api-execution.md, 6.2; owner ruling 4C): nothing adopts it by itself.
  const dry =
    (a.dry_run ? ' A dry run: on these servers every run needs a second person, a dry run too.' : '') +
    (a.role === 'candidate' ? ' The approved revision keeps running until this newer content is approved.' : '')
  const lead = a.kind === 'schedule' ? `Request #${a.id}: approve a schedule of ${a.task_name}, once for all its starts.` : `Request #${a.id}: run ${a.task_name} once.`
  // eligible_approvers (8.4): mangest never loosens the rule to unblock a request nobody may approve.
  const nobody =
    a.status === 'pending' && a.eligible_approvers === 0
      ? ' Nobody who may approve it is left. mangest does not loosen the rule; a project admin can give someone the right.'
      : ''
  const selfWords = a.independent === false ? ' as a self-review, not a second person’s approval' : ''
  const line =
    a.status === 'pending' && !changed
      ? selfReview
        ? `Your own request. Its environments allow a self-review: you may approve it yourself, and it is recorded as a self-review, not a second person’s approval. It expires ${when(a.expires_at)}.${dry}${nobody}`
        : mine
          ? `Waiting for a second person. You cannot approve your own request; a project admin, or an operator who may run on ${envWords}, can. It expires ${when(a.expires_at)}.${dry}${nobody}`
          : !a.may_decide
            ? `Waiting for a second person. Only project admins, and operators who may run on ${envWords}, approve, and not the person who saved the task version it is for${a.kind === 'schedule' ? ', nor anyone who changed a server, login, credential or host key it runs with since it was last approved' : ''}. It expires ${when(a.expires_at)}.${dry}${nobody}`
            : `${asker} asked ${when(a.created_at)}. It expires in ${left(a.expires_at)}.${dry}`
      : a.status === 'approved'
        ? `Approved by ${a.decider_name || 'a second person'}${selfWords}${a.decided_at ? `, ${when(a.decided_at)}` : ''}. ${a.kind === 'run' ? `It started ${a.run_id ? `run #${a.run_id}` : 'the run'}, recorded as started by ${a.requester_name}.` : 'The schedule starts on its own from then on.'}`
        : a.status === 'revoked'
          ? `Revoked by ${a.revoker_name || 'an admin'}${a.revoked_at ? `, ${when(a.revoked_at)}` : ''}${a.revoke_note ? `: “${a.revoke_note}”` : '.'} Nothing new starts under it; someone has to ask for a fresh review.`
          : a.status === 'cancelled'
            ? `${mine ? 'You' : a.requester_name} withdrew this request. Nothing ran.`
            : lead
  const names = groups.flatMap((g) => g.names)
  return (
    <Panel
      kind="approval"
      id={a.id}
      name={title(a)}
      status={status}
      line={line}
      needs={needs}
      main={
        decides && !changed && !approvalBlocked
          ? selfReview
            ? { icon: 'check', text: 'Approve as a self-review', label: `Approve your own request for ${a.task_name} as a self-review`, onClick: () => onDecide('approve'), busy }
            : { icon: 'check', text: a.kind === 'run' ? 'Approve and start' : 'Approve', label: `${a.kind === 'run' ? 'Approve and start' : 'Approve'} ${a.task_name}`, onClick: () => onDecide('approve'), busy }
          : again && !needs?.action
            ? again
            : null
      }
      icons={[{ icon: 'file', label: `Open ${a.task_name}`, to: tasksPath(projectId, a.task_id) }]}
      danger={
        mine && a.status === 'pending'
          ? { icon: 'undo', label: `Withdraw your request for ${a.task_name}`, onClick: () => onDecide('withdraw'), busy }
          : decides
            ? { icon: 'stop', label: `Refuse ${a.requester_name}'s request for ${a.task_name}`, onClick: () => onDecide('refuse'), busy }
            : isAdmin && a.status === 'approved'
              ? { icon: 'stop', label: `Revoke the approval of ${a.task_name}`, onClick: () => onDecide('revoke'), busy }
              : null
      }
      groups={[
        {
          id: 'req',
          title: 'What would run',
          open: decides,
          summary: `${a.task_name}${a.task_version !== null ? ` version ${a.task_version}` : ''}${names.length ? ` on ${listWords(names)}` : ''}; ${a.dry_run ? 'a dry run' : 'a real run'}${a.show_diff ? ', shows changes' : ''}${a.commit ? `; commit ${shortCommit(a.commit)}` : ''}`,
          body: (
            <Pairs>
              <Pair label="Task" wide sub={changed ? <State word={`now version ${a.current_task_version}`} tone="warning" /> : undefined}>
                <Link className="ulink" to={tasksPath(projectId, a.task_id)}>
                  {a.task_name}
                </Link>
                {a.task_version !== null && `, version ${a.task_version}`}
              </Pair>
              {a.kind === 'schedule' && sch && (
                <>
                  <Pair label="Repeats" wide>
                    {repeatWords(sch.cron_expr) ?? <code>{sch.cron_expr}</code>} <span className="faint">{zoneShort(sch.time_zone)}</span>
                  </Pair>
                  <Pair label="Runs as">{sch.run_as_name || <span className="muted">Nobody: the account is gone</span>}</Pair>
                </>
              )}
              <Pair label="Servers" wide>
                <EnvList groups={groups} />
              </Pair>
              <Pair label="Values" wide>
                <ValuesList fields={task?.fields ?? null} values={a.values ?? {}} />
              </Pair>
              <Pair label="Options">
                {a.dry_run ? 'Dry run' : 'Real run'}
                {a.show_diff ? ', shows changes' : ''}
              </Pair>
              {a.commit && (
                <Pair label="Commit">
                  <span className="mono">{shortCommit(a.commit)}</span>
                </Pair>
              )}
            </Pairs>
          ),
        },
        {
          id: 'people',
          title: 'Who and when',
          summary: `Asked by ${a.requester_name}, ${when(a.created_at)}${a.status === 'pending' ? `; expires in ${left(a.expires_at)}` : ''}${a.decided_at && a.status !== 'expired' && a.status !== 'cancelled' ? `; decided by ${a.decider_name}` : ''}`,
          body: (
            <Pairs>
              <Pair label="Asked by" sub={when(a.created_at)}>
                {a.requester_name}
              </Pair>
              {(a.status === 'pending' || a.status === 'expired') && (
                <Pair label={a.status === 'expired' ? 'Expired' : 'Expires'} sub={a.status === 'pending' ? `${left(a.expires_at)} left` : undefined}>
                  {when(a.expires_at)}
                </Pair>
              )}
              {a.decided_at && a.status !== 'expired' && (
                <Pair label={a.status === 'cancelled' ? 'Withdrawn' : 'Decided by'} sub={when(a.decided_at)}>
                  {a.status === 'cancelled' ? (mine ? 'You' : a.requester_name) : a.decider_name}
                </Pair>
              )}
              {a.note && a.status !== 'rejected' && (
                <Pair label="Note" wide>
                  {a.note}
                </Pair>
              )}
              {a.run_id !== null && (
                <Pair label="Run">
                  <Link className="ulink" to={runPath(projectId, a.run_id)}>
                    Run #{a.run_id}
                  </Link>
                </Pair>
              )}
            </Pairs>
          ),
        },
      ]}
    />
  )
}
