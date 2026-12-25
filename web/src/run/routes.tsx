// The routes of running: a task's run page, a playbook's custom run, and one
// run. Each checks that the address names one of the person's projects.

import { Suspense, lazy } from 'react'
import { useLocation, useParams } from 'react-router'
import { useFrameData } from '../app/frame-data.ts'
import { NoSuchPage, NoSuchProject } from '../app/pages.tsx'
import { parseId } from '../app/paths.ts'
import { RunTask } from './RunTask.tsx'
import { RunView } from './RunView.tsx'

const CustomRun = lazy(async () => ({ default: (await import('./CustomRun.tsx')).CustomRun }))

function useProjectId(): number | null {
  const { projectId } = useParams()
  const { projects } = useFrameData()
  const id = parseId(projectId)
  return projects.some((p) => p.id === id) ? id : null
}

export function RunTaskRoute() {
  const id = useProjectId()
  const task = parseId(useParams().taskId)
  if (id === null) return <NoSuchProject />
  if (task === null) return <NoSuchPage />
  return <RunTask key={`${id}-${task}`} projectId={id} taskId={task} />
}

export function CustomRunRoute() {
  const id = useProjectId()
  const repo = parseId(useParams().repoId)
  // The browser's own URLSearchParams: react-router's hook pulls a polyfill
  // that names another host into the built page.
  const playbook = new URLSearchParams(useLocation().search).get('playbook') ?? ''
  if (id === null) return <NoSuchProject />
  if (repo === null || playbook === '') return <NoSuchPage />
  return (
    <Suspense fallback={<p className="muted">Loading…</p>}>
      <CustomRun key={`${id}-${repo}-${playbook}`} projectId={id} repositoryId={repo} playbook={playbook} />
    </Suspense>
  )
}

export function RunRoute() {
  const id = useProjectId()
  const run = parseId(useParams().runId)
  if (id === null) return <NoSuchProject />
  if (run === null) return <NoSuchPage />
  return <RunView key={`${id}-${run}`} projectId={id} runId={run} />
}
