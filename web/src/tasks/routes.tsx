// The routes of the Tasks section. Each checks that the address names one of
// the person's projects before asking the API about it.

import { Suspense, lazy } from 'react'
import { useParams } from 'react-router'
import { useFrameData } from '../app/frame-data.ts'
import { NoSuchPage, NoSuchProject } from '../app/pages.tsx'
import { parseId } from '../app/paths.ts'
import type { TaskTab } from './TaskPage.tsx'
import { TasksPage } from './TasksPage.tsx'

const EditTask = lazy(async () => ({ default: (await import('./EditTask.tsx')).EditTask }))
const NewTask = lazy(async () => ({ default: (await import('./EditTask.tsx')).NewTask }))
const TaskPage = lazy(async () => ({ default: (await import('./TaskPage.tsx')).TaskPage }))

const loading = <p className="muted">Loading…</p>

function useProjectId(): number | null {
  const { projectId } = useParams()
  const { projects } = useFrameData()
  const id = parseId(projectId)
  return projects.some((p) => p.id === id) ? id : null
}

export function TasksRoute() {
  const id = useProjectId()
  if (id === null) return <NoSuchProject />
  return <TasksPage key={id} projectId={id} />
}

export function NewTaskRoute() {
  const id = useProjectId()
  if (id === null) return <NoSuchProject />
  return (
    <Suspense fallback={loading}>
      <NewTask key={id} projectId={id} />
    </Suspense>
  )
}

export function TaskRoute({ tab }: { tab: TaskTab }) {
  const id = useProjectId()
  const { taskId, version } = useParams()
  if (id === null) return <NoSuchProject />
  const task = parseId(taskId)
  if (task === null) return <NoSuchPage />
  const v = version === undefined ? null : parseId(version)
  if (version !== undefined && v === null) return <NoSuchPage />
  return (
    <Suspense fallback={loading}>
      <TaskPage key={`${id}-${task}`} projectId={id} taskId={task} tab={tab} version={v} />
    </Suspense>
  )
}

export function EditTaskRoute() {
  const id = useProjectId()
  const { taskId } = useParams()
  if (id === null) return <NoSuchProject />
  const task = parseId(taskId)
  if (task === null) return <NoSuchPage />
  return (
    <Suspense fallback={loading}>
      <EditTask key={`${id}-${task}`} projectId={id} taskId={task} />
    </Suspense>
  )
}
