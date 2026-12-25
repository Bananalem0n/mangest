// The server panel: head,
// what needs the person, the action bar, and six folded groups. Also the
// dialog that holds a followed file's settings, which left the panel.

import { useEffect, useState, type ReactNode } from 'react'
import { Link } from 'react-router'
import { asApiError } from '../api/client.ts'
import type { ProjectCalls } from '../api/project-calls.ts'
import type { Check, Credential, Environment, InventorySource, Run, Server, Tag } from '../api/types.ts'
import { LongValue, Pair, Pairs, Panel, PanelList, Say, StateWord, type Act, type GroupSpec, type Main, type Needs } from '../app/panel.tsx'
import { listWords, plural } from '../app/panel-words.ts'
import { at } from '../app/time.ts'
import { credentialsPath } from '../credentials/words.ts'
import { reposPath } from '../repos/paths.ts'
import { TagsBlock } from '../tasks/TagsBlock.tsx'
import { tasksPath } from '../tasks/words.ts'
import { diskFull, factsOld } from './facts-words.ts'
import { hostKeyPath, keyOf, keyStateOf } from './hostkey-words.ts'
import { serverStatus, sourcePath } from './panel-words.ts'
import { keyGroup } from './KeyGroup.tsx'
import { Dialog, Problem } from './parts.tsx'
import { checkWords, resultMark, resultWord, serversPath, type Can } from './words.ts'

const blockedByKey = (s: Server) => s.connection === 'ssh' && keyStateOf(s) !== 'confirmed'
const failedTest = (s: Server) => s.status !== 'ready' && s.status !== 'not_tested' && s.test !== null

function checkWord(c: Check): ReactNode {
  if (c.status === 'passed') return <span className="word">Passed</span>
  if (c.status === 'failed') return <span className="word failed">Failed</span>
  return <span className="word not">Not checked</span>
}

const noStop = (m: string) => m.replace(/\.$/, '')

function lastTestGroup(s: Server, changedAt: string | null): GroupSpec {
  const t = s.test
  const before = t?.tested_at && changedAt && Date.parse(t.tested_at) < Date.parse(changedAt) ? ', before the key changed' : ''
  if (!t || !t.tested_at) {
    const why = blockedByKey(s) ? 'Not tested yet: a test needs a confirmed host key' : 'Not tested yet'
    return { id: 'test', title: 'Last test', summary: why, body: <Say>{why.replace(':', '.')}.</Say> }
  }
  const failed = t.checks.find((c) => c.status === 'failed')
  const name = (c: Check) => checkWords[c.name] ?? c.name
  const summary = failed ? (
    <>
      <StateWord word={`${name(failed)} failed`} tone="negative" />, {at(t.tested_at)}
      {t.checks.some((c) => c.status === 'skipped') && `; ${listWords(t.checks.filter((c) => c.status === 'skipped').map(name))} not checked`}
    </>
  ) : (
    `${listWords(t.checks.filter((c) => c.status === 'passed').map(name))} passed, ${at(t.tested_at)}${before}`
  )
  return {
    id: 'test',
    title: 'Last test',
    summary,
    open: failedTest(s),
    body: (
      <Pairs>
        {t.checks.map((c) => (
          <Pair key={c.name} label={name(c)} wide={c.status === 'failed' || c.message.length > 20}>
            {checkWord(c)}
            {c.message && c.status !== 'failed' && (
              <>
                <span className="faint"> · </span>
                <span className="muted">{noStop(c.message)}</span>
              </>
            )}
            {c.message && c.status === 'failed' && <span className="sub">{c.message}</span>}
            {c.detail && (
              <details className="raw">
                <summary>Show what ssh said</summary>
                <pre>{c.detail}</pre>
              </details>
            )}
          </Pair>
        ))}
      </Pairs>
    ),
  }
}

function memoryWords(mb: number | null): string {
  if (mb === null) return ''
  return mb < 1024 ? `${mb} MB` : `${Math.round(mb / 1024)} GB`
}

function upDays(since: string | null): string {
  if (!since) return ''
  const d = Math.floor((Date.now() - Date.parse(since)) / 864e5)
  if (Number.isNaN(d)) return ''
  return d < 1 ? 'less than a day' : plural(d, 'day')
}

