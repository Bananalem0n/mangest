// The server panel: every
// state, its groups and their summaries, what opens by
// itself, the action bar per role, and what needs the person.

import { beforeEach, describe, expect, test } from 'bun:test'
import type { HostKeyState, InventorySource, Role, Run, Server, ServerStatus } from '../api/types.ts'
import { at as time } from '../app/time.ts'
import { $, $$, apiError, at, byText, click, domForThisFile, mount, settle, stub, text, type Answer } from '../test/harness.tsx'

domForThisFile()
beforeEach(() => localStorage.clear())

const fp = (c: string) => `SHA256:${c.repeat(43)}`
const OLD = fp('O')
const NEW = fp('N')
const env = { id: 1, name: 'Production', protected: true }
const now = Date.now()
const ago = (min: number) => new Date(now - min * 60000).toISOString()

const passed = (at: string) => ({
  status: 'passed',
  tested_at: at,
  checks: [
    { name: 'login' as const, status: 'passed' as const, message: 'Signed in as deploy.', detail: '' },
    { name: 'python' as const, status: 'passed' as const, message: 'Python 3.10.12 is usable.', detail: '' },
    { name: 'sudo' as const, status: 'passed' as const, message: 'Works without a password.', detail: '' },
  ],
})

function server(id: number, name: string, state: HostKeyState, status: ServerStatus = 'ready', more: Partial<Server> = {}): Server {
  return {
    id,
    name,
    connection: 'ssh',
    address: `10.20.1.${id}`,
    ssh_user: 'deploy',
    ssh_port: 22,
    ssh_key_path: '',
    ssh_credential_id: 9,
    groups: ['web', 'nginx'],
    uses_sudo: true,
    created_at: ago(3000),
    test: status === 'not_tested' ? null : passed(ago(60)),
    environment: env,
    origin: 'inventory',
    inventory_source_id: 7,
    in_inventory: true,
    left_inventory_at: null,
    status,
    status_reason: '',
    host_key_state: state,
    host_key_trusted: state === 'confirmed',
    host_key_type: state === 'none' ? '' : 'ssh-ed25519',
    host_key_fingerprint: state === 'none' ? '' : OLD,
    host_key_confirmed_at: state === 'confirmed' || state === 'changed' ? ago(5000) : null,
    host_key_confirmed_by: state === 'confirmed' || state === 'changed' ? 'Rina Halim' : '',
    host_key_changed_fingerprint: state === 'changed' ? NEW : '',
    host_key_changed_type: state === 'changed' ? 'ssh-ed25519' : '',
    host_key_changed_at: state === 'changed' ? ago(30) : null,
    facts: null,
    ...more,
  }
}

const source: InventorySource = {
  id: 7,
  repository_id: 3,
  path: 'inventory/production.ini',
  environment: env,
  ssh_user: '',
  ssh_key_path: '',
  uses_sudo: true,
  status: 'read',
  error: '',
  read_at: ago(10),
  server_count: 2,
  skipped: [],
}

const ready = server(1, 'web-01', 'confirmed')
const changed = server(2, 'web-02', 'changed')
const unreachable = server(3, 'web-03', 'confirmed', 'unreachable', {
  status_reason: 'No answer at 10.20.1.3 port 22 within 10 seconds.',
  test: {
    status: 'failed',
    tested_at: ago(50),
    checks: [
      { name: 'login', status: 'failed', message: 'No answer at 10.20.1.3 port 22 within 10 seconds.', detail: 'ssh: connect to host 10.20.1.3 port 22: Connection timed out' },
      { name: 'python', status: 'skipped', message: '', detail: '' },
      { name: 'sudo', status: 'skipped', message: '', detail: '' },
    ],
  },
})
const handAdded = server(4, 'db-01', 'confirmed', 'ready', { origin: 'manual', inventory_source_id: null, ssh_credential_id: null, ssh_key_path: '/home/mangest/.ssh/id_ed25519', ssh_port: 2222, groups: ['db'] })
const notConfirmed = server(5, 'cache-01', 'none', 'not_tested', { origin: 'manual', inventory_source_id: null, groups: ['cache'] })
const seen = server(6, 'mail-01', 'seen', 'ready', { groups: ['mail'] })
const local = server(7, 'mangest-host', 'none', 'ready', { connection: 'local', address: '', ssh_user: '', ssh_credential_id: null, origin: 'manual', inventory_source_id: null, groups: ['local'], uses_sudo: false })
const all = [ready, changed, unreachable, handAdded, notConfirmed, seen, local]

