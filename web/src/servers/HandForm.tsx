import { useState, type FormEvent } from 'react'
import { Link, useNavigate } from 'react-router'
import { ApiError, asApiError } from '../api/client.ts'
import type { ProjectCalls } from '../api/project-calls.ts'
import type { NewServer, Server, ServerChange } from '../api/types.ts'
import { Problem } from './parts.tsx'
import { serversPath, type Flash } from './words.ts'
import type { Base } from './serverForm.ts'

type Field = 'name' | 'address' | 'ssh_user' | 'ssh_port' | 'ssh_key_path' | 'ssh_credential_id' | 'become_credential_id' | 'groups' | 'environment_id'

/** HandForm adds one server by hand and tests it, or edits an existing manual server. */
export function HandForm({ calls, base, initial }: { calls: ProjectCalls; base: Base; initial?: Server }) {
  const navigate = useNavigate()
  const back = initial ? serversPath(base.project.id, initial.id) : serversPath(base.project.id)
  const [name, setName] = useState(initial?.name ?? '')
  const [env, setEnv] = useState(String(initial?.environment.id ?? base.environments[0]?.id ?? ''))
  const [conn, setConn] = useState<'ssh' | 'local'>(initial?.connection ?? 'ssh')
  const [address, setAddress] = useState(initial?.address ?? '')
  const [user, setUser] = useState(initial?.ssh_user ?? '')
  const [port, setPort] = useState(String(initial?.ssh_port || 22))
  const [keyPath, setKeyPath] = useState(initial?.ssh_key_path ?? '')
  const [sshCredId, setSshCredId] = useState(initial?.ssh_credential_id ? String(initial.ssh_credential_id) : '')
  const [becomeCredId, setBecomeCredId] = useState(initial?.become_credential_id ? String(initial.become_credential_id) : '')
  const [groups, setGroups] = useState(initial ? initial.groups.join(', ') : '')
  const [sudo, setSudo] = useState(initial ? initial.uses_sudo : true)
  const [busy, setBusy] = useState(false)
  const [problem, setProblem] = useState('')
  const [bad, setBad] = useState<{ field: Field; message: string } | null>(null)

  const submit = async (e: FormEvent) => {
    e.preventDefault()
    if (busy) return
    setProblem('')
    setBad(null)
    if (conn === 'ssh' && !/^[0-9]{1,5}$/.test(port.trim())) {
      setBad({ field: 'ssh_port', message: 'Give the port as a number, such as 22.' })
      return
    }
    const parsedGroups = groups
      .split(',')
      .map((g) => g.trim())
      .filter(Boolean)

    if (initial) {
      const patch: ServerChange = {}
      const trimmedName = name.trim()
      if (trimmedName !== initial.name) patch.name = trimmedName
      if (env && Number(env) !== initial.environment.id) patch.environment_id = Number(env)
      const normNext = [...new Set(parsedGroups)].sort()
      const normInit = [...initial.groups].sort()
      if (normNext.length !== normInit.length || normNext.some((g, i) => g !== normInit[i])) {
        patch.groups = parsedGroups
      }
      if (sudo !== initial.uses_sudo) patch.uses_sudo = sudo
      if (conn === 'ssh') {
        if (address.trim() !== initial.address) patch.address = address.trim()
        if (user.trim() !== initial.ssh_user) patch.ssh_user = user.trim()
        const portNum = Number(port.trim())
        if (portNum !== initial.ssh_port) patch.ssh_port = portNum
        if (keyPath.trim() !== initial.ssh_key_path) patch.ssh_key_path = keyPath.trim()
        const nextSSHCred = sshCredId ? Number(sshCredId) : null
        if (nextSSHCred !== (initial.ssh_credential_id ?? null)) patch.ssh_credential_id = nextSSHCred
      }
      const nextBecomeCred = becomeCredId ? Number(becomeCredId) : null
      if (nextBecomeCred !== (initial.become_credential_id ?? null)) patch.become_credential_id = nextBecomeCred
      if (Object.keys(patch).length === 0) {
        navigate(back, { state: { toast: `${initial.name}: no changes.` } satisfies Flash })
        return
      }
      setBusy(true)
      try {
        const updated = await calls.updateServer(initial.id, patch)
        const flash: Flash = {
          toast:
            updated.status === 'not_tested' && initial.status !== 'not_tested'
              ? `Saved ${updated.name}. Test the connection again when ready.`
              : `Saved ${updated.name}.`,
        }
        navigate(serversPath(base.project.id, updated.id), { state: flash })
      } catch (err) {
        const e2 = asApiError(err)
        const field = e2 instanceof ApiError ? (e2.details.field as Field | undefined) : undefined
        if (e2.code === 'validation_error' && field && fieldIds[field]) setBad({ field, message: e2.message })
        else setProblem(e2.message)
        setBusy(false)
      }
      return
    }

    const body: NewServer = {
      name: name.trim(),
      connection: conn,
      groups: parsedGroups,
      uses_sudo: sudo,
    }
    if (env) body.environment_id = Number(env)
    if (conn === 'ssh') {
      body.address = address.trim()
      body.ssh_user = user.trim()
      body.ssh_port = Number(port.trim())
      if (keyPath.trim()) body.ssh_key_path = keyPath.trim()
      if (sshCredId) body.ssh_credential_id = Number(sshCredId)
    }
    if (becomeCredId) body.become_credential_id = Number(becomeCredId)
    setBusy(true)
    try {
      const s = await calls.addServer(body)
      const flash: Flash = {
        toast: s.status === 'ready' ? `Added ${s.name}. It is ready.` : `Added ${s.name}. ${s.status_reason || 'Its test did not pass.'}`,
      }
      navigate(serversPath(base.project.id, s.id), { state: flash })
    } catch (err) {
      const e2 = asApiError(err)
      const field = e2 instanceof ApiError ? (e2.details.field as Field | undefined) : undefined
      if (e2.code === 'validation_error' && field && fieldIds[field]) setBad({ field, message: e2.message })
      else setProblem(e2.message)
      setBusy(false)
    }
  }

  const creds = base.credentials ?? []
  const err = (f: Field) => (bad?.field === f ? bad.message : '')
  const inv = (f: Field) => (bad?.field === f ? true : undefined)

  return (
    <form className="card form narrow" aria-label={initial ? `Edit ${initial.name}` : 'Add one by hand'} noValidate onSubmit={(e) => void submit(e)}>
      <div className="pair">
        <div className="field">
          <label htmlFor="s-name">Name</label>
          <input id="s-name" type="text" placeholder="web-5" autoComplete="off" aria-describedby="s-name-h s-name-e" aria-invalid={inv('name')} value={name} onChange={(e) => setName(e.target.value)} />
          <small id="s-name-h">Lower-case letters, digits and hyphens.</small>
          <span className="error-text" id="s-name-e" role="alert">{err('name')}</span>
        </div>
        <div className="field">
          <label htmlFor="s-env">Environment</label>
          <select id="s-env" aria-describedby="s-env-h s-env-e" aria-invalid={inv('environment_id')} value={env} onChange={(e) => setEnv(e.target.value)}>
            {base.environments.map((x) => (
              <option key={x.id} value={String(x.id)}>
                {x.name}
              </option>
            ))}
          </select>
          <small id="s-env-h">Servers in a protected environment are called out before every run.</small>
          <span className="error-text" id="s-env-e" role="alert">{err('environment_id')}</span>
        </div>
      </div>
      {initial ? (
        <div className="field">
          <span className="label">How to reach it</span>
          <p className="muted small" style={{ marginTop: 4 }}>
            {conn === 'local' ? 'This machine (local)' : 'Over SSH'} — cannot be changed
          </p>
        </div>
      ) : (
        <fieldset className="field" style={{ border: 0 }}>
          <legend className="label" style={{ marginBottom: 6 }}>
            How to reach it
          </legend>
          <div className="radios two">
            <label className="radio-row">
              <input type="radio" name="s-conn" value="ssh" checked={conn === 'ssh'} onChange={() => setConn('ssh')} />
              <span className="strong">Over SSH</span>
              <span className="help">Any Linux server mangest can reach.</span>
            </label>
            <label className="radio-row">
              <input type="radio" name="s-conn" value="local" checked={conn === 'local'} onChange={() => setConn('local')} />
              <span className="strong">It is this machine</span>
              <span className="help">The machine mangest runs on.</span>
            </label>
          </div>
        </fieldset>
      )}
      {conn === 'ssh' && (
        <>
          <div className="trio addr">
            <div className="field">
              <label htmlFor="s-addr">Address</label>
              <input id="s-addr" type="text" placeholder="192.0.2.14" aria-describedby="s-addr-e" aria-invalid={inv('address')} value={address} onChange={(e) => setAddress(e.target.value)} />
              <span className="error-text" id="s-addr-e" role="alert">{err('address')}</span>
            </div>
            <div className="field">
              <label htmlFor="s-user">Login user</label>
              <input id="s-user" type="text" placeholder="deploy" aria-describedby="s-user-e" aria-invalid={inv('ssh_user')} value={user} onChange={(e) => setUser(e.target.value)} />
              <span className="error-text" id="s-user-e" role="alert">{err('ssh_user')}</span>
            </div>
            <div className="field">
              <label htmlFor="s-port">Port</label>
              <input id="s-port" type="text" inputMode="numeric" aria-describedby="s-port-e" aria-invalid={inv('ssh_port')} value={port} onChange={(e) => setPort(e.target.value)} />
              <span className="error-text" id="s-port-e" role="alert">{err('ssh_port')}</span>
            </div>
          </div>
          <div className="field">
            <label htmlFor="s-key">SSH key file</label>
            <input id="s-key" className="mono" type="text" placeholder="/home/mangest/.ssh/id_ed25519" aria-describedby="s-key-h s-key-e" aria-invalid={inv('ssh_key_path')} value={keyPath} onChange={(e) => setKeyPath(e.target.value)} />
            <small id="s-key-h">A path on the machine mangest runs on, or pick an encrypted SSH key credential below.</small>
            <span className="error-text" id="s-key-e" role="alert">{err('ssh_key_path')}</span>
          </div>
          {creds.some((c) => c.kind === 'ssh_key') && (
            <div className="field">
              <label htmlFor="s-ssh-cred">SSH key credential</label>
              <select id="s-ssh-cred" value={sshCredId} onChange={(e) => setSshCredId(e.target.value)}>
                <option value="">None (use SSH key file path)</option>
                {creds.filter((c) => c.kind === 'ssh_key').map((c) => (
                  <option key={c.id} value={String(c.id)}>
                    {c.name}
                  </option>
                ))}
              </select>
            </div>
          )}
        </>
      )}
      {creds.some((c) => c.kind === 'become_password') && (
        <div className="field">
          <label htmlFor="s-become-cred">Sudo password credential</label>
          <select id="s-become-cred" value={becomeCredId} onChange={(e) => setBecomeCredId(e.target.value)}>
            <option value="">None (passwordless sudo)</option>
            {creds.filter((c) => c.kind === 'become_password').map((c) => (
              <option key={c.id} value={String(c.id)}>
                {c.name}
              </option>
            ))}
          </select>
        </div>
      )}
      <div className="field">
        <label htmlFor="s-groups">Groups</label>
        <input id="s-groups" type="text" placeholder="web" aria-describedby="s-groups-h s-groups-e" aria-invalid={inv('groups')} value={groups} onChange={(e) => setGroups(e.target.value)} />
        <small id="s-groups-h">Some tasks only run on one group. Separate several with commas.</small>
        <span className="error-text" id="s-groups-e" role="alert">{err('groups')}</span>
      </div>
      <label className="check">
        <input type="checkbox" id="s-sudo" checked={sudo} onChange={(e) => setSudo(e.target.checked)} /> Tasks need administrator
        rights (sudo) on this server
      </label>
      <Problem message={problem} />
      <div className="form-actions">
        <Link className="btn" to={back}>
          Cancel
        </Link>
        <button className="btn primary" type="submit" disabled={busy}>
          {initial ? (busy ? 'Saving…' : 'Save changes') : busy ? 'Adding and testing…' : 'Add and test'}
        </button>
      </div>
    </form>
  )
}

const fieldIds: Record<Field, string> = {
  name: 's-name',
  address: 's-addr',
  ssh_user: 's-user',
  ssh_port: 's-port',
  ssh_key_path: 's-key',
  ssh_credential_id: 's-ssh-cred',
  become_credential_id: 's-become-cred',
  groups: 's-groups',
  environment_id: 's-env',
}
