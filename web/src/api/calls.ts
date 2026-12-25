import { api, type Client } from './client.ts'
import type { AuthStatus, Me, NewProject, Project } from './types.ts'

export function authCalls(c: Client) {
  return {
    status: (signal?: AbortSignal) => c.get<AuthStatus>('/api/auth/status', { signal }),
    setup: (body: { email?: string; display_name?: string; password: string; setup_token?: string }) =>
      c.request<Me>('POST', '/api/auth/setup', { body }),
    login: (body: { email: string; password: string }) => c.request<Me>('POST', '/api/auth/login', { body }),
    logout: () => c.request<void>('POST', '/api/auth/logout'),
    changePassword: (body: { current_password: string; new_password: string }) =>
      c.request<void>('POST', '/api/auth/password', { body }),
    createProject: (body: NewProject) => c.request<Project>('POST', '/api/projects', { body }),
  }
}

const root = authCalls(api)

export function getAuthStatus(signal?: AbortSignal): Promise<AuthStatus> {
  return root.status(signal)
}

export function getMe(signal?: AbortSignal): Promise<Me> {
  return api.get<Me>('/api/me', { signal })
}

export async function listProjects(signal?: AbortSignal): Promise<Project[]> {
  const body = await api.get<{ projects: Project[] }>('/api/projects', { signal })
  return body.projects
}

export function setupOwner(body: { email?: string; display_name?: string; password: string; setup_token?: string }): Promise<Me> {
  return root.setup(body)
}

export function login(body: { email: string; password: string }): Promise<Me> {
  return root.login(body)
}

export function logout(): Promise<void> {
  return root.logout()
}

export function changeOwnPassword(body: { current_password: string; new_password: string }): Promise<void> {
  return root.changePassword(body)
}

export function createProject(body: NewProject): Promise<Project> {
  return root.createProject(body)
}
