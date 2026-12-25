// The repository panel: Playbooks,
// then sync and settings, Disconnect last; Source, the git host's key, Tasks
// from it and Tags, folded. Its settings left the panel for a dialog.

import { useState } from 'react'
import { asApiError } from '../api/client.ts'
import type { ProjectCalls } from '../api/project-calls.ts'
import type { Credential, Repository, Tag } from '../api/types.ts'
import { LongValue, Pair, Pairs, Panel, type Act, type GroupSpec, type Main, type Needs } from '../app/panel.tsx'
import { plural } from '../app/panel-words.ts'
import { at } from '../app/time.ts'
import { keyOf, keyStateOf, repoHostKeyPath } from '../servers/hostkey-words.ts'
import { keyGroup } from '../servers/KeyGroup.tsx'
import { Dialog, Problem } from '../servers/parts.tsx'
import type { Can } from '../servers/words.ts'
import { TagsBlock } from '../tasks/TagsBlock.tsx'
import { shortCommit, tagWord } from '../tasks/words.ts'
import { repoSettingsPath, reposPath } from './paths.ts'

export function RepoPanel({
  repo: r,
  projectId,
  can,
  creds,
  tags,
  syncing,
  kept,
  onSync,
  onDisconnect,
  onSaveTags,
}: {
  repo: Repository
  projectId: number
  can: Can
  creds: Credential[]
  tags: Tag[]
  syncing: boolean
  /** When this person kept the old git host key in this page; the API does not say so on the repository. */
  kept: string | null
  onSync: () => void
  onDisconnect: () => void
  onSaveTags: (list: Tag[]) => Promise<Tag[]>
}) {
  const [editingTags, setEditingTags] = useState(false)
  const failed = r.sync_status === 'sync_failed'
  const commit = shortCommit(r.commit ?? '')
  const host = r.ssh_host ?? ''
  const k = keyStateOf(r)
  const keyBlocks = host !== '' && k !== 'confirmed'
  const keyPath = repoHostKeyPath(projectId, r.id)
  const credName = r.auth_credential_id ? (creds.find((c) => c.id === r.auth_credential_id)?.name ?? `credential ${r.auth_credential_id}`) : ''
  const sync: Main = { icon: 'sync', text: 'Sync again', label: `Sync ${r.name} now`, onClick: onSync, busy: syncing }

  let needs: Needs | null = null
  if (keyBlocks && k === 'changed' && !kept) {
    needs = can.admin
      ? { tone: 'negative', text: `The git host ${host} sent a different host key. See both keys, then accept or refuse the new one.`, action: { icon: 'key', text: 'Review the new key', label: `Review the new key of ${host}`, to: keyPath, state: { dialog: true } } }
      : { tone: 'negative', text: `The git host ${host} sent a different host key. A project admin compares it with the confirmed one and decides.` }
  } else if (keyBlocks && k !== 'changed') {
    needs = can.admin
      ? { tone: 'warning', text: `Nobody has confirmed the host key of the git host ${host}. See the key it sends, then confirm it.`, action: { icon: 'key', text: 'Review the key', label: `Review the host key of ${host}`, to: keyPath, state: { dialog: true } } }
      : { tone: 'warning', text: `Nobody has confirmed the host key of the git host ${host}. A project admin confirms it.` }
  } else if (failed) {
    needs = { tone: 'negative', text: `${r.sync_error || 'The last sync failed.'} Then sync again.`, action: can.run ? sync : null }
  }

  const syncOff = keyBlocks && !(k === 'changed' && kept) ? `Sync ${r.name} now: needs a confirmed host key for ${host} first` : null
  const groups: GroupSpec[] = [
    {
      id: 'src',
      title: 'Source',
      open: failed,
      summary: (
        <>
          Branch {r.branch}; commit <code>{commit}</code>
          {r.synced_at ? `, synced ${at(r.synced_at)}` : ''}; {credName ? `signs in with ${credName}` : 'no sign-in credential'}
        </>
      ),
      body: (
        <Pairs>
          <LongValue label="Address" value={r.url ?? ''} copy={`Copy the address of ${r.name}`} />
          <Pair label="Branch">{r.branch ?? ''}</Pair>
          <Pair label="Commit" sub={r.synced_at ? `synced ${at(r.synced_at)}` : undefined}>
            <code>{commit}</code>
          </Pair>
          <Pair label="Sign-in" sub={credName ? 'a credential' : undefined}>
            {credName || 'None'}
          </Pair>
        </Pairs>
      ),
    },
    ...(host
      ? [
          keyGroup({
            title: 'Host key of the git host',
            name: host,
            key: { ...keyOf(r), changedType: r.host_key_changed_type ?? '' },
            act: can.admin ? { icon: 'key', label: `See the host key ${host} sends now`, to: keyPath, state: { dialog: true } } : null,
            kept,
          }),
        ]
      : []),
    {
      id: 'tasks',
      title: 'Tasks from it',
      summary: `A task per playbook: ${r.auto_tasks !== false ? 'made on its own' : 'made by hand'}; task files: ${r.task_files ? 'read from .mangest/tasks/' : 'not read'}`,
      body: (
        <Pairs>
          <Pair label="Per playbook">{r.auto_tasks !== false ? 'Made on its own' : 'Made by hand'}</Pair>
          <Pair label="Task files">{r.task_files ? 'Read from .mangest/tasks/' : 'Not read'}</Pair>
        </Pairs>
      ),
    },
    {
      id: 'tags',
      title: 'Tags',
      open: editingTags,
      act: can.admin ? { icon: 'tag', label: `Edit the tags of ${r.name}`, onClick: () => setEditingTags(true) } : null,
      summary: tags.length ? `${plural(tags.length, 'tag')}: ${tags.map(tagWord).join(', ')}` : 'No tags',
      body: <TagsBlock key={editingTags ? 'edit' : 'view'} tags={tags} canEdit={can.admin} onSave={onSaveTags} editing={editingTags} onEditing={setEditingTags} />,
    },
  ]

  const icons: (Act | null)[] = [
    can.run ? (syncOff ? { icon: 'sync', label: `Sync ${r.name} now`, off: syncOff } : { icon: 'sync', label: `Sync ${r.name} now`, onClick: onSync, busy: syncing }) : null,
    can.admin ? { icon: 'edit', label: `Settings of ${r.name}`, to: repoSettingsPath(projectId, r.id), state: { dialog: true } } : null,
  ]

  return (
    <Panel
      kind="repository"
      id={r.id}
      name={r.name}
      status={failed ? { word: 'Sync failed', tone: 'negative' } : keyBlocks ? { word: k === 'changed' ? 'Key changed' : 'Key not confirmed', tone: k === 'changed' ? 'negative' : 'warning' } : null}
      line={
        failed ? (
          <>
            Runs use commit <code>{commit}</code>
            {r.synced_at ? ` from ${at(r.synced_at)}` : ''} until a sync works.
          </>
        ) : (
          <>
            {r.synced_at ? `Synced ${at(r.synced_at)}, commit ` : 'Commit '}
            <code>{commit}</code>.
          </>
        )
      }
      needs={needs}
      main={{ icon: 'file', text: 'Playbooks', label: `Playbooks of ${r.name}`, to: reposPath(projectId, r.id) }}
      icons={icons}
      danger={can.admin ? { icon: 'trash', label: `Disconnect ${r.name}`, onClick: onDisconnect } : null}
      groups={groups}
    />
  )
}

