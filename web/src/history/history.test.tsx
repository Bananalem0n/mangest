import { describe, expect, test } from 'bun:test'
import { $, $$, at, bar, byText, click, domForThisFile, labelled, mount, opened, setValue, stub, summaries, task, text, type Answer } from '../test/harness.tsx'

domForThisFile()

const runsList = [
  {
    id: 12,
    playbook: 'playbooks/deploy.yml',
    status: 'succeeded',
    dry_run: false,
    started_at: '2026-12-08T02:00:00Z',
    finished_at: '2026-12-08T02:00:15Z',
    task_id: 1,
    task_version: 2,
    started_by: 'Rina Halim',
    results: [{ server_id: 1, server_name: 'web-1', status: 'changed' }],
  },
  {
    id: 11,
    playbook: 'playbooks/check.yml',
    status: 'failed',
    dry_run: true,
    started_at: '2026-12-07T10:00:00Z',
    finished_at: '2026-12-07T10:00:05Z',
    task_id: null,
    task_version: null,
    started_by: 'Sari',
    results: [{ server_id: 2, server_name: 'db-1', status: 'unreachable' }],
  },
]

const eventsList = [
  {
    id: 5,
    at: '2026-12-08T02:01:00Z',
    actor: 'Rina Halim',
    actor_user_id: 1,
    action: 'task.updated',
    subject_type: 'task',
    subject_id: 1,
    subject_name: 'Deploy app',
    changes: { timeout_seconds: [600, 900] },
  },
  {
    id: 4,
    at: '2026-12-08T01:00:00Z',
    actor: 'mangest',
    actor_user_id: null,
    action: 'server.left_inventory',
    subject_type: 'server',
    subject_id: 1,
    subject_name: 'web-1',
    changes: {},
  },
  {
    id: 3,
    at: '2026-12-08T00:30:00Z',
    actor: 'Rina Halim',
    actor_user_id: 1,
    action: 'playbook_note.changed',
    subject_type: 'file',
    subject_id: 1,
    subject_name: 'playbooks/deploy.yml',
    changes: { description: ['', 'Ask Lucia first.'] },
  },
]

function historyApi(extra: Record<string, Answer> = {}) {
  return stub({
    'GET /api/projects/1': { body: { id: 1, slug: 'p', name: 'Platform', description: '', admins_manage_groups: false, role: 'admin', created_at: '' } },
    'GET /api/projects/1/tasks': { body: { tasks: [task(1, 'Deploy app')] } },
    'GET /api/projects/1/servers': {
      body: {
        servers: [
          { id: 1, name: 'web-1', connection: 'ssh', address: '10.0.0.1', ssh_user: 'ops', ssh_port: 22, ssh_key_path: '', groups: [], uses_sudo: true, created_at: '', test: null, environment: { id: 1, name: 'default', protected: false }, origin: 'manual', inventory_source_id: null, in_inventory: true, left_inventory_at: null, status: 'ready', status_reason: '' },
          { id: 2, name: 'db-1', connection: 'ssh', address: '10.0.0.2', ssh_user: 'ops', ssh_port: 22, ssh_key_path: '', groups: [], uses_sudo: true, created_at: '', test: null, environment: { id: 1, name: 'default', protected: false }, origin: 'manual', inventory_source_id: null, in_inventory: true, left_inventory_at: null, status: 'ready', status_reason: '' },
        ],
      },
    },
    'GET /api/projects/1/runs': { body: { runs: runsList } },
    'GET /api/projects/1/events': { body: { events: eventsList } },
    ...extra,
  })
}