const runs: Run[] = [
  { id: 53, playbook: 'playbooks/health-check.yml', task_name: 'Health check', status: 'succeeded', dry_run: false, started_at: ago(330), results: [{ server_id: 1, server_name: 'web-01', status: 'ok' }] },
  { id: 49, playbook: 'playbooks/disk-cleanup.yml', task_name: 'Disk cleanup', status: 'succeeded', dry_run: false, started_at: ago(1200), results: [{ server_id: 1, server_name: 'web-01', status: 'changed' }] },
  { id: 44, playbook: 'restart-nginx.yml', task_name: null, status: 'succeeded', dry_run: false, started_at: ago(5000), results: [{ server_id: 1, server_name: 'web-01', status: 'changed' }] },
]

function api(role: Role, list: Server[] = all, extra: Record<string, Answer> = {}) {
  return stub({
    'GET /api/projects/1': { body: { id: 1, slug: 'p', name: 'Platform', description: '', admins_manage_groups: false, role, created_at: '' } },
    'GET /api/projects/1/servers': { body: { servers: list } },
    'GET /api/projects/1/inventory-sources': { body: { inventory_sources: [source] } },
    'GET /api/projects/1/repositories': { body: { repositories: [{ id: 3, name: 'platform-ops' }] } },
    'GET /api/projects/1/environments': { body: { environments: [env] } },
    'GET /api/projects/1/tags': { body: { tags: [{ kind: 'server', id: 1, key: 'tier', value: 'frontend', playbook: '' }, { kind: 'server', id: 1, key: 'owner', value: 'Rina Halim', playbook: '' }] } },
    'GET /api/projects/1/credentials': { body: { items: [{ id: 9, project_id: 1, name: 'deploy-ed25519', kind: 'ssh_key', fingerprint: '', created_by: 1, created_at: '', updated_at: '' }] } },
    'GET /api/projects/1/runs': { body: { runs } },
    ...extra,
  })
}

const head = () => [text($('.rail .ph h2')), text($('.rail .ph .state'))]
const line = () => text($('.rail .ph-line'))
const needs = () => text($('.rail .needs p'))
const labelled = () => $$('.rail .pnl .btn').map(text)
const bar = () => $$('.rail .abar > *').map((e) => (e.classList.contains('sep') ? '|' : e.getAttribute('aria-label') ?? text(e)))
const off = () => $$('.rail .abar [aria-disabled="true"]').map((e) => e.getAttribute('title') ?? text(e))
const summaries = () => Object.fromEntries($$('.rail .fold-btn').map((b) => [text(b.querySelector('.fold-t')), text(b.querySelector('.fold-s'))]))
const opened = () => $$('.rail .fold-btn').filter((b) => b.getAttribute('aria-expanded') === 'true').map((b) => text(b.querySelector('.fold-t')))
const pairs = (group: string) =>
  Object.fromEntries(
    $$(`.rail .fold[aria-label="${group}"] dl.st > div`).map((d) => [text(d.querySelector('dt')), text(d.querySelector('dd'))]),
  )

