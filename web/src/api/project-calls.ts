// The calls under /api/projects/{id} that the Servers page makes. Each
// takes the client, so a test can hand in one over a stubbed fetch.

import type { Client } from './client.ts'
import type {
  ApprovalReview,
  ReviewQueueItem,
  ApprovedRunOut,
  RevokeOut,
  Artifact,
  AuditEvent,
  ControlException,
  ControlExceptionsReply,
  ControlsReply,
  Credential,
  CredentialChange,
  CredentialKind,
  Environment,
  EnvironmentChange,
  Favorite,
  ExecutionPolicyState,
  InventoryPreview,
  InventorySource,
  InventorySourceChange,
  NewEnvironment,
  NewInventorySource,
  NewRepository,
  NewServer,
  PlaybookDraft,
  PlaybookNote,
  PreviewHost,
  Project,
  EmergencyStop,
  ProjectAccess,
  ProjectWebhook,
  ProjectWebhookChange,
  NewProjectWebhook,
  Preset,
  PresetBody,
  RecentRun,
  RepoScan,
  Repository,
  Role,
  Run,
  RunApproval,
  RunApprovalStatus,
  RunCommon,
  RunDetail,
  RunEvidence,
  RunListFilter,
  Scan,
  Server,
  ServerChange,
  StandardsGrid,
  Tag,
  TagEntry,
  Targets,
  Task,
  TaskDefinition,
  TaskPin,
  TaskRun,
  TaskSchedule,
  WebhookAttempt,
  TaskScheduleChange,
  TaskVersion,
  TaskVersionDetail,
  TrustHostKeyResult,
  HostKeyProbe,
  NewCredential,
  NewControlException,
  NewTaskSchedule,
} from './types.ts'

type Opt = { signal?: AbortSignal }
type ListOpt = Opt & { tag?: string }

function listQuery(o: ListOpt) {
  return o.tag ? `?tag=${encodeURIComponent(o.tag)}` : ''
}

