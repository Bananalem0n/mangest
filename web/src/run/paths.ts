// Addresses of the run pages.

export const runPath = (projectId: number, runId: number) => `/projects/${projectId}/runs/${runId}`

/** customRunPath is a playbook's custom run; the path is a query value, as it holds slashes. */
export const customRunPath = (projectId: number, repositoryId: number, playbook: string) =>
  `/projects/${projectId}/repositories/${repositoryId}/run?playbook=${encodeURIComponent(playbook)}`
