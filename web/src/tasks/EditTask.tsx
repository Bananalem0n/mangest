// Editing a task's definition, which saves a new version, and making a new
// task from a playbook in a repository. A file task has no definition to
// edit here: it says where to change it. Who may run a task is set on the
// Access pages.

import { useEffect, useMemo, useState, type FormEvent } from 'react'
import { Link, useLocation, useNavigate } from 'react-router'
import { ApiError, asApiError } from '../api/client.ts'
import { projectCalls } from '../api/project-calls.ts'
import type { Credential, CredentialKind, FieldKind, Playbook, Project, Repository, Task, TaskField } from '../api/types.ts'
import { useClient } from '../app/client-context.ts'
import { RunAccess } from '../access/RunAccess.tsx'
import { ActionIcon } from '../app/icons.tsx'
import { CREDENTIAL_KINDS } from '../credentials/words.ts'
import { Problem, Toast } from '../servers/parts.tsx'
import { canOf } from '../servers/words.ts'
import { PinnedServers } from './PinnedServers.tsx'
import { StandardSwitch } from '../standards/StandardSwitch.tsx'
import { Waiting } from './TasksPage.tsx'
import { minutesWord, tasksPath } from './words.ts'

const TIMEOUTS = [600, 1800, 3600, 4 * 3600, 12 * 3600]
const KINDS: [FieldKind, string][] = [
  ['text', 'Text'],
  ['number', 'Number'],
  ['yes_no', 'Yes or no'],
  ['choice', 'One of a list'],
  ['credential', 'Credential secret'],
]

/** A form field as the editor holds it: every value as the person typed it. */
type DraftField = {
  variable: string
  label: string
  kind: FieldKind
  default: string
  choices: string
  help: string
  required: boolean
  credential_kind: CredentialKind
  credential_id: string
}

type Draft = { name: string; summary: string; guidance: string; changes_servers: boolean; timeout_seconds: number; fields: DraftField[]; note: string }

const toDraftField = (f: TaskField): DraftField => ({
  variable: f.variable,
  label: f.label,
  kind: f.kind,
  default: f.default === null || f.default === undefined ? '' : String(f.default),
  choices: f.choices.map(String).join(', '),
  help: f.help,
  required: f.required,
  credential_kind: f.credential_kind ?? 'secret',
  credential_id: f.credential_id ? String(f.credential_id) : '',
})

/** toField turns a draft row into the contract's field, keeping a number a number. */
function toField(d: DraftField): TaskField {
  if (d.kind === 'credential') {
    return {
      variable: d.variable.trim(),
      label: d.label.trim(),
      kind: d.kind,
      default: null,
      choices: [],
      help: d.help.trim(),
      required: d.required,
      credential_kind: d.credential_kind || 'secret',
      credential_id: d.credential_id ? Number(d.credential_id) : null,
    }
  }
  const choices = d.kind === 'choice' ? d.choices.split(',').map((x) => x.trim()).filter(Boolean) : []
  let def: TaskField['default'] = null
  if (d.default.trim() !== '') {
    if (d.kind === 'number') def = Number(d.default)
    else if (d.kind === 'yes_no') def = d.default === 'true'
    else def = d.default
  }
  return { variable: d.variable.trim(), label: d.label.trim(), kind: d.kind, default: def, choices, help: d.help.trim(), required: d.required }
}

/** fieldProblem names the field a validation_error points at, such as fields.2.variable. */
function fieldProblem(err: ApiError): string {
  const f = (err.details as { field?: string } | undefined)?.field
  return f ? `${err.message} (${f})` : err.message
}