describe('a ready server', () => {
  test('says Ready beside its name and that runs can start on it', async () => {
    await mount('/projects/1/servers/1', api('admin'))
    expect(head()).toEqual(['web-01', 'Ready'])
    expect(line()).toBe(`Runs can start on it. Last tested ${time(ready.test!.tested_at)}.`)
    expect($('.rail .needs')).toBeNull()
  })

  test('has Run a task, then test, runs, file and edit, and nothing destructive for a server from a file', async () => {
    await mount('/projects/1/servers/1', api('admin'))
    expect(labelled()).toEqual(['Run a task'])
    expect(bar()).toEqual(['Run a task', 'Test the connection to web-01', 'Runs on web-01', 'Open inventory/production.ini', 'Edit how mangest reaches the servers of inventory/production.ini'])
  })

  test('has six groups, each with a summary that names its values, and none open', async () => {
    await mount('/projects/1/servers/1', api('admin'))
    expect(summaries()).toEqual({
      'Last test': `Login, Python and sudo passed, ${time(ready.test!.tested_at)}`,
      'Host key': `Confirmed ed25519 key, by Rina Halim, ${time(ready.host_key_confirmed_at!)}`,
      Connection: 'User deploy at 10.20.1.1, port 22; SSH key deploy-ed25519; from inventory/production.ini',
      Placement: 'Environment Production; groups web and nginx; 2 tags',
      System: 'Not read yet: mangest reads it after a test that works',
      'Recent runs': `3 runs; last Health check, ${time(runs[0].started_at)}: no changes needed`,
    })
    expect(opened()).toEqual([])
    expect(text($('.rail .folds-h h3'))).toBe('Details0 of 6 open')
  })

  test('labels every value inside its group', async () => {
    await mount('/projects/1/servers/1', api('admin'))
    expect(pairs('Last test')).toEqual({ Login: 'Passed · Signed in as deploy', Python: 'Passed · Python 3.10.12 is usable', sudo: 'Passed · Works without a password' })
    expect(pairs('Host key')).toEqual({ State: 'Confirmed · ed25519', 'Confirmed by': `Rina Halim, ${time(ready.host_key_confirmed_at!)}`, Fingerprint: OLD })
    expect(pairs('Connection')).toEqual({
      Source: 'platform-ops / inventory/production.ini',
      Address: '10.20.1.1, port 22',
      User: 'deploy',
      'SSH key': 'deploy-ed25519 credential',
      'Admin rights': 'Yes, with sudo',
    })
    expect(pairs('Placement')).toEqual({ Environment: 'Production', Groups: 'web, nginx', Tags: 'tier: frontendowner: Rina Halim' })
  })

  test('recent runs show the task name and the one time style', async () => {
    await mount('/projects/1/servers/1', api('admin'))
    const items = $$('.rail .fold[aria-label="Recent runs"] .plist li')
    expect(items.map((li) => text(li.querySelector('.t1')))).toEqual(['Health check', 'Disk cleanup', 'Custom run restart-nginx.yml'])
    expect(items.map((li) => text(li.querySelector('.tm')))).toEqual(runs.map((r) => time(r.started_at)))
    expect(items.map((li) => text(li.querySelector('.t2')))).toEqual(['No changes needed · run 53', 'Changed · run 49', 'Changed · run 44'])
  })

  test('asks for three recent runs', async () => {
    const a = api('admin')
    await mount('/projects/1/servers/1', a)
    expect(a.calls.some((c) => c.path === '/api/projects/1/runs?server_id=1&limit=3')).toBe(true)
  })

  test('an operator has Run a task and the test, and no edit', async () => {
    await mount('/projects/1/servers/1', api('operator'))
    expect(bar()).toEqual(['Run a task', 'Test the connection to web-01', 'Runs on web-01', 'Open inventory/production.ini'])
  })

  test('a viewer has only the looks', async () => {
    await mount('/projects/1/servers/1', api('viewer'), 'viewer')
    expect(labelled()).toEqual([])
    expect(bar()).toEqual(['Runs on web-01', 'Open inventory/production.ini'])
  })
})

