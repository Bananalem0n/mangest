// "Add servers": follow an inventory file, or add
// one server by hand. Only a project admin may do either, so anyone else is
// told so and given nothing to press.

import { useEffect, useMemo, useState } from 'react'
import { Link } from 'react-router'
import { asApiError } from '../api/client.ts'
import { projectCalls } from '../api/project-calls.ts'
import type { Credential } from '../api/types.ts'
import { useClient } from '../app/client-context.ts'
import { Problem } from './parts.tsx'
import { serversPath } from './words.ts'
import { HandForm } from './HandForm.tsx'
import { FollowForm } from './FollowForm.tsx'
import type { Base } from './serverForm.ts'

export type AddMode = 'import' | 'hand'

const adminOnly = 'Only a project admin can change the set-up.'

export function AddServers({ projectId, mode }: { projectId: number; mode: AddMode }) {
  const client = useClient()
  const calls = useMemo(() => projectCalls(client, projectId), [client, projectId])
  const [base, setBase] = useState<Base | null>(null)
  const [loadError, setLoadError] = useState('')
  useEffect(() => {
    const ctl = new AbortController()
    const o = { signal: ctl.signal }
    Promise.all([
      calls.project(o),
      calls.environments(o),
      calls.servers(o),
      calls.credentials(o).then(
        (items: Credential[]) => (Array.isArray(items) ? items : null),
        () => null,
      ),
    ]).then(
      ([project, environments, servers, credentials]) => setBase({ project, environments, servers, credentials }),
      (err: unknown) => {
        if (!ctl.signal.aborted) setLoadError(asApiError(err).message)
      },
    )
    return () => ctl.abort()
  }, [calls])

  const back = serversPath(projectId)
  const crumbs = (
    <nav className="crumbs" aria-label="Breadcrumb">
      <Link to={back}>Servers</Link>
      <span aria-hidden="true">/</span>
      <span>Add servers</span>
    </nav>
  )
  if (!base) {
    return (
      <>
        {crumbs}
        <div className="title-row">
          <h1>Add servers</h1>
        </div>
        {loadError ? <Problem message={loadError} /> : <p className="muted" role="status">Loading…</p>}
      </>
    )
  }
  if (base.project.role !== 'admin') {
    return (
      <>
        {crumbs}
        <div className="title-row">
          <div>
            <h1>Add servers</h1>
            <p className="sub">{adminOnly}</p>
          </div>
          <div className="side">
            <Link className="btn" to={back}>
              Back
            </Link>
          </div>
        </div>
      </>
    )
  }
  return (
    <>
      {crumbs}
      <div className="title-row">
        <div>
          <h1>Add servers</h1>
          <p className="sub">They join {base.project.name}. mangest tests each connection as soon as it is added.</p>
        </div>
      </div>
      <div className="tabs" role="tablist" aria-label="How">
        <Link role="tab" aria-selected={mode === 'import'} to={`${back}/new/import`}>
          Follow an inventory file
        </Link>
        <Link role="tab" aria-selected={mode === 'hand'} to={`${back}/new`}>
          Add one by hand
        </Link>
      </div>
      {mode === 'import' ? (
        <FollowForm calls={calls} base={base} />
      ) : (
        <HandForm calls={calls} base={base} />
      )}
    </>
  )
}

/** EditServer loads the server and renders HandForm pre-filled for editing. */
export function EditServer({ projectId, serverId }: { projectId: number; serverId: number }) {
  const client = useClient()
  const calls = useMemo(() => projectCalls(client, projectId), [client, projectId])
  const [base, setBase] = useState<Base | null>(null)
  const [loadError, setLoadError] = useState('')
  useEffect(() => {
    const ctl = new AbortController()
    const o = { signal: ctl.signal }
    Promise.all([
      calls.project(o),
      calls.environments(o),
      calls.servers(o),
      calls.credentials(o).then(
        (items: Credential[]) => (Array.isArray(items) ? items : null),
        () => null,
      ),
    ]).then(
      ([project, environments, servers, credentials]) => setBase({ project, environments, servers, credentials }),
      (err: unknown) => {
        if (!ctl.signal.aborted) setLoadError(asApiError(err).message)
      },
    )
    return () => ctl.abort()
  }, [calls])

  const back = serversPath(projectId)
  const target = base?.servers.find((s) => s.id === serverId) ?? null
  const crumbs = (
    <nav className="crumbs" aria-label="Breadcrumb">
      <Link to={back}>Servers</Link>
      <span aria-hidden="true">/</span>
      {target ? (
        <>
          <Link to={serversPath(projectId, target.id)}>{target.name}</Link>
          <span aria-hidden="true">/</span>
        </>
      ) : null}
      <span>Edit</span>
    </nav>
  )
  if (!base) {
    return (
      <>
        {crumbs}
        <div className="title-row">
          <h1>Edit server</h1>
        </div>
        {loadError ? <Problem message={loadError} /> : <p className="muted" role="status">Loading…</p>}
      </>
    )
  }
  if (base.project.role !== 'admin') {
    return (
      <>
        {crumbs}
        <div className="title-row">
          <div>
            <h1>Edit server</h1>
            <p className="sub">{adminOnly}</p>
          </div>
          <div className="side">
            <Link className="btn" to={back}>
              Back
            </Link>
          </div>
        </div>
      </>
    )
  }
  if (!target) {
    return (
      <>
        {crumbs}
        <div className="title-row">
          <div>
            <h1>No such server</h1>
            <p className="sub">There is no server with that id in {base.project.name}.</p>
          </div>
          <div className="side">
            <Link className="btn" to={back}>
              Back
            </Link>
          </div>
        </div>
      </>
    )
  }
  if (target.origin === 'inventory') {
    return (
      <>
        {crumbs}
        <div className="title-row">
          <div>
            <h1>Edit {target.name}</h1>
            <p className="sub">
              {target.name} comes from a followed inventory file, which decides its settings. Change it in the file, or
              in the followed file's settings.
            </p>
          </div>
          <div className="side">
            <Link className="btn" to={serversPath(projectId, target.id)}>
              Back
            </Link>
          </div>
        </div>
      </>
    )
  }
  return (
    <>
      {crumbs}
      <div className="title-row">
        <div>
          <h1>Edit {target.name}</h1>
          <p className="sub">
            Changing the address, login settings, or enabling sudo sets the status back to not tested until you test it
            again.
          </p>
        </div>
      </div>
      <HandForm calls={calls} base={base} initial={target} />
    </>
  )
}
