// The Groups page, under "All projects": every group
// the person may see, who keeps it, and for the owner making shared groups,
// changing who is in them and deleting them. A project's own groups are kept
// on that project's Access page by its admins, when the owner allows it.

import { useCallback, useEffect, useMemo, useState, type FormEvent } from 'react'
import { Link } from 'react-router'
import { asApiError } from '../api/client.ts'
import { peopleCalls } from '../api/people-calls.ts'
import type { Group, User } from '../api/types.ts'
import { useClient } from '../app/client-context.ts'
import { useFrameData } from '../app/frame-data.ts'
import { ActionIcon } from '../app/icons.tsx'
import { Pair, Pairs, Panel } from '../app/panel.tsx'
import { lc1, plural } from '../app/panel-words.ts'
import { Confirm, Problem, Toast } from '../servers/parts.tsx'
import { Waiting } from '../tasks/TasksPage.tsx'
import { GroupPeople } from './GroupPeople.tsx'
import { accessPath, roleName } from './words.ts'

export function GroupsPage() {
  const client = useClient()
  const calls = useMemo(() => peopleCalls(client), [client])
  const { me, projects } = useFrameData()
  const owner = me.user.is_owner
  const mayLook = owner || projects.some((p) => p.role === 'admin')
  const [groups, setGroups] = useState<Group[] | null>(null)
  const [users, setUsers] = useState<User[] | null>(null)
  const [loadError, setLoadError] = useState('')
  const [attempt, setAttempt] = useState(0)
  const [sel, setSel] = useState<number | null>(null)
  const [name, setName] = useState('')
  const [problem, setProblem] = useState('')
  const [toast, setToast] = useState('')
  const clearToast = useCallback(() => setToast(''), [])
  const [deleting, setDeleting] = useState<Group | null>(null)
  const [busy, setBusy] = useState(false)

  useEffect(() => {
    if (!mayLook) return
    const ctl = new AbortController()
    const o = { signal: ctl.signal }
    Promise.all([calls.groups(o), calls.users(o)]).then(
      ([g, u]) => {
        setGroups(g)
        setUsers(u)
        setLoadError('')
      },
      (err: unknown) => {
        if (!ctl.signal.aborted) setLoadError(asApiError(err).message)
      },
    )
    return () => ctl.abort()
  }, [calls, mayLook, attempt])

  if (!mayLook)
    return (
      <>
        <div className="title-row">
          <h1>Groups</h1>
        </div>
        <p className="empty">Only the owner of this mangest, or an admin of a project, can see the groups.</p>
      </>
    )
  if (!groups) return <Waiting title="Groups" error={loadError} onRetry={() => setAttempt((n) => n + 1)} what="the groups" />
  const shown = groups.find((g) => g.id === sel) ?? groups[0] ?? null
  const keptBy = (g: Group) => {
    if (g.project_id === null) return 'The owner, for every project'
    return `Admins of ${projects.find((p) => p.id === g.project_id)?.name ?? `project ${g.project_id}`}`
  }
  const reload = () => setAttempt((n) => n + 1)

  const create = async (e: FormEvent) => {
    e.preventDefault()
    if (!name.trim()) return
    setProblem('')
    try {
      const g = await calls.createGroup({ name: name.trim() })
      setName('')
      setSel(g.id)
      reload()
      setToast(`Made ${g.name}. Add people on the right, then give it a role in a project on that project's Access page.`)
    } catch (err) {
      setProblem(asApiError(err).message)
    }
  }
  const remove = async () => {
    if (!deleting) return
    setBusy(true)
    setProblem('')
    try {
      await calls.deleteGroup(deleting.id)
      setToast(`Deleted ${deleting.name}. Its people lost what the group gave them.`)
      setSel(null)
      reload()
    } catch (err) {
      setProblem(asApiError(err).message)
    } finally {
      setBusy(false)
      setDeleting(null)
    }
  }

  return (
    <>
      <div className="title-row">
        <div>
          <h1>
            Groups <span className="count">({groups.length})</span>
          </h1>
          <p className="sub">Sets of people. Give a group a role in a project, or hand it tasks.</p>
        </div>
      </div>
      <Problem message={problem} />
      <div className="with-panel">
        <section className="card" aria-label="Groups">
          {owner && (
            <form className="toolbar addrow" id="group-form" onSubmit={(e) => void create(e)}>
              <div className="filters">
                <label className="vh" htmlFor="g-name">
                  Name of a new shared group
                </label>
                <input id="g-name" type="text" value={name} maxLength={80} placeholder="Name of a new group" onChange={(e) => setName(e.target.value)} />
                <button className="btn small" type="submit" disabled={!name.trim()}>
                  <ActionIcon name="plus" />
                  New group
                </button>
              </div>
            </form>
          )}
          {groups.length ? (
            <div className="table-wrap">
              <table className="stack-sm calm">
                <thead>
                  <tr>
                    <th>Group</th>
                    <th>People</th>
                    <th className="hide-rail">Kept by</th>
                  </tr>
                </thead>
                <tbody>
                  {groups.map((g) => (
                    <tr
                      key={g.id}
                      className={['click', g === shown ? 'sel' : ''].filter(Boolean).join(' ')}
                      tabIndex={0}
                      data-group={g.id}
                      aria-label={`Show ${g.name}`}
                      onClick={() => setSel(g.id)}
                      onKeyDown={(e) => {
                        if (e.target === e.currentTarget && (e.key === 'Enter' || e.key === ' ')) {
                          e.preventDefault()
                          setSel(g.id)
                        }
                      }}
                    >
                      <td className="k1">
                        <span className="strong">{g.name}</span>
                      </td>
                      <td className="l2 muted num">{g.member_count}</td>
                      <td className="l2 muted hide-rail">{keptBy(g)}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          ) : (
            <p className="empty">No groups yet.</p>
          )}
        </section>
        <aside className="rail" aria-label="The selected row">
          {shown && (
            <Panel
              key={shown.id}
              kind="group"
              id={shown.id}
              name={shown.name}
              line={`Kept by ${lc1(keptBy(shown))}.`}
              danger={owner ? { icon: 'trash', label: `Delete the group ${shown.name}`, onClick: () => setDeleting(shown) } : null}
              groups={[
                {
                  id: 'roles',
                  title: 'Where it has a role',
                  summary: `${shown.projects?.length ? shown.projects.map((p) => `${roleName(p.role)} in ${p.name}`).join(', ') : 'No role in any project yet'}${shown.project_id !== null ? '; kept on the Access page of its project' : ''}`,
                  body: (
                    <Pairs>
                      <Pair label="Roles" wide>
                        {shown.projects?.length ? shown.projects.map((p) => `${roleName(p.role)} in ${p.name}`).join(', ') : 'None yet'}
                      </Pair>
                      <Pair label="Kept by" wide>
                        {keptBy(shown)}
                      </Pair>
                      {shown.project_id !== null && (
                        <Pair label="Kept on" wide>
                          <Link className="ulink" to={accessPath(shown.project_id, 'groups')}>
                            its Access page
                          </Link>
                        </Pair>
                      )}
                    </Pairs>
                  ),
                },
                {
                  id: 'people',
                  title: 'People',
                  summary: plural(shown.member_count, 'person', 'people'),
                  body: <GroupPeople key={shown.id} groupId={shown.id} canChange={owner} users={users} onChanged={reload} onToast={setToast} />,
                },
              ]}
            />
          )}
        </aside>
      </div>
      {deleting && (
        <Confirm title={`Delete ${deleting.name}?`} action="Delete group" icon="trash" busy={busy} onCancel={() => setDeleting(null)} onConfirm={() => void remove()}>
          <p>Its people lose the roles and tasks it gave them. The people stay.</p>
        </Confirm>
      )}
      {toast && <Toast message={toast} onDone={clearToast} />}
    </>
  )
}
