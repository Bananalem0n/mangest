import { useParams } from 'react-router'
import { useFrameData } from '../app/frame-data.ts'
import { NoSuchProject } from '../app/pages.tsx'
import { parseId } from '../app/paths.ts'
import { OverviewPage } from './OverviewPage.tsx'

/** OverviewRoute is the page at /projects/{id}, which used to send the person on to Servers. */
export function OverviewRoute() {
  const { projectId } = useParams()
  const { projects } = useFrameData()
  const project = projects.find((p) => p.id === parseId(projectId))
  if (!project) return <NoSuchProject />
  return <OverviewPage key={project.id} project={project} />
}