function systemGroup(s: Server, can: Can, reading: boolean, onRead: () => void): GroupSpec {
  const f = s.facts ?? null
  const act: Act | null = can.run && !blockedByKey(s) ? { icon: 'sync', label: `Read the system facts of ${s.name} again`, onClick: onRead, busy: reading } : null
  if (!f) return { id: 'sys', title: 'System', act, summary: 'Not read yet: mangest reads it after a test that works', body: <Say>Not read yet. mangest reads it after a test that works.</Say> }
  const system = [f.system, f.system_version].filter(Boolean).join(' ')
  const disk = f.root_disk
  const full = diskFull(f)
  const parts: ReactNode[] = [
    system,
    f.cpus !== null ? plural(f.cpus, 'CPU') : '',
    f.memory_mb !== null ? `${memoryWords(f.memory_mb)} memory` : '',
    disk ? full ? <span className="state warning">disk {disk.used_percent}% used</span> : `disk ${disk.used_percent}% used` : '',
    f.up_since ? `up ${upDays(f.up_since)}` : '',
  ].filter((x) => x !== '')
  const foot = factsOld(f) ? 'Read more than 7 days ago, so this may have changed.' : keyStateOf(s) === 'changed' ? 'Read before the key changed.' : ''
  return {
    id: 'sys',
    title: 'System',
    act,
    summary: parts.map((p, i) => (
      <span key={i}>
        {i > 0 && ', '}
        {p}
      </span>
    )),
    body: (
      <>
        <Pairs>
          <Pair label="System" wide>
            {system}
            {(f.architecture || f.kernel) && (
              <span className="faint">
                {' · '}
                {[f.architecture, f.kernel && `kernel ${f.kernel}`].filter(Boolean).join(', ')}
              </span>
            )}
          </Pair>
          <Pair label="CPU, memory">{[f.cpus !== null ? plural(f.cpus, 'CPU') : '', memoryWords(f.memory_mb)].filter(Boolean).join(', ')}</Pair>
          <Pair label="Root disk" sub={full ? 'Nearly full. Free some space before it fills up.' : undefined}>
            {disk ? full ? <StateWord word={`${disk.used_percent}% used`} tone="warning" /> : `${disk.used_percent}% used` : 'Not known'}
          </Pair>
          {f.up_since && (
            <Pair label="Up since" wide>
              {at(f.up_since)}
              <span className="faint"> · {upDays(f.up_since)}</span>
            </Pair>
          )}
        </Pairs>
        <p className="pg-foot">Read {at(f.collected_at)}.{foot && ` ${foot}`}</p>
      </>
    ),
  }
}

function runTitle(r: Run): ReactNode {
  return r.task_name ? (
    r.task_name
  ) : (
    <>
      Custom run <span className="mono-in">{r.playbook}</span>
    </>
  )
}

const runTitleText = (r: Run) => r.task_name || `Custom run ${r.playbook}`

function runsGroup(s: Server, projectId: number, runs: Run[] | null, error: string): GroupSpec {
  const resultOf = (r: Run) => r.results.find((x) => x.server_id === s.id)?.status ?? (r.status === 'running' ? 'running' : 'not_targeted')
  const summary =
    error !== '' ? 'Could not be loaded' : runs === null ? 'Loading…' : runs.length === 0 ? 'No runs yet' : `${plural(runs.length, 'run')}; last ${runTitleText(runs[0])}, ${at(runs[0].started_at)}: ${resultWord(resultOf(runs[0])).toLowerCase()}`
  return {
    id: 'runs',
    title: 'Recent runs',
    summary,
    body:
      error !== '' ? (
        <Problem message={error} />
      ) : runs === null ? (
        <Say>Loading…</Say>
      ) : runs.length === 0 ? (
        <Say>No runs yet.</Say>
      ) : (
        <PanelList
          items={runs.map((r) => ({
            key: r.id,
            mark: resultMark(resultOf(r)),
            title: (
              <Link to={`/projects/${projectId}/runs/${r.id}`}>
                {runTitle(r)}
                {r.dry_run && <span className="faint"> dry run</span>}
              </Link>
            ),
            time: at(r.started_at),
            line: `${resultWord(resultOf(r))} · run ${r.id}`,
          }))}
        />
      ),
  }
}

