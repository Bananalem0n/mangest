// The calls about people and groups that are not under one project
// (docs/api-slice-2.md, "People and groups").

import type { Client } from './client.ts'
import type { Group, User } from './types.ts'

type Opt = { signal?: AbortSignal }

export function peopleCalls(c: Client) {
  return {
    createUser: (body: { email: string; display_name: string; password?: string; is_owner?: boolean }) =>
      c.request<User>('POST', '/api/users', { body }),
    updateUser: (id: number, body: { display_name?: string; is_owner?: boolean; disabled?: boolean }) =>
      c.request<User>('PATCH', `/api/users/${id}`, { body }),
    setUserPassword: (id: number, password: string) =>
      c.request<void>('POST', `/api/users/${id}/password`, { body: { password } }),
    users: async (o: Opt = {}) => (await c.get<{ users: User[] }>('/api/users', o)).users,
    groups: async (o: Opt = {}) => (await c.get<{ groups: Group[] }>('/api/groups', o)).groups,
    group: (id: number, o: Opt = {}) => c.get<Group>(`/api/groups/${id}`, o),
    createGroup: (body: { name: string; description?: string; project_id?: number }) => c.request<Group>('POST', '/api/groups', { body }),
    deleteGroup: (id: number) => c.request<void>('DELETE', `/api/groups/${id}`),
    addMember: (id: number, userId: number) => c.request<void>('PUT', `/api/groups/${id}/members/${userId}`),
    removeMember: (id: number, userId: number) => c.request<void>('DELETE', `/api/groups/${id}/members/${userId}`),
  }
}

export type PeopleCalls = ReturnType<typeof peopleCalls>