export function projectCalls(c: Client, projectId: number) {
  const base = `/api/projects/${projectId}`
  return {
    project: (o: Opt = {}) => c.get<Project>(base, o),
    servers: async (o: ListOpt = {}) => (await c.get<{ servers: Server[] }>(`${base}/servers${listQuery(o)}`, o)).servers,
    addServer: (body: NewServer) => c.request<Server>('POST', `${base}/servers`, { body }),
    testServer: (id: number) => c.request<Server>('POST', `${base}/servers/${id}/test`),
    collectFacts: (id: number) => c.request<Server>('POST', `${base}/servers/${id}/facts`, { body: {} }),
    setEnvironment: (id: number, environmentId: number) =>
      c.request<Server>('PATCH', `${base}/servers/${id}`, { body: { environment_id: environmentId } }),
    updateServer: (id: number, body: ServerChange) =>
      c.request<Server>('PATCH', `${base}/servers/${id}`, { body }),
    probeHostKey: (id: number, o: Opt = {}) => c.request<HostKeyProbe>('POST', `${base}/servers/${id}/host-key-probe`, { ...o, body: {} }),
    trustHostKey: (id: number, fingerprint: string) =>
      c.request<TrustHostKeyResult>('POST', `${base}/servers/${id}/trust-host-key`, { body: { fingerprint } }),
    removeServer: (id: number) => c.request<void>('DELETE', `${base}/servers/${id}`),
    environments: async (o: Opt = {}) =>
      (await c.get<{ environments: Environment[] }>(`${base}/environments`, o)).environments,
    sources: async (o: Opt = {}) =>
      (await c.get<{ inventory_sources: InventorySource[] }>(`${base}/inventory-sources`, o)).inventory_sources,
    follow: (body: NewInventorySource) => c.request<InventorySource>('POST', `${base}/inventory-sources`, { body }),
    updateSource: (id: number, body: InventorySourceChange) =>
      c.request<InventorySource>('PATCH', `${base}/inventory-sources/${id}`, { body }),
    readAgain: (id: number) => c.request<InventorySource>('POST', `${base}/inventory-sources/${id}/read`),
    unfollow: (id: number) => c.request<void>('DELETE', `${base}/inventory-sources/${id}`),
    repositories: async (o: ListOpt = {}) =>
      (await c.get<{ repositories: Repository[] }>(`${base}/repositories${listQuery(o)}`, o)).repositories,
    scan: (repoId: number, o: Opt = {}) => c.get<Scan>(`${base}/repositories/${repoId}/scan`, o),
    preview: async (repoId: number, path: string, o: Opt = {}) =>
      onlyKnown(
        await c.get<InventoryPreview>(`${base}/repositories/${repoId}/inventory?path=${encodeURIComponent(path)}`, o),
      ),
    runsOn: async (serverId: number, limit: number, o: Opt = {}) =>
      (await c.get<{ runs: Run[] }>(`${base}/runs?server_id=${serverId}&limit=${limit}`, o)).runs,
    runsLatest: async (o: Opt = {}) => (await c.get<{ runs: Run[] }>(`${base}/runs?limit=1`, o)).runs,
    runs: async (f: RunListFilter = {}, o: Opt = {}) => {
      const q = new URLSearchParams()
      if (f.status) q.set('status', f.status)
      if (f.task_id) q.set('task_id', String(f.task_id))
      if (f.server_id) q.set('server_id', String(f.server_id))
      if (f.since) q.set('since', f.since)
      q.set('limit', String(f.limit ?? 100))
      return (await c.get<{ runs: TaskRun[] }>(`${base}/runs?${q.toString()}`, o)).runs
    },
    events: async (limit = 200, o: Opt = {}) =>
      (await c.get<{ events: AuditEvent[] }>(`${base}/events?limit=${limit}`, o)).events,
    updateProject: (body: { name?: string; description?: string }) => c.request<Project>('PATCH', base, { body }),
    engageEmergencyStop: (reason?: string) => c.request<{ emergency_stop: EmergencyStop; runs_asked_to_stop: number[] }>('POST', `${base}/emergency-stop`, { body: reason ? { reason } : {} }),
    releaseEmergencyStop: (reason: string, revision: number) => c.request<{ emergency_stop: null }>('POST', `${base}/emergency-stop/release`, { body: { reason, revision } }),
    executionPolicy: (o: Opt = {}) => c.get<ExecutionPolicyState>(`${base}/iam/execution-policy`, o),
    saveExecutionPolicy: (revision: number, policy_json: string) =>
      c.request<ExecutionPolicyState>('PUT', `${base}/iam/execution-policy`, { body: { revision, policy_json } }),
    disableExecutionPolicy: (revision: number) =>
      c.request<ExecutionPolicyState>('PUT', `${base}/iam/execution-policy`, { body: { revision, policy: null } }),
    createEnvironment: (body: NewEnvironment) => c.request<Environment>('POST', `${base}/environments`, { body }),
    updateEnvironment: (id: number, body: EnvironmentChange) =>
      c.request<Environment>('PATCH', `${base}/environments/${id}`, { body }),
    deleteEnvironment: (id: number) => c.request<void>('DELETE', `${base}/environments/${id}`),
    connectRepo: (body: NewRepository) => c.request<Repository>('POST', `${base}/repositories`, { body }),
    deleteRepo: (id: number) => c.request<void>('DELETE', `${base}/repositories/${id}`),
    people: async (o: Opt = {}) => (await c.get<{ people: unknown[] }>(`${base}/access`, o)).people,

    // Tasks (docs/api-slice-3.md)
    tasks: async (o: ListOpt = {}) => (await c.get<{ tasks: Task[] }>(`${base}/tasks${listQuery(o)}`, o)).tasks,
    task: (id: number, o: Opt = {}) => c.get<Task>(`${base}/tasks/${id}`, o),
    createTask: (body: Partial<TaskDefinition> & { repository_id: number; note?: string }) =>
      c.request<Task>('POST', `${base}/tasks`, { body }),
    editTask: (id: number, body: Partial<TaskDefinition> & { base_version: number; note?: string }) =>
      c.request<Task>('PATCH', `${base}/tasks/${id}`, { body }),
    archiveTask: (id: number, archived: boolean) =>
      c.request<Task>('POST', `${base}/tasks/${id}/${archived ? 'archive' : 'unarchive'}`),
    copyTask: (id: number) => c.request<Task>('POST', `${base}/tasks/${id}/copy`, { body: {} }),
    versions: async (id: number, o: Opt = {}) =>
      (await c.get<{ versions: TaskVersion[] }>(`${base}/tasks/${id}/versions`, o)).versions,
    version: (id: number, v: number, o: Opt = {}) => c.get<TaskVersionDetail>(`${base}/tasks/${id}/versions/${v}`, o),
    restore: (id: number, v: number, baseVersion: number) =>
      c.request<Task>('POST', `${base}/tasks/${id}/versions/${v}/restore`, { body: { base_version: baseVersion } }),
    taskFileUrl: (id: number) => `${base}/tasks/${id}/file`,
    runsOfTask: async (id: number, limit: number, o: Opt = {}) =>
      (await c.get<{ runs: TaskRun[] }>(`${base}/runs?task_id=${id}&limit=${limit}`, o)).runs,
    repoScan: (repoId: number, o: Opt = {}) => c.get<RepoScan>(`${base}/repositories/${repoId}/scan`, o),
    playbookDraft: (repoId: number, playbook: string, o: Opt = {}) =>
      c.get<PlaybookDraft>(`${base}/repositories/${repoId}/playbook-draft?playbook=${encodeURIComponent(playbook)}`, o),

    // Running (docs/api.md, "Runs"; docs/api-slice-3.md, "Run a task")
    runTask: (id: number, body: RunCommon & { values: Record<string, unknown> }) =>
      c.request<RunDetail>('POST', `${base}/tasks/${id}/runs`, { body }),
    customRun: (
      body: RunCommon & { repository_id: number; playbook: string; arguments: Record<string, unknown>; tags: string[]; skip_tags: string[]; timeout_seconds: number },
    ) => c.request<RunDetail>('POST', `${base}/runs`, { body }),
    recentRuns: async (id: number, o: Opt = {}) => (await c.get<{ runs: RecentRun[] }>(`${base}/tasks/${id}/recent-runs`, o)).runs,
    // Run presets (docs/api-workspace.md, "Run presets")
    presets: async (id: number, o: Opt = {}) => (await c.get<{ presets: Preset[] }>(`${base}/tasks/${id}/presets`, o)).presets,
    createPreset: (id: number, body: PresetBody) => c.request<Preset>('POST', `${base}/tasks/${id}/presets`, { body }),
    updatePreset: (id: number, presetId: number, body: PresetBody) => c.request<Preset>('PUT', `${base}/tasks/${id}/presets/${presetId}`, { body }),
    deletePreset: (id: number, presetId: number) => c.request<void>('DELETE', `${base}/tasks/${id}/presets/${presetId}`),
    targets: (id: number, o: Opt = {}) => c.get<Targets>(`${base}/tasks/${id}/targets`, o),
    run: (id: number, o: Opt = {}) => c.get<RunDetail>(`${base}/runs/${id}`, o),
    runOutputStream: (id: number) => `${base}/runs/${id}/output`,
    runOutput: (id: number, o: Opt = {}) => c.text(`${base}/runs/${id}/output?format=text`, o),
    cancelRun: (id: number) => c.request<RunDetail>('POST', `${base}/runs/${id}/cancel`),
    artifacts: async (id: number, o: Opt = {}) => (await c.get<{ artifacts: Artifact[] }>(`${base}/runs/${id}/artifacts`, o)).artifacts,
    runEvidence: (id: number, o: Opt = {}) => c.get<RunEvidence>(`${base}/runs/${id}/evidence`, o),
    artifactUrl: (id: number, path: string) => `${base}/runs/${id}/artifacts/${path.split('/').map(encodeURIComponent).join('/')}`,

    // Access (docs/api-slice-2.md, "Access to a project"; docs/api-slice-3.md, "Who may run a task")
    access: (o: Opt = {}) => c.get<ProjectAccess>(`${base}/access`, o),
    setMemberRole: (userId: number, role: Role, mayRunProtected?: boolean) =>
      c.request<ProjectAccess>('PUT', `${base}/members/${userId}`, {
        body: mayRunProtected === undefined ? { role } : { role, may_run_protected: mayRunProtected },
      }),
    removeMember: (userId: number) => c.request<void>('DELETE', `${base}/members/${userId}`),
    setGroupRole: (groupId: number, role: Role, mayRunProtected?: boolean) =>
      c.request<ProjectAccess>('PUT', `${base}/groups/${groupId}`, {
        body: mayRunProtected === undefined ? { role } : { role, may_run_protected: mayRunProtected },
      }),
    removeGroup: (groupId: number) => c.request<void>('DELETE', `${base}/groups/${groupId}`),
    setAdminsManageGroups: (on: boolean) => c.request<Project>('PATCH', base, { body: { admins_manage_groups: on } }),
    setTaskAccess: (id: number, runAccess: 'operators' | 'groups', groupIds: number[]) =>
      c.request<Task>('PUT', `${base}/tasks/${id}/access`, { body: { run_access: runAccess, group_ids: groupIds } }),
    setTaskPins: (id: number, pins: Pick<TaskPin, 'environment_id' | 'group_name'>[]) =>
      c.request<Task>('PUT', `${base}/tasks/${id}/pins`, { body: { pins } }),

    // Standards (docs/api-slice-8.md)
    standards: (o: Opt = {}) => c.get<StandardsGrid>(`${base}/standards`, o),
    setStandard: (id: number, standard: boolean) => c.request<Task>('PUT', `${base}/tasks/${id}/standard`, { body: { standard } }),
    // Control evidence and exceptions (docs/api-slice-9.md)
    controls: (taskId: number, serverId: number, o: Opt = {}) => c.get<ControlsReply>(`${base}/standards/${taskId}/servers/${serverId}/controls`, o),
    controlExceptions: (taskId: number, o: Opt = {}) => c.get<ControlExceptionsReply>(`${base}/tasks/${taskId}/control-exceptions`, o),
    acceptException: (taskId: number, body: NewControlException) =>
      c.request<ControlException>('POST', `${base}/tasks/${taskId}/control-exceptions`, { body }),
    revokeException: (taskId: number, id: number) => c.request<ControlException>('POST', `${base}/tasks/${taskId}/control-exceptions/${id}/revoke`),

    // Favorites (docs/api-workspace.md)
    favorites: async (o: Opt = {}) => (await c.get<{ favorites: Favorite[] }>(`${base}/favorites`, o)).favorites,
    // Only the Overview asks for suggestions; an older server ignores the query and leaves the field out.
    favoritesWithSuggestions: (o: Opt = {}) => c.get<{ favorites: Favorite[]; suggested?: unknown }>(`${base}/favorites?suggestions=true`, o),
    setFavorites: async (taskIds: number[]) => (await c.request<{ favorites: Favorite[] }>('PUT', `${base}/favorites`, { body: { task_ids: taskIds } })).favorites,
    // The same favorites in a new order. The path is not ruled yet: rename it here only.
    orderFavorites: async (taskIds: number[]) => (await c.request<{ favorites: Favorite[] }>('PUT', `${base}/favorites/order`, { body: { task_ids: taskIds } })).favorites,

    // Repositories and their playbooks
    probeGitHost: (id: number, o: Opt = {}) =>
      c.request<HostKeyProbe>('POST', `${base}/repositories/${id}/host-key-probe`, { ...o, body: {} }),
    trustGitHost: (id: number, fingerprint: string) =>
      c.request<TrustHostKeyResult>('POST', `${base}/repositories/${id}/trust-host-key`, { body: { fingerprint } }),
    probeGitUrl: (url: string, o: Opt = {}) =>
      c.request<HostKeyProbe>('POST', `${base}/repositories/host-key-probe`, { ...o, body: { url } }),
    trustGitUrl: (url: string, fingerprint: string) =>
      c.request<TrustHostKeyResult>('POST', `${base}/repositories/trust-host-key`, { body: { url, fingerprint } }),
    syncRepo: (id: number) => c.request<Repository>('POST', `${base}/repositories/${id}/sync`),
    setTaskFiles: (id: number, on: boolean) => c.request<Repository>('PATCH', `${base}/repositories/${id}`, { body: { task_files: on } }),
    setAutoTasks: (id: number, on: boolean) =>
      c.request<Repository & { tasks_made: string[] }>('PATCH', `${base}/repositories/${id}`, { body: { auto_tasks: on } }),
    setRepoAuth: (id: number, authCredentialId: number | null) =>
      c.request<Repository>('PATCH', `${base}/repositories/${id}`, { body: { auth_credential_id: authCredentialId } }),
    setRepoTags: async (id: number, tags: Tag[]) =>
      (await c.request<{ tags: Tag[] }>('PUT', `${base}/repositories/${id}/tags`, { body: { tags } })).tags,
    playbookNotes: async (id: number, o: Opt = {}) =>
      (await c.get<{ playbook_notes: PlaybookNote[] }>(`${base}/repositories/${id}/playbook-notes`, o)).playbook_notes,
    setPlaybookNote: (id: number, playbook: string, description: string, tags: Tag[]) =>
      c.request<PlaybookNote>('PUT', `${base}/repositories/${id}/playbook-notes`, { body: { playbook, description, tags } }),

    // Tags (docs/api-slice-3.md, "Tags")
    tags: async (kind: TagEntry['kind'], o: Opt = {}) =>
      (await c.get<{ tags: TagEntry[] }>(`${base}/tags?kind=${kind}`, o)).tags,
    setServerTags: async (id: number, tags: Tag[]) =>
      (await c.request<{ tags: Tag[] }>('PUT', `${base}/servers/${id}/tags`, { body: { tags } })).tags,
    setTaskTags: async (id: number, tags: Tag[]) =>
      (await c.request<{ tags: Tag[] }>('PUT', `${base}/tasks/${id}/tags`, { body: { tags } })).tags,

    // Credentials (docs/api-slice-5.md)
    credentials: async (o: Opt & { kind?: CredentialKind } = {}) => {
      const qs = o.kind ? `?kind=${encodeURIComponent(o.kind)}` : ''
      return (await c.get<{ items: Credential[] }>(`${base}/credentials${qs}`, o)).items
    },
    credential: (id: number, o: Opt = {}) => c.get<Credential>(`${base}/credentials/${id}`, o),
    createCredential: (body: NewCredential) => c.request<Credential>('POST', `${base}/credentials`, { body }),
    updateCredential: (id: number, body: CredentialChange) => c.request<Credential>('PATCH', `${base}/credentials/${id}`, { body }),
    deleteCredential: (id: number) => c.request<void>('DELETE', `${base}/credentials/${id}`),

    // Schedules
    schedules: async (o: Opt = {}) => (await c.get<{ schedules: TaskSchedule[] }>(`${base}/schedules`, o)).schedules,
    taskSchedules: async (taskId: number, o: Opt = {}) =>
      (await c.get<{ schedules: TaskSchedule[] }>(`${base}/tasks/${taskId}/schedules`, o)).schedules,
    createSchedule: (taskId: number, body: NewTaskSchedule) =>
      c.request<TaskSchedule>('POST', `${base}/tasks/${taskId}/schedules`, { body }),
    updateSchedule: (id: number, body: TaskScheduleChange) =>
      c.request<TaskSchedule>('PATCH', `${base}/schedules/${id}`, { body }),
    deleteSchedule: (id: number) => c.request<void>('DELETE', `${base}/schedules/${id}`),
    /** A fresh request for a held schedule, at mangest's last complete sync (docs/api-execution.md, 8.5). */
    requestScheduleReview: (id: number) => c.request<TaskSchedule>('POST', `${base}/schedules/${id}/request-review`, { body: {} }),

    // Webhooks
    webhooks: async (o: Opt = {}) => (await c.get<{ webhooks: ProjectWebhook[] }>(`${base}/webhooks`, o)).webhooks,
    createWebhook: (body: NewProjectWebhook) => c.request<ProjectWebhook>('POST', `${base}/webhooks`, { body }),
    updateWebhook: (id: number, body: ProjectWebhookChange) =>
      c.request<ProjectWebhook>('PATCH', `${base}/webhooks/${id}`, { body }),
    deleteWebhook: (id: number) => c.request<void>('DELETE', `${base}/webhooks/${id}`),
    testWebhook: (id: number) => c.request<WebhookAttempt>('POST', `${base}/webhooks/${id}/test`, { body: {} }),

    // Two-person approvals
    approvals: async (status?: RunApprovalStatus, o: Opt = {}) => {
      const qs = status ? `?status=${encodeURIComponent(status)}` : ''
      return (await c.get<{ approvals: RunApproval[] }>(`${base}/approvals${qs}`, o)).approvals
    },
    /** The review approve needs (docs/api-execution.md, 8.1): each call makes a fresh token. */
    approvalReview: (id: number, o: Opt = {}) => c.get<ApprovalReview>(`${base}/approvals/${id}/review`, o),
    /** Approve with the token of the approver's own review; never with an empty body (8.2). */
    approveRun: (id: number, review: { token: string; acceptUnknown: boolean }, note = '') =>
      c.request<ApprovedRunOut>('POST', `${base}/approvals/${id}/approve`, {
        body: { review_token: review.token, accept_unknown: review.acceptUnknown, ...(note ? { note } : {}) },
      }),
    /** Operators and admins only; others get 403 (docs/api-execution.md, 8.4). */
    reviewQueue: async (o: Opt = {}) => (await c.get<{ items: ReviewQueueItem[] }>(`${base}/review-queue`, o)).items,
    revokeApproval: (id: number, note: string) => c.request<RevokeOut>('POST', `${base}/approvals/${id}/revoke`, { body: { note } }),
    rejectApproval: (id: number, note = '') =>
      c.request<RunApproval>('POST', `${base}/approvals/${id}/reject`, { body: note ? { note } : {} }),
  }
}

export type ProjectCalls = ReturnType<typeof projectCalls>

/**
 * onlyKnown keeps a preview's hosts to the fields the contract names. Should
 * the API ever send more of a host's variables, the page drops them here,
 * before anything can show them.
 */
function onlyKnown(p: InventoryPreview): InventoryPreview {
  const host = (h: PreviewHost): PreviewHost => ({
    name: String(h.name),
    address: String(h.address ?? ''),
    ssh_port: Number(h.ssh_port) || 0,
    ssh_user: String(h.ssh_user ?? ''),
    connection: String(h.connection ?? ''),
    groups: Array.isArray(h.groups) ? h.groups.map(String) : [],
  })
  return {
    path: p.path,
    hosts: (p.hosts ?? []).map(host),
    skipped: (p.skipped ?? []).map((s) => ({ name: String(s.name), reason: String(s.reason) })),
  }
}