export function ServerPanel({
  server: s,
  source: f,
  credentials,
  tags,
  onSaveTags,
  repoName,
  can,
  calls,
  testing,
  onTest,
  reading,
  onReadFacts,
  onRemove,
  projectId,
  kept,
}: {
  server: Server
  source: InventorySource | null
  credentials: Credential[] | null
  tags: Tag[]
  onSaveTags: (list: Tag[]) => Promise<Tag[]>
  repoName: (id: number) => string
  can: Can
  calls: ProjectCalls
  testing: boolean
  onTest: () => void
  reading: boolean
  onReadFacts: () => void
  onRemove: () => void
  projectId: number
  /** When this person kept the old key in this page (the API does not say so on the server). */
  kept: string | null
}) {
  const [runs, setRuns] = useState<Run[] | null>(null)
  const [runsError, setRunsError] = useState('')
  const [editingTags, setEditingTags] = useState(false)
  useEffect(() => {
    const ctl = new AbortController()
    calls.runsOn(s.id, 3, { signal: ctl.signal }).then(setRuns, (err: unknown) => {
      if (!ctl.signal.aborted) setRunsError(asApiError(err).message)
    })
    return () => ctl.abort()
  }, [calls, s.id])

  const credName = (id?: number | null) => (id ? (credentials?.find((c) => c.id === id)?.name ?? `credential ${id}`) : '')
  const k = keyStateOf(s)
  const ssh = s.connection === 'ssh'
  const changed = ssh && k === 'changed'
  const blocked = blockedByKey(s)
  const testOff = blocked && !(changed && kept)
  const tested = s.test?.tested_at ?? null
  const keyPath = hostKeyPath(projectId, s.id)
  const test: Main = { icon: 'test', text: 'Test again', label: `Test the connection to ${s.name}`, onClick: onTest, busy: testing }

  let line: ReactNode
  let needs: Needs | null = null
  if (changed && kept) {
    line = `You kept the old key, ${at(kept)}. The server still sends a different one, so runs on it stay stopped.`
    needs = { tone: 'negative', text: `Ask whoever runs ${s.name} why its key changed. Test it again once it sends the confirmed key.`, action: can.run ? test : null }
  } else if (changed) {
    line = can.admin ? 'Runs on this server are stopped until you accept or refuse the new key.' : 'Runs on this server are stopped until an admin accepts or refuses the new key.'
    const seenAt = s.host_key_changed_at ? `, ${at(s.host_key_changed_at)}` : ''
    needs = can.admin
      ? { tone: 'negative', text: `${s.name} sent a different host key${seenAt}. See both keys, then accept or refuse the new one.`, action: { icon: 'key', text: 'Review the new key', label: `Review the new key of ${s.name}`, to: keyPath, state: { dialog: true } } }
      : { tone: 'negative', text: `${s.name} sent a different host key${seenAt}. A project admin compares it with the confirmed one and decides.` }
  } else if (blocked) {
    line = can.admin ? 'Runs and tests cannot start on it until you confirm its host key.' : 'Runs and tests cannot start on it until an admin confirms its host key.'
    const what = k === 'seen' ? `mangest knew a key for ${s.name} from before keys had to be confirmed.` : `Nobody has confirmed the host key of ${s.name} yet.`
    needs = can.admin
      ? { tone: 'warning', text: `${what} ${k === 'seen' ? 'Check it, then confirm it.' : 'See the key it sends, then confirm it.'}`, action: { icon: 'key', text: 'Review the key', label: `Review the host key of ${s.name}`, to: keyPath, state: { dialog: true } } }
      : { tone: 'warning', text: `${what} A project admin confirms it.` }
  } else if (failedTest(s)) {
    line =
      s.status === 'unreachable'
        ? `The last test, ${at(tested)}, got no answer. Runs that include it will fail on it.`
        : `The last test, ${at(tested)}, did not pass. Runs that include it will fail on it.`
    const what = s.status === 'unreachable' ? `Check that ${s.name} is on and that port ${s.ssh_port} is open to mangest, then test again.` : `${s.status_reason || 'The last test failed.'} Then test again.`
    needs = { tone: 'negative', text: what, action: can.run ? test : null }
  } else if (s.status === 'not_tested' || !tested) {
    line = 'Not tested yet. Test it to see that it is ready.'
  } else {
    line = s.connection === 'local' ? `Runs on the machine mangest runs on. Last tested ${at(tested)}.` : `Runs can start on it. Last tested ${at(tested)}.`
  }

  const main: Main | null = can.run
    ? {
        icon: 'run',
        text: 'Run a task',
        label: `Run a task on ${s.name}`,
        to: `${tasksPath(projectId)}?server_id=${s.id}`,
        off: blocked ? `Run a task on ${s.name}: stopped until its host key is ${changed ? 'settled' : 'confirmed'}` : null,
      }
    : null
  const icons: (Act | null)[] = [
    can.run
      ? testOff
        ? { icon: 'test', label: `Test the connection to ${s.name}`, off: `Test the connection to ${s.name}: needs a confirmed host key first` }
        : { icon: 'test', label: `Test the connection to ${s.name}`, onClick: onTest, busy: testing }
      : null,
    { icon: 'history', label: `Runs on ${s.name}`, to: `/projects/${projectId}/history?server_id=${s.id}` },
    f ? { icon: 'file', label: `Open ${f.path}`, to: reposPath(projectId, f.repository_id) } : null,
    can.admin
      ? f
        ? { icon: 'edit', label: `Edit how mangest reaches the servers of ${f.path}`, to: sourcePath(projectId, s.id, f.id), state: { dialog: true } }
        : { icon: 'edit', label: `Edit ${s.name}`, to: `${serversPath(projectId, s.id)}/edit` }
      : null,
  ]

  const sshKey = s.ssh_credential_id ? credName(s.ssh_credential_id) : s.ssh_key_path ? 'from a file' : 'as the repository says'
  const connection: GroupSpec = {
    id: 'conn',
    title: 'Connection',
    summary: ssh ? (
      <>
        User <span className="mono-in">{s.ssh_user || 'as the file says'}</span> at <span className="mono-in">{s.address}</span>, port {s.ssh_port}; SSH key {sshKey};{' '}
        {f ? `from ${f.path}` : 'added by hand'}
      </>
    ) : (
      `This machine, no sign-in; admin rights: ${s.uses_sudo ? 'yes' : 'no'}`
    ),
    body: (
      <>
        <Pairs>
          {f ? (
            <LongValue label="Source" value={`${repoName(f.repository_id)} / ${f.path}`} copy={`Copy the path of ${f.path}`} />
          ) : (
            <Pair label="Source" sub={at(s.created_at)}>
              Added by hand
            </Pair>
          )}
          {ssh ? (
            <>
              <Pair label="Address" wide>
                <span className="mono-in">{s.address}</span>
                <span className="faint">, port</span> {s.ssh_port}
              </Pair>
              <Pair label="User">
                <span className="mono-in">{s.ssh_user || 'As the file says'}</span>
              </Pair>
              {s.ssh_credential_id ? (
                <Pair label="SSH key" wide>
                  <Link className="ulink" to={`/projects/${projectId}/credentials`}>
                    {credName(s.ssh_credential_id)}
                  </Link>{' '}
                  <span className="faint">credential</span>
                </Pair>
              ) : s.ssh_key_path ? (
                <LongValue label="SSH key" value={s.ssh_key_path} copy={`Copy the key path of ${s.name}`} after="a file on the mangest machine" />
              ) : (
                <Pair label="SSH key">As the repository says</Pair>
              )}
            </>
          ) : (
            <>
              <Pair label="Address">This machine</Pair>
              <Pair label="Sign-in">Not needed</Pair>
            </>
          )}
          {s.become_credential_id ? <Pair label="Sudo password">{credName(s.become_credential_id)}</Pair> : null}
          <Pair label="Admin rights">{s.uses_sudo ? 'Yes, with sudo' : 'No'}</Pair>
        </Pairs>
        {f && <p className="pg-foot">Name, address and groups come from the file. Change them there.</p>}
        {f && !s.in_inventory && (
          <p className="pg-foot state warning">No longer in the file{s.left_inventory_at ? `, since ${at(s.left_inventory_at)}` : ''}.</p>
        )}
      </>
    ),
  }

  const placement: GroupSpec = {
    id: 'place',
    title: 'Placement',
    open: editingTags,
    act: can.admin ? { icon: 'tag', label: `Edit the tags of ${s.name}`, onClick: () => setEditingTags(true) } : null,
    summary: `Environment ${s.environment.name}; ${s.groups.length === 1 ? 'group' : 'groups'} ${s.groups.length ? listWords(s.groups) : 'none'}; ${tags.length ? plural(tags.length, 'tag') : 'no tags'}`,
    body: (
      <Pairs>
        <Pair label="Environment">{s.environment.name}</Pair>
        <Pair label="Groups">{s.groups.join(', ') || 'None'}</Pair>
        <Pair label="Tags" wide>
          <TagsBlock key={editingTags ? 'edit' : 'view'} tags={tags} canEdit={can.admin} onSave={onSaveTags} editing={editingTags} onEditing={setEditingTags} />
        </Pair>
      </Pairs>
    ),
  }

  const groups: GroupSpec[] = [
    lastTestGroup(s, changed ? (s.host_key_changed_at ?? null) : null),
    ...(ssh
      ? [
          keyGroup({
            title: 'Host key',
            name: s.name,
            key: { ...keyOf(s), changedType: s.host_key_changed_type ?? '' },
            act: can.admin ? { icon: 'key', label: `See the host key ${s.name} sends now`, to: keyPath, state: { dialog: true } } : null,
            kept,
          }),
        ]
      : []),
    connection,
    placement,
    systemGroup(s, can, reading, onReadFacts),
    runsGroup(s, projectId, runs, runsError),
  ]

  return (
    <Panel
      kind="server"
      id={s.id}
      name={s.name}
      status={serverStatus(s)}
      line={line}
      needs={needs}
      main={main}
      icons={icons}
      danger={can.admin && !f ? { icon: 'trash', label: `Remove ${s.name}`, onClick: onRemove } : null}
      groups={groups}
    />
  )
}

