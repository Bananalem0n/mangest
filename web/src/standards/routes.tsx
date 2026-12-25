import { useParams } from 'react-router'
import { useFrameData } from '../app/frame-data.ts'
import { NoSuchProject } from '../app/pages.tsx'
import { parseId } from '../app/paths.ts'
import { StandardsPage } from './StandardsPage.tsx'

export function StandardsRoute() {
  const { projectId } = useParams()
  const { projects } = useFrameData()
  const id = parseId(projectId)
  if (id === null || !projects.some((p) => p.id === id)) return <NoSuchProject />
  return <StandardsPage key={id} projectId={id} />
}
