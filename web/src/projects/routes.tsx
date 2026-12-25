import { useParams } from 'react-router'
import { useFrameData } from '../app/frame-data.ts'
import { NoSuchPage, NoSuchProject } from '../app/pages.tsx'
import { parseId } from '../app/paths.ts'
import { SettingsPage } from './SettingsPage.tsx'

/** SettingsRoute: General at …/settings (an environment's dialog at …/settings/env/1), Webhooks at …/settings/webhooks and below. */
export function SettingsRoute() {
  const { projectId, '*': rest = '' } = useParams()
  const { projects } = useFrameData()
  const id = parseId(projectId)
  if (id === null || !projects.some((p) => p.id === id)) return <NoSuchProject />
  const first = rest.split('/')[0]
  if (first !== '' && first !== 'webhooks' && first !== 'env') return <NoSuchPage />
  return <SettingsPage key={id} projectId={id} tab={first === 'webhooks' ? 'webhooks' : 'general'} />
}
