// The Repositories pages: the project's repositories with their
// tags, and one repository's playbooks with what people wrote about them,
// their tags, their task, and the custom run. mangest only reads a
// repository: descriptions and tags are kept in mangest.

import { useCallback, useEffect, useMemo, useState, type FormEvent } from 'react'
import { Link, useLocation, useNavigate } from 'react-router'
import { asApiError } from '../api/client.ts'
import { projectCalls } from '../api/project-calls.ts'
import type { Credential, Playbook, PlaybookNote, Project, Repository, Tag, TagEntry, Task, TrustHostKeyResult } from '../api/types.ts'
import { useClient } from '../app/client-context.ts'
import { useFrameData } from '../app/frame-data.ts'
import { TagFilter } from '../app/TagFilter.tsx'
import { matchTagFilter, replaceTagEntries } from '../app/tag-filter.ts'
import { customRunPath } from '../run/paths.ts'
import { connectRepoPath, reposPath } from './paths.ts'
import { ActionIcon } from '../app/icons.tsx'
import { HostKeyDialog } from '../servers/HostKey.tsx'
import { keyOf } from '../servers/hostkey-words.ts'
import { RepoPanel, RepoSettings } from './RepoPanel.tsx'
import { Confirm, IconButton, Problem, Toast } from '../servers/parts.tsx'
import { canOf } from '../servers/words.ts'
import { TagChips } from '../tasks/TagsBlock.tsx'
import { Waiting } from '../tasks/TasksPage.tsx'
import { parseTags, shortCommit, tagOptions, tagWord, tagsByID, tagsWords, tasksPath, when } from '../tasks/words.ts'

