// The body of a review (docs/api-execution.md, 8.1): the approved revision, this request and what is live, side by side, by path, key name and server
// field. It shows what the API sends and nothing more: no value, key file path or digest ever reaches it. Every label is marked as a guess, and the
// closing sentences say what was not evaluated and that approving undoes nothing.

import type { ApprovalReview, ReviewTarget } from '../api/types.ts'
import { fieldWords, fileWords, flagWords, identityWords, labelWords, moved } from './review-words.ts'
import { shortCommit } from './words.ts'

export function ReviewBody({
  review,
  mine,
  accept,
  onAccept,
}: {
  review: ApprovalReview
  mine: boolean
  accept: boolean
  onAccept: (v: boolean) => void
}) {
  const unknown = review.unknown ?? []
  const cmp = review.comparison
  const base = review.baseline
  const author = review.candidate.author_from_git
  const deps = review.dependencies
  return (
    <>
      {review.decision.self_review && (
        <p className="notice health-warn">
          {mine
            ? 'This is your own request.'
            : 'You saved its task version, or changed a server, login, credential or host key it runs with since it was last approved.'}{' '}
          It is recorded as a self-review, not a second person’s approval, and it stops counting as soon as an environment it runs in needs a second person.
        </p>
      )}
      {!review.actual.binding_matches_candidate && (
        <p className="notice">
          A server, login, credential or setting changed since this was asked for, so approving it would be refused. {mine ? 'Withdraw it' : 'Refuse it'} and ask
          again.
        </p>
      )}
      {base &&
        (base.in_force === false ? (
          <p>
            Nothing is in force now. It is shown beside the last approval, at commit {shortCommit(base.commit)}
            {base.task_version !== null ? `, task version ${base.task_version}` : ''}.
          </p>
        ) : (
          <p>
            It replaces the approved revision at commit {shortCommit(base.commit)}
            {base.task_version !== null ? `, task version ${base.task_version}` : ''}, which keeps running until this one is approved.
          </p>
        ))}
      {cmp && <p>{cmp.compared ? cmp.summary : cmp.why_not}</p>}
      {cmp && cmp.labels.length > 0 && (
        <p className="help">
          {labelWords(cmp.labels)}. {cmp.label_note}
        </p>
      )}
      {review.newer_commits && <p className="notice">{review.newer_commits.message}</p>}
      {author && (
        <p className="help">
          Commit {shortCommit(review.candidate.commit)} by {author.name} ({author.note}).
        </p>
      )}
      {review.targets.length > 0 && <Targets targets={review.targets} withBase={base !== null} />}
      {review.identity.length > 0 && (
        <>
          <h4>Logins and credentials</h4>
          <ul>
            {review.identity.map((r, i) => (
              <li key={`${r.server_id}-${r.role}-${i}`}>
                {r.credential || 'A credential'} ({r.role}): {identityWords(r.since_baseline, r.since_request)}
              </li>
            ))}
          </ul>
        </>
      )}
      {review.sections.map((s) => (
        <div key={s.kind}>
          <h4>{s.title}</h4>
          <ul>
            {s.rows.map((r) => (
              <li key={r.what}>
                {r.what}: {r.baseline ? `${r.baseline} → ${r.candidate}` : r.candidate}
              </li>
            ))}
            {s.files.map((f) => (
              <li key={f.path}>{fileWords(f)}</li>
            ))}
          </ul>
        </div>
      ))}
      {deps && deps.files.length > 0 && (
        <details>
          <summary>
            What the playbook reaches ({deps.files.length + deps.more} files{deps.complete ? '' : ', traced in part'})
          </summary>
          <ul>
            {deps.files.map((p) => (
              <li key={p} className="mono">
                {p}
              </li>
            ))}
            {deps.more > 0 && <li>and {deps.more} more</li>}
          </ul>
          {deps.notes.map((n) => (
            <p key={n} className="help">
              {n}
            </p>
          ))}
        </details>
      )}
      {unknown.length > 0 && (
        <>
          <ul>
            {unknown.map((u) => (
              <li key={u.what}>
                Unknown: {u.what} ({u.why}).
              </li>
            ))}
          </ul>
          <label className="check">
            <input type="checkbox" checked={accept} onChange={(e) => onAccept(e.target.checked)} /> I accept that some of the impact is unknown.
          </label>
        </>
      )}
      <p className="help">{review.not_evaluated}</p>
      {review.not_undone && <p className="help">{review.not_undone}</p>}
      <p className="help">{review.not_bound}</p>
    </>
  )
}

/** Targets: the servers that differ, field by field, first; a server where nothing differs is one row. */
function Targets({ targets, withBase }: { targets: ReviewTarget[]; withBase: boolean }) {
  const span = withBase ? 4 : 3
  return (
    <div className="table-wrap">
      <table className="calm" aria-label="Servers">
        <thead>
          <tr>
            <th>Server</th>
            <th>Field</th>
            {withBase && <th>Approved</th>}
            <th>This request</th>
            <th>Live now</th>
          </tr>
        </thead>
        <tbody>
          {targets.map((t) => {
            const fields = moved(t) ? t.fields.filter((f) => f.changed) : []
            const head = (
              <td rowSpan={Math.max(fields.length, 1)}>
                <b className="strong">{t.name}</b>
                {t.flags.map((f) => (
                  <span key={f} className="tagq">
                    {flagWords[f] ?? f}
                  </span>
                ))}
                <span className="sub2">{t.provenance}</span>
              </td>
            )
            if (fields.length === 0)
              return (
                <tr key={t.server_id}>
                  {head}
                  <td colSpan={span} className="muted">
                    {moved(t) ? 'Changed' : 'Unchanged'}
                  </td>
                </tr>
              )
            return fields.map((f, i) => (
              <tr key={`${t.server_id}-${f.field}`}>
                {i === 0 && head}
                <td>{fieldWords[f.field] ?? f.field}</td>
                {withBase && <td>{f.baseline || '—'}</td>}
                <td>{f.candidate || '—'}</td>
                <td>{f.actual || 'gone'}</td>
              </tr>
            ))
          })}
        </tbody>
      </table>
    </div>
  )
}
