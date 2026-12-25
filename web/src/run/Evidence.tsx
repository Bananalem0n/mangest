// A run's evidence (docs/api-execution.md, section 21): who started it, whom
// it ran as, who asked and who approved, the files and inputs it ran with,
// and what reached Ansible. It names what it does not hold, and never
// claims that anything isolated the run.

import { useEffect, useState } from 'react'
import { Link } from 'react-router'
import type { projectCalls } from '../api/project-calls.ts'
import type { EvidenceCredential, EvidenceServer, RunEvidence, RunManifest } from '../api/types.ts'
import { shortCommit, when } from '../tasks/words.ts'

type Calls = ReturnType<typeof projectCalls>

const credential = (c: EvidenceCredential) => `credential ${c.name || `#${c.id}`}, value version ${c.value_version}`

function startedBy(m: RunManifest): string {
  const t = m.trigger
  if (t.kind === 'schedule') return 'mangest'
  return t.by?.name ?? (t.kind === 'approval' ? 'Not recorded' : m.runs_as.name)
}

function approvedBy(a: NonNullable<RunManifest['approval']>): string {
  if (!a.approved_by) return 'Not recorded'
  const who = a.independent ? 'a second person' : 'a self-review, not a second person'
  return `${a.approved_by.name}, ${who}${a.approved_at ? `, ${when(a.approved_at)}` : ''}`
}

const SOURCE: Record<RunManifest['revision']['source'], string> = {
  approved_snapshot: 'Approved snapshot',
  synced_checkout: 'Synced checkout',
  last_commit: 'Cached checkout (sync failed)',
}

const ROLE: Record<string, string> = {
  candidate: ' (a newly approved revision, not verified yet)',
  fallback: ' (the previous verified revision)',
}

function files(m: RunManifest): string {
  const r = m.revision
  const inv = r.inventory ? `; servers from ${r.inventory.path} at ${shortCommit(r.inventory.commit)}` : ''
  return `${SOURCE[r.source] ?? r.source} · ${shortCommit(r.commit)}${ROLE[r.revision_role ?? ''] ?? ''}${inv}`
}

function server(s: EvidenceServer): string {
  const where = s.connection === 'local' ? 'local' : `${s.connection} to ${s.address}:${s.port} as ${s.user}`
  return [
    `${s.name} in ${s.environment}: ${where}`,
    s.connection === 'local' ? '' : s.key_file === 'set' ? 'key file set' : 'key file not set',
    s.become ? 'become' : '',
    s.host_key ? `host key ${s.host_key.state}` : '',
    s.from_file ? `from ${s.from_file}` : '',
    s.ssh_credential ? `login ${credential(s.ssh_credential)}` : '',
    s.become_credential ? `become ${credential(s.become_credential)}` : '',
  ]
    .filter(Boolean)
    .join(', ')
}