export function ReposPage({
  projectId,
  keyDialogFor = null,
  settingsFor = null,
}: {
  projectId: number
  keyDialogFor?: number | null
  settingsFor?: number | null
}) {
  const client = useClient()
  const me = useFrameData().me.user.display_name
  const calls = useMemo(() => projectCalls(client, projectId), [client, projectId])
  const location = useLocation()
  const navigate = useNavigate()
  const tag = useMemo(() => new URLSearchParams(location.search).get('tag') ?? '', [location.search])
  const setTag = (val: string) => {
    const next = new URLSearchParams(location.search)
    if (val) next.set('tag', val)
    else next.delete('tag')
    const qs = next.toString()
    navigate({ pathname: location.pathname, search: qs ? `?${qs}` : '' }, { replace: true })
  }
  const [data, setData] = useState<{
    project: Project
    repos: Repository[]
    tagEntries: TagEntry[]
    tags: Map<number, Tag[]>
    gitCreds: Credential[]
  } | null>(null)
  const [loadError, setLoadError] = useState('')
  const [attempt, setAttempt] = useState(0)
  const [sel, setSel] = useState<number | null>(keyDialogFor ?? settingsFor)
  // A keep is not on the repository object, so the page remembers the one made here.
  const [kept, setKept] = useState<ReadonlyMap<string, string>>(new Map())
  const [problem, setProblem] = useState('')
  const [toast, setToast] = useState('')
  const clearToast = useCallback(() => setToast(''), [])
  const [syncing, setSyncing] = useState<number | null>(null)
  const [removing, setRemoving] = useState<Repository | null>(null)
  const [busy, setBusy] = useState(false)
  useEffect(() => {
    const ctl = new AbortController()
    const o = { signal: ctl.signal }
    Promise.all([
      calls.project(o),
      calls.repositories({ ...o, tag: tag || undefined }),
      calls.tags('repository', o),
      calls.credentials(o).catch(() => [] as Credential[]),
    ]).then(
      ([project, repos, tagEntries, creds]) => {
        setData({
          project,
          repos,
          tagEntries,
          tags: tagsByID(tagEntries),
          gitCreds: creds.filter((c) => c.kind === 'git_ssh_key' || c.kind === 'git_token'),
        })
        setLoadError('')
      },
      (err: unknown) => {
        if (!ctl.signal.aborted) setLoadError(asApiError(err).message)
      },
    )
    return () => ctl.abort()
  }, [calls, attempt, tag])

  if (!data) return <Waiting title="Repositories" error={loadError} onRetry={() => setAttempt((n) => n + 1)} what="the repositories" />
  const { project, repos, tagEntries, tags, gitCreds } = data
  const can = canOf(project.role)
  const tagsOf = (r: Repository) => tags.get(r.id) ?? []
  const rows = repos.filter((r) => matchTagFilter(tagsOf(r), tag))
  const shown = repos.find((r) => r.id === sel) ?? rows[0] ?? null
  const replace = (r: Repository) => setData((d) => d && { ...d, repos: d.repos.map((x) => (x.id === r.id ? { ...x, ...r } : x)) })
  const keyRepo = keyDialogFor !== null && can.admin ? repos.find((r) => r.id === keyDialogFor && r.ssh_host) ?? null : null
  const closeKeyDialog = () => {
    if ((location.state as { dialog?: boolean } | null)?.dialog) navigate(-1)
    else navigate(reposPath(project.id), { replace: true })
  }
  const hostOf = (x: Repository) => `${x.ssh_host}:${x.ssh_port}`
  const keyDecided = (r: Repository, res: TrustHostKeyResult) => {
    if (!res.host_key_trusted) {
      setKept((m) => new Map(m).set(hostOf(r), new Date().toISOString()))
      setToast(`You kept the old key of ${r.ssh_host}. Only a sync by hand may reach it until it sends that key again.`)
      closeKeyDialog()
      return
    }
    // One key per address and port: every repository on that host now has it.
    const sameHost = (x: Repository) => x.ssh_host === r.ssh_host && x.ssh_port === r.ssh_port
    const after = {
      host_key_state: 'confirmed' as const,
      host_key_fingerprint: res.fingerprint,
      host_key_type: res.key_type,
      host_key_confirmed_at: new Date().toISOString(),
      host_key_confirmed_by: me,
      host_key_changed_fingerprint: '',
      host_key_changed_type: '',
      host_key_changed_at: null,
    }
    setData((d) => d && { ...d, repos: d.repos.map((x) => (sameHost(x) ? { ...x, ...after } : x)) })
    setKept((m) => {
      const n = new Map(m)
      n.delete(hostOf(r))
      return n
    })
    setToast(`Confirmed the host key of ${r.ssh_host}. Sync the repository to check that git reaches it.`)
    closeKeyDialog()
  }
  const settingsRepo = settingsFor !== null && can.admin ? (repos.find((r) => r.id === settingsFor) ?? null) : null

  const sync = async (r: Repository) => {
    setSyncing(r.id)
    setProblem('')
    try {
      const after = await calls.syncRepo(r.id)
      replace(after)
      setToast(`Synced ${r.name}. It is at commit ${shortCommit(after.commit ?? '')}.`)
    } catch (err) {
      setProblem(asApiError(err).message)
      setAttempt((n) => n + 1)
    } finally {
      setSyncing(null)
    }
  }
  const disconnect = async () => {
    if (!removing) return
    setBusy(true)
    setProblem('')
    try {
      await calls.deleteRepo(removing.id)
      const gone = removing
      setRemoving(null)
      setData((d) => d && { ...d, repos: d.repos.filter((x) => x.id !== gone.id) })
      setToast(`Disconnected ${gone.name}.`)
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
          <h1>
            Repositories <span className="count">({repos.length})</span>
          </h1>
          <p className="sub">Git repositories with this project's playbooks. mangest only reads them.</p>
        </div>
        {can.admin && (
          <div className="side">
            <Link className="btn primary" to={connectRepoPath(project.id)}>
              <ActionIcon name="plus" />
              Connect repository
            </Link>
          </div>
        )}
      </div>
      <Problem message={problem} />
      {!tag && repos.length === 0 ? (
        <section className="card">
          <p className="empty">
            No repository is connected to {project.name} yet.
            {can.admin && (
              <>
                {' '}
                <Link className="ulink" to={connectRepoPath(project.id)}>
                  Connect a repository
                </Link>
                .
              </>
            )}
          </p>
        </section>
      ) : (
        <div className="with-panel">
          <section className="card" aria-label="Repositories">
            {(tagEntries.length > 0 || tag !== '') && (
              <div className="toolbar">
                <div className="filters">
                  <TagFilter id="repo-tag" entries={tagEntries} value={tag} onChange={setTag} />
                </div>
              </div>
            )}
            {rows.length === 0 ? (
              <p className="empty">No repository matches these filters.</p>
            ) : (
            <div className="table-wrap">
              <table className="stack-sm calm">
                <thead>
                  <tr>
                    <th>Repository</th>
                    <th>Branch</th>
                    <th>Updated</th>
                    <th>
                      <span className="vh">Actions</span>
                    </th>
                  </tr>
                </thead>
                <tbody>
                  {rows.map((r) => (
                    <tr
                      key={r.id}
                      className={['click', r === shown ? 'sel' : ''].filter(Boolean).join(' ')}
                      tabIndex={0}
                      data-repo={r.id}
                      aria-label={`Show ${r.name}`}
                      onClick={() => setSel(r.id)}
                      onKeyDown={(e) => {
                        if (e.target === e.currentTarget && (e.key === 'Enter' || e.key === ' ')) {
                          e.preventDefault()
                          setSel(r.id)
                        }
                      }}
                    >
                      <td className="k1">
                        <Link className="name-link" to={reposPath(project.id, r.id)} tabIndex={-1} onClick={(e) => e.stopPropagation()}>
                          {r.name}
                        </Link>
                        <TagChips tags={tagsOf(r)} />
                      </td>
                      <td className="l2 muted">{r.branch}</td>
                      <td className="k2 nowrap">
                        {r.sync_status === 'sync_failed' ? (
                          <span className="state negative">
                            <i className="dot" />
                            The last sync failed
                          </span>
                        ) : (
                          <span className="muted">{when(r.synced_at ?? null)}</span>
                        )}
                      </td>
                      <td className="act">
                        {can.run ? (
                          <IconButton icon="sync" label={`Sync ${r.name} now`} onClick={() => void sync(r)} disabled={syncing === r.id} spin={syncing === r.id} />
                        ) : (
                          <span className="ib-gap" aria-hidden="true" />
                        )}
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
            )}
          </section>
          <aside className="rail" aria-label="The selected row">
            {shown && (
              <RepoPanel
                key={shown.id}
                repo={shown}
                projectId={project.id}
                can={can}
                creds={gitCreds}
                tags={tagsOf(shown)}
                syncing={syncing === shown.id}
                kept={shown.ssh_host ? (kept.get(hostOf(shown)) ?? null) : null}
                onSync={() => void sync(shown)}
                onDisconnect={() => setRemoving(shown)}
                onSaveTags={async (list) => {
                  const keptTags = await calls.setRepoTags(shown.id, list)
                  setData((d) => {
                    if (!d) return d
                    return {
                      ...d,
                      tagEntries: replaceTagEntries(d.tagEntries, 'repository', shown.id, keptTags),
                      tags: new Map(d.tags).set(shown.id, keptTags),
                    }
                  })
                  setToast(keptTags.length ? `Tags of ${shown.name}: ${keptTags.map(tagWord).join(', ')}.` : `${shown.name} has no tags now.`)
                  return keptTags
                }}
              />
            )}
          </aside>
        </div>
      )}
      {removing && (
        <Confirm
          title={`Disconnect ${removing.name}?`}
          action="Disconnect"
          icon="trash"
          busy={busy}
          onCancel={() => setRemoving(null)}
          onConfirm={() => void disconnect()}
        >
          mangest will remove its local checkout of {removing.name}. The remote repository itself is not touched. Past runs remain in history.
        </Confirm>
      )}
      {keyRepo && (
        <HostKeyDialog
          key={keyRepo.id}
          name={keyRepo.ssh_host ?? ''}
          host={keyRepo.ssh_host ?? ''}
          port={keyRepo.ssh_port ?? 22}
          known={keyOf(keyRepo)}
          kind="git"
          probe={(signal) => calls.probeGitHost(keyRepo.id, { signal })}
          confirm={(f) => calls.trustGitHost(keyRepo.id, f)}
          onClose={closeKeyDialog}
          onDone={(res) => keyDecided(keyRepo, res)}
        />
      )}
      {settingsRepo && (
        <RepoSettings
          key={settingsRepo.id}
          repo={settingsRepo}
          creds={gitCreds}
          calls={calls}
          onClose={closeKeyDialog}
          onSaved={(after, said) => {
            replace(after)
            setToast(said)
            closeKeyDialog()
          }}
        />
      )}
      {toast && <Toast message={toast} onDone={clearToast} />}
    </>
  )
}

type RepoLoaded = { project: Project; repo: Repository | null; playbooks: Playbook[]; commit: string; notes: PlaybookNote[]; tasks: Task[] }

/** RepoPage is one repository's playbooks. */
export function RepoPage({ projectId, repoId }: { projectId: number; repoId: number }) {
  const client = useClient()
  const calls = useMemo(() => projectCalls(client, projectId), [client, projectId])
  const [data, setData] = useState<RepoLoaded | null>(null)
  const [loadError, setLoadError] = useState('')
  const [attempt, setAttempt] = useState(0)
  const [tag, setTag] = useState('')
  const [editing, setEditing] = useState<string | null>(null)
  const [toast, setToast] = useState('')
  const clearToast = useCallback(() => setToast(''), [])
  useEffect(() => {
    const ctl = new AbortController()
    const o = { signal: ctl.signal }
    Promise.all([calls.project(o), calls.repositories(o), calls.repoScan(repoId, o), calls.playbookNotes(repoId, o), calls.tasks(o)]).then(
      ([project, repos, scan, notes, tasks]) => {
        setData({ project, repo: repos.find((r) => r.id === repoId) ?? null, playbooks: scan.playbooks, commit: scan.commit, notes, tasks })
        setLoadError('')
      },
      (err: unknown) => {
        if (!ctl.signal.aborted) setLoadError(asApiError(err).message)
      },
    )
    return () => ctl.abort()
  }, [calls, repoId, attempt])

  if (!data) return <Waiting title="Repository" error={loadError} onRetry={() => setAttempt((n) => n + 1)} what="the repository's playbooks" />
  const { project, repo, playbooks, commit, notes, tasks } = data
  const can = canOf(project.role)
  const noteOf = (p: string) => notes.find((n) => n.playbook === p) ?? null
  const options = tagOptions(notes.map((n) => n.tags))
  const rows = playbooks.filter((p) => !tag || (noteOf(p.path)?.tags ?? []).some((t) => tagWord(t) === tag))
  const taskOf = (p: string) => tasks.find((t) => t.repository_id === repoId && t.playbook === p) ?? null
  const runnable = (p: Playbook) => p.plays.some((x) => x.hosts !== '')

  return (
    <>
      <nav className="crumbs" aria-label="Breadcrumb">
        <Link to={reposPath(project.id)}>Repositories</Link>
        <span aria-hidden="true">/</span>
        <span>{repo?.name ?? `Repository ${repoId}`}</span>
      </nav>
      <div className="title-row">
        <div>
          <h1>{repo?.name ?? `Repository ${repoId}`}</h1>
          <p className="sub">
            Playbooks at commit <code>{shortCommit(commit)}</code>. Descriptions and tags are kept in mangest.
          </p>
        </div>
      </div>
      <section className="card" aria-label="Playbooks">
        {options.length > 0 && (
          <div className="toolbar">
            <div className="filters">
              <label className="vh" htmlFor="pb-tag">
                Tag
              </label>
              <select id="pb-tag" className="f-sel" value={tag} onChange={(e) => setTag(e.target.value)}>
                <option value="">Any tag</option>
                {options.map((o) => (
                  <option key={o} value={o}>
                    {o}
                  </option>
                ))}
              </select>
            </div>
            {rows.length !== playbooks.length && (
              <span className="meta num">
                {rows.length} of {playbooks.length}
              </span>
            )}
          </div>
        )}
        {rows.length === 0 ? (
          <p className="empty">{playbooks.length ? 'No playbook has this tag.' : 'mangest found no playbook in this repository.'}</p>
        ) : (
          <ul className="pb-list">
            {rows.map((p) => {
              const note = noteOf(p.path)
              const t = taskOf(p.path)
              return (
                <li key={p.path} data-playbook={p.path}>
                  <div className="pb-head">
                    <div>
                      <span className="strong mono">{p.path}</span>
                      <span className="muted small"> {p.plays.map((x) => (x.hosts ? `${x.name || 'a play'} on ${x.hosts}` : `runs ${x.name}`)).join('; ')}</span>
                      <TagChips tags={note?.tags ?? []} />
                    </div>
                    <div className="qops">
                      {t ? (
                        <Link className="btn small" to={tasksPath(project.id, t.id)}>
                          Task: {t.name}
                        </Link>
                      ) : (
                        can.admin &&
                        runnable(p) && (
                          <Link className="btn small" to={`${tasksPath(project.id, undefined, '/new')}?repository=${repoId}&playbook=${encodeURIComponent(p.path)}`}>
                            <ActionIcon name="plus" />
                            Make a task
                          </Link>
                        )
                      )}
                      {can.run && runnable(p) && (
                        <Link className="btn small" to={customRunPath(project.id, repoId, p.path)}>
                          <ActionIcon name="run" />
                          Custom run
                        </Link>
                      )}
                      {can.admin && editing !== p.path && (
                        <button className="btn quiet small" type="button" onClick={() => setEditing(p.path)}>
                          <ActionIcon name="edit" />
                          {note ? 'Edit notes' : 'Add notes'}
                        </button>
                      )}
                    </div>
                  </div>
                  {editing === p.path ? (
                    <NoteForm
                      key={p.path}
                      note={note}
                      onCancel={() => setEditing(null)}
                      onSave={async (description, tags) => {
                        const saved = await calls.setPlaybookNote(repoId, p.path, description, tags)
                        setData((d) => d && { ...d, notes: [...d.notes.filter((n) => n.playbook !== p.path), saved] })
                        setEditing(null)
                        setToast(`Saved what is written about ${p.path}. The file is unchanged.`)
                      }}
                    />
                  ) : (
                    note?.description && (
                      <p className="pb-desc">
                        {note.description}
                        {note.updated_by && (
                          <span className="faint small">
                            {' '}
                            {note.updated_by}, {when(note.updated_at)}
                          </span>
                        )}
                      </p>
                    )
                  )}
                </li>
              )
            })}
          </ul>
        )}
      </section>
      {toast && <Toast message={toast} onDone={clearToast} />}
    </>
  )
}

function NoteForm({ note, onCancel, onSave }: { note: PlaybookNote | null; onCancel: () => void; onSave: (d: string, t: Tag[]) => Promise<void> }) {
  const [description, setDescription] = useState(note?.description ?? '')
  const [tags, setTags] = useState(tagsWords(note?.tags ?? []))
  const [problem, setProblem] = useState('')
  const [busy, setBusy] = useState(false)
  const save = async (e: FormEvent) => {
    e.preventDefault()
    const parsed = parseTags(tags)
    if ('error' in parsed) {
      setProblem(parsed.error)
      return
    }
    setBusy(true)
    setProblem('')
    try {
      await onSave(description.trim(), parsed.tags)
    } catch (err) {
      setProblem(asApiError(err).message)
    } finally {
      setBusy(false)
    }
  }
  return (
    <form className="form note-form" onSubmit={(e) => void save(e)} noValidate>
      <div className="field">
        <label htmlFor="pn-desc">Description</label>
        <textarea id="pn-desc" rows={3} maxLength={2000} value={description} onChange={(e) => setDescription(e.target.value)} aria-describedby="pn-desc-h" />
        <small id="pn-desc-h">When to use it, what to watch out for.</small>
      </div>
      <div className="field">
        <label htmlFor="pn-tags">Tags</label>
        <input id="pn-tags" type="text" value={tags} placeholder="risk: high, team: web" onChange={(e) => setTags(e.target.value)} />
      </div>
      <Problem message={problem} />
      <div className="form-actions">
        <button className="btn quiet small" type="button" onClick={onCancel} disabled={busy}>
          Cancel
        </button>
        <button className="btn small primary" type="submit" disabled={busy}>
          {busy ? 'Saving…' : 'Save'}
        </button>
      </div>
    </form>
  )
}
