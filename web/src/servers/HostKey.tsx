// The host key of a server or a git host (docs/api-slice-7.md, "Host keys"):
// the dialog that scans as it opens and shows
// the key, never asking for one to be typed, and what a refused run shows.

import { useEffect, useEffectEvent, useState, type ReactNode } from 'react'
import { Link } from 'react-router'
import { asApiError, type ApiError } from '../api/client.ts'
import type { HostKey, HostKeyProbe, TrustHostKeyResult } from '../api/types.ts'
import { ActionIcon } from '../app/icons.tsx'
import { StateWord } from '../app/panel.tsx'
import { listWords } from '../app/panel-words.ts'
import { at } from '../app/time.ts'
import { Dialog, Problem } from './parts.tsx'
import { hostKeyPath, isHostKeyRefusal, keyWord, repoHostKeyPath, sentNow, type KnownKey } from './hostkey-words.ts'

type ScanState = { status: 'scanning' } | { status: 'failed'; error: ApiError } | { status: 'done'; probe: HostKeyProbe }

/** The key mangest reads when a server sends several: ed25519, else ecdsa, else the first. */
function preferred(keys: HostKey[]): HostKey | null {
  return keys.find((k) => k.type.includes('ed25519')) ?? keys.find((k) => k.type.includes('ecdsa')) ?? keys[0] ?? null
}

/** A long value in a column: breaks after "SHA256:". */
function Fingerprint({ value }: { value: string }) {
  return (
    <code className="lv">
      {value.startsWith('SHA256:') ? (
        <>
          <span className="lv-pre">SHA256:</span>
          <wbr />
          {value.slice(7)}
        </>
      ) : (
        value
      )}
    </code>
  )
}

function Column({ title, type, fp, rows, fresh = false }: { title: string; type: string; fp: string; rows?: ReactNode; fresh?: boolean }) {
  return (
    <div className={fresh ? 'hkc new' : 'hkc'}>
      <h3>{title}</h3>
      <dl>
        <dt>Type</dt>
        <dd>{keyWord(type)}</dd>
        {rows}
      </dl>
      <Fingerprint value={fp} />
    </div>
  )
}

const article = (w: string) => (/^[aeiour]/.test(w) ? 'an' : 'a')

/** alsoSent says which other keys the server sent, and which one mangest uses. */
function alsoSent(keys: HostKey[], used: HostKey): string {
  const others = [...new Set(keys.filter((k) => k.fingerprint !== used.fingerprint).map((k) => keyWord(k.type)))]
  if (others.length === 0) return ''
  return `The server also sent ${listWords(others.map((w) => `${article(w)} ${w}`))} key. mangest uses the ${keyWord(used.type)} one.`
}

function CheckLine({ kind, verb, which }: { kind: 'server' | 'git'; verb: string; which: ReactNode }) {
  return kind === 'server' ? (
    <p className="hk-check">
      To check it, open the server’s own console (not over SSH), run <code>ssh-keygen -lf /etc/ssh/ssh_host_ed25519_key.pub</code> and {verb} only if it
      prints {which}.
    </p>
  ) : (
    <p className="hk-check">
      To check it, compare it with the fingerprints your git host publishes, or run <code>ssh-keygen -lf /etc/ssh/ssh_host_ed25519_key.pub</code> on the git
      server’s own console, and {verb} only if it shows {which}.
    </p>
  )
}

/**
 * HostKeyDialog scans as it opens and shows what the server sends now beside
 * what mangest knew. It sends the fingerprint it showed: nothing is typed.
 */
