// Addresses of the Repositories pages.

export const reposPath = (projectId: number, repoId?: number) => `/projects/${projectId}/repositories${repoId ? `/${repoId}` : ''}`
export const connectRepoPath = (projectId: number) => `/projects/${projectId}/repositories/new`

export const repoSettingsPath = (projectId: number, repoId: number) => `${reposPath(projectId, repoId)}/settings`
