import type { Group, Project, ProjectAccess, Task, User } from '../api/types.ts'

export type Loaded = { project: Project; access: ProjectAccess; tasks: Task[]; users: User[] | null; groups: Group[] | null }

export type Act = (fn: () => Promise<unknown>, done: string) => Promise<void>
