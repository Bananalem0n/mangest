// The Access page: who can open the
// project. People: each person's role, where it comes from, and what they
// can run. Groups: the groups with a role here, the owner's switch that lets
// the project's admins keep groups of their own, and those groups.

import { useCallback, useEffect, useMemo, useState } from 'react'
import { Link } from 'react-router'
import { asApiError } from '../api/client.ts'
import { peopleCalls } from '../api/people-calls.ts'
import { projectCalls } from '../api/project-calls.ts'
import type { ProjectAccess } from '../api/types.ts'
import { useClient } from '../app/client-context.ts'
import { useFrameData } from '../app/frame-data.ts'
import { Problem, Toast } from '../servers/parts.tsx'
import { canOf } from '../servers/words.ts'
import { Waiting } from '../tasks/TasksPage.tsx'
import { accessPath } from './words.ts'
import type { Loaded } from './accessTypes.ts'
import { PeopleTab } from './PeopleTab.tsx'
import { GroupsTab } from './GroupsTab.tsx'

export function AccessPage({ projectId, tab, passwordFor = null }: { projectId: number; tab: 'people' | 'groups'; passwordFor?: number | null }) {
  const client = useClient()
  const calls = useMemo(() => projectCalls(client, projectId), [client, projectId])
  const people = useMemo(() => peopleCalls(client), [client])
  const { me } = useFrameData()
  const [data, setData] = useState<Loaded | null>(null)
  const [loadError, setLoadError] = useState('')
  const [attempt, setAttempt] = useState(0)
  const [problem, setProblem] = useState('')
  const [toast, setToast] = useState('')
  const clearToast = useCallback(() => setToast(''), [])
  const [sel, setSel] = useState<number | null>(passwordFor)

  useEffect(() => {
    const ctl = new AbortController()
    const o = { signal: ctl.signal }
    Promise.all([calls.project(o), calls.access(o), calls.tasks(o)]).then(
      async ([project, access, tasks]) => {
        // Only an owner or an admin may list accounts and groups; others see the page without the add forms.
        const admin = project.role === 'admin'
        const [users, groups] = admin
          ? await Promise.all([people.users(o).catch(() => null), people.groups(o).catch(() => null)])
          : [null, null]
        setData({ project, access, tasks, users, groups })
        setLoadError('')
      },
      (err: unknown) => {
        if (!ctl.signal.aborted) setLoadError(asApiError(err).message)
      },
    )
    return () => ctl.abort()
  }, [calls, people, attempt])

  if (!data) return <Waiting title="Access" error={loadError} onRetry={() => setAttempt((n) => n + 1)} what="who can open this project" />
  const { project, access } = data
  const can = canOf(project.role)
  const reload = () => setAttempt((n) => n + 1)
  const act = async (fn: () => Promise<unknown>, done: string) => {
    setProblem('')
    try {
      const out = await fn()
      if (out && typeof out === 'object' && 'people' in out) setData((d) => d && { ...d, access: out as ProjectAccess })
      else reload()
      setToast(done)
    } catch (err) {
      setProblem(asApiError(err).message)
    }
  }

  const tabs = (
    <div className="tabs" role="tablist" aria-label="Access">
      <Link role="tab" to={accessPath(project.id)} aria-selected={tab === 'people'}>
        People<span className="n">{access.people.length}</span>
      </Link>
      <Link role="tab" to={accessPath(project.id, 'groups')} aria-selected={tab === 'groups'}>
        Groups<span className="n">{access.groups.length}</span>
      </Link>
    </div>
  )

  return (
    <>
      <div className="title-row">
        <div>
          <h1>Access</h1>
          <p className="sub">Who can open {project.name}, and with which role.</p>
        </div>
      </div>
      {tabs}
      <Problem message={problem} />
      {tab === 'people' ? (
        <PeopleTab
          data={data}
          calls={calls}
          meId={me.user.id}
          sel={sel}
          onSel={setSel}
          passwordFor={passwordFor}
          onToast={setToast}
          act={act}
          admin={can.admin}
          isOwner={me.user.is_owner}
          createUser={(email, name, password) =>
            people.createUser(password ? { email, display_name: name, password } : { email, display_name: name })
          }
          setUserPassword={(id, pw) => people.setUserPassword(id, pw)}
          setUserDisabled={(id, disabled) => people.updateUser(id, { disabled })}
        />
      ) : (
        <GroupsTab
          data={data}
          calls={calls}
          isOwner={me.user.is_owner}
          sel={sel}
          onSel={setSel}
          act={act}
          admin={can.admin}
          onProject={(p) => setData((d) => d && { ...d, project: { ...p, role: d.project.role } })}
          onChanged={reload}
          onToast={setToast}
          onProblem={setProblem}
          createGroup={async (name) => {
            const g = await people.createGroup({ name, project_id: project.id })
            await calls.setGroupRole(g.id, 'viewer')
            return g
          }}
        />
      )}
      {toast && <Toast message={toast} onDone={clearToast} />}
    </>
  )
}