describe('a changed key', () => {
  test('says Key changed, stops runs, and makes reviewing the key the one labelled button', async () => {
    await mount('/projects/1/servers/2', api('admin'))
    expect(head()).toEqual(['web-02', 'Key changed'])
    expect(line()).toBe('Runs on this server are stopped until you accept or refuse the new key.')
    expect($('.rail .needs.negative')).not.toBeNull()
    expect(needs()).toBe(`web-02 sent a different host key, ${time(changed.host_key_changed_at!)}. See both keys, then accept or refuse the new one.`)
    expect(labelled()).toEqual(['Review the new key'])
    await click(byText('.rail .needs a', 'Review the new key'))
    expect(at.path).toBe('/projects/1/servers/2/host-key')
  })

  test('greys out Run a task and the test as the first icons, with why in their titles', async () => {
    await mount('/projects/1/servers/2', api('admin'))
    expect(off()).toEqual(['Run a task on web-02: stopped until its host key is settled', 'Test the connection to web-02: needs a confirmed host key first'])
    expect(bar().slice(0, 2)).toEqual(off())
  })

  test('opens the Host key group by itself, with the confirmed key and the key sent now', async () => {
    await mount('/projects/1/servers/2', api('admin'))
    expect(opened()).toEqual(['Host key'])
    expect(summaries()['Last test']).toBe(`Login, Python and sudo passed, ${time(changed.test!.tested_at)}, before the key changed`)
    expect(pairs('Host key')).toEqual({
      State: 'Changed',
      'Confirmed key': `${OLD}ed25519, confirmed by Rina Halim, ${time(changed.host_key_confirmed_at!)}`,
      'Sent now': `${NEW}ed25519, first seen ${time(changed.host_key_changed_at!)}`,
    })
    expect($$('.rail .fold[aria-label="Host key"] .long .pib').map((b) => b.getAttribute('aria-label'))).toEqual([
      'Copy the confirmed fingerprint of web-02',
      'Copy the fingerprint web-02 sends now',
    ])
  })

  test('an operator is told an admin decides, with no button', async () => {
    await mount('/projects/1/servers/2', api('operator'))
    expect(line()).toBe('Runs on this server are stopped until an admin accepts or refuses the new key.')
    expect(needs()).toBe(`web-02 sent a different host key, ${time(changed.host_key_changed_at!)}. A project admin compares it with the confirmed one and decides.`)
    expect($('.rail .needs .btn')).toBeNull()
    expect(labelled()).toEqual(['Run a task'])
    expect($('.rail .abar .btn')?.getAttribute('aria-disabled')).toBe('true')
    expect($('.rail .abar .btn')?.getAttribute('title')).toBe('Run a task on web-02: stopped until its host key is settled')
  })
})

describe('a key nobody confirmed', () => {
  test('not confirmed: an amber block with Review the key, and the Host key group open', async () => {
    await mount('/projects/1/servers/5', api('admin'))
    expect(head()).toEqual(['cache-01', 'Key not confirmed'])
    expect(line()).toBe('Runs and tests cannot start on it until you confirm its host key.')
    expect($('.rail .needs.warning')).not.toBeNull()
    expect(needs()).toBe('Nobody has confirmed the host key of cache-01 yet. See the key it sends, then confirm it.')
    expect(labelled()).toEqual(['Review the key'])
    expect(opened()).toEqual(['Host key'])
    expect(summaries()['Host key']).toBe('Not confirmed: mangest has no key for it yet')
    expect(summaries()['Last test']).toBe('Not tested yet: a test needs a confirmed host key')
    expect(bar()).toEqual([
      'Run a task on cache-01: stopped until its host key is confirmed',
      'Test the connection to cache-01: needs a confirmed host key first',
      'Runs on cache-01',
      'Edit cache-01',
      '|',
      'Remove cache-01',
    ])
  })

  test('seen before: the key mangest had, not confirmed', async () => {
    await mount('/projects/1/servers/6', api('admin'))
    expect(head()).toEqual(['mail-01', 'Key not confirmed'])
    expect(needs()).toBe('mangest knew a key for mail-01 from before keys had to be confirmed. Check it, then confirm it.')
    expect(summaries()['Host key']).toBe('Seen before, not confirmed: an ed25519 key')
    expect(pairs('Host key')).toEqual({ State: 'Seen before, not confirmed · ed25519', Seen: 'Before keys had to be confirmed', Fingerprint: OLD })
  })

  test('a viewer reads who confirms it', async () => {
    await mount('/projects/1/servers/5', api('viewer'), 'viewer')
    expect(line()).toBe('Runs and tests cannot start on it until an admin confirms its host key.')
    expect(needs()).toBe('Nobody has confirmed the host key of cache-01 yet. A project admin confirms it.')
    expect($('.rail .needs .btn')).toBeNull()
  })
})

