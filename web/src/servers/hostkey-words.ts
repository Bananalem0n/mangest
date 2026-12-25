// Words and addresses for host keys (docs/api-slice-7.md, "Host keys"),
// apart from React so tests and other pages
// can use them.

import type { ApiError } from '../api/client.ts'
import type { HostKey, HostKeyState, Repository, Server } from '../api/types.ts'
import { listWords, plural } from '../app/panel-words.ts'
import { connectRepoPath, reposPath } from '../repos/paths.ts'
import { serversPath } from './words.ts'

export const hostKeyPath = (projectId: number, serverId: number) => `${serversPath(projectId, serverId)}/host-key`
export const repoHostKeyPath = (projectId: number, repoId: number) => `${reposPath(projectId, repoId)}/host-key`
export const connectHostKeyPath = (projectId: number) => `${connectRepoPath(projectId)}/host-key`

/** An answer from before D13 has no state; host_key_trusted is all it says. */
export function keyStateOf(x: Pick<Server, 'host_key_state' | 'host_key_trusted'> | Repository): HostKeyState {
  if (x.host_key_state) return x.host_key_state
  return 'host_key_trusted' in x && x.host_key_trusted ? 'confirmed' : 'none'
}

/** What mangest knew about a key before the dialog scans: the server's or the repository's fields. */
export type KnownKey = {
  state: HostKeyState
  type: string
  fingerprint: string
  confirmedBy: string
  confirmedAt: string | null
  changedFingerprint: string
  changedAt: string | null
}

export function keyOf(x: Server | Repository): KnownKey {
  return {
    state: keyStateOf(x),
    type: x.host_key_type ?? '',
    fingerprint: x.host_key_fingerprint ?? '',
    confirmedBy: x.host_key_confirmed_by ?? '',
    confirmedAt: x.host_key_confirmed_at ?? null,
    changedFingerprint: x.host_key_changed_fingerprint ?? '',
    changedAt: x.host_key_changed_at ?? null,
  }
}

export const noKey: KnownKey = { state: 'none', type: '', fingerprint: '', confirmedBy: '', confirmedAt: null, changedFingerprint: '', changedAt: null }

/** needsKey is true for a server runs refuse until an admin confirms or settles its key. */
export function needsKey(s: Server): boolean {
  return s.connection === 'ssh' && keyStateOf(s) !== 'confirmed'
}

/** The servers the list's notice counts, those offered for runs that would be refused; changed keys first. */
export function waitingForKey(servers: Server[]): Server[] {
  const list = servers.filter((s) => s.in_inventory && needsKey(s))
  return [...list.filter((s) => keyStateOf(s) === 'changed'), ...list.filter((s) => keyStateOf(s) !== 'changed')]
}

/**
 * waitingNotice is the notice over the list: "3
 * servers will not run:" then "the host key of web-02 changed; cache-01 and
 * mail-01 have host keys nobody confirmed."
 */
export function waitingNotice(waiting: Server[]): { lead: string; rest: string } {
  const changed = waiting.filter((s) => keyStateOf(s) === 'changed').map((s) => s.name)
  const others = waiting.filter((s) => keyStateOf(s) !== 'changed').map((s) => s.name)
  const parts = [
    changed.length ? `the host ${changed.length === 1 ? 'key' : 'keys'} of ${listWords(changed)} changed` : '',
    others.length ? `${listWords(others)} ${others.length === 1 ? 'has a host key' : 'have host keys'} nobody confirmed` : '',
  ].filter(Boolean)
  return { lead: `${plural(waiting.length, 'server')} will not run:`, rest: `${parts.join('; ')}.` }
}

/** keyWord names a key type the way ssh-keygen's file names do: ed25519, ecdsa, rsa. */
export function keyWord(type: string): string {
  for (const w of ['ed25519', 'ecdsa', 'rsa']) if (type.includes(w)) return w
  if (type.includes('dss')) return 'dsa'
  return type
}

/**
 * sentNow is the key to show beside the one mangest had: that same key when
 * the server still sends it, else one of the same type, else the first.
 */
export function sentNow(old: { type: string; fingerprint: string }, keys: HostKey[]): HostKey | null {
  return keys.find((k) => k.fingerprint === old.fingerprint) ?? keys.find((k) => k.type === old.type) ?? keys[0] ?? null
}

/** isHostKeyRefusal is true for a run or sync refused over a host key (host_key_untrusted, host_key_changed). */
export const isHostKeyRefusal = (e: ApiError) => e.code === 'host_key_untrusted' || e.code === 'host_key_changed'
