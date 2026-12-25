// The routes of the Repositories section.

import { useParams } from 'react-router'
import { useFrameData } from '../app/frame-data.ts'
import { NoSuchPage, NoSuchProject } from '../app/pages.tsx'
import { parseId } from '../app/paths.ts'
import { ConnectRepo } from './ConnectRepo.tsx'
import { RepoPage, ReposPage } from './ReposPage.tsx'

function useProjectId(): number | null {
  const { projectId } = useParams()
  const { projects } = useFrameData()
  const id = parseId(projectId)
  return projects.some((p) => p.id === id) ? id : null
}

export function ReposRoute({ dialog = null }: { dialog?: 'host-key' | 'settings' | null }) {
  const id = useProjectId()
  const repo = parseId(useParams().repoId)
  if (id === null) return <NoSuchProject />
  return <ReposPage key={id} projectId={id} keyDialogFor={dialog === 'host-key' ? repo : null} settingsFor={dialog === 'settings' ? repo : null} />
}

export function ConnectRepoRoute({ dialog = false }: { dialog?: boolean }) {
  const id = useProjectId()
  if (id === null) return <NoSuchProject />
  return <ConnectRepo key={id} projectId={id} keyDialog={dialog} />
}

export function RepoRoute() {
  const id = useProjectId()
  const repo = parseId(useParams().repoId)
  if (id === null) return <NoSuchProject />
  if (repo === null) return <NoSuchPage />
  return <RepoPage key={`${id}-${repo}`} projectId={id} repoId={repo} />
}
