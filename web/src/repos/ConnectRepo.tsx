import { useEffect, useMemo, useState, type FormEvent } from 'react'
import { Link, useLocation, useNavigate } from 'react-router'
import { asApiError } from '../api/client.ts'
import { projectCalls } from '../api/project-calls.ts'
import type { Credential, Project } from '../api/types.ts'
import { useClient } from '../app/client-context.ts'
import { HostKeyDialog } from '../servers/HostKey.tsx'
import { noKey } from '../servers/hostkey-words.ts'
import { connectHostKeyPath } from '../servers/hostkey-words.ts'
import { Problem } from '../servers/parts.tsx'
import { canOf } from '../servers/words.ts'
import { Waiting } from '../tasks/TasksPage.tsx'
import { connectRepoPath, reposPath } from './paths.ts'

export function ConnectRepo({ projectId, keyDialog = false }: { projectId: number; keyDialog?: boolean }) {
  const client = useClient()
  const calls = useMemo(() => projectCalls(client, projectId), [client, projectId])
  const navigate = useNavigate()
  const location = useLocation()
  const [project, setProject] = useState<Project | null>(null)
  const [loadError, setLoadError] = useState('')
  const [attempt, setAttempt] = useState(0)

  const [name, setName] = useState('')
  const [url, setUrl] = useState('')
  const [branch, setBranch] = useState('')
  const [authCredId, setAuthCredId] = useState('')
  const [autoTasks, setAutoTasks] = useState(true)
  const [credentials, setCredentials] = useState<Credential[]>([])
  const [busy, setBusy] = useState(false)
  const [problem, setProblem] = useState('')
  const [fieldErr, setFieldErr] = useState<Record<string, string>>({})
  const [output, setOutput] = useState('')
  // The git host a connect was refused for (docs/api-slice-7.md, "Before a repository is connected").
  const [gitHost, setGitHost] = useState<{ host: string; port: number } | null>(null)
  const [keyDone, setKeyDone] = useState('')

  useEffect(() => {
    const ctl = new AbortController()
    const o = { signal: ctl.signal }
    Promise.all([calls.project(o), calls.credentials(o).catch(() => [] as Credential[])]).then(
      ([p, creds]) => {
        setProject(p)
        setCredentials(creds.filter((c) => c.kind === 'git_ssh_key' || c.kind === 'git_token'))
        setLoadError('')
      },
      (err: unknown) => {
        if (!ctl.signal.aborted) setLoadError(asApiError(err).message)
      },
    )
    return () => ctl.abort()
  }, [calls, attempt])

  if (!project) return <Waiting title="Connect repository" error={loadError} onRetry={() => setAttempt((n) => n + 1)} what="this project" />

  const can = canOf(project.role)
  if (!can.admin) {
    return (
      <>
        <div className="crumbs">
          <Link to={reposPath(projectId)}>Repositories</Link>
          <span aria-hidden="true">/</span>
          <span>Connect repository</span>
        </div>
        <div className="title-row">
          <h1>Connect repository</h1>
        </div>
        <p className="notice">Only an admin of {project.name} can connect a repository.</p>
      </>
    )
  }

  const closeKeyDialog = () => {
    if ((location.state as { dialog?: boolean } | null)?.dialog) navigate(-1)
    else navigate(connectRepoPath(projectId), { replace: true })
  }

  const submit = async (e: FormEvent) => {
    e.preventDefault()
    setProblem('')
    setFieldErr({})
    setOutput('')
    setGitHost(null)
    setKeyDone('')
    if (!name.trim()) {
      setFieldErr({ name: 'Give the repository a short name, such as ops-playbooks.' })
      return
    }
    if (!url.trim()) {
      setFieldErr({ url: 'Give a git URL or a repository path on this machine.' })
      return
    }
    setBusy(true)
    try {
      const repo = await calls.connectRepo({
        name: name.trim(),
        url: url.trim(),
        ...(branch.trim() ? { branch: branch.trim() } : {}),
        ...(authCredId ? { auth_credential_id: Number(authCredId) } : {}),
        auto_tasks: autoTasks,
      })
      navigate(reposPath(projectId, repo.id), { state: { toast: `Connected ${repo.name}.` } })
    } catch (err) {
      const ae = asApiError(err)
      const f = typeof ae.details.field === 'string' ? ae.details.field : ''
      const host = ae.details.git_host as { host?: unknown; port?: unknown } | null | undefined
      if (ae.code === 'host_key_untrusted' && host && typeof host.host === 'string') {
        setProblem(ae.message)
        setGitHost({ host: host.host, port: Number(host.port) || 22 })
      } else if (f) {
        setFieldErr({ [f]: ae.message })
      } else {
        setProblem(ae.message)
        if (typeof ae.details.output === 'string') setOutput(ae.details.output)
      }
    } finally {
      setBusy(false)
    }
  }

  return (
    <>
      <div className="crumbs">
        <Link to={reposPath(projectId)}>Repositories</Link>
        <span aria-hidden="true">/</span>
        <span>Connect repository</span>
      </div>
      <div className="title-row">
        <div>
          <h1>Connect repository</h1>
          <p className="sub">Clone a git repository read-only into {project.name}.</p>
        </div>
      </div>
      {/* A run's playbook runs as mangest's own OS user, with mangest's data folder
          in reach. Nothing here claims a boundary mangest does not make. */}
      <p className="notice" id="cr-trust">
        When a run starts, the playbooks, roles, variable files and ansible.cfg in this repository run as mangest’s own user on this machine, with no
        sandbox. Whoever can push to it can read every credential mangest holds, in every project, and act as mangest. Connect only a repository whose
        writers you trust as much as whoever runs mangest.
      </p>
      <Problem message={problem} />
      {gitHost && (
        <p>
          <Link className="btn small" to={connectHostKeyPath(projectId)} state={{ dialog: true }}>
            Confirm host key
          </Link>
        </p>
      )}
      {keyDone && (
        <p className="notice calm" role="status">
          {keyDone}
        </p>
      )}
      {output && (
        <details className="nt">
          <summary>Git output</summary>
          <pre className="output">{output}</pre>
        </details>
      )}
      <section className="card narrow">
        <form className="form" id="connect-repo-form" onSubmit={(e) => void submit(e)} noValidate>
          <div className="field">
            <label htmlFor="cr-name">Name</label>
            <input
              id="cr-name"
              type="text"
              maxLength={63}
              value={name}
              onChange={(e) => setName(e.target.value)}
              placeholder="ops-playbooks"
            />
            {fieldErr.name ? <p className="field-err">{fieldErr.name}</p> : <p className="help">Lower-case letters, digits, and hyphens.</p>}
          </div>
          <div className="field">
            <label htmlFor="cr-url">Git URL or local path</label>
            <input
              id="cr-url"
              type="text"
              value={url}
              onChange={(e) => setUrl(e.target.value)}
              placeholder="git@git.example:team/ops.git or /srv/git/ops.git"
            />
            {fieldErr.url ? (
              <p className="field-err">{fieldErr.url}</p>
            ) : (
              <p className="help">mangest only reads this repository. Do not put a password or token in the URL.</p>
            )}
          </div>
          <div className="field">
            <label htmlFor="cr-branch">Branch</label>
            <input id="cr-branch" type="text" value={branch} onChange={(e) => setBranch(e.target.value)} placeholder="Default branch" />
            {fieldErr.branch ? <p className="field-err">{fieldErr.branch}</p> : <p className="help">Leave blank to follow the repository's default branch.</p>}
          </div>
          <div className="field">
            <label htmlFor="cr-auth">Auth credential</label>
            {credentials.length > 0 ? (
              <>
                <select id="cr-auth" value={authCredId} onChange={(e) => setAuthCredId(e.target.value)}>
                  <option value="">None (public or local repository)</option>
                  {credentials.map((c) => (
                    <option key={c.id} value={String(c.id)}>
                      {c.name} ({c.kind === 'git_ssh_key' ? 'SSH key' : 'Token'})
                    </option>
                  ))}
                </select>
                {fieldErr.auth_credential_id && <p className="field-err">{fieldErr.auth_credential_id}</p>}
              </>
            ) : (
              <p className="help" id="cr-auth">
                No Git SSH key or token saved yet. Public or local repositories need none; for a private repository,{' '}
                <Link className="ulink" to={`/projects/${projectId}/credentials`}>
                  add a Git credential
                </Link>{' '}
                first.
              </p>
            )}
          </div>
          <label className="check">
            <input type="checkbox" id="cr-auto" checked={autoTasks} onChange={(e) => setAutoTasks(e.target.checked)} /> Make a task for each playbook automatically
          </label>
          <div className="form-actions">
            <Link className="btn" to={reposPath(projectId)}>
              Cancel
            </Link>
            <button className="btn primary" type="submit" disabled={busy}>
              {busy ? 'Connecting…' : 'Connect repository'}
            </button>
          </div>
        </form>
      </section>
      {keyDialog && gitHost && url.trim() && (
        <HostKeyDialog
          name={gitHost.host}
          host={gitHost.host}
          port={gitHost.port}
          known={noKey}
          kind="git"
          probe={(signal) => calls.probeGitUrl(url.trim(), { signal })}
          confirm={(f) => calls.trustGitUrl(url.trim(), f)}
          onClose={closeKeyDialog}
          onDone={() => {
            setProblem('')
            setKeyDone(`Confirmed the host key of ${gitHost.host}. Connect the repository again.`)
            setGitHost(null)
            closeKeyDialog()
          }}
        />
      )}
    </>
  )
}
