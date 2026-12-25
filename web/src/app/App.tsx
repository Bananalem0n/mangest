import { Suspense, lazy, useEffect, useState, type ReactNode } from 'react'
import { BrowserRouter, Route, Routes } from 'react-router'
import { getAuthStatus, getMe, listProjects } from '../api/calls.ts'
import { asApiError } from '../api/client.ts'
import { AuthScreen } from '../auth/AuthScreen.tsx'
import { Frame } from './Frame.tsx'
import type { FrameState } from './frame-data.ts'
import { Home, NoSuchPage, SectionPage } from './pages.tsx'
import { OverviewRoute } from '../overview/routes.tsx'
import { AddServersRoute, EditServerRoute, ServersRoute } from '../servers/routes.tsx'
import { HistoryRoute } from '../history/routes.tsx'
import { CustomRunRoute, RunRoute, RunTaskRoute } from '../run/routes.tsx'
import { EditTaskRoute, NewTaskRoute, TaskRoute, TasksRoute } from '../tasks/routes.tsx'

const AccountPage = lazy(async () => ({ default: (await import('../auth/AccountPage.tsx')).AccountPage }))
const AccessRoute = lazy(async () => ({ default: (await import('../access/routes.tsx')).AccessRoute }))
const GroupsPage = lazy(async () => ({ default: (await import('../access/GroupsPage.tsx')).GroupsPage }))
const NewProjectPage = lazy(async () => ({ default: (await import('../projects/NewProjectPage.tsx')).NewProjectPage }))
const SettingsRoute = lazy(async () => ({ default: (await import('../projects/routes.tsx')).SettingsRoute }))
const ConnectRepoRoute = lazy(async () => ({ default: (await import('../repos/routes.tsx')).ConnectRepoRoute }))
const RepoRoute = lazy(async () => ({ default: (await import('../repos/routes.tsx')).RepoRoute }))
const ReposRoute = lazy(async () => ({ default: (await import('../repos/routes.tsx')).ReposRoute }))
const ApprovalsRoute = lazy(async () => ({ default: (await import('../approvals/routes.tsx')).ApprovalsRoute }))
const CredentialsRoute = lazy(async () => ({ default: (await import('../credentials/routes.tsx')).CredentialsRoute }))
const StandardsRoute = lazy(async () => ({ default: (await import('../standards/routes.tsx')).StandardsRoute }))

const lazyPage = (node: ReactNode) => <Suspense fallback={<p className="muted">Loading…</p>}>{node}</Suspense>