/** SourceDialog holds a followed file's settings, at its own address. */
export function SourceDialog({
  source: f,
  environments,
  credentials,
  projectId,
  admin,
  calls,
  onClose,
  onSaved,
}: {
  source: InventorySource
  environments: Environment[]
  credentials: Credential[] | null
  projectId: number
  admin: boolean
  calls: ProjectCalls
  onClose: () => void
  onSaved: (updated: InventorySource, refreshedServers: Server[]) => void
}) {
  const [envId, setEnvId] = useState(String(f.environment.id))
  const [user, setUser] = useState(f.ssh_user)
  const [keyPath, setKeyPath] = useState(f.ssh_key_path)
  const [sshCredId, setSshCredId] = useState(f.ssh_credential_id ? String(f.ssh_credential_id) : '')
  const [becomeCredId, setBecomeCredId] = useState(f.become_credential_id ? String(f.become_credential_id) : '')
  const [sudo, setSudo] = useState(f.uses_sudo)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const id = `src-${f.id}`
  const sshKeys = credentials ? credentials.filter((c) => c.kind === 'ssh_key') : []
  const becomeCreds = credentials ? credentials.filter((c) => c.kind === 'become_password') : []

  const save = async () => {
    if (busy) return
    setBusy(true)
    setError('')
    try {
      const updated = await calls.updateSource(f.id, {
        environment_id: Number(envId),
        ssh_user: user.trim(),
        ssh_key_path: keyPath.trim(),
        ssh_credential_id: sshCredId ? Number(sshCredId) : null,
        become_credential_id: becomeCredId ? Number(becomeCredId) : null,
        uses_sudo: sudo,
      })
      const refreshed = await calls.servers()
      onSaved(updated, refreshed)
    } catch (err) {
      setError(asApiError(err).message)
      setBusy(false)
    }
  }

  return (
    <Dialog
      title={`Settings of ${f.path}`}
      sub="How mangest reaches the servers this file lists. Name, address and groups come from the file."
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
      <div className="field">
        <label htmlFor={`${id}-env`}>Environment</label>
        <select id={`${id}-env`} value={envId} onChange={(e) => setEnvId(e.target.value)}>
          {environments.map((x) => (
            <option key={x.id} value={String(x.id)}>
              {x.name}
            </option>
          ))}
        </select>
      </div>
      <div className="field">
        <label htmlFor={`${id}-user`}>Login user</label>
        <input id={`${id}-user`} type="text" placeholder="As the file says" value={user} onChange={(e) => setUser(e.target.value)} autoComplete="off" />
      </div>
      <div className="field">
        <label htmlFor={`${id}-key`}>SSH key file</label>
        <input id={`${id}-key`} type="text" className="mono" placeholder="As the repository says" value={keyPath} onChange={(e) => setKeyPath(e.target.value)} autoComplete="off" />
      </div>
      {credentials !== null && (
        <div className="field">
          {sshKeys.length > 0 && <label htmlFor={`${id}-ssh-cred`}>SSH key credential</label>}
          {sshKeys.length > 0 ? (
            <select id={`${id}-ssh-cred`} value={sshCredId} onChange={(e) => setSshCredId(e.target.value)}>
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
              {admin && (
                <Link className="ulink" to={credentialsPath(projectId)}>
                  Add an SSH key
                </Link>
              )}
            </p>
          )}
        </div>
      )}
      {becomeCreds.length > 0 && (
        <div className="field">
          <label htmlFor={`${id}-become-cred`}>Sudo password credential</label>
          <select id={`${id}-become-cred`} value={becomeCredId} onChange={(e) => setBecomeCredId(e.target.value)}>
            <option value="">None (passwordless sudo)</option>
            {becomeCreds.map((c) => (
              <option key={c.id} value={String(c.id)}>
                {c.name}
              </option>
            ))}
          </select>
        </div>
      )}
      <label className="check">
        <input type="checkbox" id={`${id}-sudo`} checked={sudo} onChange={(e) => setSudo(e.target.checked)} /> Tasks need administrator rights (sudo)
      </label>
      <Problem message={error} />
    </Dialog>
  )
}
