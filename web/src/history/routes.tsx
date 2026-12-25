import { useParams } from 'react-router'
import { useFrameData } from '../app/frame-data.ts'
import { NoSuchProject } from '../app/pages.tsx'
import { parseId } from '../app/paths.ts'
import { HistoryPage } from './HistoryPage.tsx'

export function HistoryRoute() {
  const { projectId } = useParams()
  const { projects } = useFrameData()
  const id = parseId(projectId)
  if (id === null || !projects.some((p) => p.id === id)) return <NoSuchProject />
  return <HistoryPage key={id} projectId={id} />
}
