import { ExecutionPolicy } from './ExecutionPolicy.tsx'
import { Link, useLocation, useNavigate } from 'react-router'
import { useCallback, useEffect, useMemo, useState, type FormEvent } from 'react'
import { asApiError } from '../api/client.ts'
import { projectCalls } from '../api/project-calls.ts'
import type { Environment, Project } from '../api/types.ts'
import { useClient } from '../app/client-context.ts'
import { useFrameData } from '../app/frame-data.ts'
import { ActionIcon } from '../app/icons.tsx'
import { parseId } from '../app/paths.ts'
import { Confirm, Dialog, IconButton, Problem, Toast } from '../servers/parts.tsx'
import { canOf } from '../servers/words.ts'
import { Waiting } from '../tasks/TasksPage.tsx'
import { ProjectWebhooks } from './ProjectWebhooks.tsx'

export type SettingsTab = 'general' | 'webhooks'

/** safety is an environment's safety in words, with its review rules where a second person is required (docs/api-execution.md, 19). */
const safety = (e: Environment) => {
  if (!e.protected) return 'Standard'
  if (!e.require_approval) return 'Protected'
  const extra = [e.review_by === 'self' ? 'self-review allowed' : '', e.while_review_pending === 'suspend' ? 'schedules wait while newer content waits for review' : '']
  return ['Protected, two people', ...extra.filter(Boolean)].join('; ')
}

type EnvDraft = {
  id: number
  name: string
  protected: boolean
  require_approval: boolean
  while_review_pending: 'continue' | 'suspend'
  review_by: 'second_person' | 'self'
}