export function EditTask({ projectId, taskId }: { projectId: number; taskId: number }) {
  const client = useClient()
  const calls = useMemo(() => projectCalls(client, projectId), [client, projectId])
  const navigate = useNavigate()
  const [loaded, setLoaded] = useState<{ project: Project; task: Task; credentials: Credential[] } | null>(null)
  const [loadError, setLoadError] = useState('')
  const [attempt, setAttempt] = useState(0)
  const [draft, setDraft] = useState<Draft | null>(null)
  const [problem, setProblem] = useState('')
  const [changedTo, setChangedTo] = useState<number | null>(null)
  const [drafting, setDrafting] = useState(false)
  const [draftNotes, setDraftNotes] = useState<string[]>([])
  const [busy, setBusy] = useState(false)
  const shown = useLocation().state as { toast?: string } | null
  const [toast, setToast] = useState(shown?.toast ?? '')
  const copyIt = async () => {
    if (!loaded) return
    setProblem('')
    try {
      const made = await calls.copyTask(loaded.task.id)
      navigate(tasksPath(projectId, made.id, '/edit'), { state: { toast: `Copied. ${made.name} is yours to edit.` } })
    } catch (err) {
      setProblem(asApiError(err).message)
    }
  }
  const accessSaved = (task: Task) => {
    setLoaded((l) => l && { ...l, task })
    setToast(`Saved who can run ${task.name}.`)
  }
  const pinsSaved = (task: Task) => {
    setLoaded((l) => l && { ...l, task })
    setToast(`Saved pinned servers for ${task.name}.`)
  }
  const standardSaved = (task: Task) => {
    setLoaded((l) => l && { ...l, task })
    setToast(task.standard ? `${task.name} is a standard now. Its servers show on the Standards page.` : `${task.name} is no longer a standard.`)
  }
  useEffect(() => {
    const ctl = new AbortController()
    const o = { signal: ctl.signal }
    Promise.all([calls.project(o), calls.task(taskId, o), calls.credentials(o).catch(() => [] as Credential[])]).then(
      ([project, task, credentials]) => {
        setLoaded({ project, task, credentials })
        setDraft({
          name: task.name,
          summary: task.summary,
          guidance: task.guidance,
          changes_servers: task.changes_servers,
          timeout_seconds: task.timeout_seconds,
          fields: task.fields.map(toDraftField),
          note: '',
        })
        setChangedTo(null)
        setLoadError('')
      },
      (err: unknown) => {
        if (!ctl.signal.aborted) setLoadError(asApiError(err).message)
      },
    )
    return () => ctl.abort()
  }, [calls, taskId, attempt])

  if (!loaded || !draft) return <Waiting title="Edit task" error={loadError} onRetry={() => setAttempt((n) => n + 1)} what="the task" />
  const { project, task: t } = loaded
  const back = tasksPath(project.id, t.id)
  const crumbs = (
    <nav className="crumbs" aria-label="Breadcrumb">
      <Link to={tasksPath(project.id)}>Tasks</Link>
      <span aria-hidden="true">/</span>
      <Link to={back}>{t.name}</Link>
      <span aria-hidden="true">/</span>
      <span>Edit</span>
    </nav>
  )
  if (!canOf(project.role).admin) {
    return (
      <>
        {crumbs}
        <div className="title-row">
          <h1>Edit {t.name}</h1>
        </div>
        <p className="empty">Only a project admin can change a task.</p>
      </>
    )
  }
  if (t.origin === 'file') {
    return (
      <>
        {crumbs}
        <div className="title-row">
          <div>
            <h1>Edit {t.name}</h1>
            <p className="sub">
              This task comes from <code>{t.source_path}</code>. Edit that file and sync to change it, or copy it to edit here.
            </p>
          </div>
          <div className="side">
            <button className="btn" type="button" onClick={() => void copyIt()}>
              <ActionIcon name="copy" />
              Copy to edit here
            </button>
          </div>
        </div>
        <Problem message={problem} />
        <section className="card form narrow" aria-label="The task, from its file">
          <fieldset disabled className="locked">
            <legend className="locked-h">
              <ActionIcon name="lock" /> From the file
            </legend>
            <div className="field">
              <label htmlFor="tf-name">Name</label>
              <input id="tf-name" type="text" value={t.name} readOnly />
            </div>
            <div className="field">
              <label htmlFor="tf-summary">One-line description</label>
              <input id="tf-summary" type="text" value={t.summary} readOnly />
            </div>
            <div className="field">
              <label htmlFor="tf-guidance">When to use it</label>
              <textarea id="tf-guidance" rows={3} value={t.guidance} readOnly />
            </div>
            <dl className="facts">
              <dt>Playbook</dt>
              <dd className="mono">{t.playbook}</dd>
              <dt>Changes the server</dt>
              <dd>{t.changes_servers ? 'Yes' : 'No'}</dd>
              <dt>Stops after</dt>
              <dd>{minutesWord(t.timeout_seconds)}</dd>
              <dt>Form</dt>
              <dd>{t.fields.length ? t.fields.map((f) => f.label).join(', ') : 'None'}</dd>
            </dl>
          </fieldset>
        </section>
        <RunAccess calls={calls} task={t} onSaved={accessSaved} />
        <PinnedServers calls={calls} task={t} onSaved={pinsSaved} />
        <StandardSwitch calls={calls} task={t} onSaved={standardSaved} />
        {toast && <Toast message={toast} onDone={() => setToast('')} />}
      </>
    )
  }

  const set = (patch: Partial<Draft>) => setDraft((d) => d && { ...d, ...patch })
  const setField = (i: number, patch: Partial<DraftField>) =>
    setDraft((d) => d && { ...d, fields: d.fields.map((f, j) => (j === i ? { ...f, ...patch } : f)) })
  const draftFromPlaybook = async () => {
    setDrafting(true)
    setProblem('')
    try {
      const got = await calls.playbookDraft(t.repository_id, t.playbook)
      set({ fields: got.fields.map(toDraftField) })
      setDraftNotes(got.notes.length ? got.notes : got.fields.length ? [] : ['No vars_prompt or role argument_specs inputs were found in this playbook.'])
    } catch (err) {
      setProblem(asApiError(err).message)
    } finally {
      setDrafting(false)
    }
  }

  const save = async (e: FormEvent) => {
    e.preventDefault()
    if (!draft.name.trim()) {
      setProblem('Give the task a name.')
      return
    }
    setBusy(true)
    setProblem('')
    try {
      const after = await calls.editTask(t.id, {
        base_version: t.version,
        name: draft.name.trim(),
        summary: draft.summary.trim(),
        guidance: draft.guidance.trim(),
        changes_servers: draft.changes_servers,
        timeout_seconds: draft.timeout_seconds,
        fields: draft.fields.map(toField),
        note: draft.note.trim(),
      })
      navigate(back, {
        state: {
          toast: after.version === t.version ? 'Saved. The task did not change, so no new version was made.' : `Saved ${after.name} as version ${after.version}.`,
        },
      })
    } catch (err) {
      const ae = asApiError(err)
      if (ae.code === 'task_changed') {
        setChangedTo(Number((ae.details as { version?: number } | undefined)?.version) || null)
        setProblem('')
      } else setProblem(fieldProblem(ae))
    } finally {
      setBusy(false)
    }
  }

  return (
    <>
      {crumbs}
      <div className="title-row">
        <div>
          <h1>Edit {t.name}</h1>
          <p className="sub">
            Saving makes version {t.version + 1}. Earlier versions stay under History; the playbook file is not changed.
          </p>
        </div>
      </div>
      {changedTo !== null && (
        <p className="notice bad" role="alert">
          Someone saved version {changedTo} while you were editing, so nothing was saved.{' '}
          <button className="btn quiet small" type="button" onClick={() => setAttempt((n) => n + 1)}>
            Load version {changedTo}
          </button>{' '}
          and make your change again.
        </p>
      )}
      <form className="card form narrow" id="task-form" noValidate onSubmit={(e) => void save(e)}>
        <div className="field">
          <label htmlFor="te-name">Name</label>
          <input id="te-name" type="text" value={draft.name} maxLength={80} onChange={(e) => set({ name: e.target.value })} />
        </div>
        <div className="field">
          <label htmlFor="te-summary">One-line description</label>
          <input id="te-summary" type="text" value={draft.summary} maxLength={200} aria-describedby="te-summary-h" onChange={(e) => set({ summary: e.target.value })} />
          <small id="te-summary-h">Shown in the task list.</small>
        </div>
        <div className="field">
          <label htmlFor="te-guidance">When to use it</label>
          <textarea id="te-guidance" className="plain" rows={4} value={draft.guidance} maxLength={2000} onChange={(e) => set({ guidance: e.target.value })} />
        </div>
        <label className="check">
          <input type="checkbox" id="te-changes" checked={draft.changes_servers} onChange={(e) => set({ changes_servers: e.target.checked })} /> This task
          changes the server
        </label>
        <p className="help">A task that only reads can run on a protected environment without the extra tick.</p>
        <div className="field">
          <label htmlFor="te-timeout">Stops after</label>
          <select id="te-timeout" value={draft.timeout_seconds} onChange={(e) => set({ timeout_seconds: Number(e.target.value) })}>
            {[...new Set([...TIMEOUTS, draft.timeout_seconds])].sort((a, b) => a - b).map((s) => (
              <option key={s} value={s}>
                {minutesWord(s)}
              </option>
            ))}
          </select>
        </div>
        <div className="section-title">
          <h3>Form fields</h3>
          <div className="side">
            <button className="btn small" type="button" disabled={drafting} onClick={() => void draftFromPlaybook()}>
              {drafting ? 'Reading playbook…' : 'Draft from playbook'}
            </button>
            <button
              className="btn small"
              type="button"
              onClick={() => set({ fields: [...draft.fields, { variable: '', label: '', kind: 'text', default: '', choices: '', help: '', required: false, credential_kind: 'secret', credential_id: '' }] })}
            >
              <ActionIcon name="plus" />
              Add a field
            </button>
          </div>
        </div>
        {draftNotes.length > 0 && (
          <div className="notice calm" role="status">
            <strong>Notes from playbook:</strong>
            <ul>
              {draftNotes.map((n, idx) => (
                <li key={idx}>{n}</li>
              ))}
            </ul>
          </div>
        )}
        {draft.fields.length === 0 ? (
          <p className="help">No fields. The task runs as it is.</p>
        ) : (
          <div className="fields-edit" role="group" aria-label="Form fields">
            {draft.fields.map((f, i) => (
              <fieldset key={i} className="field-row">
                <legend className="vh">Field {i + 1}</legend>
                <input type="text" className="mono" aria-label={`Field ${i + 1}: sent to the playbook as`} placeholder="variable_name" value={f.variable} onChange={(e) => setField(i, { variable: e.target.value })} />
                <input type="text" aria-label={`Field ${i + 1}: label`} placeholder="Label" value={f.label} onChange={(e) => setField(i, { label: e.target.value })} />
                <select aria-label={`Field ${i + 1}: kind`} value={f.kind} onChange={(e) => setField(i, { kind: e.target.value as FieldKind, default: '' })}>
                  {KINDS.map(([k, w]) => (
                    <option key={k} value={k}>
                      {w}
                    </option>
                  ))}
                </select>
                {f.kind === 'yes_no' ? (
                  <select aria-label={`Field ${i + 1}: usual value`} value={f.default} onChange={(e) => setField(i, { default: e.target.value })}>
                    <option value="">No usual value</option>
                    <option value="true">Yes</option>
                    <option value="false">No</option>
                  </select>
                ) : f.kind === 'credential' ? (
                  <>
                    <select
                      aria-label={`Field ${i + 1}: credential kind`}
                      value={f.credential_kind}
                      onChange={(e) => setField(i, { credential_kind: e.target.value as CredentialKind, credential_id: '' })}
                    >
                      {CREDENTIAL_KINDS.map((ck) => (
                        <option key={ck.kind} value={ck.kind}>
                          {ck.label}
                        </option>
                      ))}
                    </select>
                    <select
                      aria-label={`Field ${i + 1}: default credential`}
                      value={f.credential_id}
                      onChange={(e) => setField(i, { credential_id: e.target.value })}
                    >
                      <option value="">No default credential</option>
                      {loaded.credentials
                        .filter((c) => c.kind === f.credential_kind)
                        .map((c) => (
                          <option key={c.id} value={String(c.id)}>
                            {c.name}
                          </option>
                        ))}
                    </select>
                  </>
                ) : (
                  <input
                    type={f.kind === 'number' ? 'number' : 'text'}
                    aria-label={`Field ${i + 1}: usual value`}
                    placeholder="Usual value"
                    value={f.default}
                    onChange={(e) => setField(i, { default: e.target.value })}
                  />
                )}
                {f.kind === 'choice' && (
                  <input type="text" aria-label={`Field ${i + 1}: choices, separated by commas`} placeholder="Choices, separated by commas" value={f.choices} onChange={(e) => setField(i, { choices: e.target.value })} />
                )}
                <input type="text" aria-label={`Field ${i + 1}: help text`} placeholder="Help text" value={f.help} onChange={(e) => setField(i, { help: e.target.value })} />
                <label className="check small">
                  <input type="checkbox" checked={f.required} onChange={(e) => setField(i, { required: e.target.checked })} /> Required
                </label>
                <button className="btn quiet small" type="button" aria-label={`Remove field ${i + 1}`} onClick={() => set({ fields: draft.fields.filter((_, j) => j !== i) })}>
                  <ActionIcon name="trash" />
                  Remove
                </button>
              </fieldset>
            ))}
          </div>
        )}
        <p className="help">
          Text, number, choice, and yes/no values are saved in run history. Use <strong>Credential secret</strong> for passwords, keys, or tokens — they stay encrypted and are hidden in run output.
        </p>
        <div className="field">
          <label htmlFor="te-note">
            What changed <span className="faint">(optional)</span>
          </label>
          <input id="te-note" type="text" maxLength={200} value={draft.note} placeholder="Shown with this version under History" onChange={(e) => set({ note: e.target.value })} />
        </div>
        <Problem message={problem} />
        <div className="form-actions">
          <Link className="btn" to={back}>
            Cancel
          </Link>
          <button className="btn primary" type="submit" disabled={busy}>
            {busy ? 'Saving…' : 'Save'}
          </button>
        </div>
      </form>
      <RunAccess calls={calls} task={t} onSaved={accessSaved} />
      <PinnedServers calls={calls} task={t} onSaved={pinsSaved} />
      <StandardSwitch calls={calls} task={t} onSaved={standardSaved} />
      {toast && <Toast message={toast} onDone={() => setToast('')} />}
    </>
  )
}

