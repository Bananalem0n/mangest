// Words and small rules of the Access and Groups pages.

import type { AccessPerson, Role, Task } from '../api/types.ts'

export const ROLES: Role[] = ['viewer', 'operator', 'admin']

export const accessPath = (projectId: number, tab: 'people' | 'groups' = 'people') =>
  `/projects/${projectId}/members${tab === 'groups' ? '/groups' : ''}`

export const roleName = (r: Role) => (r === 'admin' ? 'an admin' : r === 'operator' ? 'an operator' : 'a viewer')

export function roleLine(r: Role): string {
  if (r === 'admin') return 'Runs tasks and changes servers, repositories, tasks and access'
  if (r === 'operator') return 'Runs tasks, tests servers and reads history'
  return 'Reads tasks and history'
}

/**
 * mayRunAs answers "may this person run this task" the way the contract does
 * (docs/api-slice-3.md, "Who may run a task"), for a person on the Access
 * page. The API's may_run answers it only for the person looking.
 */
export function mayRunAs(t: Task, p: AccessPerson): boolean {
  if (p.role === 'admin') return true
  if (p.groups.some((g) => t.groups.some((x) => x.id === g.id))) return true
  return t.run_access === 'operators' && p.role === 'operator'
}
