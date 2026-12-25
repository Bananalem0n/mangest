// The Webhooks tab of Settings: a quiet list of the project's
// webhooks, with Paused and Last delivery failed the only named states, the
// chosen webhook's settings, the exact body it sends (D4: the result and a
// link) and its last deliveries in the rail on the right. A chosen webhook
// and an open dialog have their own address: …/webhooks/2, …/webhooks/new,
// …/2/edit, …/2/delete.

import { useEffect, useState } from 'react'
import { Link } from 'react-router'
import { asApiError, type ApiError } from '../api/client.ts'
import type { ProjectCalls } from '../api/project-calls.ts'
import type { Credential, ProjectWebhook, ProjectWebhookChange, WebhookAttempt, WebhookKind } from '../api/types.ts'
import { ActionIcon } from '../app/icons.tsx'
import { Pair, Pairs, Panel, Say, type Main } from '../app/panel.tsx'
import { pickRow, usePicked } from '../app/picked.ts'
import { at } from '../app/time.ts'
import { credentialsPath } from '../credentials/words.ts'
import { runPath } from '../run/words.ts'
import { Dialog, IconButton, Problem } from '../servers/parts.tsx'
import type { Can } from '../servers/words.ts'
import { Empty, ListFailed, ListLoading } from '../tasks/facts.tsx'

const KINDS: { kind: WebhookKind; label: string }[] = [
  { kind: 'generic', label: 'Generic JSON' },
  { kind: 'slack', label: 'Slack' },
  { kind: 'teams', label: 'Microsoft Teams' },
]
const kindLabel = (k: WebhookKind) => KINDS.find((x) => x.kind === k)?.label ?? k

/**
 * payload is the exact body a webhook of kind sends for a failed run (docs/api-slice-7.md, "What is sent", D4).
 * The link starts with the address this page was opened at; mangest uses --public-url when it was started with one.
 */
function payload(kind: WebhookKind, projectId: number, origin: string): string {
  const link = `${origin}/projects/${projectId}/runs/41`
  const body = kind === 'generic' ? { event: 'run.finished', result: 'failed', link } : { text: `mangest: a run failed. ${link}` }
  return JSON.stringify(body, null, 2)
}

/** sendsWhen names the results a webhook sends: "Failed, Cancelled". */
function sendsWhen(wh: Pick<ProjectWebhook, 'on_failed' | 'on_cancelled' | 'on_succeeded'>): string {
  const parts = [wh.on_failed && 'Failed', wh.on_cancelled && 'Cancelled', wh.on_succeeded && 'Succeeded'].filter(Boolean)
  return parts.length ? parts.join(', ') : 'Never: no result is chosen'
}

/** lastFailure: the newest attempt failed, and how many tries of that delivery failed. */
function lastFailure(wh: ProjectWebhook): { a: WebhookAttempt; n: number; test: boolean } | null {
  const list = wh.attempts ?? []
  const a = list[0]
  if (!a) return wh.last_error ? { a: { at: wh.last_sent_at ?? '', run_id: 0, delivery_id: '', attempt: 1, status_code: wh.last_status_code, error: wh.last_error }, n: 1, test: false } : null
  if (!a.error) return null
  let n = 0
  for (const x of list) {
    if (x.delivery_id === a.delivery_id && x.error) n++
    else break
  }
  return { a, n, test: a.run_id === null }
}

