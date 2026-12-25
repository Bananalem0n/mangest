import { useEffect, useState } from 'react'
import { useLocation } from 'react-router'
import { projectCalls } from '../api/project-calls.ts'
import type { EmergencyStop, Project } from '../api/types.ts'
import { useClient } from './client-context.ts'

type Snapshot = { project: Project | null; status: 'checking' | 'ready' | 'failed' }

export function useCurrentProject(listed: Project | null) {
  const client = useClient()
  const location = useLocation()
  const [snapshot, setSnapshot] = useState<Snapshot>({ project: listed, status: 'checking' })
  const [attempt, setAttempt] = useState(0)
  const [address, setAddress] = useState(location)
  // Never expose the previous project's controls, even for one render before effect cleanup.
  if (address !== location || listed?.id !== snapshot.project?.id) {
    setAddress(location)
    setSnapshot({ project: listed?.id === snapshot.project?.id ? snapshot.project : listed, status: 'checking' })
  }
  const id = listed?.id
  useEffect(() => {
    if (id === undefined) return
    const ctl = new AbortController()
    projectCalls(client, id).project({ signal: ctl.signal }).then((project) => {
      if (ctl.signal.aborted) return
      if (project.id === id) setSnapshot({ project, status: 'ready' })
      else setSnapshot(prev => ({ ...prev, status: 'failed' }))
    }, () => {
      if (!ctl.signal.aborted) setSnapshot(prev => ({ ...prev, status: 'failed' }))
    })
    return () => ctl.abort()
  }, [client, id, location, attempt])

  const refresh = (stop?: EmergencyStop | null) => {
    setSnapshot(prev => {
      if (!prev.project || prev.project.id !== id) return prev
      const project = stop === undefined ? prev.project : { ...prev.project, emergency_stop: stop }
      return { project, status: 'checking' }
    })
    setAttempt(n => n + 1)
  }
  return { ...snapshot, refresh }
}