export function SettingsPage({ projectId, tab = 'general' }: { projectId: number; tab?: SettingsTab }) {
  const client = useClient()
  const calls = useMemo(() => projectCalls(client, projectId), [client, projectId])
  const { onReload } = useFrameData()

  const [project, setProject] = useState<Project | null>(null)
  const [envs, setEnvs] = useState<Environment[]>([])
  const [loadError, setLoadError] = useState('')
  const [attempt, setAttempt] = useState(0)

  const [projName, setProjName] = useState('')
  const [projDesc, setProjDesc] = useState('')
  const [newEnvName, setNewEnvName] = useState('')
  const [newEnvProt, setNewEnvProt] = useState(false)
  const [newEnvReqApp, setNewEnvReqApp] = useState(false)
  const [editingEnv, setEditingEnv] = useState<EnvDraft | null>(null)
  const [hookCount, setHookCount] = useState<number | null>(null)
  const location = useLocation()
  const navigate = useNavigate()
  // An environment's dialog has its own address, …/settings/env/1.
  const envMatch = /\/settings\/env\/([^/]+)$/.exec(location.pathname)
  const envId = envMatch ? parseId(envMatch[1]) : null
  const settingsPath = `/projects/${projectId}/settings`
  const [removingEnv, setRemovingEnv] = useState<Environment | null>(null)
  const [busy, setBusy] = useState(false)
  const [problem, setProblem] = useState('')
  const [toast, setToast] = useState('')
  const clearToast = useCallback(() => setToast(''), [])

  useEffect(() => {
    const ctl = new AbortController()
    const o = { signal: ctl.signal }
    calls.webhooks(o).then(
      (l) => setHookCount(l.length),
      () => {},
    )
    Promise.all([calls.project(o), calls.environments(o)]).then(
      ([p, list]) => {
        setProject(p)
        setProjName(p.name)
        setProjDesc(p.description)
        setEnvs(list)
        setLoadError('')
      },
      (err: unknown) => {
        if (!ctl.signal.aborted) setLoadError(asApiError(err).message)
      },
    )
    return () => ctl.abort()
  }, [calls, attempt])

  if (!project) return <Waiting title="Settings" error={loadError} onRetry={() => setAttempt((n) => n + 1)} what="project settings" />

  const can = canOf(project.role)
  const envOpen = envId !== null ? (envs.find((e) => e.id === envId) ?? null) : null
  const closeEnv = () => {
    setEditingEnv(null)
    if ((location.state as { dialog?: boolean } | null)?.dialog) navigate(-1)
    else navigate(settingsPath, { replace: true })
  }
  const openEnv = (env: Environment) => navigate(`${settingsPath}/env/${env.id}`, { state: { dialog: true } })
  const draft: EnvDraft | null =
    envOpen && can.admin
      ? editingEnv?.id === envOpen.id
        ? editingEnv
        : {
            id: envOpen.id,
            name: envOpen.name,
            protected: envOpen.protected,
            require_approval: Boolean(envOpen.require_approval),
            // The conservative defaults when an older server sends neither (docs/api-execution.md, 3).
            while_review_pending: envOpen.while_review_pending ?? 'continue',
            review_by: envOpen.review_by ?? 'second_person',
          }
      : null
  const twoPeople = Boolean(draft && draft.protected && draft.require_approval)

  const saveProject = async (e: FormEvent) => {
    e.preventDefault()
    if (!projName.trim()) {
      setProblem('Project name is required.')
      return
    }
    setBusy(true)
    setProblem('')
    try {
      const updated = await calls.updateProject({ name: projName.trim(), description: projDesc })
      setProject(updated)
      onReload?.()
      setToast('Project details saved.')
    } catch (err) {
      setProblem(asApiError(err).message)
    } finally {
      setBusy(false)
    }
  }

  const addEnvironment = async (e: FormEvent) => {
    e.preventDefault()
    if (!newEnvName.trim()) {
      setProblem('Give the environment a name.')
      return
    }
    setBusy(true)
    setProblem('')
    try {
      const created = await calls.createEnvironment({
        name: newEnvName.trim(),
        protected: newEnvProt,
        ...(newEnvProt && newEnvReqApp ? { require_approval: true } : {}),
      })
      setEnvs((list) => [...list, created])
      setNewEnvName('')
      setNewEnvProt(false)
      setNewEnvReqApp(false)
      setToast(`Added environment ${created.name}.`)
    } catch (err) {
      setProblem(asApiError(err).message)
    } finally {
      setBusy(false)
    }
  }

  const saveEnvironment = async () => {
    if (!draft || !draft.name.trim()) return
    setBusy(true)
    setProblem('')
    try {
      // The review rules are accepted only where a second person is required (else 422), so they go only then.
      // review_by goes only when the person changed it: a host that locks self-review refuses any save that
      // chooses self (409 policy_locked), and an environment may still say self from a time a host allowed it.
      const storedReviewBy = envOpen?.id === draft.id ? (envOpen.review_by ?? 'second_person') : undefined
      const updated = await calls.updateEnvironment(draft.id, {
        name: draft.name.trim(),
        protected: draft.protected,
        require_approval: draft.protected && draft.require_approval,
        ...(twoPeople ? { while_review_pending: draft.while_review_pending } : {}),
        ...(twoPeople && draft.review_by !== storedReviewBy ? { review_by: draft.review_by } : {}),
      })
      setEnvs((list) => list.map((x) => (x.id === updated.id ? updated : x)))
      setEditingEnv(null)
      navigate(settingsPath, { replace: true })
      setToast(`Saved ${updated.name}: ${safety(updated).toLowerCase()}.`)
    } catch (err) {
      setProblem(asApiError(err).message)
    } finally {
      setBusy(false)
    }
  }

  const deleteEnvironment = async () => {
    if (!removingEnv) return
    setBusy(true)
    setProblem('')
    try {
      await calls.deleteEnvironment(removingEnv.id)
      const gone = removingEnv
      setRemovingEnv(null)
      setEnvs((list) => list.filter((x) => x.id !== gone.id))
      setToast(`Removed environment ${gone.name}.`)
    } catch (err) {
      setRemovingEnv(null)
      setProblem(asApiError(err).message)
    } finally {
      setBusy(false)
    }
  }

  return (
    <>
      <div className="title-row">
        <div>
          <h1>Settings</h1>
          <p className="sub">Project details, environments and webhooks for {project.name}.</p>
        </div>
      </div>
      <Problem message={problem} />

      <div className="tabs" role="tablist" aria-label="Settings">
        <Link role="tab" to={`/projects/${projectId}/settings`} aria-selected={tab === 'general'}>
          General
        </Link>
        <Link role="tab" to={`/projects/${projectId}/settings/webhooks`} aria-selected={tab === 'webhooks'}>
          Webhooks
          {hookCount !== null && <span className="n">{hookCount}</span>}
        </Link>
      </div>
      {tab === 'general' && (
        <>
      <section className="card narrow" aria-labelledby="proj-h">
        <div className="card-head">
          <h2 id="proj-h">Project</h2>
          <code className="muted">{project.slug}</code>
        </div>
        {can.admin ? (
          <form className="form" id="project-form" onSubmit={(e) => void saveProject(e)} noValidate>
            <div className="field">
              <label htmlFor="ps-name">Name</label>
              <input id="ps-name" type="text" maxLength={80} value={projName} onChange={(e) => setProjName(e.target.value)} />
            </div>
            <div className="field">
              <label htmlFor="ps-desc">Description</label>
              <textarea id="ps-desc" rows={2} value={projDesc} onChange={(e) => setProjDesc(e.target.value)} />
            </div>
            <div className="form-actions">
              <button className="btn primary" type="submit" disabled={busy}>
                {busy ? 'Saving…' : 'Save project'}
              </button>
            </div>
          </form>
        ) : (
          <dl className="facts">
            <dt>Name</dt>
            <dd>{project.name}</dd>
            <dt>Description</dt>
            <dd>{project.description || '—'}</dd>
          </dl>
        )}
      </section>

      {can.admin && project.id === projectId && <ExecutionPolicy key={projectId} projectId={projectId} />}

      <section className="card narrow" aria-labelledby="env-h">
        <div className="card-head">
          <h2 id="env-h">Environments</h2>
        </div>
        <p className="safety-help">
          Protected: a run that changes servers asks for a tick first. Two people: it also waits for a second person to approve it, and so does every schedule on
          those servers.
        </p>
        <p className="safety-help">
          Two-person approval guards against mistakes and against operators acting alone, not against an admin: an admin can switch it off, or move a server out of
          the environment, and then run alone. Each of these is recorded in History and sent to the project’s webhooks.
        </p>
        {can.admin && (
          <form className="toolbar addrow" id="env-form" onSubmit={(e) => void addEnvironment(e)}>
            <div className="filters">
              <label className="vh" htmlFor="en-name">
                Environment name
              </label>
              <input id="en-name" type="text" maxLength={60} value={newEnvName} placeholder="e.g. production" onChange={(e) => setNewEnvName(e.target.value)} />
              <label className="check">
                <input
                  id="en-prot"
                  type="checkbox"
                  checked={newEnvProt}
                  onChange={(e) => {
                    setNewEnvProt(e.target.checked)
                    if (!e.target.checked) setNewEnvReqApp(false)
                  }}
                />{' '}
                Protected
              </label>
              {newEnvProt && (
                <label className="check">
                  <input id="en-2p" type="checkbox" checked={newEnvReqApp} onChange={(e) => setNewEnvReqApp(e.target.checked)} /> 2-person approval
                </label>
              )}
              <button className="btn small" type="submit" disabled={busy || !newEnvName.trim()}>
                <ActionIcon name="plus" />
                Add environment
              </button>
            </div>
          </form>
        )}
        <div className="table-wrap">
          <table className="stack-sm calm">
            <thead>
              <tr>
                <th>Environment</th>
                <th>Safety</th>
                {can.admin && (
                  <th>
                    <span className="vh">Actions</span>
                  </th>
                )}
              </tr>
            </thead>
            <tbody>
              {envs.map((env) => (
                <tr key={env.id} data-env={env.id}>
                  <td className="k1">
                    <span className="strong">{env.name}</span>
                  </td>
                  <td className="k2">{safety(env)}</td>
                  {can.admin && (
                    <td className="act">
                      <IconButton
                        icon="edit"
                        label={`Edit ${env.name}`}
                        onClick={() => openEnv(env)}
                      />
                      <IconButton icon="trash" label={`Remove ${env.name}`} onClick={() => setRemovingEnv(env)} />
                    </td>
                  )}
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      </section>
        </>
      )}
      {tab === 'webhooks' && <ProjectWebhooks calls={calls} projectId={projectId} can={can} onToast={setToast} onCount={setHookCount} />}
      {tab === 'general' && envId !== null && !draft && (
        <Dialog small title="Only a project admin changes environments" onClose={closeEnv} foot={<button className="btn" type="button" onClick={closeEnv}>Close</button>}>
          <p>{envOpen ? `Ask a project admin of ${project.name}.` : 'There is no such environment in this project.'}</p>
        </Dialog>
      )}
      {tab === 'general' && draft && (
        <Dialog
          small
          title={`Edit ${envOpen?.name ?? ''}`}
          onClose={closeEnv}
          onSubmit={() => void saveEnvironment()}
          foot={
            <>
              <button className="btn" type="button" onClick={closeEnv} disabled={busy}>
                Cancel
              </button>
              <button className="btn primary" type="submit" disabled={busy || !draft.name.trim()}>
                {busy ? 'Saving…' : 'Save'}
              </button>
            </>
          }
        >
          <div className="field">
            <label htmlFor="env-name">Name</label>
            <input id="env-name" type="text" maxLength={60} value={draft.name} onChange={(e) => setEditingEnv({ ...draft, name: e.target.value })} />
          </div>
          <label className="check">
            <input
              type="checkbox"
              id="env-prot"
              checked={draft.protected}
              onChange={(e) => setEditingEnv({ ...draft, protected: e.target.checked, require_approval: e.target.checked ? draft.require_approval : false })}
            />{' '}
            Protected: a run that changes servers asks for a tick first
          </label>
          <label className="check">
            <input
              type="checkbox"
              id="env-two"
              checked={draft.require_approval}
              disabled={!draft.protected}
              onChange={(e) => setEditingEnv({ ...draft, require_approval: e.target.checked })}
            />{' '}
            Two people: a second person approves every run that changes servers
          </label>
          <p className="help" id="env-two-h">
            {draft.protected
              ? 'Turning this on also holds every schedule on these servers until a second person approves it.'
              : 'Only a protected environment can ask for a second person.'}
          </p>
          {twoPeople && (
            <>
              <fieldset className="field">
                <legend>While newer content waits for review</legend>
                <label className="check">
                  <input
                    type="radio"
                    name="env-wrp"
                    value="continue"
                    checked={draft.while_review_pending === 'continue'}
                    onChange={() => setEditingEnv({ ...draft, while_review_pending: 'continue' })}
                  />{' '}
                  Keep running the approved revision (the default)
                </label>
                <label className="check">
                  <input
                    type="radio"
                    name="env-wrp"
                    value="suspend"
                    checked={draft.while_review_pending === 'suspend'}
                    onChange={() => setEditingEnv({ ...draft, while_review_pending: 'suspend' })}
                  />{' '}
                  Skip each start until someone approves the newer content
                </label>
                <p className="help">
                  Newer code never runs here before it is approved, either way. Changing this holds the schedules approved here until someone reviews them again.
                </p>
              </fieldset>
              <fieldset className="field">
                <legend>Who reviews</legend>
                <label className="check">
                  <input
                    type="radio"
                    name="env-rb"
                    value="second_person"
                    checked={draft.review_by === 'second_person'}
                    onChange={() => setEditingEnv({ ...draft, review_by: 'second_person' })}
                  />{' '}
                  A second person (the default)
                </label>
                <label className="check">
                  <input type="radio" name="env-rb" value="self" checked={draft.review_by === 'self'} onChange={() => setEditingEnv({ ...draft, review_by: 'self' })} />{' '}
                  The person who asked may review their own request
                </label>
                <p className="help">
                  A self-review is recorded as a self-review, never as a second person’s approval, and stops counting once an environment it runs in needs a second
                  person. mangest can be started so that self-review is never allowed.
                </p>
              </fieldset>
            </>
          )}
        </Dialog>
      )}

      {removingEnv && (
        <Confirm
          title={`Remove ${removingEnv.name}?`}
          action="Remove"
          icon="trash"
          busy={busy}
          onCancel={() => setRemovingEnv(null)}
          onConfirm={() => void deleteEnvironment()}
        >
          Only unused environments can be removed. If servers or followed inventory files still point to {removingEnv.name}, move them first.
        </Confirm>
      )}
      {toast && <Toast message={toast} onDone={clearToast} />}
    </>
  )
}
