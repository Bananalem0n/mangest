import type { Credential, Environment, Project, Server } from '../api/types.ts'

export type Base = { project: Project; environments: Environment[]; servers: Server[]; credentials: Credential[] | null }
