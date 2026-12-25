import type { CredentialKind, CredentialUsedBy } from '../api/types.ts'

export const CREDENTIAL_KINDS: { kind: CredentialKind; label: string; hint: string }[] = [
  { kind: 'ssh_key', label: 'Server SSH key', hint: 'Unencrypted SSH private key used to connect to servers' },
  { kind: 'become_password', label: 'Sudo password', hint: 'Password sent to sudo (--become-password-file)' },
  { kind: 'vault_password', label: 'Vault password', hint: 'Ansible Vault password passed to ansible-playbook' },
  { kind: 'git_ssh_key', label: 'Git SSH key', hint: 'Unencrypted SSH deploy key for private repositories' },
  { kind: 'git_token', label: 'Git token', hint: 'HTTPS personal access token for private repositories' },
  { kind: 'secret', label: 'Task secret', hint: 'Generic secret value passed to a task credential field' },
]

export function kindLabel(kind: CredentialKind): string {
  return CREDENTIAL_KINDS.find((k) => k.kind === kind)?.label ?? kind
}

export function isSSHKeyKind(kind: CredentialKind): boolean {
  return kind === 'ssh_key' || kind === 'git_ssh_key'
}

export function credentialsPath(projectId: number): string {
  return `/projects/${projectId}/credentials`
}

export function usedBySummary(u: CredentialUsedBy | undefined): string {
  if (!u) return 'Not referenced'
  const parts: string[] = []
  if (u.servers) parts.push(`${u.servers} server${u.servers === 1 ? '' : 's'}`)
  if (u.inventory_sources) parts.push(`${u.inventory_sources} inventory file${u.inventory_sources === 1 ? '' : 's'}`)
  if (u.repositories) parts.push(`${u.repositories} repositor${u.repositories === 1 ? 'y' : 'ies'}`)
  if (u.task_fields) parts.push(`${u.task_fields} task field${u.task_fields === 1 ? '' : 's'}`)
  if (u.webhooks) parts.push(`${u.webhooks} webhook${u.webhooks === 1 ? '' : 's'}`)
  return parts.length ? parts.join(', ') : 'Not referenced'
}
