import { useEffect, useState } from 'react'
import { asApiError } from '../api/client.ts'
import type { ProjectCalls } from '../api/project-calls.ts'
import type { Credential, Environment, InventorySource, Project, Repository, Server, TagEntry } from '../api/types.ts'

export type Loaded = {
  project: Project
  servers: Server[]
  sources: InventorySource[]
  repos: Repository[]
  environments: Environment[]
  tagEntries: TagEntry[]
  credentials: Credential[] | null
}

/** useServersData loads what the page shows, and loads it again on request. */
export function useServersData(calls: ProjectCalls, tagFilter: string) {
  const [data, setData] = useState<Loaded | null>(null)
  const [loadError, setLoadError] = useState('')
  const [attempt, setAttempt] = useState(0)
  useEffect(() => {
    const ctl = new AbortController()
    const o = { signal: ctl.signal }
    Promise.all([
      calls.project(o),
      calls.servers({ ...o, tag: tagFilter || undefined }),
      calls.sources(o),
      calls.repositories(o),
      calls.environments(o),
      calls.tags('server', o),
      calls.credentials(o).then(
        (items: Credential[]) => (Array.isArray(items) ? items : null),
        () => null,
      ),
    ]).then(
      ([project, servers, sources, repos, environments, tagEntries, credentials]) => {
        setData({ project, servers, sources, repos, environments, tagEntries, credentials })
        setLoadError('')
      },
      (err: unknown) => {
        if (!ctl.signal.aborted) setLoadError(asApiError(err).message)
      },
    )
    return () => ctl.abort()
  }, [calls, attempt, tagFilter])
  const retry = () => {
    setLoadError('')
    setAttempt((n) => n + 1)
  }
  return { data, setData, loadError, retry }
}
