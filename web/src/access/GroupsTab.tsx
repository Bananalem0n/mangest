import { useState, type FormEvent } from 'react'
import { Link } from 'react-router'
import { asApiError } from '../api/client.ts'
import type { ProjectCalls } from '../api/project-calls.ts'
import type { Group, Project, Role } from '../api/types.ts'
import { ActionIcon } from '../app/icons.tsx'
import { Pair, Pairs, Panel, PanelList, Say } from '../app/panel.tsx'
import { listWords, plural } from '../app/panel-words.ts'
import { IconButton } from '../servers/parts.tsx'
import { tasksPath } from '../tasks/words.ts'
import { GroupPeople } from './GroupPeople.tsx'
import { ROLES, roleLine, roleName } from './words.ts'
import type { Loaded, Act } from './accessTypes.ts'

export function GroupsTab({
  data,
  calls,
  isOwner,
  sel,
  onSel,
  act,
  admin,
  onProject,
  onChanged,
  onToast,
  onProblem,
  createGroup,
}: {
  data: Loaded
  calls: ProjectCalls
  isOwner: boolean
  sel: number | null
  onSel: (id: number) => void
  act: Act
  admin: boolean
  onProject: (p: Project) => void
  onChanged: () => void
  onToast: (m: string) => void
  onProblem: (m: string) => void
  createGroup: (name: string) => Promise<Group>
}) {
  const { project, access, tasks, groups, users } = data
  const [addGroup, setAddGroup] = useState('')
  const [addRole, setAddRole] = useState<Role>('viewer')
  const [newName, setNewName] = useState('')
  const [busy, setBusy] = useState(false)
  const shown = access.groups.find((g) => g.id === sel) ?? access.groups[0] ?? null
  // Groups that can be added here: shared ones, and this project's own.
  const free = (groups ?? []).filter((g) => !access.groups.some((x) => x.id === g.id) && (g.project_id === null || g.project_id === project.id))
  const keeps = (g: Group) => isOwner || (g.project_id === project.id && project.admins_manage_groups && admin)
  const handed = (id: number) => tasks.filter((t) => t.groups.some((x) => x.id === id))

  const toggle = async (on: boolean) => {
    onProblem('')
    try {
      onProject(await calls.setAdminsManageGroups(on))
      onToast(on ? `Admins of ${project.name} may now keep groups of their own.` : `Only an owner can change ${project.name}'s own groups now. They keep their roles.`)
    } catch (err) {
      onProblem(asApiError(err).message)
    }
  }
  const create = async (e: FormEvent) => {
    e.preventDefault()
    if (!newName.trim()) return
    setBusy(true)
    onProblem('')
    try {
      const g = await createGroup(newName.trim())
      setNewName('')
      onSel(g.id)
      onChanged()
      onToast(`Made ${g.name}, a group of ${project.name} only, as viewers here. Add people on the right.`)
    } catch (err) {
      onProblem(asApiError(err).message)
    } finally {
      setBusy(false)
    }
  }

  return (
    <>
      {isOwner && (
        <div className="notice calm switchrow">
          <label className="check">
            <input type="checkbox" id="adm-groups" checked={project.admins_manage_groups} onChange={(e) => void toggle(e.target.checked)} /> Admins of {project.name} may keep groups of
            their own
          </label>
          <span>Their groups stay in this project only.</span>
        </div>
      )}
      <div className="with-panel">
        <section className="card" aria-label="Groups">
          {admin && groups !== null && (
            <form
              className="toolbar addrow"
              id="pgroup-form"
              onSubmit={(e) => {
                e.preventDefault()
                const g = free.find((x) => String(x.id) === addGroup) ?? free[0]
                if (g) void act(() => calls.setGroupRole(g.id, addRole), `${g.name} are now ${addRole}s in ${project.name}.`)
              }}
            >
              <div className="filters">
                {free.length ? (
                  <>
                    <label className="vh" htmlFor="pg-group">
                      Group to add
                    </label>
                    <select id="pg-group" className="f-sel" value={addGroup || String(free[0].id)} onChange={(e) => setAddGroup(e.target.value)}>
                      {free.map((g) => (
                        <option key={g.id} value={g.id}>
                          {g.name}
                        </option>
                      ))}
                    </select>
                    <label className="vh" htmlFor="pg-role">
                      Role of the group
                    </label>
                    <select id="pg-role" className="f-sel" value={addRole} onChange={(e) => setAddRole(e.target.value as Role)}>
                      {ROLES.map((r) => (
                        <option key={r} value={r}>
                          as {r}s
                        </option>
                      ))}
                    </select>
                    <button className="btn small" type="submit">
                      <ActionIcon name="plus" />
                      Add group
                    </button>
                  </>
                ) : (
                  <span className="meta">Every group you can use is already in this project.</span>
                )}
              </div>
              {isOwner ? (
                <Link className="ulink meta" to="/groups">
                  All groups
                </Link>
              ) : (
                <span className="meta">{project.admins_manage_groups ? '' : 'The owner makes groups.'}</span>
              )}
            </form>
          )}
          {admin && project.admins_manage_groups && (
            <form className="toolbar addrow" id="pgnew-form" onSubmit={(e) => void create(e)}>
              <div className="filters">
                <label className="vh" htmlFor="pgn-name">
                  Name of a new group for this project
                </label>
                <input id="pgn-name" type="text" value={newName} maxLength={80} placeholder={`Name of a group for ${project.name} only`} onChange={(e) => setNewName(e.target.value)} />
                <button className="btn small" type="submit" disabled={busy || !newName.trim()}>
                  <ActionIcon name="plus" />
                  New group
                </button>
              </div>
            </form>
          )}
          {access.groups.length ? (
            <div className="table-wrap">
              <table className="stack-sm calm">
                <thead>
                  <tr>
                    <th>Group</th>
                    <th>People</th>
                    <th>Role here</th>
                    <th>Protected</th>
                    <th>Tasks handed to it</th>
                    <th>
                      <span className="vh">Actions</span>
                    </th>
                  </tr>
                </thead>
                <tbody>
                  {access.groups.map((g) => (
                    <tr
                      key={g.id}
                      className={['click', g === shown ? 'sel' : ''].filter(Boolean).join(' ')}
                      tabIndex={0}
                      data-group={g.id}
                      aria-label={`Show ${g.name}`}
                      onClick={() => onSel(g.id)}
                      onKeyDown={(e) => {
                        if (e.target === e.currentTarget && (e.key === 'Enter' || e.key === ' ')) {
                          e.preventDefault()
                          onSel(g.id)
                        }
                      }}
                    >
                      <td className="k1">
                        <span className="strong">{g.name}</span>
                        {g.project_id !== null && <span className="faint small"> this project's own</span>}
                      </td>
                      <td className="l2 muted num">{g.member_count}</td>
                      <td className="k2" onClick={(e) => e.stopPropagation()}>
                        {admin ? (
                          <>
                            <label className="vh" htmlFor={`grole-${g.id}`}>
                              Role of {g.name}
                            </label>
                            <select
                              id={`grole-${g.id}`}
                              className="f-sel"
                              value={g.role}
                              onChange={(e) => {
                                const r = e.target.value as Role
                                void act(() => calls.setGroupRole(g.id, r), `${g.name} are now ${r}s in ${project.name}.`)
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
                          g.role
                        )}
                      </td>
                      <td className="k2" onClick={(e) => e.stopPropagation()}>
                        {g.role === 'admin' ? (
                          <span className="faint small">Always</span>
                        ) : admin ? (
                          <label className="check small">
                            <input
                              type="checkbox"
                              aria-label={`Protected environment access for ${g.name}`}
                              checked={g.may_run_protected !== false}
                              onChange={(e) => {
                                const on = e.target.checked
                                void act(
                                  () => calls.setGroupRole(g.id, g.role, on),
                                  `${g.name} ${on ? 'may now' : 'can no longer'} run against protected environments.`,
                                )
                              }}
                            />
                            <span>{g.may_run_protected !== false ? 'Allowed' : 'No'}</span>
                          </label>
                        ) : (
                          <span className="muted small">{g.may_run_protected !== false ? 'Allowed' : 'No'}</span>
                        )}
                      </td>
                      <td className="l2 muted num">{tasks.filter((t) => t.groups.some((x) => x.id === g.id)).length || ''}</td>
                      <td className="act">
                        {admin ? (
                          <IconButton
                            icon="stop"
                            label={`Take ${g.name} out of this project`}
                            onClick={() => {
                              const n = tasks.filter((t) => t.groups.some((x) => x.id === g.id)).length
                              void act(() => calls.removeGroup(g.id), `${g.name} is out of ${project.name}.${n ? ` It no longer runs ${n === 1 ? '1 task' : `${n} tasks`} here.` : ''}`)
                            }}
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
          ) : (
            <p className="empty">No group has a role here. Add a group to give all its people the same role in one step.</p>
          )}
        </section>
        <aside className="rail" aria-label="The selected row">
          {shown && (
            <Panel
              key={shown.id}
              kind="project-group"
              id={shown.id}
              name={shown.name}
              line={`${shown.role.charAt(0).toUpperCase() + shown.role.slice(1)}s in ${project.name}: ${roleLine(shown.role).toLowerCase()}.`}
              icons={admin ? [{ icon: 'edit', label: `Change the role of ${shown.name}`, onClick: () => document.getElementById(`grole-${shown.id}`)?.focus() }] : []}
              danger={
                admin
                  ? {
                      icon: 'trash',
                      label: `Take ${shown.name} out of ${project.name}`,
                      onClick: () => {
                        const n = handed(shown.id).length
                        void act(() => calls.removeGroup(shown.id), `${shown.name} is out of ${project.name}.${n ? ` It no longer runs ${n === 1 ? '1 task' : `${n} tasks`} here.` : ''}`)
                      },
                    }
                  : null
              }
              groups={[
                {
                  id: 'role',
                  title: 'Role here',
                  summary: `${roleName(shown.role).charAt(0).toUpperCase() + roleName(shown.role).slice(1)}; kept by ${shown.project_id === null ? 'the owner, for every project' : `admins of ${project.name}`}`,
                  body: (
                    <Pairs>
                      <Pair label="Role">{roleName(shown.role)}</Pair>
                      <Pair label="Kept by" wide>
                        {shown.project_id === null ? 'The owner, for every project' : `Admins of ${project.name}`}
                      </Pair>
                    </Pairs>
                  ),
                },
                {
                  id: 'people',
                  title: 'People',
                  summary: plural(shown.member_count, 'person', 'people'),
                  body: <GroupPeople key={shown.id} groupId={shown.id} canChange={keeps(shown)} users={users} onChanged={onChanged} onToast={onToast} />,
                },
                {
                  id: 'tasks',
                  title: 'Tasks handed to it',
                  summary: handed(shown.id).length ? `${plural(handed(shown.id).length, 'task')}: ${listWords(handed(shown.id).map((t) => t.name))}` : 'No task',
                  body: handed(shown.id).length ? (
                    <PanelList items={handed(shown.id).map((t) => ({ key: t.id, title: <Link to={tasksPath(project.id, t.id, '/edit')}>{t.name}</Link> }))} />
                  ) : (
                    <Say>None.</Say>
                  ),
                },
              ]}
            />
          )}
        </aside>
      </div>
    </>
  )
}