export function Evidence({ calls, runId, projectId, ended }: { calls: Calls; runId: number; projectId: number; ended: boolean }) {
  const [ev, setEv] = useState<RunEvidence | null>(null)
  const [failed, setFailed] = useState(false)

  // Read again once the run ends: what reached Ansible is recorded just before it starts.
  useEffect(() => {
    const ctl = new AbortController()
    calls.runEvidence(runId, { signal: ctl.signal }).then(
      (e) => {
        setEv(e)
        setFailed(false)
      },
      () => {
        if (!ctl.signal.aborted) setFailed(true)
      },
    )
    return () => ctl.abort()
  }, [calls, runId, ended])

  const m = ev?.manifest ?? null
  const a = m?.approval ?? null
  const fb = a?.fallback ?? null
  const exe = ev?.execution ?? null
  return (
    <section className="card run-detail" id="evidence" aria-labelledby="ev-h">
      <div className="card-head">
        <h2 id="ev-h">Run details</h2>
      </div>
      {failed && <p className="muted small">mangest could not read this run’s evidence.</p>}
      {ev && (
        <>
          {ev.limits.note && <p className="notice calm">{ev.limits.note}</p>}
          {m && (
            <dl className="facts execution-facts">
              <dt>Trigger</dt>
              <dd>{m.trigger.kind === 'schedule' ? `Schedule: ${m.trigger.schedule?.name ?? 'unknown'}` : m.trigger.kind === 'approval' ? `Approval: request ${a?.id ?? 'unknown'}` : 'Manual'}</dd>
              <dt>Started by</dt>
              <dd>{startedBy(m)}</dd>
              <dt>Ran as</dt>
              <dd>{m.runs_as.name}</dd>
              {a && (
                <>
                  <dt>Requested by</dt>
                  <dd>
                    {a.requested_by.name}, {when(a.requested_at)}
                    {a.role === 'candidate' ? ', for newer content' : ''}
                  </dd>
                  <dt>Approved by</dt>
                  <dd>{approvedBy(a)}</dd>
                </>
              )}
              <dt>Source</dt>
              <dd>
                <span title={m.revision.commit}>{files(m)}</span>
              </dd>
              {fb && (
                <>
                  <dt>Fallback</dt>
                  <dd>
                    This start ran the previous verified revision instead of request {fb.instead_of_approval_id || 'unknown'}
                    {fb.after_run_id !== null && (
                      <>
                        , after <Link to={`/projects/${projectId}/runs/${fb.after_run_id}`}>run {fb.after_run_id}</Link> failed before Ansible started
                      </>
                    )}
                    . {fb.note}
                  </dd>
                </>
              )}
              <dt>Input names</dt>
              <dd>{m.inputs.values.length ? m.inputs.values.map((v) => (v.credential ? `${v.name}: ${credential(v.credential)}` : v.name)).join('; ') : 'None'}</dd>
              <dt>Servers</dt>
              <dd>{m.servers.map(server).join('; ')}</dd>
              <dt>Runtime</dt>
              <dd>
                {exe
                  ? `Ansible Core ${exe.versions.ansible_core || 'unknown'} · Python ${exe.versions.python || 'unknown'} · Jinja ${exe.versions.jinja || 'unknown'}`
                  : 'Not started.'}
              </dd>
              {exe && (
                <>
                  <dt>Configuration</dt>
                  <dd>{exe.config === 'repository' ? 'Repository ansible.cfg' : 'No repository ansible.cfg'}</dd>
                  <dt>Isolation</dt>
                  <dd>
                    {exe.isolation.sandbox || 'Unknown'}
                    {exe.isolation.mode ? ` · mode ${exe.isolation.mode}` : ''}
                    {exe.isolation.os_user ? ` · OS user ${exe.isolation.os_user}` : ''}
                    {exe.isolation.uid !== undefined ? ` · UID ${exe.isolation.uid}` : ''}
                    {exe.isolation.network ? ` · network ${exe.isolation.network}` : ''}
                    {exe.isolation.unit ? ` · unit ${exe.isolation.unit}` : ''}
                    {exe.isolation.invocation_id ? ` · invocation ${exe.isolation.invocation_id}` : ''}
                    {exe.isolation.template_sha256 ? ` · template ${exe.isolation.template_sha256}` : ''}
                  </dd>
                </>
              )}
            </dl>
          )}
          <p className={`notice${exe?.isolation.sandbox === 'none' || !exe ? ' warning' : ''}`} id="evidence-isolation">
            {exe?.isolation.sandbox === 'none'
              ? 'No sandbox. Playbooks have the service account’s file and network access. Use only trusted repositories.'
              : exe
                ? ev.limits.isolation
                : 'Isolation unknown. This run has no execution isolation evidence.'}
          </p>
          <details className="nt">
            <summary>Isolation and recording limits</summary>
            <p className="muted small">{ev.limits.isolation}</p>
            <h3>Not recorded</h3>
            <ul>
              {ev.limits.not_recorded.map((n) => (
                <li key={n}>{n}</li>
              ))}
            </ul>
            <p className="muted small">{ev.limits.reproduction}</p>
          </details>
        </>
      )}
    </section>
  )
}