describe('the History page', () => {
  test('lists runs, filters by status/period, and shows the selected run panel', async () => {
    const api = historyApi()
    await mount('/projects/1/history', api)

    expect($$('tbody tr').map((r) => r.getAttribute('data-run'))).toEqual(['12', '11'])
    expect(text($('.rail .ph-line'))).toStartWith('Run 12.')
    expect($('.rail a.btn')?.getAttribute('href')).toBe('/projects/1/runs/12')

    await click($('tr[data-run="11"]'))
    expect(text($('.rail .ph-line'))).toStartWith('Run 11, a dry run.')

    await setValue('#hr-status', 'failed')
    await setValue('#hr-period', '7d')
    const runCalls = api.calls.filter((c) => c.path.startsWith('/api/projects/1/runs?'))
    const last = runCalls[runCalls.length - 1].path
    expect(last).toContain('status=failed')
    expect(last).toContain('since=')
  })

  test('shows setup changes in the Changes tab and filters by subject', async () => {
    const api = historyApi()
    await mount('/projects/1/history', api)
    await click(byText('[role="tab"]', 'Changes'))

    expect($$('tbody tr').length).toBe(3)
    expect(text($('tbody'))).toContain('Updated task')
    expect(text($('tbody'))).toContain('Server left inventory file')
    expect(text($('tbody'))).toContain('timeout_seconds: 600 → 900')

    await setValue('#ev-subj', 'file')
    expect($$('tbody tr').length).toBe(1)
    expect(text($('tbody'))).toContain('playbooks/deploy.yml')

    await setValue('#ev-subj', 'server')
    expect($$('tbody tr').length).toBe(1)
    expect(text($('tbody'))).toContain('web-1')
  })

  test('filters in the address', async () => {
    const api = historyApi()
    await mount('/projects/1/history?status=failed&server_id=2&period=7d', api)

    expect(($('#hr-status') as HTMLSelectElement).value).toBe('failed')
    expect(($('#hr-srv') as HTMLSelectElement).value).toBe('2')
    expect(($('#hr-period') as HTMLSelectElement).value).toBe('7d')
    const initialCalls = api.calls.filter((c) => c.path.startsWith('/api/projects/1/runs?'))
    expect(initialCalls[0].path).toContain('status=failed')
    expect(initialCalls[0].path).toContain('server_id=2')
    expect(initialCalls[0].path).toContain('since=')

    await setValue('#hr-task', '1')
    expect(at.search).toContain('task_id=1')
    expect(at.search).toContain('server_id=2')

    await setValue('#hr-srv', '')
    expect(at.search).not.toContain('server_id=')
  })
})

describe('the run panel', () => {
  test('is titled by its task, with Open the run and the groups The run and Servers', async () => {
    await mount('/projects/1/history', historyApi())
    expect(text($('.rail .ph h2'))).toBe('Deploy app')
    expect(text($('.rail .ph .state'))).toBe('Succeeded')
    expect(labelled()).toEqual(['Open the run'])
    expect(bar()).toEqual(['Open the run', 'Run Deploy app again'])
    expect(Object.keys(summaries())).toEqual(['The run', 'Servers'])
    expect(summaries().Servers).toBe('1 server: web-1 changed')
    expect(opened()).toEqual([])
  })

  test('a custom run that failed is titled by its playbook and opens Servers', async () => {
    await mount('/projects/1/history', historyApi())
    await click($('tr[data-run="11"]'))
    expect(text($('.rail .ph h2'))).toBe('Custom run playbooks/check.yml')
    expect(text($('.rail .ph .state.negative'))).toBe('Failed')
    expect(opened()).toEqual(['Servers'])
    expect(summaries().Servers).toBe('1 server: db-1 could not be reached')
  })

  test('a server whose key changed since says so, with a link to the key dialog', async () => {
    const changedDb = { id: 2, name: 'db-1', connection: 'ssh', address: '192.0.2.2', ssh_user: '', ssh_port: 22, ssh_key_path: '', groups: [], uses_sudo: false, created_at: '', test: null, environment: { id: 1, name: 'default', protected: false }, origin: 'manual', inventory_source_id: null, in_inventory: true, left_inventory_at: null, status: 'ready', status_reason: '', host_key_state: 'changed', host_key_trusted: false }
    await mount('/projects/1/history', historyApi({ 'GET /api/projects/1/servers': { body: { servers: [changedDb] } } }))
    await click($('tr[data-run="11"]'))
    expect(text($('.rail .needs.negative p'))).toBe('The host key of db-1 changed, so it was not run there. Review the new key, then run it again on that server.')
    expect(labelled()).toEqual(['Review the key of db-1'])
    expect($('.rail .needs a')?.getAttribute('href')).toBe('/projects/1/servers/2/host-key')
  })
})
