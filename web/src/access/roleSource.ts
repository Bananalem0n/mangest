import type { AccessPerson } from '../api/types.ts'

export function comesFrom(p: AccessPerson): string {
  const parts = [p.own_role ? 'Added by name' : '', ...p.groups.map((g) => g.name)].filter(Boolean)
  return parts.length ? parts.join(', ') : p.user.is_owner ? 'Owner of this mangest' : ''
}
