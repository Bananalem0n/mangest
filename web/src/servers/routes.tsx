// The routes of the Servers section. Each checks that the address names one
// of the person's projects before asking the API about it.

import { Suspense, lazy } from 'react'
import { useParams } from 'react-router'
import { useFrameData } from '../app/frame-data.ts'
import { NoSuchProject } from '../app/pages.tsx'
import { parseId } from '../app/paths.ts'
import type { AddMode } from './AddServers.tsx'
import { ServersPage } from './ServersPage.tsx'

const AddServers = lazy(async () => ({ default: (await import('./AddServers.tsx')).AddServers }))
const EditServer = lazy(async () => ({ default: (await import('./AddServers.tsx')).EditServer }))
const loading = <p className="muted">Loading…</p>

function useProjectId(): number | null {
  const { projectId } = useParams()
  const { projects } = useFrameData()
  const id = parseId(projectId)
  return projects.some((p) => p.id === id) ? id : null
}

export function ServersRoute({ dialog = null }: { dialog?: 'host-key' | 'file' | null }) {
  const id = useProjectId()
  const { serverId, sourceId } = useParams()
  if (id === null) return <NoSuchProject />
  return <ServersPage key={id} projectId={id} serverId={parseId(serverId)} dialog={dialog} sourceId={parseId(sourceId)} />
}

export function AddServersRoute({ mode }: { mode: AddMode }) {
  const id = useProjectId()
  if (id === null) return <NoSuchProject />
  return (
    <Suspense fallback={loading}>
      <AddServers key={`${id}-${mode}`} projectId={id} mode={mode} />
    </Suspense>
  )
}

export function EditServerRoute() {
  const id = useProjectId()
  const serverId = parseId(useParams().serverId)
  if (id === null) return <NoSuchProject />
  if (serverId === null) return <NoSuchProject />
  return (
    <Suspense fallback={loading}>
      <EditServer key={`${id}-edit-${serverId}`} projectId={id} serverId={serverId} />
    </Suspense>
  )
}
