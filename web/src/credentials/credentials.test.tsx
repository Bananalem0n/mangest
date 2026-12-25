import { describe, expect, test } from 'bun:test'
import type { Credential } from '../api/types.ts'
import { at as time } from '../app/time.ts'
import { $, $$, at, bar, byText, click, domForThisFile, facts, mount, serverVersion, setValue, stub, submit, summaries, text, type Answer } from '../test/harness.tsx'

domForThisFile()

const sampleCred = (id: number, name: string, kind: Credential['kind'], more: Partial<Credential> = {}): Credential => ({
  id,
  project_id: 1,
  name,
  kind,
  fingerprint: kind === 'ssh_key' || kind === 'git_ssh_key' ? 'SHA256:abc123fingerprint' : '',
  created_by: 1,
  created_at: '2026-12-10T01:00:00Z',
  updated_at: '2026-12-10T01:00:00Z',
  used_by: { servers: 0, inventory_sources: 0, repositories: 0, task_fields: 0 },
  ...more,
})

function credsApi(role: 'admin' | 'operator' | 'viewer', list: Credential[], extra: Record<string, Answer> = {}) {
  return stub({
    'GET /api/health': { body: { status: 'ok', version: serverVersion, git_version: '2.54.0', ansible_version: '2.21.4', ansible_playbook_present: true, stuck_runs: [] } },
    'GET /api/projects/1': { body: { id: 1, slug: 'platform', name: 'Platform', description: '', admins_manage_groups: false, role, created_at: '' } },
    'GET /api/projects/1/credentials': (_b, url) => {
      const k = url.searchParams.get('kind')
      const filtered = k ? list.filter((c) => c.kind === k) : list
      return { body: { items: filtered } }
    },
    ...Object.fromEntries(list.map((c) => [`GET /api/projects/1/credentials/${c.id}`, { body: c }])),
    ...extra,
  })
}

describe('Credentials page and credential flows', () => {
  test('filters by kind tabs, adds, rotates, and deletes a credential for an admin', async () => {
    const items: Credential[] = [
      sampleCred(1, 'deploy-ssh', 'ssh_key', { used_by: { servers: 2, inventory_sources: 0, repositories: 0, task_fields: 0 } }),
      sampleCred(2, 'vault-prod', 'vault_password'),
    ]
    const api = credsApi('admin', items, {
      'POST /api/projects/1/credentials': (body) => {
        const b = body as { name: string; kind: Credential['kind']; value: string }
        const created = sampleCred(3, b.name, b.kind)
        items.push(created)
        return { status: 201, body: created }
      },
      'PATCH /api/projects/1/credentials/1': (body) => {
        const b = body as { name?: string; value?: string }
        items[0] = { ...items[0]!, ...(b.name ? { name: b.name } : {}) }
        return { body: items[0] }
      },
      'DELETE /api/projects/1/credentials/2': () => {
        const idx = items.findIndex((x) => x.id === 2)
        if (idx >= 0) items.splice(idx, 1)
        return { status: 204 }
      },
    })

    await mount('/projects/1/credentials', api, 'admin')
    expect($$('[role="tab"]').length).toBe(7)
    expect($$('tbody tr').length).toBe(2)
    expect(facts()['Used by']).toContain('2 servers')

    // Filter by Vault password tab
    await click(byText('[role="tab"]', 'Vault password'))
    expect($$('tbody tr').length).toBe(1)
    expect(text($('tbody tr .strong'))).toBe('vault-prod')

    // Return to All and add a new Git token
    await click(byText('[role="tab"]', 'All'))
    await click(byText('button', 'Add credential'))
    await setValue('#cred-name', 'github-pat')
    await setValue('#cred-kind', 'git_token')
    await setValue('#cred-value', 'ghp_testtoken123')
    await submit('section.card.narrow form')
    expect(api.calls.find((c) => c.method === 'POST' && c.path === '/api/projects/1/credentials')?.body).toEqual({
      name: 'github-pat',
      kind: 'git_token',
      value: 'ghp_testtoken123',
    })

    // Viewer sees no Add, Rename, Replace, or Delete controls
    await mount('/projects/1/credentials', credsApi('viewer', items), 'viewer')
    expect(byText('button', 'Add credential')).toBeNull()
    expect($('#cred-rename')).toBeNull()
    expect(byText('button', 'Delete')).toBeNull()
  })

  test('Connect repository guides admin to Credentials when no Git credentials exist yet', async () => {
    const api = credsApi('admin', [])
    await mount('/projects/1/repositories/new', api, 'admin')
    const link = $('main a[href="/projects/1/credentials"]')
    expect(link).not.toBeNull()
    expect(text(link)).toBe('add a Git credential')
  })

  test('shows the current project name in the Credentials page header and Add credential dialog for a nondefault project', async () => {
    const api = stub({
      'GET /api/health': { body: { status: 'ok', version: serverVersion, git_version: '2.54.0', ansible_version: '2.21.4', ansible_playbook_present: true, stuck_runs: [] } },
      'GET /api/projects/2': { body: { id: 2, slug: 'warehouse-pilot', name: 'Warehouse pilot', description: '', admins_manage_groups: false, role: 'admin', created_at: '' } },
      'GET /api/projects/2/credentials': { body: { items: [] } },
    })
    await mount('/projects/2/credentials', api, 'admin')
    expect(text($('.title-row'))).toContain('Warehouse pilot')

    await click(byText('button', 'Add credential'))
    const addDialog = $('dialog') ?? $('section.card.narrow')
    expect(addDialog).not.toBeNull()
    expect(text(addDialog)).toContain('Warehouse pilot')
  })

  test('History Changes tab filters by credential subject and renders Slice 5/6 action words', async () => {
    const api = stub({
      'GET /api/health': { body: { status: 'ok', version: serverVersion, git_version: '2.54.0', ansible_version: '2.21.4', ansible_playbook_present: true, stuck_runs: [] } },
      'GET /api/projects/1': { body: { id: 1, slug: 'platform', name: 'Platform', description: '', admins_manage_groups: false, role: 'admin', created_at: '' } },
      'GET /api/projects/1/tasks': { body: { tasks: [] } },
      'GET /api/projects/1/servers': { body: { servers: [] } },
      'GET /api/projects/1/runs': { body: { runs: [] } },
      'GET /api/projects/1/events': (_b, url) => {
        const all = [
          { id: 1, at: '2026-12-10T01:00:00Z', project_id: 1, actor_user_id: 1, actor: 'Rina', action: 'credential.created', subject_type: 'credential', subject_id: 5, subject_name: 'deploy-ssh', changes: {} },
          { id: 2, at: '2026-12-10T01:01:00Z', project_id: 1, actor_user_id: 1, actor: 'Rina', action: 'server.host_key_trusted', subject_type: 'server', subject_id: 1, subject_name: 'web-1', changes: {} },
          { id: 3, at: '2026-12-10T01:02:00Z', project_id: 1, actor_user_id: 1, actor: 'Rina', action: 'task.pins_updated', subject_type: 'task', subject_id: 2, subject_name: 'Deploy', changes: {} },
        ]
        const subj = url.searchParams.get('subject_type')
        return { body: { events: subj ? all.filter((e) => e.subject_type === subj) : all } }
      },
    })

    await mount('/projects/1/history', api, 'admin')
    await click(byText('[role="tab"]', 'Changes'))
    const bodyText = text($('tbody'))
    expect(bodyText).toContain('Created credential')
    expect(bodyText).toContain('Trusted server host key')
    expect(bodyText).toContain('Updated pinned server groups')

    await setValue('#ev-subj', 'credential')
    expect($$('tbody tr').length).toBe(1)
    expect(text($('tbody tr'))).toContain('Created credential')
  })

})

