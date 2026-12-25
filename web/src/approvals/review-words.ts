// The words of a review's comparison (docs/api-execution.md, 8.1, stage S3). A label is a guess and says so; a file mangest found no reference to is
// never called unused; values are never shown, because the API never sends them.

import type { ReviewFile, ReviewTarget } from '../api/types.ts'

export const changeWords: Record<ReviewFile['change'], string> = { added: 'added', removed: 'removed', modified: 'changed' }

export const reachWords: Record<ReviewFile['reach'], string> = {
  playbook: 'the task’s playbook',
  traced: 'the playbook names it',
  implicit: 'Ansible reads it by its place',
  not_traced: 'mangest found no reference to it from the playbook; Ansible may still read it',
}

const labels: Record<string, string> = {
  no_file_changes: 'No file changed',
  documentation_only: 'Documentation only',
  variables_only: 'Variables only',
  playbook_changed: 'The playbook changed',
  config_changed: 'Config changed',
  targets_changed: 'Servers changed',
}

/** labelWords names a comparison's labels, each marked as the guess it is. */
export const labelWords = (ls: string[]) => ls.map((l) => `${labels[l] ?? l} (a guess)`).join('; ')

export const flagWords: Record<string, string> = {
  same_name_different_endpoint: 'Same name, different endpoint',
  removed: 'Gone from mangest now',
  added: 'Added since the approved revision',
  not_in_this_request: 'Not in this request',
}

export const fieldWords: Record<string, string> = {
  environment: 'Environment',
  connection: 'Connection',
  address: 'Address',
  port: 'Port',
  user: 'Login user',
  become: 'Become (sudo)',
  groups: 'Groups',
  key_file: 'Key file',
  host_key: 'Host key',
}

const since: Record<string, string> = {
  added: 'added since the approved revision',
  replaced: 'another credential replaced the approved one',
  value_replaced: 'its value was replaced since the approved revision. The value is not shown',
  removed: 'no longer used since the approved revision',
}

const now: Record<string, string> = {
  replaced: 'another credential is set on the server now',
  value_replaced: 'its value was replaced since this was asked for. The value is not shown',
  removed: 'no longer set on the server now',
}

/** identityWords says what happened to a credential since the approved revision and since the request; "" when nothing did. */
export function identityWords(sinceBaseline = '', sinceRequest = '') {
  const parts = [since[sinceBaseline], now[sinceRequest]].filter(Boolean)
  return parts.length ? `${parts.join('; ')}.` : 'unchanged.'
}

/** fileWords is one changed file, as a sentence: what changed, how the playbook reaches it, and key names only. */
export function fileWords(f: ReviewFile) {
  const out = [`${f.path} ${changeWords[f.change]}: ${reachWords[f.reach]}.`]
  if (f.link) out.push('It is a link.')
  if (f.encrypted) out.push('Encrypted: mangest can tell it changed, not what.')
  if (f.keys) {
    const what = f.class === 'inventory' ? 'Servers' : f.class === 'config' ? 'Settings' : 'Keys'
    if (f.keys.added.length) out.push(`${what} added: ${f.keys.added.join(', ')}.`)
    if (f.keys.removed.length) out.push(`${what} removed: ${f.keys.removed.join(', ')}.`)
    if (f.keys.changed.length) out.push(`${what} changed: ${f.keys.changed.join(', ')}.`)
    if (f.keys.hidden) out.push(`${f.keys.hidden} other ${f.keys.hidden === 1 ? 'server' : 'servers'} you may not see changed.`)
    out.push('Values are not shown.')
  }
  return out.join(' ')
}

/** moved reports whether a target differs anywhere: a flag, or a field. */
export const moved = (t: ReviewTarget) => t.flags.length > 0 || t.fields.some((f) => f.changed)