/** NewTask makes a task from a playbook the repository's scan found. */
export function NewTask({ projectId }: { projectId: number }) {
  const client = useClient()
  const calls = useMemo(() => projectCalls(client, projectId), [client, projectId])
  const navigate = useNavigate()
  // A playbook's page sends ?repository=&playbook= to start from that one.
  const query = new URLSearchParams(useLocation().search)
  const wantRepo = Number(query.get('repository')) || 0
  const wantPlaybook = query.get('playbook') ?? ''
  const [project, setProject] = useState<Project | null>(null)
  const [repos, setRepos] = useState<Repository[] | null>(null)
  const [loadError, setLoadError] = useState('')
  const [attempt, setAttempt] = useState(0)
  const [repoId, setRepoId] = useState(0)
  // The scan is kept with the repository it is of, so picking another one
  // shows as reading without clearing state in an effect.
  const [scanned, setScanned] = useState<{ repoId: number; list: Playbook[] } | null>(null)
  const [playbook, setPlaybook] = useState('')
  const playbooks = scanned?.repoId === repoId ? scanned.list : null
  const [name, setName] = useState('')
  const [summary, setSummary] = useState('')
  const [drafted, setDrafted] = useState<{ repoId: number; playbook: string; fields: TaskField[]; notes: string[] } | null>(null)
  const [drafting, setDrafting] = useState(false)
  const [problem, setProblem] = useState('')
  const [busy, setBusy] = useState(false)
  useEffect(() => {
    const ctl = new AbortController()
    const o = { signal: ctl.signal }
    Promise.all([calls.project(o), calls.repositories(o)]).then(
      ([p, rs]) => {
        setProject(p)
        setRepos(rs)
        setRepoId((id) => id || (rs.some((r) => r.id === wantRepo) ? wantRepo : rs[0]?.id || 0))
        setLoadError('')
      },
      (err: unknown) => {
        if (!ctl.signal.aborted) setLoadError(asApiError(err).message)
      },
    )
    return () => ctl.abort()
  }, [calls, attempt, wantRepo])
  useEffect(() => {
    if (!repoId) return
    const ctl = new AbortController()
    calls.repoScan(repoId, { signal: ctl.signal }).then(
      (scan) => {
        const runnable = scan.playbooks.filter((p) => p.plays.some((x) => x.hosts !== ''))
        setScanned({ repoId, list: runnable })
        setPlaybook(runnable.some((p) => p.path === wantPlaybook) ? wantPlaybook : (runnable[0]?.path ?? ''))
      },
      (err: unknown) => {
        if (!ctl.signal.aborted) setProblem(asApiError(err).message)
      },
    )
    return () => ctl.abort()
  }, [calls, repoId, wantPlaybook])

  if (!project || !repos) return <Waiting title="New task" error={loadError} onRetry={() => setAttempt((n) => n + 1)} what="the repositories" />
  const crumbs = (
    <nav className="crumbs" aria-label="Breadcrumb">
      <Link to={tasksPath(project.id)}>Tasks</Link>
      <span aria-hidden="true">/</span>
      <span>New task</span>
    </nav>
  )
  if (!canOf(project.role).admin) {
    return (
      <>
        {crumbs}
        <div className="title-row">
          <h1>New task</h1>
        </div>
        <p className="empty">Only a project admin can make a task.</p>
      </>
    )
  }
  if (repos.length === 0) {
    return (
      <>
        {crumbs}
        <div className="title-row">
          <h1>New task</h1>
        </div>
        <p className="empty">A task is made from a playbook, and playbooks come from a repository. Connect a repository first.</p>
      </>
    )
  }
  const pick = playbooks?.find((p) => p.path === playbook)
  const activeDraft = drafted && drafted.repoId === repoId && drafted.playbook === playbook ? drafted : null
  const draftFromPlaybook = async () => {
    if (!repoId || !playbook) return
    setDrafting(true)
    setProblem('')
    try {
      const got = await calls.playbookDraft(repoId, playbook)
      if (!name.trim() && got.name) setName(got.name)
      setDrafted({
        repoId,
        playbook,
        fields: got.fields,
        notes: got.notes.length ? got.notes : got.fields.length ? [] : ['No vars_prompt or role argument_specs inputs were found in this playbook.'],
      })
    } catch (err) {
      setProblem(asApiError(err).message)
    } finally {
      setDrafting(false)
    }
  }
  const create = async (e: FormEvent) => {
    e.preventDefault()
    const n = name.trim() || pick?.plays[0]?.name || ''
    if (!playbook) return
    setBusy(true)
    setProblem('')
    try {
      const made = await calls.createTask({
        repository_id: repoId,
        playbook,
        name: n,
        summary: summary.trim(),
        ...(activeDraft?.fields.length ? { fields: activeDraft.fields } : {}),
      })
      navigate(tasksPath(project.id, made.id, '/edit'), {
        state: { toast: activeDraft?.fields.length ? `Made ${made.name}, version 1, with drafted fields.` : `Made ${made.name}, version 1. Add its form here.` },
      })
    } catch (err) {
      setProblem(fieldProblem(asApiError(err)))
    } finally {
      setBusy(false)
    }
  }
  return (
    <>
      {crumbs}
      <div className="title-row">
        <div>
          <h1>New task</h1>
          <p className="sub">A task is a playbook with a plain name and a form, so anyone on the team can run it.</p>
        </div>
      </div>
      <form className="card form narrow" id="newtask-form" noValidate onSubmit={(e) => void create(e)}>
        <div className="pair">
          <div className="field">
            <label htmlFor="nt-repo">Repository</label>
            <select id="nt-repo" value={repoId} onChange={(e) => setRepoId(Number(e.target.value))}>
              {repos.map((r) => (
                <option key={r.id} value={r.id}>
                  {r.name}
                </option>
              ))}
            </select>
          </div>
          <div className="field">
            <label htmlFor="nt-pb">Playbook</label>
            {playbooks === null ? (
              <p className="help">Reading the repository…</p>
            ) : playbooks.length ? (
              <select id="nt-pb" value={playbook} onChange={(e) => setPlaybook(e.target.value)}>
                {playbooks.map((p) => (
                  <option key={p.path} value={p.path}>
                    {p.path}
                  </option>
                ))}
              </select>
            ) : (
              <p className="help">mangest found no playbook in this repository.</p>
            )}
          </div>
        </div>
        {pick && (
          <p className="help">
            In the file it is called “{pick.plays[0]?.name || pick.path}” and runs on {pick.plays.map((x) => x.hosts).join(', ')}.
          </p>
        )}
        <div className="field">
          <label htmlFor="nt-name">Name</label>
          <input id="nt-name" type="text" maxLength={80} value={name} placeholder={pick?.plays[0]?.name || 'Rotate the app logs'} onChange={(e) => setName(e.target.value)} />
        </div>
        <div className="field">
          <label htmlFor="nt-summary">One-line description</label>
          <input id="nt-summary" type="text" maxLength={200} value={summary} placeholder="What it does, for someone who has never seen the playbook." onChange={(e) => setSummary(e.target.value)} />
        </div>
        {playbook && (
          <div className="field">
            <div className="section-title">
              <span>Form fields</span>
              <button className="btn small" type="button" disabled={drafting} onClick={() => void draftFromPlaybook()}>
                {drafting ? 'Reading playbook…' : 'Draft from playbook'}
              </button>
            </div>
            {activeDraft ? (
              <>
                {activeDraft.fields.length > 0 && (
                  <p className="help">
                    Drafted {activeDraft.fields.length} {activeDraft.fields.length === 1 ? 'field' : 'fields'}:{' '}
                    {activeDraft.fields.map((f) => `${f.label} (${f.variable}, ${f.kind})`).join(', ')}.
                  </p>
                )}
                {activeDraft.notes.length > 0 && (
                  <div className="notice calm" role="status">
                    <ul>
                      {activeDraft.notes.map((n, idx) => (
                        <li key={idx}>{n}</li>
                      ))}
                    </ul>
                  </div>
                )}
              </>
            ) : (
              <p className="help">You can add fields after creating the task, or draft them from the playbook now.</p>
            )}
          </div>
        )}
        <Problem message={problem} />
        <div className="form-actions">
          <Link className="btn" to={tasksPath(project.id)}>
            Cancel
          </Link>
          <button className="btn primary" type="submit" disabled={busy || !playbook}>
            {busy ? 'Making it…' : 'Create task'}
          </button>
        </div>
      </form>
    </>
  )
}