export function HostKeyDialog({
  name,
  host,
  port,
  known,
  kind,
  step,
  probe,
  confirm,
  onClose,
  onDone,
}: {
  /** The server's name, or the git host's. */
  name: string
  host: string
  port: number
  known: KnownKey
  kind: 'server' | 'git'
  /** A line added under the address when the dialog goes through several servers in turn. */
  step?: string
  probe: (signal: AbortSignal) => Promise<HostKeyProbe>
  confirm: (fingerprint: string) => Promise<TrustHostKeyResult>
  onClose: () => void
  onDone: (res: TrustHostKeyResult) => void
}) {
  const [scan, setScan] = useState<ScanState>({ status: 'scanning' })
  const [attempt, setAttempt] = useState(0)
  const [busy, setBusy] = useState(false)
  const [problem, setProblem] = useState('')

  // Scanned once per opening and per "Scan again", not whenever the parent draws a new probe function.
  const scanNow = useEffectEvent((signal: AbortSignal) => probe(signal))
  useEffect(() => {
    const ctl = new AbortController()
    scanNow(ctl.signal).then(
      (p) => setScan({ status: 'done', probe: p }),
      (err: unknown) => {
        if (!ctl.signal.aborted) setScan({ status: 'failed', error: asApiError(err) })
      },
    )
    return () => ctl.abort()
  }, [attempt])

  const send = async (fingerprint: string) => {
    if (busy) return
    setBusy(true)
    setProblem('')
    try {
      onDone(await confirm(fingerprint))
    } catch (err) {
      setProblem(asApiError(err).message)
      setBusy(false)
    }
  }
  const rescan = () => {
    setProblem('')
    setScan({ status: 'scanning' })
    setAttempt((n) => n + 1)
  }

  const where = scan.status === 'done' ? { host: scan.probe.host, port: scan.probe.port } : { host, port }
  const cancel = (
    <button className="btn" type="button" onClick={onClose} disabled={busy}>
      Cancel
    </button>
  )
  const confirmBy = known.confirmedBy ? (
    <>
      <dt>Confirmed</dt>
      <dd>
        {known.confirmedBy}{' '}
        {known.confirmedAt && <span className="sub">{at(known.confirmedAt)}</span>}
      </dd>
    </>
  ) : null
  const scanned = <span className="muted">Scanned just now.</span>

  let body: ReactNode
  let foot: ReactNode = cancel
  if (scan.status === 'scanning') {
    body = (
      <p className="hk-scan" role="status">
        <i aria-hidden="true" />
        Asking {host} for the key it sends now…
      </p>
    )
  } else if (scan.status === 'failed') {
    const e = scan.error
    const noAnswer = e.code === 'validation_error' && e.details.field === 'host_key'
    body = (
      <p className="notice bad" role="alert">
        {noAnswer ? `No answer from ${where.host} port ${where.port} within 15 seconds. Check that the ${kind === 'server' ? 'server' : 'git host'} is on, then scan again.` : e.message}
      </p>
    )
    foot = (
      <>
        {cancel}
        <button className="btn primary" type="button" onClick={rescan}>
          <ActionIcon name="sync" />
          Scan again
        </button>
      </>
    )
  } else {
    const p = scan.probe
    const keys = p.keys
    const confirmedFp = p.confirmed_fingerprint
    const seenFp = p.seen_fingerprint
    const same = confirmedFp ? keys.find((k) => k.same_as_confirmed || k.fingerprint === confirmedFp) : undefined
    const confirmButton = (fp: string) => (
      <button className="btn primary" type="button" disabled={busy} onClick={() => void send(fp)}>
        <ActionIcon name="check" />
        Confirm this key
      </button>
    )
    if (keys.length === 0) {
      body = <p className="notice bad">{where.host} sent no key. Check its address and port, then scan again.</p>
    } else if (confirmedFp && same) {
      body = (
        <>
          <p className="hk-verdict">
            <StateWord word="Same as the confirmed key" tone="positive" />{' '}
            <span className="muted">Scanned just now. Nothing to do.</span>
          </p>
          <div className="hk2 one">
            <Column title="Sent now" type={same.type} fp={same.fingerprint} rows={confirmBy} />
          </div>
        </>
      )
      foot = (
        <>
          {known.state === 'changed' && (
            <button className="btn keep" type="button" disabled={busy} onClick={() => void send(confirmedFp)}>
              Keep the old key
            </button>
          )}
          <button className="btn" type="button" onClick={onClose}>
            Close
          </button>
        </>
      )
    } else if (confirmedFp) {
      const now = sentNow({ type: known.type, fingerprint: confirmedFp }, keys)!
      const firstSeen = known.changedFingerprint === now.fingerprint && known.changedAt ? at(known.changedAt) : 'Just now'
      body = (
        <>
          <p className="hk-verdict">
            <StateWord word="Different from the confirmed key" tone="negative" />{' '}
            {scanned}
          </p>
          <div className="hk2">
            <Column title="Confirmed key" type={known.type} fp={confirmedFp} rows={confirmBy} />
            <Column
              title="Sent now"
              type={now.type}
              fp={now.fingerprint}
              fresh
              rows={
                <>
                  <dt>First seen</dt>
                  <dd>{firstSeen}</dd>
                </>
              }
            />
          </div>
          <p className="hk-why">
            A key changes when the {kind === 'server' ? 'server' : 'git server'} was reinstalled or its keys were replaced. It can also mean something else is
            answering at this address.
          </p>
          <CheckLine kind={kind} verb="accept" which={<>the fingerprint under <b>Sent now</b></>} />
          <p className="hk-also">
            {kind === 'server'
              ? `Until you decide, runs and tests on ${name} are stopped. Keeping the old key keeps them stopped.`
              : `Until you decide, mangest does not reach repositories on ${name}. Keeping the old key keeps it that way.`}
          </p>
        </>
      )
      // Its two buttons are the decision; Esc, a click outside and Back close it undecided (choice 8).
      foot = (
        <>
          <button className="btn keep" type="button" disabled={busy} onClick={() => void send(confirmedFp)}>
            Keep the old key
          </button>
          <button className="btn primary" type="button" disabled={busy} onClick={() => void send(now.fingerprint)}>
            <ActionIcon name="check" />
            Accept the new key
          </button>
        </>
      )
    } else if (seenFp) {
      const sameSeen = keys.find((k) => k.fingerprint === seenFp)
      if (sameSeen) {
        body = (
          <>
            <p className="hk-verdict">
              <StateWord word="Same as the key seen before" tone="neutral" />{' '}
              <span className="muted">Scanned just now. Nobody confirmed it yet.</span>
            </p>
            <div className="hk2 one">
              <Column
                title="Sent now"
                type={sameSeen.type}
                fp={sameSeen.fingerprint}
                rows={
                  <>
                    <dt>Seen</dt>
                    <dd>Before keys had to be confirmed</dd>
                  </>
                }
              />
            </div>
            {alsoSent(keys, sameSeen) && <p className="hk-also">{alsoSent(keys, sameSeen)}</p>}
            <CheckLine kind={kind} verb="confirm" which="this fingerprint" />
          </>
        )
        foot = (
          <>
            {cancel}
            {confirmButton(sameSeen.fingerprint)}
          </>
        )
      } else {
        const now = sentNow({ type: known.type, fingerprint: seenFp }, keys)!
        body = (
          <>
            <p className="hk-verdict">
              <StateWord word="Different from the key seen before" tone="warning" />{' '}
              {scanned}
            </p>
            <div className="hk2">
              <Column title="Seen before" type={known.type} fp={seenFp} />
              <Column title="Sent now" type={now.type} fp={now.fingerprint} fresh />
            </div>
            <CheckLine kind={kind} verb="confirm" which={<>the fingerprint under <b>Sent now</b></>} />
          </>
        )
        foot = (
          <>
            {cancel}
            {confirmButton(now.fingerprint)}
          </>
        )
      }
    } else {
      const now = preferred(keys)!
      body = (
        <>
          <p className="hk-verdict">
            <StateWord word="Nothing confirmed before" tone="warning" />{' '}
            {scanned}
          </p>
          <div className="hk2 one">
            <Column title="Sent now" type={now.type} fp={now.fingerprint} />
          </div>
          {alsoSent(keys, now) && <p className="hk-also">{alsoSent(keys, now)}</p>}
          <CheckLine kind={kind} verb="confirm" which="this fingerprint" />
        </>
      )
      foot = (
        <>
          {cancel}
          {confirmButton(now.fingerprint)}
        </>
      )
    }
  }

  return (
    <Dialog
      title={`Host key of ${name}`}
      sub={
        <>
          <span className="mono">{where.host}</span>, port <span className="num">{where.port}</span>.{step ? ` ${step}` : ''}
        </>
      }
      className="hk"
      onClose={onClose}
      foot={foot}
    >
      {body}
      <Problem message={problem} />
    </Dialog>
  )
}

