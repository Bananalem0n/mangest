import { useParams } from 'react-router'
import { parseId } from '../app/paths.ts'
import { NoSuchPage } from '../app/pages.tsx'
import { CredentialsPage } from './CredentialsPage.tsx'

export function CredentialsRoute({ edit = false }: { edit?: boolean }) {
  const { projectId: p, credentialId } = useParams()
  const projectId = parseId(p)
  if (projectId === null) return <NoSuchPage />
  return <CredentialsPage key={projectId} projectId={projectId} editFor={edit ? parseId(credentialId) : null} />
}
