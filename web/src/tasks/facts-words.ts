// Rules the schedule and approval panels share: servers grouped by
// environment, and a value as a person reads it.

import type { Credential, Environment, Server, TaskField } from '../api/types.ts'

export type EnvGroup = { env: Environment | null; names: string[] }

/**
 * byEnv groups servers by their environment, in the project's order of
 * environments. A server the list does not have (gone, or not readable)
 * goes last under no environment, by the name the caller knows.
 */
export function byEnv(ids: number[], servers: Server[], envs: Environment[], names: string[] = []): EnvGroup[] {
  const order = (e: Environment) => {
    const i = envs.findIndex((x) => x.id === e.id)
    return i < 0 ? envs.length + (e.position ?? 0) : i
  }
  const groups = new Map<number, EnvGroup>()
  const lost: string[] = []
  ids.forEach((id, i) => {
    const s = servers.find((x) => x.id === id)
    if (!s) {
      lost.push(names[i] ?? `server #${id}`)
      return
    }
    const env = envs.find((e) => e.id === s.environment.id) ?? s.environment
    const g = groups.get(env.id) ?? { env, names: [] }
    g.names.push(s.name)
    groups.set(env.id, g)
  })
  const out = [...groups.values()].sort((a, b) => order(a.env!) - order(b.env!))
  if (lost.length) out.push({ env: null, names: lost })
  return out
}

/** twoPeople: the environment asks for a second person (require_approval). */
export const twoPeople = (e: Environment | null | undefined) => Boolean(e?.require_approval)

/** valueWord is one value as a person reads it: Yes or No, a credential's name, "not set". */
export function valueWord(f: TaskField | undefined, v: unknown, credentials: Credential[] = []): string {
  if (f?.kind === 'credential') return v === null || v === undefined ? 'not set' : (credentials.find((c) => c.id === v)?.name ?? `credential #${String(v)}`)
  if (typeof v === 'boolean') return v ? 'Yes' : 'No'
  if (v === null || v === undefined || v === '') return 'not set'
  return typeof v === 'string' || typeof v === 'number' ? String(v) : JSON.stringify(v)
}