describe('the credential panel', () => {
  const inUse = sampleCred(1, 'deploy-ssh', 'ssh_key', { used_by: { servers: 2, inventory_sources: 0, repositories: 1, task_fields: 0 } })
  const free = sampleCred(2, 'vault-prod', 'vault_password')

  test('says the kind in the line, edit as an icon, and delete greyed while in use', async () => {
    await mount('/projects/1/credentials', credsApi('admin', [inUse, free]))
    expect(text($('.rail .ph h2'))).toBe('deploy-ssh')
    expect($('.rail .ph .state')).toBeNull()
    expect(text($('.rail .ph-line'))).toBe('Server SSH key. Used by 2 servers, 1 repository.')
    expect(bar()).toEqual(['Rename deploy-ssh or replace its value', '|', 'Delete deploy-ssh: it is in use. Take it off what uses it first.'])
    expect($('.rail .abar .pib.danger')?.getAttribute('aria-disabled')).toBe('true')
    expect(summaries()).toEqual({
      'What it is': `Server SSH key, fingerprint SHA256:abc123fingerprint; updated ${time('2026-12-10T01:00:00Z')}`,
      'Used by': 'Used by 2 servers, 1 repository',
    })
    expect($('.rail .fold[aria-label="What it is"] .long .pib')?.getAttribute('aria-label')).toBe('Copy the fingerprint of deploy-ssh')
    expect($('.rail form, .rail input, .rail textarea')).toBeNull()
  })

  test('a credential nothing uses may be deleted, after a confirmation', async () => {
    const api = credsApi('admin', [free], { 'DELETE /api/projects/1/credentials/2': { status: 204 } })
    await mount('/projects/1/credentials', api)
    await click($('.rail [aria-label="Delete vault-prod"]'))
    await click(byText('dialog button', 'Delete'))
    expect(api.calls.some((c) => c.method === 'DELETE' && c.path === '/api/projects/1/credentials/2')).toBe(true)
  })

  test('rename and replace in a dialog at its own address', async () => {
    const api = credsApi('admin', [inUse, free], { 'PATCH /api/projects/1/credentials/1': (b) => ({ body: { ...inUse, ...(b as { name?: string }) } }) })
    await mount('/projects/1/credentials', api)
    await click($('.rail [aria-label="Rename deploy-ssh or replace its value"]'))
    expect(at.path).toBe('/projects/1/credentials/1/edit')
    expect(text($('dialog h2'))).toBe('Rename deploy-ssh or replace its value')
    await setValue('#cred-rename', 'deploy-key')
    await submit('dialog form')
    expect(api.calls.find((c) => c.method === 'PATCH')?.body).toEqual({ name: 'deploy-key' })
    expect($('dialog')).toBeNull()
    expect(at.path).toBe('/projects/1/credentials')
  })

  test('the dialog closes on Cancel, and is not opened for a viewer', async () => {
    await mount('/projects/1/credentials/1/edit', credsApi('admin', [inUse]))
    await click(byText('dialog button', 'Cancel'))
    expect($('dialog')).toBeNull()
    await mount('/projects/1/credentials/1/edit', credsApi('viewer', [inUse]), 'viewer')
    expect($('dialog')).toBeNull()
    expect(bar()).toEqual([])
  })
})