type Named = { id: number; name: string }


/**
 * RefusedHostKeys is what a run refused for a host key shows: what happened,
 * in mangest's words or the page's, and a way to each key it names.
 */
export function RefusedHostKeys({ projectId, error, admin = true }: { projectId: number; error: ApiError; admin?: boolean }) {
  if (!isHostKeyRefusal(error)) return null
  const d = error.details as { servers?: Named[]; git_host?: { host: string; port: number } | null; repository?: Named | null }
  const servers = Array.isArray(d.servers) ? d.servers : []
  const changed = error.code === 'host_key_changed'
  const git = d.git_host && d.repository ? { host: d.git_host.host, repository: d.repository } : null
  const names = listWords(servers.map((s) => s.name))
  const what =
    servers.length > 0
      ? `The host ${servers.length === 1 ? 'key' : 'keys'} of ${names} ${changed ? 'changed' : servers.length === 1 ? 'is not confirmed' : 'are not confirmed'}, so mangest stopped before it started. ${changed ? 'Review the new key' : 'Confirm the key'}, then start the run again.`
      : error.message
  return (
    <div className="notice bad refused" role="alert">
      <p>
        <b>Nothing ran.</b> {what}
      </p>
      {admin ? <HostKeyLinks projectId={projectId} servers={servers} git={git} /> : <p>A project admin reviews the key on the Servers page.</p>}
    </div>
  )
}

export function HostKeyLinks({ projectId, servers, git = null }: { projectId: number; servers: Named[]; git?: { host: string; repository: Named } | null }) {
  if (servers.length === 0 && !git) return null
  return (
    <ul className="hk-links">
      {servers.map((s) => (
        <li key={s.id}>
          <Link className="ulink" to={hostKeyPath(projectId, s.id)} state={{ dialog: true }}>
            Review the key of {s.name}
          </Link>
        </li>
      ))}
      {git && (
        <li>
          <Link className="ulink" to={repoHostKeyPath(projectId, git.repository.id)} state={{ dialog: true }}>
            Review the key of {git.host}
          </Link>
        </li>
      )}
    </ul>
  )
}
