import { useState } from 'react'
import { Link } from 'react-router'
import { asApiError } from '../api/client.ts'
import type { AccessPerson, Project, Task } from '../api/types.ts'
import { Pair, Pairs, Panel, PanelList, Say } from '../app/panel.tsx'
import { lc1, listWords, plural } from '../app/panel-words.ts'
import { Dialog, Problem } from '../servers/parts.tsx'
import { tasksPath } from '../tasks/words.ts'
import { mayRunAs, roleName } from './words.ts'
import { comesFrom } from './roleSource.ts'

export function PersonPanel({
  person: p,
  tasks,
  project,
  isOwner,
  isMe,
  canChangeRole,
  passwordTo,
  onToggleDisabled,
}: {
  person: AccessPerson
  tasks: Task[]
  project: Project
  isOwner: boolean
  isMe: boolean
  canChangeRole: boolean
  passwordTo: string
  onToggleDisabled: (disabled: boolean) => void
}) {
  const runs = tasks.filter((t) => mayRunAs(t, p))
  const name = p.user.display_name
  const role = roleName(p.role)
  const role1 = role.charAt(0).toUpperCase() + role.slice(1)
  const viaGroups = p.groups.map((g) => g.name)
  const comes = comesFrom(p) || 'No role of its own'
  const prot = p.role === 'admin' ? 'may run on protected environments' : p.may_run_protected !== false ? 'may run on protected environments' : 'may not run on protected environments'
  return (
    <Panel
      kind="person"
      id={p.user.id}
      name={name}
      status={p.user.disabled ? { word: 'Disabled', tone: 'negative' } : null}
      line={`${role1} in ${project.name}${!p.own_role && viaGroups.length ? `, through the group ${listWords(viaGroups)}` : ''}.`}
      icons={[
        canChangeRole ? { icon: 'edit', label: `Change the role of ${name}`, onClick: () => document.getElementById(`role-${p.user.id}`)?.focus() } : null,
        isOwner ? { icon: 'lock', label: `Set a new password for ${name}`, to: passwordTo, state: { dialog: true } } : null,
      ]}
      danger={isOwner && !isMe ? { icon: 'stop', label: p.user.disabled ? `Turn ${name}'s account back on` : `Turn off ${name}'s account`, onClick: () => onToggleDisabled(!p.user.disabled) } : null}
      groups={[
        {
          id: 'role',
          title: 'Role here',
          summary: `${role1}, ${lc1(comes)}; ${prot}`,
          body: (
            <Pairs>
              <Pair label="Role">{role1}</Pair>
              <Pair label="Protected environments">{p.role === 'admin' || p.may_run_protected !== false ? 'Allowed' : 'Restricted'}</Pair>
              <Pair label="Added by name" wide>
                {p.own_role ? `Yes, as ${p.own_role}` : p.user.is_owner ? 'No. Owner of this mangest' : 'No'}
              </Pair>
              {p.groups.length > 0 && (
                <Pair label="Through groups" wide>
                  {p.groups.map((g) => `${g.name} (${g.role})`).join(', ')}
                </Pair>
              )}
            </Pairs>
          ),
        },
        {
          id: 'runs',
          title: 'Can run',
          summary: p.role === 'admin' ? `Every task in ${project.name}` : runs.length ? `${plural(runs.length, 'task')}: ${listWords(runs.map((t) => t.name))}` : 'No task',
          body:
            p.role === 'admin' ? (
              <Say>Every task in {project.name}.</Say>
            ) : runs.length ? (
              <PanelList items={runs.map((t) => ({ key: t.id, title: <Link to={tasksPath(project.id, t.id)}>{t.name}</Link> }))} />
            ) : (
              <Say>No task.</Say>
            ),
        },
        {
          id: 'acct',
          title: 'Account',
          open: p.user.disabled,
          summary: `Email ${p.user.email}${p.user.disabled ? '; turned off' : ''}`,
          body: (
            <Pairs>
              <Pair label="Email" wide>
                {p.user.email}
              </Pair>
              <Pair label="Account">{p.user.disabled ? 'Turned off' : 'On'}</Pair>
            </Pairs>
          ),
        },
      ]}
    />
  )
}

/** PasswordDialog sets a person's password, at its own address. */
export function PasswordDialog({ person, onClose, onSave }: { person: AccessPerson; onClose: () => void; onSave: (pw: string) => Promise<void> }) {
  const [pw, setPw] = useState('')
  const [busy, setBusy] = useState(false)
  const [problem, setProblem] = useState('')
  const save = async () => {
    if (pw.length < 10 || busy) return
    setBusy(true)
    setProblem('')
    try {
      await onSave(pw)
    } catch (err) {
      setProblem(asApiError(err).message)
      setBusy(false)
    }
  }
  return (
    <Dialog
      title={`Set a new password for ${person.user.display_name}`}
      sub="They sign in with it from now on. Tell it to them another way."
      small
      onClose={onClose}
      onSubmit={() => void save()}
      foot={
        <>
          <button className="btn" type="button" onClick={onClose} disabled={busy}>
            Cancel
          </button>
          <button className="btn primary" type="submit" disabled={busy || pw.length < 10}>
            {busy ? 'Saving…' : 'Set password'}
          </button>
        </>
      }
    >
      <div className="field">
        <label htmlFor="up-pw">New password</label>
        <input id="up-pw" type="password" autoComplete="new-password" value={pw} onChange={(e) => setPw(e.target.value)} aria-describedby="up-pw-h" />
        <small id="up-pw-h">At least 10 characters.</small>
      </div>
      <Problem message={problem} />
    </Dialog>
  )
}
