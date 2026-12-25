import { useCallback, useEffect, useMemo, useState, type FormEvent } from 'react'
import { useLocation, useNavigate } from 'react-router'
import { asApiError } from '../api/client.ts'
import { projectCalls } from '../api/project-calls.ts'
import type { Credential, CredentialKind, Project } from '../api/types.ts'
import { useClient } from '../app/client-context.ts'
import { ActionIcon } from '../app/icons.tsx'
import { LongValue, Pair, Pairs, Panel, Say } from '../app/panel.tsx'
import { Confirm, Dialog, Problem, Toast } from '../servers/parts.tsx'
import { canOf } from '../servers/words.ts'
import { Waiting } from '../tasks/TasksPage.tsx'
import { when } from '../tasks/words.ts'
import { CREDENTIAL_KINDS, isSSHKeyKind, kindLabel, usedBySummary } from './words.ts'

export function CredentialsPage({ projectId, editFor = null }: { projectId: number; editFor?: number | null }) {
  const client = useClient()
  const calls = useMemo(() => projectCalls(client, projectId), [client, projectId])
  const [data, setData] = useState<{ project: Project; items: Credential[] } | null>(null)
  const [loadError, setLoadError] = useState('')
  const [attempt, setAttempt] = useState(0)
  const [kindFilter, setKindFilter] = useState<CredentialKind | ''>('')
  const [sel, setSel] = useState<number | null>(editFor)
  const location = useLocation()
  const navigate = useNavigate()
  const [detail, setDetail] = useState<Credential | null>(null)
  const [adding, setAdding] = useState(false)
  const [name, setName] = useState('')
  const [kind, setKind] = useState<CredentialKind>('ssh_key')
  const [secretValue, setSecretValue] = useState('')
  const [rotateValue, setRotateValue] = useState('')
  const [rename, setRename] = useState('')
  const [removing, setRemoving] = useState<Credential | null>(null)
  const [busy, setBusy] = useState(false)
  const [problem, setProblem] = useState('')
  const [toast, setToast] = useState('')
  const clearToast = useCallback(() => setToast(''), [])

  useEffect(() => {
    const ctl = new AbortController()
    const o = { signal: ctl.signal }
    Promise.all([calls.project(o), calls.credentials({ ...o, kind: kindFilter || undefined })]).then(
      ([project, items]) => {
        setData({ project, items })
        setLoadError('')
      },
      (err: unknown) => {
        if (!ctl.signal.aborted) setLoadError(asApiError(err).message)
      },
    )
    return () => ctl.abort()
  }, [calls, attempt, kindFilter])

  const activeId = detail?.id ?? null
  const shown = data?.items.find((x) => x.id === sel) ?? data?.items[0] ?? null
  const shownId = shown?.id ?? null

  useEffect(() => {
    if (!shownId) return
    const ctl = new AbortController()
    calls.credential(shownId, { signal: ctl.signal }).then(
      (c) => {
        setDetail(c)
        setRename(c.name)
      },
      () => {},
    )
    return () => ctl.abort()
  }, [calls, shownId, attempt])

  if (!data) return <Waiting title="Credentials" error={loadError} onRetry={() => setAttempt((n) => n + 1)} what="the project credentials" />

  const { project, items } = data
  const can = canOf(project.role)
  const selected = (activeId === shown?.id ? detail : null) ?? shown

  const create = async (e: FormEvent) => {
    e.preventDefault()
    if (busy) return
    setProblem('')
    if (!name.trim()) {
      setProblem('Give the credential a name.')
      return
    }
    if (!secretValue) {
      setProblem('Enter the secret value or paste the private key.')
      return
    }
    setBusy(true)
    try {
      const created = await calls.createCredential({ name: name.trim(), kind, value: secretValue })
      setSecretValue('')
      setName('')
      setAdding(false)
      setSel(created.id)
      setAttempt((n) => n + 1)
      setToast(`Saved ${created.name}.`)
    } catch (err) {
      setProblem(asApiError(err).message)
    } finally {
      setBusy(false)
    }
  }

  const editPath = (id: number) => `/projects/${projectId}/credentials/${id}/edit`
  const closeEdit = () => {
    setRotateValue('')
    if ((location.state as { dialog?: boolean } | null)?.dialog) navigate(-1)
    else navigate(`/projects/${projectId}/credentials`, { replace: true })
  }
  const editing = editFor !== null && can.admin && selected && selected.id === editFor ? selected : null

  const updateSelected = async (e?: FormEvent) => {
    e?.preventDefault()
    if (!selected || busy) return
    const patch: { name?: string; value?: string } = {}
    if (rename.trim() && rename.trim() !== selected.name) patch.name = rename.trim()
    if (rotateValue !== '') patch.value = rotateValue
    if (!patch.name && patch.value === undefined) return
    setBusy(true)
    setProblem('')
    try {
      const updated = await calls.updateCredential(selected.id, patch)
      setRotateValue('')
      setDetail(updated)
      setAttempt((n) => n + 1)
      setToast(patch.value ? `Updated secret for ${updated.name}.` : `Renamed to ${updated.name}.`)
      closeEdit()
    } catch (err) {
      setProblem(asApiError(err).message)
    } finally {
      setBusy(false)
    }
  }

  const remove = async () => {
    if (!removing || busy) return
    setBusy(true)
    setProblem('')
    try {
      await calls.deleteCredential(removing.id)
      const gone = removing
      setRemoving(null)
      setSel(null)
      setAttempt((n) => n + 1)
      setToast(`Deleted ${gone.name}.`)
    } catch (err) {
      setRemoving(null)
      setProblem(asApiError(err).message)
    } finally {
      setBusy(false)
    }
  }

  return (
    <>
      <div className="title-row">
        <div>
          <h1>Credentials</h1>
          <p className="sub">Encrypted keys, passwords, and tokens for {project.name}. Values can be replaced, never read back.</p>
        </div>
        {can.admin && (
          <div className="side">
            <button className="btn primary" type="button" onClick={() => { setAdding((a) => !a); setProblem('') }}>
              <ActionIcon name="plus" />
              {adding ? 'Close form' : 'Add credential'}
            </button>
          </div>
        )}
      </div>

      <Problem message={problem} />

      {can.admin && adding && (
        <section className="card narrow">
          <div className="card-head">
            <h2>Add credential to {project.name}</h2>
          </div>
          <form className="form" onSubmit={(e) => void create(e)} noValidate>
            <div className="pair">
              <div className="field">
                <label htmlFor="cred-name">Name</label>
                <input id="cred-name" type="text" value={name} maxLength={120} placeholder="deploy-ssh-key" onChange={(e) => setName(e.target.value)} />
              </div>
              <div className="field">
                <label htmlFor="cred-kind">Kind</label>
                <select id="cred-kind" value={kind} onChange={(e) => setKind(e.target.value as CredentialKind)}>
                  {CREDENTIAL_KINDS.map((k) => (
                    <option key={k.kind} value={k.kind}>
                      {k.label}
                    </option>
                  ))}
                </select>
                <small>{CREDENTIAL_KINDS.find((k) => k.kind === kind)?.hint}</small>
              </div>
            </div>
            <div className="field">
              <label htmlFor="cred-value">{isSSHKeyKind(kind) ? 'Private key (PEM / OpenSSH)' : 'Secret value'}</label>
              {isSSHKeyKind(kind) ? (
                <textarea
                  id="cred-value"
                  className="mono"
                  rows={5}
                  value={secretValue}
                  placeholder="-----BEGIN OPENSSH PRIVATE KEY-----"
                  onChange={(e) => setSecretValue(e.target.value)}
                />
              ) : (
                <input
                  id="cred-value"
                  type="password"
                  autoComplete="new-password"
                  value={secretValue}
                  onChange={(e) => setSecretValue(e.target.value)}
                />
              )}
              <small>Stored encrypted with AES-256-GCM. Passphrase-protected SSH keys are rejected.</small>
            </div>
            <div className="form-actions">
              <button className="btn" type="button" onClick={() => setAdding(false)} disabled={busy}>
                Cancel
              </button>
              <button className="btn primary" type="submit" disabled={busy}>
                {busy ? 'Saving…' : 'Save credential'}
              </button>
            </div>
          </form>
        </section>
      )}

      <div className="tabs" role="tablist" aria-label="Credential kinds">
        <button role="tab" aria-selected={kindFilter === ''} type="button" onClick={() => setKindFilter('')}>
          All
        </button>
        {CREDENTIAL_KINDS.map((k) => (
          <button
            key={k.kind}
            role="tab"
            aria-selected={kindFilter === k.kind}
            type="button"
            onClick={() => setKindFilter(k.kind)}
          >
            {k.label}
          </button>
        ))}
      </div>

      {items.length === 0 ? (
        <section className="card">
          <p className="empty">
            {kindFilter ? `No ${kindLabel(kindFilter).toLowerCase()} credentials.` : 'No credentials yet.'}{' '}
            {can.admin ? 'Add an SSH key, sudo password, vault password, Git credential, or task secret.' : 'A project admin can add credentials here.'}
          </p>
        </section>
      ) : (
        <div className="with-panel">
          <section className="card" aria-label="Credentials">
            <div className="table-wrap">
              <table className="stack-sm calm">
                <thead>
                  <tr>
                    <th>Name</th>
                    <th>Kind</th>
                    <th>Fingerprint</th>
                    <th>Updated</th>
                  </tr>
                </thead>
                <tbody>
                  {items.map((c) => (
                    <tr
                      key={c.id}
                      className={['click', c.id === selected?.id ? 'sel' : ''].filter(Boolean).join(' ')}
                      tabIndex={0}
                      onClick={() => setSel(c.id)}
                      onKeyDown={(e) => {
                        if (e.target === e.currentTarget && (e.key === 'Enter' || e.key === ' ')) {
                          e.preventDefault()
                          setSel(c.id)
                        }
                      }}
                    >
                      <td className="k1">
                        <span className="strong">{c.name}</span>
                      </td>
                      <td className="k2">{kindLabel(c.kind)}</td>
                      <td className="l2 mono muted">{c.fingerprint || '—'}</td>
                      <td className="l2 muted">{when(c.updated_at)}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          </section>

          <aside className="rail" aria-label="Selected credential">
            {selected && <CredentialPanel key={selected.id} c={selected} admin={can.admin} editTo={editPath(selected.id)} onDelete={() => setRemoving(selected)} />}
          </aside>
        </div>
      )}

      {removing && (
        <Confirm
          title={`Delete ${removing.name}?`}
          action="Delete"
          icon="trash"
          busy={busy}
          onCancel={() => setRemoving(null)}
          onConfirm={() => void remove()}
        >
          <p>Credentials in use by servers, inventory files, repositories, or task fields cannot be deleted until detached.</p>
        </Confirm>
      )}
      {editing && (
        <Dialog
          title={`Rename ${editing.name} or replace its value`}
          sub="A value is kept encrypted and can only be replaced, never read back."
          onClose={closeEdit}
          onSubmit={() => void updateSelected()}
          foot={
            <>
              <button className="btn" type="button" onClick={closeEdit} disabled={busy}>
                Cancel
              </button>
              <button className="btn primary" type="submit" disabled={busy || (rename.trim() === editing.name && rotateValue === '')}>
                {busy ? 'Saving…' : 'Save changes'}
              </button>
            </>
          }
        >
          <div className="field">
            <label htmlFor="cred-rename">Name</label>
            <input id="cred-rename" type="text" value={rename} onChange={(e) => setRename(e.target.value)} />
          </div>
          <div className="field">
            <label htmlFor="cred-rotate">{isSSHKeyKind(editing.kind) ? 'Replace private key' : 'Replace secret value'}</label>
            {isSSHKeyKind(editing.kind) ? (
              <textarea id="cred-rotate" className="mono" rows={4} value={rotateValue} placeholder="Leave blank to keep the current key" onChange={(e) => setRotateValue(e.target.value)} />
            ) : (
              <input id="cred-rotate" type="password" autoComplete="new-password" placeholder="Leave blank to keep the current secret" value={rotateValue} onChange={(e) => setRotateValue(e.target.value)} />
            )}
          </div>
          <Problem message={problem} />
        </Dialog>
      )}
      {toast && <Toast message={toast} onDone={clearToast} />}
    </>
  )
}

const inUse = (c: Credential) => !!c.used_by && Object.values(c.used_by).some((n) => (n ?? 0) > 0)

/** CredentialPanel is a credential's panel: the kind in the line, edit in a dialog, delete greyed while in use. */
function CredentialPanel({ c, admin, editTo, onDelete }: { c: Credential; admin: boolean; editTo: string; onDelete: () => void }) {
  const used = inUse(c)
  const usage = usedBySummary(c.used_by)
  return (
    <Panel
      kind="credential"
      id={c.id}
      name={c.name}
      line={`${kindLabel(c.kind)}. ${used ? `Used by ${usage}.` : 'Nothing uses it.'}`}
      icons={admin ? [{ icon: 'edit', label: `Rename ${c.name} or replace its value`, to: editTo, state: { dialog: true } }] : []}
      danger={
        admin
          ? used
            ? { icon: 'trash', label: `Delete ${c.name}`, off: `Delete ${c.name}: it is in use. Take it off what uses it first.` }
            : { icon: 'trash', label: `Delete ${c.name}`, onClick: onDelete }
          : null
      }
      groups={[
        {
          id: 'what',
          title: 'What it is',
          summary: `${kindLabel(c.kind)}${c.fingerprint ? `, fingerprint ${c.fingerprint.length > 24 ? `${c.fingerprint.slice(0, 24)}…` : c.fingerprint}` : ', kept encrypted'}; updated ${when(c.updated_at)}`,
          body: (
            <Pairs>
              <Pair label="Kind">{kindLabel(c.kind)}</Pair>
              <Pair label="Updated">{when(c.updated_at)}</Pair>
              {c.fingerprint && <LongValue label="Fingerprint" value={c.fingerprint} copy={`Copy the fingerprint of ${c.name}`} />}
              <Pair label="Value" wide>
                <span className="faint">Kept encrypted. Nobody can read it back.</span>
              </Pair>
            </Pairs>
          ),
        },
        {
          id: 'used',
          title: 'Used by',
          summary: used ? `Used by ${usage}` : 'Nothing uses it',
          body: (
            <>
              <Pairs>
                <Pair label="Used by" wide>
                  {used ? usage : 'Nothing'}
                </Pair>
              </Pairs>
              {used && admin && <Say>Take it off what uses it before deleting it.</Say>}
            </>
          ),
        },
      ]}
    />
  )
}
