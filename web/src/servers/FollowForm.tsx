import { useCallback, useEffect, useState, type FormEvent } from 'react'
import { Link, useNavigate } from 'react-router'
import { asApiError } from '../api/client.ts'
import type { ProjectCalls } from '../api/project-calls.ts'
import type { InventoryPreview, InventorySource, Repository } from '../api/types.ts'
import { credentialsPath } from '../credentials/words.ts'
import { Confirm, Problem, Toast } from './parts.tsx'
import { plural, serversPath, whereOf, type Flash } from './words.ts'
import type { Base } from './serverForm.ts'

type FileChoice = { key: string; repo: Repository; path: string; source: InventorySource | null }

/**
 * FollowForm picks a repository's inventory file, shows what following it
 * would give, and follows it. A file already followed can be read again or
 * no longer followed.
 */
export function FollowForm({ calls, base }: { calls: ProjectCalls; base: Base }) {
  const navigate = useNavigate()
  const back = serversPath(base.project.id)
  const [files, setFiles] = useState<FileChoice[] | null>(null)
  const [servers, setServers] = useState(base.servers)
  const [problem, setProblem] = useState('')
  const [chosen, setChosen] = useState('')
  const [read, setRead] = useState<{ key: string; preview: InventoryPreview | null; error: string } | null>(null)
  const [env, setEnv] = useState(String(base.environments[0]?.id ?? ''))
  const [user, setUser] = useState('')
  const [keyPath, setKeyPath] = useState('')
  const [sshCredId, setSshCredId] = useState('')
  const [becomeCredId, setBecomeCredId] = useState('')
  const [sudo, setSudo] = useState(false)
  const [busy, setBusy] = useState(false)
  const [stopping, setStopping] = useState(false)
  const [toast, setToast] = useState('')
  const clearToast = useCallback(() => setToast(''), [])

  const loadFiles = useCallback(
    async (signal?: AbortSignal) => {
      const o = { signal }
      const [repos, sources] = await Promise.all([calls.repositories(o), calls.sources(o)])
      const scans = await Promise.all(repos.map((r) => calls.scan(r.id, o)))
      return repos.flatMap((repo, i) =>
        (scans[i].inventories ?? []).map((path) => ({
          key: `${repo.id}:${path}`,
          repo,
          path,
          source: sources.find((f) => f.repository_id === repo.id && f.path === path) ?? null,
        })),
      )
    },
    [calls],
  )

  useEffect(() => {
    const ctl = new AbortController()
    loadFiles(ctl.signal).then(
      (list) => {
        setFiles(list)
        setChosen((c) => (list.some((x) => x.key === c) ? c : (list.find((x) => !x.source)?.key ?? list[0]?.key ?? '')))
      },
      (err: unknown) => {
        if (!ctl.signal.aborted) setProblem(asApiError(err).message)
      },
    )
    return () => ctl.abort()
  }, [loadFiles])

  const file = files?.find((x) => x.key === chosen) ?? null
  const fileRepo = file?.repo.id
  const filePath = file?.path

  useEffect(() => {
    if (fileRepo === undefined || filePath === undefined) return
    const ctl = new AbortController()
    const key = `${fileRepo}:${filePath}`
    calls.preview(fileRepo, filePath, { signal: ctl.signal }).then(
      (preview) => setRead({ key, preview, error: '' }),
      (err: unknown) => {
        if (!ctl.signal.aborted) setRead({ key, preview: null, error: asApiError(err).message })
      },
    )
    return () => ctl.abort()
  }, [calls, fileRepo, filePath])
  // A read of another file than the one now chosen is not shown.
  const current = read && file && read.key === file.key ? read : null
  const preview = current?.preview ?? null
  const previewError = current?.error ?? ''

  if (files === null) {
    return problem ? <Problem message={problem} /> : <p className="muted" role="status">Looking for inventory files…</p>
  }
  if (files.length === 0) {
    return (
      <section className="card narrow">
        <p className="empty">
          No repository in this project has an inventory file. Connect a repository that has one, or{' '}
          <Link className="ulink" to={`${back}/new`}>
            add servers by hand
          </Link>
          .
        </p>
      </section>
    )
  }

  const hosts = preview ? [...preview.hosts] : []
  const mine = (name: string) => servers.find((s) => s.name === name) ?? null
  // A host already here from this very file is not new; one from elsewhere is skipped by the read.
  hosts.sort((a, b) => Number(!!mine(a.name)) - Number(!!mine(b.name)))
  const fresh = hosts.filter((h) => !mine(h.name)).length
  const followed = file?.source ?? null

  const sshKeys = base.credentials ? base.credentials.filter((c) => c.kind === 'ssh_key') : []
  const becomeCreds = base.credentials ? base.credentials.filter((c) => c.kind === 'become_password') : []
  const isAdmin = base.project.role === 'admin'

  const refresh = async () => {
    const [list, after] = await Promise.all([loadFiles(), calls.servers()])
    setFiles(list)
    setServers(after)
  }

  const follow = async (e: FormEvent) => {
    e.preventDefault()
    if (!file || busy) return
    setBusy(true)
    setProblem('')
    try {
      const src = await calls.follow({
        repository_id: file.repo.id,
        path: file.path,
        environment_id: Number(env),
        ssh_user: user.trim(),
        ssh_key_path: keyPath.trim(),
        ...(sshCredId ? { ssh_credential_id: Number(sshCredId) } : {}),
        ...(becomeCredId ? { become_credential_id: Number(becomeCredId) } : {}),
        uses_sudo: sudo,
      })
      const flash: Flash = { toast: `Now following ${src.path}: ${plural(src.server_count, 'server')}.` }
      navigate(back, { state: flash })
    } catch (err) {
      setProblem(asApiError(err).message)
      setBusy(false)
    }
  }

  const readAgain = async () => {
    if (!followed || busy) return
    setBusy(true)
    setProblem('')
    try {
      const src = await calls.readAgain(followed.id)
      await refresh()
      setToast(
        src.status === 'read'
          ? `Read ${src.path} again: ${plural(src.server_count, 'server')}.`
          : `${src.path} could not be read: ${src.error}`,
      )
    } catch (err) {
      setProblem(asApiError(err).message)
    } finally {
      setBusy(false)
    }
  }

  const unfollow = async () => {
    if (!followed) return
    setBusy(true)
    setProblem('')
    try {
      await calls.unfollow(followed.id)
      const flash: Flash = { toast: `No longer following ${followed.path}. Its servers were removed; past runs keep their results.` }
      navigate(back, { state: flash })
    } catch (err) {
      setProblem(asApiError(err).message)
      setBusy(false)
      setStopping(false)
    }
  }

  return (
    <form className="card form narrow" aria-label="Follow an inventory file" noValidate onSubmit={(e) => void follow(e)}>
      <div className="field">
        <label htmlFor="i-file">Inventory file</label>
        <select id="i-file" value={chosen} onChange={(e) => setChosen(e.target.value)}>
          {files.map((x) => (
            <option key={x.key} value={x.key}>
              {x.repo.name} / {x.path}
              {x.source ? ' (followed)' : ''}
            </option>
          ))}
        </select>
        {preview && (
          <small>
            {followed ? 'mangest already follows this file. ' : ''}
            {plural(hosts.length, 'server')} in the file,{' '}
            {fresh ? `${fresh} not in mangest yet` : 'all of them already in mangest'}.
          </small>
        )}
      </div>
      {previewError ? (
        <Problem message={previewError} />
      ) : !preview ? (
        <p className="muted small" role="status">
          Reading the file…
        </p>
      ) : (
        <>
          {hosts.length > 0 && (
            <div className="table-wrap">
              <table className="stack-sm preview">
                <thead>
                  <tr>
                    <th>Server</th>
                    <th>Address</th>
                    <th>Group</th>
                    <th>In mangest</th>
                  </tr>
                </thead>
                <tbody>
                  {hosts.map((h) => {
                    const have = !!mine(h.name)
                    return (
                      <tr key={h.name} className={have ? 'off' : ''}>
                        <td className="k1">
                          <span className="strong">{h.name}</span>
                        </td>
                        <td className="l2 mono muted">
                          {h.connection === 'local' ? whereOf(h) : `${whereOf(h)}:${h.ssh_port}`}
                        </td>
                        <td className="l2 muted">{h.groups.join(', ') || 'None'}</td>
                        <td className="k2">
                          {have ? 'Already here' : <span className="state positive"><i className="dot" />New</span>}
                        </td>
                      </tr>
                    )
                  })}
                </tbody>
              </table>
            </div>
          )}
          {preview.skipped.length > 0 && (
            <div className="help skipped">
              <p>{plural(preview.skipped.length, 'host')} in the file will be left out:</p>
              <ul>
                {preview.skipped.map((s) => (
                  <li key={s.name}>
                    <span className="strong">{s.name}</span>: {s.reason}
                  </li>
                ))}
              </ul>
            </div>
          )}
        </>
      )}
      {followed ? (
        <dl className="facts">
          <dt>Environment</dt>
          <dd>{followed.environment.name}</dd>
          <dt>Login user</dt>
          <dd className="mono">{followed.ssh_user || 'As the file says'}</dd>
          <dt>SSH key file</dt>
          <dd className="mono">{followed.ssh_key_path || 'As the repository says'}</dd>
          <dt>Admin rights</dt>
          <dd>{followed.uses_sudo ? 'Yes, with sudo' : 'No'}</dd>
        </dl>
      ) : (
        <>
          <div className="trio">
            <div className="field">
              <label htmlFor="i-user">Login user</label>
              <input id="i-user" type="text" placeholder="As the file says" value={user} onChange={(e) => setUser(e.target.value)} autoComplete="off" />
            </div>
            <div className="field">
              <label htmlFor="i-env">Environment</label>
              <select id="i-env" value={env} onChange={(e) => setEnv(e.target.value)}>
                {base.environments.map((x) => (
                  <option key={x.id} value={String(x.id)}>
                    {x.name}
                  </option>
                ))}
              </select>
            </div>
            <div className="field">
              <label htmlFor="i-key">SSH key file</label>
              <input id="i-key" type="text" className="mono" placeholder="As the repository says" value={keyPath} onChange={(e) => setKeyPath(e.target.value)} autoComplete="off" />
            </div>
          </div>
          {base.credentials !== null && (
            <div className={becomeCreds.length > 0 ? 'pair' : undefined}>
              <div className="field">
                {sshKeys.length > 0 && <label htmlFor="i-ssh-cred">SSH key credential</label>}
                {sshKeys.length > 0 ? (
                  <select id="i-ssh-cred" value={sshCredId} onChange={(e) => setSshCredId(e.target.value)}>
                    <option value="">None (use path or repository setting)</option>
                    {sshKeys.map((c) => (
                      <option key={c.id} value={String(c.id)}>
                        {c.name}
                      </option>
                    ))}
                  </select>
                ) : (
                  <p className="help">
                    No SSH key saved in this project yet.{' '}
                    {isAdmin && (
                      <Link className="ulink" to={credentialsPath(base.project.id)}>
                        Add an SSH key
                      </Link>
                    )}
                  </p>
                )}
              </div>
              {becomeCreds.length > 0 && (
                <div className="field">
                  <label htmlFor="i-become-cred">Sudo password credential</label>
                  <select id="i-become-cred" value={becomeCredId} onChange={(e) => setBecomeCredId(e.target.value)}>
                    <option value="">None (passwordless sudo)</option>
                    {becomeCreds.map((c) => (
                      <option key={c.id} value={String(c.id)}>
                        {c.name}
                      </option>
                    ))}
                  </select>
                </div>
              )}
            </div>
          )}
          <label className="check">
            <input type="checkbox" id="i-sudo" checked={sudo} onChange={(e) => setSudo(e.target.checked)} /> Tasks need
            administrator rights (sudo) on these servers
          </label>
        </>
      )}
      <p className="help">
        From then on the file is the list. After every sync mangest reads it again: a server added to the file appears
        here and is tested, a changed address is updated, and a server taken out of the file is kept for its history
        but can no longer be picked. Leave the login user and key file empty to log in the way the repository says; a
        value here replaces it for every server from this file.
      </p>
      <Problem message={problem} />
      <div className="form-actions">
        {followed ? (
          <>
            <button className="btn danger" type="button" disabled={busy} onClick={() => setStopping(true)}>
              Stop following
            </button>
            <button className="btn primary" type="button" disabled={busy} onClick={() => void readAgain()}>
              {busy ? 'Reading…' : 'Read it again'}
            </button>
          </>
        ) : (
          <>
            <Link className="btn" to={back}>
              Cancel
            </Link>
            <button className="btn primary" type="submit" disabled={busy || !preview || !env}>
              {busy ? 'Following…' : 'Follow this file'}
            </button>
          </>
        )}
      </div>
      {stopping && followed && (
        <Confirm
          title={`Stop following ${followed.path}?`}
          action="Stop following"
          busy={busy}
          onCancel={() => setStopping(false)}
          onConfirm={() => void unfollow()}
        >
          <p>
            Its {plural(followed.server_count, 'server')} leave {base.project.name}. Past runs keep their results. The
            file and the servers themselves are not changed.
          </p>
        </Confirm>
      )}
      {toast && <Toast message={toast} onDone={clearToast} />}
    </form>
  )
}
