// The routes of the Access section and the Groups page.

import { useParams } from 'react-router'
import { useFrameData } from '../app/frame-data.ts'
import { NoSuchProject } from '../app/pages.tsx'
import { parseId } from '../app/paths.ts'
import { AccessPage } from './AccessPage.tsx'

export function AccessRoute({ tab, password = false }: { tab: 'people' | 'groups'; password?: boolean }) {
  const { projectId, userId } = useParams()
  const { projects } = useFrameData()
  const id = parseId(projectId)
  if (!projects.some((p) => p.id === id) || id === null) return <NoSuchProject />
  return <AccessPage key={`${id}-${tab}`} projectId={id} tab={tab} passwordFor={password ? parseId(userId) : null} />
}