export function ProjectWebhooks({
  calls,
  projectId,
  can,
  onToast,
  onCount,
}: {
  calls: ProjectCalls
  projectId: number
  can: Can
  onToast: (msg: string) => void
  onCount?: (n: number) => void
}) {
  const [hooks, setHooks] = useState<ProjectWebhook[] | null>(null)
  const [secrets, setSecrets] = useState<Credential[]>([])
  const [names, setNames] = useState<Map<number, string>>(new Map())
  const [busy, setBusy] = useState(false)
  const [testing, setTesting] = useState<number | null>(null)
  const [problem, setProblem] = useState('')
  const [loadError, setLoadError] = useState<ApiError | null>(null)
  const [attempt, setAttempt] = useState(0)
  const nav = usePicked(`/projects/${projectId}/settings/webhooks`)

  useEffect(() => {
    const ctl = new AbortController()
    const o = { signal: ctl.signal }
    Promise.all([calls.webhooks(o), calls.credentials({ ...o, kind: 'secret' }).catch(() => [] as Credential[])]).then(
      ([list, creds]) => {
        if (ctl.signal.aborted) return
        setHooks(list)
        setLoadError(null)
        setSecrets(creds)
      },
      (err: unknown) => {
        if (!ctl.signal.aborted) setLoadError(asApiError(err))
      },
    )
    calls.access(o).then(
      (acc) => {
        if (!ctl.signal.aborted) setNames(new Map(acc.people.map((p) => [p.user.id, p.user.display_name])))
      },
      () => {},
    )
    return () => ctl.abort()
  }, [calls, attempt])

  useEffect(() => {
    if (hooks) onCount?.(hooks.length)
  }, [hooks, onCount])

  // Send a test: one attempt, kept with the webhook's deliveries.
  const sendTest = async (wh: ProjectWebhook) => {
    if (busy) return
    setBusy(true)
    setTesting(wh.id)
    setProblem('')
    try {
      const a = await calls.testWebhook(wh.id)
      setHooks((prev) =>
        (prev ?? []).map((x) =>
          x.id === wh.id ? { ...x, attempts: [a, ...(x.attempts ?? [])].slice(0, 20), last_sent_at: a.at, last_status_code: a.status_code, last_error: a.error } : x,
        ),
      )
      onToast(
        a.error
          ? `The test to ${wh.name} failed: ${a.error.replace(/\.$/, '').replace(/^./, (c) => c.toLowerCase())}. Check the receiving system, then try again.`
          : `Test sent to ${wh.name}. The address answered ${a.status_code}.`,
      )
      if (nav.id !== wh.id) nav.pick(wh.id)
    } catch (err) {
      setProblem(asApiError(err).message)
    } finally {
      setBusy(false)
      setTesting(null)
    }
  }

  const toggleEnabled = async (wh: ProjectWebhook) => {
    if (busy) return
    setBusy(true)
    setProblem('')
    try {
      const updated = await calls.updateWebhook(wh.id, { enabled: !wh.enabled })
      setHooks((prev) => (prev ?? []).map((x) => (x.id === updated.id ? updated : x)))
      onToast(updated.enabled ? `Turned on ${updated.name}.` : `Paused ${updated.name}. It sends nothing until someone turns it on.`)
    } catch (err) {
      setProblem(asApiError(err).message)
    } finally {
      setBusy(false)
    }
  }

  const remove = async (wh: ProjectWebhook) => {
    if (busy) return
    setBusy(true)
    setProblem('')
    try {
      await calls.deleteWebhook(wh.id)
      setHooks((prev) => (prev ?? []).filter((x) => x.id !== wh.id))
      onToast(`Deleted ${wh.name}.`)
      nav.done()
    } catch (err) {
      setProblem(asApiError(err).message)
      nav.close()
    } finally {
      setBusy(false)
    }
  }

  const toolbar = (
    <div className="toolbar">
      <p className="meta">When a run ends, mangest tells another system its result and a link to it, nothing else.</p>
      {can.admin && (
        <button className="btn small" type="button" onClick={() => nav.open('new')}>
          <ActionIcon name="plus" />
          Add webhook
        </button>
      )}
    </div>
  )

  if (hooks === null) {
    return (
      <section className="card" aria-label="Webhooks">
        {toolbar}
        {loadError ? <ListFailed what="the webhooks" error={loadError} onRetry={() => setAttempt((n) => n + 1)} /> : <ListLoading what="webhooks" />}
      </section>
    )
  }

  const [r0, r1] = nav.rest
  const sel = nav.id !== null ? (hooks.find((w) => w.id === nav.id) ?? null) : null
  const shown = sel ?? hooks[0] ?? null
  const madeBy = (wh: ProjectWebhook) => (wh.created_by !== null ? names.get(wh.created_by) : undefined)

  const dialog = !can.admin ? null : r0 === 'new' ? (
    <WebhookDialog
      hook={null}
      secrets={secrets}
      projectId={projectId}
      calls={calls}
      onClose={nav.close}
      onSaved={(w) => {
        setHooks((prev) => [...(prev ?? []), w])
        onToast(`Saved ${w.name}. Send a test to check the address.`)
        nav.done(String(w.id))
      }}
    />
  ) : sel && r1 === 'edit' ? (
    <WebhookDialog
      key={sel.id}
      hook={sel}
      secrets={secrets}
      projectId={projectId}
      calls={calls}
      onClose={nav.close}
      onSaved={(w) => {
        setHooks((prev) => (prev ?? []).map((x) => (x.id === w.id ? w : x)))
        onToast(`Saved ${w.name}. Send a test to check the address.`)
        nav.done(String(w.id))
      }}
    />
  ) : sel && r1 === 'delete' ? (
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
            {busy ? 'Deleting…' : 'Delete webhook'}
          </button>
        </>
      }
    >
      <p>
        It sends nothing more, and its last deliveries go with it. The secret {sel.url_credential_name || `#${sel.url_credential_id}`} stays under Credentials.
      </p>
    </Dialog>
  ) : null

  if (hooks.length === 0) {
    return (
      <>
        <section className="card" aria-label="Webhooks">
          {toolbar}
          <Problem message={problem} />
          <Empty>{can.admin ? 'No webhooks yet. Add one to tell Slack, Teams or another system when a run fails.' : 'No webhooks. A project admin can add one.'}</Empty>
        </section>
        {dialog}
      </>
    )
  }

  return (
    <>
      <div className="with-panel">
        <section className="card" aria-label="Webhooks">
          {toolbar}
          <Problem message={problem} />
          <div className="table-wrap">
            <table className="stack-sm calm">
              <thead>
                <tr>
                  <th>Webhook</th>
                  <th>Sends when a run</th>
                  <th>Last delivery</th>
                  {can.admin && (
                    <th className="act">
                      <span className="vh">Actions</span>
                    </th>
                  )}
                </tr>
              </thead>
              <tbody>
                {hooks.map((wh) => {
                  const f = lastFailure(wh)
                  const a = (wh.attempts ?? [])[0]
                  return (
                    <tr key={wh.id} {...pickRow(`Show ${wh.name}`, wh === sel, () => nav.pick(wh.id), wh.enabled ? '' : 'off')}>
                      <td className="k1">
                        <span className="strong">{wh.name}</span>
                        <span className="sub2">{kindLabel(wh.kind)}</span>
                        {!wh.enabled && (
                          <span className="row-state">
                            <span className="state neutral">
                              <i className="dot" aria-hidden="true" />
                              Paused
                            </span>
                          </span>
                        )}
                      </td>
                      <td className="l2">
                        {sendsWhen(wh)}
                        {wh.protected_only && <span className="faint"> · protected only</span>}
                      </td>
                      <td className="k2">
                        {f ? (
                          <>
                            <span className="state negative">
                              <i className="dot" aria-hidden="true" />
                              {f.test ? 'Test failed' : `Failed after ${f.n} ${f.n > 1 ? 'tries' : 'try'}`}
                            </span>{' '}
                            <span className="muted nowrap">{at(f.a.at)}</span>
                          </>
                        ) : a || wh.last_sent_at ? (
                          <span className="muted">
                            {a && a.run_id === null ? 'Test delivered' : 'Delivered'} <span className="nowrap">{at(a ? a.at : wh.last_sent_at)}</span>
                          </span>
                        ) : (
                          <span className="muted">Never sent</span>
                        )}
                      </td>
                      {can.admin && (
                        <td className="act">
                          <IconButton icon="send" label={`Send a test to ${wh.name}`} disabled={busy} spin={testing === wh.id} onClick={() => void sendTest(wh)} />
                          <IconButton icon="edit" label={`Edit ${wh.name}`} disabled={busy} onClick={() => nav.open(`${wh.id}/edit`)} />
                          <IconButton icon={wh.enabled ? 'pause' : 'run'} label={`${wh.enabled ? 'Pause' : 'Turn on'} ${wh.name}`} disabled={busy} onClick={() => void toggleEnabled(wh)} />
                          <IconButton icon="trash" label={`Delete ${wh.name}`} disabled={busy} onClick={() => nav.open(`${wh.id}/delete`)} />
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
          <aside className={sel ? 'rail' : 'rail auto'} aria-label="The selected webhook">
            <WebhookPanel
              key={shown.id}
              wh={shown}
              can={can}
              busy={busy}
              projectId={projectId}
              madeBy={madeBy(shown)}
              onTest={() => void sendTest(shown)}
              onEdit={() => nav.open(`${shown.id}/edit`)}
              onDelete={() => nav.open(`${shown.id}/delete`)}
              onToggle={() => void toggleEnabled(shown)}
            />
          </aside>
        )}
      </div>
      {dialog}
    </>
  )
}

function WebhookPanel({
  wh,
  can,
  busy,
  projectId,
  madeBy,
  onTest,
  onEdit,
  onDelete,
  onToggle,
}: {
  wh: ProjectWebhook
  can: Can
  busy: boolean
  projectId: number
  madeBy: string | undefined
  onTest: () => void
  onEdit: () => void
  onDelete: () => void
  onToggle: () => void
}) {
  const f = lastFailure(wh)
  const lower = (s: string) => s.replace(/\.$/, '').replace(/^./, (c) => c.toLowerCase())
  const results = [wh.on_failed && 'failed or timed out', wh.on_cancelled && 'cancelled', wh.on_succeeded && 'succeeded'].filter(Boolean).join(', ')
  const attempts = wh.attempts ?? []
  const last = attempts[0]
  const test: Main = { icon: 'send', text: 'Send a test', label: `Send a test to ${wh.name}`, onClick: onTest, busy }
  return (
    <Panel
      kind="webhook"
      id={wh.id}
      name={wh.name}
      status={!wh.enabled ? { word: 'Paused', tone: 'neutral' } : f ? { word: f.test ? 'Test failed' : 'Last delivery failed', tone: 'negative' } : null}
      line={`Sends ${kindLabel(wh.kind)} messages when a run ${results || 'never ends: no result is chosen'}${wh.protected_only ? ', only for runs on protected servers' : ''}.`}
      needs={
        !wh.enabled
          ? { tone: 'warning', text: 'Paused. It sends nothing until a project admin turns it on.', action: can.admin ? { icon: 'run', text: 'Turn on', label: `Turn on ${wh.name}`, onClick: onToggle, busy } : null }
          : f
            ? {
                tone: 'negative',
                text: `${f.test ? 'The last test failed' : `The last delivery failed after ${f.n} ${f.n > 1 ? 'tries' : 'try'}`}: ${lower(f.a.error)}. Check the receiving system, then send a test.`,
                action: can.admin ? test : null,
              }
            : null
      }
      icons={
        can.admin
          ? [
              { icon: 'send', label: `Send a test to ${wh.name}`, onClick: onTest, busy },
              wh.enabled ? { icon: 'pause', label: `Pause ${wh.name}`, onClick: onToggle, busy } : { icon: 'run', label: `Turn on ${wh.name}`, onClick: onToggle, busy },
              { icon: 'edit', label: `Edit ${wh.name}`, onClick: onEdit, busy },
            ]
          : []
      }
      danger={can.admin ? { icon: 'trash', label: `Delete ${wh.name}`, onClick: onDelete, busy } : null}
      groups={[
        {
          id: 'sends',
          title: 'What it sends',
          summary: `${kindLabel(wh.kind)} format; when a run ${results || 'never ends: no result is chosen'}; ${wh.protected_only ? 'only runs on protected servers' : 'every run of the project'}`,
          body: (
            <Pairs>
              <Pair label="Format">{kindLabel(wh.kind)}</Pair>
              <Pair label="Sends when a run" wide>
                {results || 'never: no result is chosen'}
              </Pair>
              <Pair label="Which runs" wide>
                {wh.protected_only ? 'Only runs on protected servers' : 'Every run of the project'}
              </Pair>
            </Pairs>
          ),
        },
        {
          id: 'addr',
          title: 'Where it sends',
          summary: `Address in the credential ${wh.url_credential_name || `#${wh.url_credential_id}`}; ${wh.signing_credential_id ? `signed with ${wh.signing_credential_name || `#${wh.signing_credential_id}`}` : 'not signed'}${madeBy ? `; made by ${madeBy}` : ''}`,
          body: (
            <Pairs>
              <Pair label="Address" wide>
                In the secret{' '}
                <Link className="ulink" to={credentialsPath(projectId)}>
                  {wh.url_credential_name || `#${wh.url_credential_id}`}
                </Link>
              </Pair>
              <Pair label="Signed" wide>
                {wh.signing_credential_id ? (
                  <>
                    With{' '}
                    <Link className="ulink" to={credentialsPath(projectId)}>
                      {wh.signing_credential_name || `#${wh.signing_credential_id}`}
                    </Link>
                  </>
                ) : (
                  'No'
                )}
              </Pair>
              <Pair label="Made by" wide>
                {madeBy ?? <span className="muted">{at(wh.created_at)}</span>}
              </Pair>
            </Pairs>
          ),
        },
        {
          id: 'body',
          title: 'The message, for a failed run',
          summary: "The run's result, and a link to the run",
          body: <pre className="code payload">{payload(wh.kind, projectId, window.location.origin)}</pre>,
        },
        {
          id: 'deliv',
          title: 'Last deliveries',
          open: !!f,
          summary: last
            ? `Last try ${last.error ? `failed with ${last.status_code === null ? 'no answer' : last.status_code}` : 'delivered'}, ${at(last.at)}; the last 20 are kept`
            : 'Nothing sent yet',
          body:
            attempts.length > 0 ? (
              <ul className="deliv" aria-label={`Last deliveries of ${wh.name}`}>
                {attempts.map((a) => (
                  <li key={`${a.delivery_id}-${a.attempt}-${a.at}`}>
                    <i className={a.error ? 'dot bad' : 'dot ok'} aria-hidden="true" />
                    <span>
                      {a.run_id === null ? (
                        'Test'
                      ) : (
                        <Link className="ulink" to={runPath(projectId, a.run_id)}>
                          Run #{a.run_id}
                        </Link>
                      )}{' '}
                      <span className="muted">
                        · try {a.attempt} of {a.run_id === null ? 1 : 4}
                      </span>{' '}
                      <span className="code">{a.status_code === null ? 'no answer' : a.status_code}</span>
                      <span className="vh">{a.error ? ', failed' : ', delivered'}</span>
                    </span>
                    <span className="t">{at(a.at, undefined, { secs: true })}</span>
                    {a.error && <span className="why">{a.error}</span>}
                  </li>
                ))}
              </ul>
            ) : (
              <Say>Nothing sent yet.{can.admin ? ' Send a test to check the address.' : ''}</Say>
            ),
        },
      ]}
    />
  )
}

/** WebhookDialog adds a webhook or changes one (#settings/webhooks/new and …/2/edit), with a live preview of the body. */
function WebhookDialog({
  hook: w,
  secrets,
  projectId,
  calls,
  onClose,
  onSaved,
}: {
  hook: ProjectWebhook | null
  secrets: Credential[]
  projectId: number
  calls: ProjectCalls
  onClose: () => void
  onSaved: (w: ProjectWebhook) => void
}) {
  const [name, setName] = useState(w?.name ?? '')
  const [kind, setKind] = useState<WebhookKind>(w?.kind ?? 'slack')
  const [url, setUrl] = useState(w ? String(w.url_credential_id) : '')
  const [sig, setSig] = useState(w?.signing_credential_id ? String(w.signing_credential_id) : '')
  const [onFailed, setOnFailed] = useState(w ? w.on_failed : true)
  const [onCancelled, setOnCancelled] = useState(w ? w.on_cancelled : true)
  const [onSucceeded, setOnSucceeded] = useState(w ? w.on_succeeded : false)
  const [protectedOnly, setProtectedOnly] = useState(w ? w.protected_only : false)
  const [errs, setErrs] = useState<{ name?: string; url?: string; events?: string }>({})
  const [problem, setProblem] = useState('')
  const [busy, setBusy] = useState(false)

  const save = async () => {
    if (busy) return
    const e = {
      name: name.trim() ? '' : 'Give the webhook a name.',
      url: url ? '' : 'Choose the credential that holds the address.',
      events: onFailed || onCancelled || onSucceeded ? '' : 'Tick at least one result to send.',
    }
    setErrs(e)
    setProblem('')
    if (e.name || e.url || e.events) return
    const body = {
      name: name.trim(),
      kind,
      url_credential_id: Number(url),
      signing_credential_id: sig ? Number(sig) : null,
      on_failed: onFailed,
      on_cancelled: onCancelled,
      on_succeeded: onSucceeded,
      protected_only: protectedOnly,
    }
    setBusy(true)
    try {
      if (!w) {
        onSaved(await calls.createWebhook(body))
        return
      }
      // Only what changed is sent.
      const change: ProjectWebhookChange = {}
      if (body.name !== w.name) change.name = body.name
      if (body.kind !== w.kind) change.kind = body.kind
      if (body.url_credential_id !== w.url_credential_id) change.url_credential_id = body.url_credential_id
      if (body.signing_credential_id !== w.signing_credential_id) change.signing_credential_id = body.signing_credential_id
      if (body.on_failed !== w.on_failed) change.on_failed = body.on_failed
      if (body.on_cancelled !== w.on_cancelled) change.on_cancelled = body.on_cancelled
      if (body.on_succeeded !== w.on_succeeded) change.on_succeeded = body.on_succeeded
      if (body.protected_only !== w.protected_only) change.protected_only = body.protected_only
      onSaved(Object.keys(change).length ? await calls.updateWebhook(w.id, change) : w)
    } catch (err) {
      const ae = asApiError(err)
      const field = typeof ae.details.field === 'string' ? ae.details.field : ''
      if (field === 'url_credential_id') setErrs({ url: ae.message })
      else if (field === 'name') setErrs({ name: ae.message })
      else if (field === 'events') setErrs({ events: ae.message })
      else setProblem(ae.message)
    } finally {
      setBusy(false)
    }
  }

  return (
    <Dialog
      title={w ? `Edit ${w.name}` : 'Add a webhook'}
      sub="When a run ends, mangest sends one request to the address: the result and a link to the run."
      onClose={onClose}
      onSubmit={() => void save()}
      foot={
        <>
          <button className="btn" type="button" onClick={onClose} disabled={busy}>
            Cancel
          </button>
          <button className="btn primary" type="submit" disabled={busy}>
            {busy ? 'Saving…' : 'Save webhook'}
          </button>
        </>
      }
    >
      <div className="pair">
        <div className="field">
          <label htmlFor="wh-name">Name</label>
          <input
            id="wh-name"
            type="text"
            maxLength={120}
            value={name}
            placeholder="Ops channel"
            autoComplete="off"
            aria-describedby="wh-name-e"
            aria-invalid={errs.name ? true : undefined}
            onChange={(e) => setName(e.target.value)}
          />
          <span className="field-err" id="wh-name-e" role="alert">
            {errs.name}
          </span>
        </div>
        <div className="field">
          <label htmlFor="wh-kind">Format</label>
          <select id="wh-kind" value={kind} onChange={(e) => setKind(e.target.value as WebhookKind)}>
            {KINDS.map((k) => (
              <option key={k.kind} value={k.kind}>
                {k.label}
              </option>
            ))}
          </select>
        </div>
      </div>
      <div className="field">
        <label htmlFor="wh-url">Address</label>
        <select id="wh-url" value={url} aria-describedby="wh-url-h wh-url-e" aria-invalid={errs.url ? true : undefined} onChange={(e) => setUrl(e.target.value)}>
          <option value="">Choose the credential that holds it</option>
          {secrets.map((c) => (
            <option key={c.id} value={String(c.id)}>
              {c.name}
            </option>
          ))}
        </select>
        <small id="wh-url-h">
          The address is kept as a secret under{' '}
          <Link className="ulink" to={credentialsPath(projectId)}>
            Credentials
          </Link>
          , because a Slack or Teams address works like a password. Add it there first.
        </small>
        <span className="field-err" id="wh-url-e" role="alert">
          {errs.url}
        </span>
      </div>
      <div className="field">
        <label htmlFor="wh-sig">
          Signing key <span className="faint">(optional)</span>
        </label>
        <select id="wh-sig" value={sig} onChange={(e) => setSig(e.target.value)}>
          <option value="">None</option>
          {secrets.map((c) => (
            <option key={c.id} value={String(c.id)}>
              {c.name}
            </option>
          ))}
        </select>
        <small>
          With a key, each request carries an <code>X-Mangest-Signature-256</code> header, so the receiver can check it came from mangest.
        </small>
      </div>
      <fieldset className="plain">
        <legend>Sends when a run</legend>
        <div className="checks-row">
          <label className="check">
            <input type="checkbox" id="wh-f" checked={onFailed} onChange={(e) => setOnFailed(e.target.checked)} /> Failed or timed out
          </label>
          <label className="check">
            <input type="checkbox" id="wh-c" checked={onCancelled} onChange={(e) => setOnCancelled(e.target.checked)} /> Was cancelled
          </label>
          <label className="check">
            <input type="checkbox" id="wh-s" checked={onSucceeded} onChange={(e) => setOnSucceeded(e.target.checked)} /> Succeeded
          </label>
        </div>
        <span className="field-err" id="wh-ev-e" role="alert">
          {errs.events}
        </span>
        <label className="check">
          <input type="checkbox" id="wh-p" checked={protectedOnly} onChange={(e) => setProtectedOnly(e.target.checked)} /> Only runs that touched a protected environment
        </label>
      </fieldset>
      <div className="preview">
        <h3>What it sends, for a failed run</h3>
        <pre className="code payload" id="wh-payload">
          {payload(kind, projectId, window.location.origin)}
        </pre>
      </div>
      <p className="help">When the address does not answer with a 2xx, mangest tries again after 10 seconds, 1 minute and 5 minutes, then gives up.</p>
      <Problem message={problem} />
    </Dialog>
  )
}
