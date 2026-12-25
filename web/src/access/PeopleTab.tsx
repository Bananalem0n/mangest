import { useState, type FormEvent } from 'react'
import { useLocation, useNavigate } from 'react-router'
import type { ProjectCalls } from '../api/project-calls.ts'
import type { Role, User } from '../api/types.ts'
import { ActionIcon } from '../app/icons.tsx'
import { IconButton } from '../servers/parts.tsx'
import { ROLES, accessPath, roleName } from './words.ts'
import type { Loaded, Act } from './accessTypes.ts'
import { PersonPanel, PasswordDialog } from './PersonPanel.tsx'
import { comesFrom } from './roleSource.ts'

export function PeopleTab({
  data,
  calls,
  meId,
  sel,
  onSel,
  act,
  admin,
  isOwner,
  createUser,
  setUserPassword,
  setUserDisabled,
  passwordFor,
  onToast,
}: {
  data: Loaded
  calls: ProjectCalls
  meId: number
  sel: number | null
  onSel: (id: number) => void
  act: Act
  admin: boolean
  isOwner: boolean
  createUser: (email: string, name: string, password?: string) => Promise<User>
  setUserPassword: (id: number, password: string) => Promise<void>
  setUserDisabled: (id: number, disabled: boolean) => Promise<User>
  passwordFor: number | null
  onToast: (m: string) => void
}) {
  const { project, access, tasks, users } = data
  const navigate = useNavigate()
  const location = useLocation()
  const pwFor = passwordFor !== null ? (access.people.find((p) => p.user.id === passwordFor) ?? null) : null
  const closePw = () => {
    if ((location.state as { dialog?: boolean } | null)?.dialog) navigate(-1)
    else navigate(accessPath(project.id), { replace: true })
  }
  const [email, setEmail] = useState('')
  const [name, setName] = useState('')
  const [password, setPassword] = useState('')
  const [newRole, setNewRole] = useState<Role>('viewer')
  const makeAccount = (e: FormEvent) => {
    e.preventDefault()
    if (!email.trim() || !name.trim()) return
    void act(async () => {
      const u = await createUser(email.trim(), name.trim(), password || undefined)
      setEmail('')
      setName('')
      setPassword('')
      return calls.setMemberRole(u.id, newRole)
    }, `Made an account for ${name.trim()}, ${roleName(newRole)} in ${project.name}.`)
  }
  const [addUser, setAddUser] = useState('')
  const [addRole, setAddRole] = useState<Role>('viewer')
  const shown = access.people.find((p) => p.user.id === sel) ?? access.people[0] ?? null
  const outside = (users ?? []).filter((u) => !u.disabled && !access.people.some((p) => p.user.id === u.id))
  const add = (e: FormEvent) => {
    e.preventDefault()
    const u = outside.find((x) => String(x.id) === addUser) ?? outside[0]
    if (u) void act(() => calls.setMemberRole(u.id, addRole), `${u.display_name} is now ${roleName(addRole)} in ${project.name}.`)
  }
  return (
    <div className="with-panel">
      <section className="card" aria-label="People">
        {admin && users !== null && (
          <form className="toolbar addrow" id="person-form" onSubmit={add}>
            <div className="filters">
              {outside.length ? (
                <>
                  <label className="vh" htmlFor="ap-user">
                    Person to add
                  </label>
                  <select id="ap-user" className="f-sel" value={addUser || String(outside[0].id)} onChange={(e) => setAddUser(e.target.value)}>
                    {outside.map((u) => (
                      <option key={u.id} value={u.id}>
                        {u.display_name}
                      </option>
                    ))}
                  </select>
                  <label className="vh" htmlFor="ap-role">
                    Their role
                  </label>
                  <select id="ap-role" className="f-sel" value={addRole} onChange={(e) => setAddRole(e.target.value as Role)}>
                    {ROLES.map((r) => (
                      <option key={r} value={r}>
                        as {r}
                      </option>
                    ))}
                  </select>
                  <button className="btn small" type="submit">
                    <ActionIcon name="person" />
                    Add
                  </button>
                </>
              ) : (
                <span className="meta">Everyone with an account is in this project.{isOwner ? '' : ' The owner makes accounts.'}</span>
              )}
            </div>
          </form>
        )}
        {isOwner && (
          <form className="toolbar addrow" id="account-form" onSubmit={makeAccount} noValidate>
            <div className="filters">
              <label className="vh" htmlFor="ac-name">
                Name of the new person
              </label>
              <input id="ac-name" type="text" maxLength={80} value={name} placeholder="Name" onChange={(e) => setName(e.target.value)} />
              <label className="vh" htmlFor="ac-email">
                Their email
              </label>
              <input id="ac-email" type="text" maxLength={254} value={email} placeholder="Email" onChange={(e) => setEmail(e.target.value)} />
              <label className="vh" htmlFor="ac-pw">
                Initial password (optional)
              </label>
              <input id="ac-pw" type="password" value={password} placeholder="Password (optional)" onChange={(e) => setPassword(e.target.value)} />
              <label className="vh" htmlFor="ac-role">
                Their role here
              </label>
              <select id="ac-role" className="f-sel" value={newRole} onChange={(e) => setNewRole(e.target.value as Role)}>
                {ROLES.map((r) => (
                  <option key={r} value={r}>
                    as {r}
                  </option>
                ))}
              </select>
              <button className="btn small" type="submit" disabled={!email.trim() || !name.trim()}>
                <ActionIcon name="person" />
                New account
              </button>
            </div>
          </form>
        )}
        <div className="table-wrap">
          <table className="stack-sm calm">
            <thead>
              <tr>
                <th>Person</th>
                <th>Role here</th>
                <th>Protected</th>
                <th>Comes from</th>
                <th>
                  <span className="vh">Actions</span>
                </th>
              </tr>
            </thead>
            <tbody>
              {access.people.map((p) => (
                <tr
                  key={p.user.id}
                  className={['click', p === shown ? 'sel' : ''].filter(Boolean).join(' ')}
                  tabIndex={0}
                  data-person={p.user.id}
                  aria-label={`Show ${p.user.display_name}`}
                  onClick={() => onSel(p.user.id)}
                  onKeyDown={(e) => {
                    if (e.target === e.currentTarget && (e.key === 'Enter' || e.key === ' ')) {
                      e.preventDefault()
                      onSel(p.user.id)
                    }
                  }}
                >
                  <td className="k1">
                    <span className="strong">{p.user.display_name}</span>
                    {p.user.id === meId && <span className="faint"> you</span>}
                  </td>
                  <td className="k2" onClick={(e) => e.stopPropagation()}>
                    {admin && p.own_role && p.user.id !== meId ? (
                      <>
                        <label className="vh" htmlFor={`role-${p.user.id}`}>
                          Role of {p.user.display_name}
                        </label>
                        <select
                          id={`role-${p.user.id}`}
                          className="f-sel"
                          value={p.own_role}
                          onChange={(e) => {
                            const r = e.target.value as Role
                            void act(() => calls.setMemberRole(p.user.id, r), `${p.user.display_name} is now ${roleName(r)} in ${project.name}.`)
                          }}
                        >
                          {ROLES.map((r) => (
                            <option key={r} value={r}>
                              {r}
                            </option>
                          ))}
                        </select>
                      </>
                    ) : (
                      p.role
                    )}
                  </td>
                  <td className="k2" onClick={(e) => e.stopPropagation()}>
                    {p.role === 'admin' ? (
                      <span className="faint small">Always</span>
                    ) : admin && p.own_role && p.user.id !== meId ? (
                      <label className="check small">
                        <input
                          type="checkbox"
                          aria-label={`Protected environment access for ${p.user.display_name}`}
                          checked={p.may_run_protected !== false}
                          onChange={(e) => {
                            const on = e.target.checked
                            void act(
                              () => calls.setMemberRole(p.user.id, p.own_role!, on),
                              `${p.user.display_name} ${on ? 'may now' : 'can no longer'} run against protected environments.`,
                            )
                          }}
                        />
                        <span>{p.may_run_protected !== false ? 'Allowed' : 'No'}</span>
                      </label>
                    ) : (
                      <span className="muted small">{p.may_run_protected !== false ? 'Allowed' : 'No'}</span>
                    )}
                  </td>
                  <td className="l2 muted">{comesFrom(p)}</td>
                  <td className="act">
                    {admin && p.own_role && p.user.id !== meId ? (
                      <IconButton
                        icon="stop"
                        label={`Take ${p.user.display_name}'s own role away`}
                        onClick={() => void act(() => calls.removeMember(p.user.id), `${p.user.display_name} no longer has a role here by name.`)}
                      />
                    ) : (
                      <span className="ib-gap" aria-hidden="true" />
                    )}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      </section>
      <aside className="rail" aria-label="The selected row">
        {shown && (
          <PersonPanel
            key={shown.user.id}
            person={shown}
            tasks={tasks}
            project={project}
            isOwner={isOwner}
            isMe={shown.user.id === meId}
            canChangeRole={admin && !!shown.own_role && shown.user.id !== meId}
            passwordTo={`${accessPath(project.id)}/${shown.user.id}/password`}
            onToggleDisabled={(disabled) =>
              void act(() => setUserDisabled(shown.user.id, disabled), disabled ? `Disabled ${shown.user.display_name}.` : `Enabled ${shown.user.display_name}.`)
            }
          />
        )}
      </aside>
      {pwFor && isOwner && (
        <PasswordDialog
          key={pwFor.user.id}
          person={pwFor}
          onClose={closePw}
          onSave={async (pw) => {
            await setUserPassword(pwFor.user.id, pw)
            onToast(`Updated password for ${pwFor.user.display_name}.`)
            closePw()
          }}
        />
      )}
    </div>
  )
}