describe('an unreachable server', () => {
  test('says what the last test got, opens Last test, and makes Test again the labelled button', async () => {
    await mount('/projects/1/servers/3', api('operator'))
    expect(head()).toEqual(['web-03', 'Unreachable'])
    expect(line()).toBe(`The last test, ${time(unreachable.test!.tested_at)}, got no answer. Runs that include it will fail on it.`)
    expect(needs()).toBe('Check that web-03 is on and that port 22 is open to mangest, then test again.')
    expect(labelled()).toEqual(['Test again'])
    expect(opened()).toEqual(['Last test'])
    expect(summaries()['Last test']).toBe(`Login failed, ${time(unreachable.test!.tested_at)}; Python and sudo not checked`)
    expect(pairs('Last test')).toEqual({
      Login: 'FailedNo answer at 10.20.1.3 port 22 within 10 seconds.Show what ssh saidssh: connect to host 10.20.1.3 port 22: Connection timed out',
      Python: 'Not checked',
      sudo: 'Not checked',
    })
  })

  test('Test again tests the server', async () => {
    const a = api('operator', all, { 'POST /api/projects/1/servers/3/test': { body: { ...unreachable, status: 'ready', test: passed(new Date().toISOString()) } } })
    await mount('/projects/1/servers/3', a)
    await click(byText('.rail .needs button', 'Test again'))
    expect(a.calls.filter((c) => c.method === 'POST' && c.path === '/api/projects/1/servers/3/test')).toHaveLength(1)
    expect(head()).toEqual(['web-03', 'Ready'])
  })
})

describe('other servers', () => {
  test('a server added by hand: its key path is a long value, and Remove is last and apart', async () => {
    await mount('/projects/1/servers/4', api('admin'))
    expect(summaries().Connection).toBe('User deploy at 10.20.1.4, port 2222; SSH key from a file; added by hand')
    expect(pairs('Connection')['SSH key']).toBe('/home/mangest/.ssh/id_ed25519a file on the mangest machine')
    expect(bar().slice(-2)).toEqual(['|', 'Remove db-01'])
    expect($('.rail .abar .pib.danger')?.getAttribute('aria-label')).toBe('Remove db-01')
  })

  test('a local server has no Host key group', async () => {
    await mount('/projects/1/servers/7', api('admin'))
    expect(head()).toEqual(['mangest-host', 'Ready'])
    expect(line()).toBe(`Runs on the machine mangest runs on. Last tested ${time(local.test!.tested_at)}.`)
    expect(Object.keys(summaries())).toEqual(['Last test', 'Connection', 'Placement', 'System', 'Recent runs'])
    expect(summaries().Connection).toBe('This machine, no sign-in; admin rights: no')
  })
})

describe('Expand all on the server panel', () => {
  test('opens every group of every server, until Collapse all', async () => {
    await mount('/projects/1/servers/1', api('admin'))
    await click($('.rail .folds-h .pib'))
    expect(opened()).toHaveLength(6)
    await click($('tr[data-server="4"]'))
    expect(head()[0]).toBe('db-01')
    expect(opened()).toHaveLength(6)
    expect($('.rail .folds-h .pib')?.getAttribute('aria-label')).toBe('Collapse all groups of db-01')
    await click($('.rail .folds-h .pib'))
    expect(opened()).toEqual([])
  })
})

describe('the followed file settings', () => {
  test('leave the panel for a dialog at its own address', async () => {
    const a = api('admin', all, {
      'PATCH /api/projects/1/inventory-sources/7': (b) => ({ body: { ...source, ...(b as object) } }),
    })
    await mount('/projects/1/servers/1', a)
    expect($('.rail form')).toBeNull()
    await click($('.rail .abar [aria-label="Edit how mangest reaches the servers of inventory/production.ini"]'))
    expect(at.path).toBe('/projects/1/servers/1/file/7')
    expect(text($('dialog h2'))).toBe('Settings of inventory/production.ini')
    await click(byText('dialog button', 'Cancel'))
    expect(at.path).toBe('/projects/1/servers/1')
    expect($('dialog')).toBeNull()
  })

  test('save from the dialog, and the dialog closes', async () => {
    const a = api('admin', all, {
      'PATCH /api/projects/1/inventory-sources/7': (b) => ({ body: { ...source, ...(b as object) } }),
    })
    await mount('/projects/1/servers/1/file/7', a)
    await click(byText('dialog button', 'Save settings'))
    await settle()
    expect(a.calls.filter((c) => c.method === 'PATCH').length).toBe(1)
    expect($('dialog')).toBeNull()
    expect(at.path).toBe('/projects/1/servers/1')
  })

  test('a refused save stays open with the reason', async () => {
    const a = api('admin', all, { 'PATCH /api/projects/1/inventory-sources/7': apiError(422, 'validation_error', 'ssh_user is too long.') })
    await mount('/projects/1/servers/1/file/7', a)
    await click(byText('dialog button', 'Save settings'))
    expect(text($('dialog .problem'))).toBe('ssh_user is too long.')
  })
})