/** AppRoutes is every address of the page, inside the frame. */
export function AppRoutes({ state, onRetry }: { state: FrameState; onRetry: () => void }) {
  if (state.status === 'unauthenticated') {
    return <AuthScreen status={state.auth} onDone={onRetry} />
  }
  return (
    <Routes>
      <Route element={<Frame state={state} onRetry={onRetry} />}>
        <Route index element={<Home />} />
        <Route path="account" element={lazyPage(<AccountPage />)} />
        <Route path="projects/new" element={lazyPage(<NewProjectPage />)} />
        <Route path="projects/:projectId" element={<OverviewRoute />} />
        <Route path="projects/:projectId/servers/new" element={<AddServersRoute mode="hand" />} />
        <Route path="projects/:projectId/servers/new/import" element={<AddServersRoute mode="import" />} />
        <Route path="projects/:projectId/servers/:serverId/edit" element={<EditServerRoute />} />
        <Route path="projects/:projectId/servers/:serverId/host-key" element={<ServersRoute dialog="host-key" />} />
        <Route path="projects/:projectId/servers/:serverId/file/:sourceId" element={<ServersRoute dialog="file" />} />
        <Route path="projects/:projectId/servers/file/:sourceId" element={<ServersRoute dialog="file" />} />
        <Route path="projects/:projectId/servers/:serverId?" element={<ServersRoute />} />
        <Route path="projects/:projectId/history" element={<HistoryRoute />} />
        <Route path="projects/:projectId/approvals/*" element={lazyPage(<ApprovalsRoute />)} />
        <Route path="projects/:projectId/standards/*" element={lazyPage(<StandardsRoute />)} />
        <Route path="projects/:projectId/tasks" element={<TasksRoute />} />
        <Route path="projects/:projectId/tasks/new" element={<NewTaskRoute />} />
        <Route path="projects/:projectId/tasks/:taskId/edit" element={<EditTaskRoute />} />
        <Route path="projects/:projectId/tasks/:taskId/run" element={<RunTaskRoute />} />
        <Route path="projects/:projectId/repositories/:repoId/run" element={<CustomRunRoute />} />
        <Route path="projects/:projectId/repositories/new" element={lazyPage(<ConnectRepoRoute />)} />
        <Route path="projects/:projectId/repositories/new/host-key" element={lazyPage(<ConnectRepoRoute dialog />)} />
        <Route path="projects/:projectId/repositories/:repoId/host-key" element={lazyPage(<ReposRoute dialog="host-key" />)} />
        <Route path="projects/:projectId/repositories/:repoId/settings" element={lazyPage(<ReposRoute dialog="settings" />)} />
        <Route path="projects/:projectId/repositories" element={lazyPage(<ReposRoute />)} />
        <Route path="projects/:projectId/repositories/:repoId" element={lazyPage(<RepoRoute />)} />
        <Route path="projects/:projectId/credentials" element={lazyPage(<CredentialsRoute />)} />
        <Route path="projects/:projectId/credentials/:credentialId/edit" element={lazyPage(<CredentialsRoute edit />)} />
        <Route path="projects/:projectId/runs/:runId" element={<RunRoute />} />
        <Route path="projects/:projectId/members" element={lazyPage(<AccessRoute tab="people" />)} />
        <Route path="projects/:projectId/members/groups" element={lazyPage(<AccessRoute tab="groups" />)} />
        <Route path="projects/:projectId/members/:userId/password" element={lazyPage(<AccessRoute tab="people" password />)} />
        <Route path="projects/:projectId/settings/*" element={lazyPage(<SettingsRoute />)} />
        <Route path="groups" element={lazyPage(<GroupsPage />)} />
        <Route path="projects/:projectId/tasks/:taskId/history/:version" element={<TaskRoute tab="history" />} />
        <Route path="projects/:projectId/tasks/:taskId/history" element={<TaskRoute tab="history" />} />
        <Route path="projects/:projectId/tasks/:taskId/runs" element={<TaskRoute tab="runs" />} />
        <Route path="projects/:projectId/tasks/:taskId/schedules/*" element={<TaskRoute tab="schedules" />} />
        <Route path="projects/:projectId/tasks/:taskId" element={<TaskRoute tab="about" />} />
        <Route path="projects/:projectId/:section/*" element={<SectionPage />} />
        <Route path="*" element={<NoSuchPage />} />
      </Route>
    </Routes>
  )
}

/** useFrameState asks mangest who is signed in and which projects they have. */
function useFrameState(): [FrameState, () => void] {
  const [state, setState] = useState<FrameState>({ status: 'loading' })
  const [attempt, setAttempt] = useState(0)
  useEffect(() => {
    const ctl = new AbortController()
    getAuthStatus(ctl.signal)
      .then(async (auth) => {
        if (auth.auth_enabled && !auth.authenticated) {
          setState({ status: 'unauthenticated', auth })
          return
        }
        try {
          const [me, projects] = await Promise.all([getMe(ctl.signal), listProjects(ctl.signal)])
          setState({ status: 'ready', me, projects, auth })
        } catch (err) {
          const ae = asApiError(err)
          if (ae.code === 'unauthenticated') {
            setState({ status: 'unauthenticated', auth: { ...auth, auth_enabled: true, authenticated: false } })
            return
          }
          throw err
        }
      })
      .catch((err: unknown) => {
        if (!ctl.signal.aborted) setState({ status: 'failed', error: asApiError(err) })
      })
    return () => ctl.abort()
  }, [attempt])
  const retry = () => {
    setState({ status: 'loading' })
    setAttempt((n) => n + 1)
  }
  return [state, retry]
}

export default function App() {
  const [state, retry] = useFrameState()
  return (
    <BrowserRouter>
      <AppRoutes state={state} onRetry={retry} />
    </BrowserRouter>
  )
}