/** RepoSettings holds the sign-in and the two task switches, at the repository's own settings address. */
export function RepoSettings({
  repo: r,
  creds,
  calls,
  onClose,
  onSaved,
}: {
  repo: Repository
  creds: Credential[]
  calls: ProjectCalls
  onClose: () => void
  onSaved: (after: Repository, said: string) => void
}) {
  const [cred, setCred] = useState(r.auth_credential_id ? String(r.auth_credential_id) : '')
  const [auto, setAuto] = useState(r.auto_tasks !== false)
  const [files, setFiles] = useState(!!r.task_files)
  const [busy, setBusy] = useState(false)
  const [problem, setProblem] = useState('')

  const save = async () => {
    if (busy) return
    setBusy(true)
    setProblem('')
    let after: Repository = r
    const said: string[] = []
    try {
      const credId = cred ? Number(cred) : null
      if (credId !== (r.auth_credential_id ?? null)) {
        after = { ...after, ...(await calls.setRepoAuth(r.id, credId)) }
        said.push(credId ? 'changed the sign-in credential' : 'cleared the sign-in credential')
      }
      if (auto !== (r.auto_tasks !== false)) {
        const res = await calls.setAutoTasks(r.id, auto)
        after = { ...after, ...res }
        const n = res.tasks_made?.length ?? 0
        said.push(auto ? `makes a task for each playbook${n ? ` (${plural(n, 'task')} made now)` : ''}` : 'no longer makes tasks for new playbooks')
      }
      if (files !== !!r.task_files) {
        after = { ...after, ...(await calls.setTaskFiles(r.id, files)) }
        said.push(files ? 'reads the task files' : 'no longer reads task files')
      }
      onSaved(after, said.length ? `Saved ${r.name}: mangest ${said.join('; ')}.` : `Nothing changed in ${r.name}.`)
    } catch (err) {
      setProblem(asApiError(err).message)
      setBusy(false)
    }
  }

  return (
    <Dialog
      title={`Settings of ${r.name}`}
      sub={
        <>
          Branch {r.branch}, from <span className="mono">{r.url}</span>. The branch and address are set when the repository is connected.
        </>
      }
      onClose={onClose}
      onSubmit={() => void save()}
      foot={
        <>
          <button className="btn" type="button" onClick={onClose} disabled={busy}>
            Cancel
          </button>
          <button className="btn primary" type="submit" disabled={busy}>
            {busy ? 'Saving…' : 'Save settings'}
          </button>
        </>
      }
    >
      {(creds.length > 0 || r.auth_credential_id) && (
        <div className="field">
          <label htmlFor="repo-cred">Sign-in credential</label>
          <select id="repo-cred" value={cred} onChange={(e) => setCred(e.target.value)}>
            <option value="">None</option>
            {creds.map((c) => (
              <option key={c.id} value={String(c.id)}>
                {c.name}
              </option>
            ))}
          </select>
        </div>
      )}
      <label className="check">
        <input type="checkbox" id="auto-tasks" checked={auto} onChange={(e) => setAuto(e.target.checked)} /> Make a task for each playbook on its own
      </label>
      <label className="check">
        <input type="checkbox" id="task-files" checked={files} onChange={(e) => setFiles(e.target.checked)} /> Read the task files in .mangest/tasks/
      </label>
      <Problem message={problem} />
    </Dialog>
  )
}
