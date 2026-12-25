// The run pages against a stubbed API: a task's run page filled
// from past runs, the targeted servers, the check step and its tick, the
// custom run, and watching a run.

import { describe, expect, test } from 'bun:test'
import type { RecentRun, RunDetail, RunEvidence, RunExecution, RunManifest, Server, Targets } from '../api/types.ts'
import { domForThisFile, act, $, $$, apiError, at, byText, click, facts, mount, setValue, settle, stub, submit, task, text, type Answer } from '../test/harness.tsx'
import { readArguments } from './words.ts'

domForThisFile()

const env = { id: 1, name: 'Staging', protected: false }
const prod = { id: 2, name: 'Production', protected: true }

function server(id: number, name: string, groups: string[], environment = env): Server {
  return {
    id,
    name,
    connection: 'ssh',
    address: `192.0.2.${id}`,
    ssh_user: 'deploy',
    ssh_port: 22,
    ssh_key_path: '',
    groups,
    uses_sudo: true,
    created_at: '2026-12-06T02:15:04Z',
    test: null,
    environment,
    origin: 'manual',
    inventory_source_id: null,
    in_inventory: true,
    left_inventory_at: null,
    status: 'ready',
    status_reason: '',
  }
}

const servers = [server(1, 'web-1', ['web'], prod), server(2, 'web-2', ['web']), server(3, 'db-1', ['db'], prod), server(4, 'old-1', ['web'])]
servers[3].in_inventory = false

const patch = task(1, 'Patch servers', {
  fields: [
    { variable: 'reboot', label: 'Restart if needed', kind: 'yes_no', default: false, choices: [], help: '', required: false },
    { variable: 'window', label: 'Window', kind: 'text', default: null, choices: [], help: 'When it may run.', required: true },
    { variable: 'level', label: 'Level', kind: 'choice', default: 'info', choices: ['info', 'debug'], help: '', required: false },
  ],
})
const fetchTask = task(2, 'Fetch a file', { changes_servers: false })

const recent: RecentRun[] = [
  { run_id: 41, started_at: '2026-12-07T02:20:00Z', dry_run: false, show_diff: false, server_ids: [1], values: { reboot: true, window: 'night', level: 'debug' }, dropped_servers: [{ id: 9, name: 'web-9' }], dropped_values: ['old_field'] },
  { run_id: 30, started_at: '2026-12-05T02:20:00Z', dry_run: true, show_diff: true, server_ids: [2], values: { window: 'noon' }, dropped_servers: [], dropped_values: [] },
]

const targets: Targets = {
  playbook: 'playbooks/t1.yml',
  commit: '9f2c1e7a4b0d3c5e6f708192a3b4c5d6e7f80910',
  servers: [
    { id: 1, name: 'web-1', targeted: true },
    { id: 2, name: 'web-2', targeted: null },
    { id: 3, name: 'db-1', targeted: false },
  ],
  notes: ['mangest cannot tell which of the servers added by hand this playbook targets.'],
}

function runDetail(id: number, more: Partial<RunDetail> = {}): RunDetail {
  return {
    id,
    repository_id: 1,
    playbook: 'playbooks/t1.yml',
    server_ids: [1, 2],
    arguments: { window: 'night' },
    dry_run: false,
    show_diff: false,
    tags: [],
    skip_tags: [],
    timeout_seconds: 1800,
    status: 'succeeded',
    reason: null,
    message: 'The task finished on web-1 and web-2.',
    notes: [],
    commit: targets.commit,
    used_last_commit: false,
    started_by: 'Rina Halim',
    started_by_user_id: 1,
    started_at: '2026-12-07T02:20:00Z',
    finished_at: '2026-12-07T02:20:09Z',
    confirmed_protected: true,
    task_id: 1,
    task_name: 'Patch servers',
    task_version: 3,
    results: [
      { server_id: 1, server_name: 'web-1', environment: 'Production', address: '192.0.2.1', status: 'changed', counts: { ok: 2, changed: 1, unreachable: 0, failed: 0, skipped: 0, rescued: 0, ignored: 0 } },
      { server_id: 2, server_name: 'web-2', environment: 'Staging', address: '192.0.2.2', status: 'unreachable', counts: { ok: 0, changed: 0, unreachable: 1, failed: 0, skipped: 0, rescued: 0, ignored: 0 } },
    ],
    ...more,
  }
}

function runApi(role: 'admin' | 'operator' | 'viewer', extra: Record<string, Answer> = {}) {
  return stub({
    'GET /api/projects/1': { body: { id: 1, slug: 'p', name: 'Platform', description: '', admins_manage_groups: false, role, created_at: '' } },
    'GET /api/projects/1/servers': { body: { servers } },
    'GET /api/projects/1/tasks/1': { body: patch },
    'GET /api/projects/1/tasks/1/recent-runs': { body: { runs: recent } },
    'GET /api/projects/1/tasks/1/targets': { body: targets },
    'GET /api/projects/1/tasks/2': { body: fetchTask },
    'GET /api/projects/1/tasks/2/recent-runs': { body: { runs: [] } },
    'GET /api/projects/1/tasks/2/targets': { body: { ...targets, notes: [] } },
    'GET /api/projects/1/repositories': { body: { repositories: [{ id: 1, name: 'ops-playbooks' }] } },
    'GET /api/projects/1/repositories/1/scan': { body: { commit: 'abc', playbooks: [{ path: 'playbooks/deploy.yml', plays: [{ name: 'Deploy', hosts: 'web' }] }] } },
    // The project's environments, by id: Production is protected, and no second person approves there.
    'GET /api/projects/1/environments': { body: { environments: [env, prod] } },
    ...extra,
  })
}

const picked = () => $$('input[data-server]:checked').map((e) => e.closest('label')!.textContent!.trim())
const stop = { engaged_at: '2026-12-19T00:00:00Z', engaged_by: 1, engaged_by_name: 'Admin', reason: 'maintenance', revision: 7 }

for (const path of ['/projects/1/tasks/2/run', '/projects/1/repositories/1/run?playbook=playbooks/deploy.yml']) {
  test(`engage and release update the open form without losing targets: ${path}`, async () => {
    let active = false
    const api = runApi('admin', {
      'GET /api/projects/1': () => ({ body: { id: 1, role: 'admin', name: 'Platform', emergency_stop: active ? stop : null } }),
      'POST /api/projects/1/emergency-stop': () => { active = true; return { body: { emergency_stop: stop, runs_asked_to_stop: [] } } },
      'POST /api/projects/1/emergency-stop/release': () => { active = false; return { body: { emergency_stop: null } } },
    })
    await mount(path, api)
    await click($('input[data-server="2"]'))
    const disabled = () => ($('#run-btn') as HTMLButtonElement).disabled
    expect(disabled()).toBe(false)
    await click(byText('button', 'Emergency stop'))
    await click(byText('dialog button', 'Engage stop'))
    expect(disabled()).toBe(true)
    await submit('#run-form')
    expect(api.calls.some(c => c.method === 'POST' && c.path.endsWith('/runs'))).toBe(false)
    await click(byText('button', 'Release emergency stop'))
    await setValue('dialog textarea', 'safe')
    await click(byText('dialog button', 'Release stop'))
    expect(disabled()).toBe(false)
    expect(picked()).toEqual(['web-2'])
  })
}

describe('running a task', () => {
  test('a failed stop check blocks direct starts until a successful retry', async () => {
    let failed = true
    const api = runApi('admin', {
      'GET /api/projects/1': () => failed ? apiError(500, 'internal', 'Unavailable') : { body: { id: 1, role: 'admin', name: 'Platform', emergency_stop: null } },
    })
    await mount('/projects/1/tasks/2/run', api)
    await click($('input[data-server="2"]'))
    await submit('#run-form')
    expect(api.calls.some(c => c.method === 'POST')).toBe(false)
    failed = false
    await click(byText('button', 'Retry stop check'))
    expect(($('#run-btn') as HTMLButtonElement).disabled).toBe(false)
  })
  test('Emergency stop disables task launch controls while stopped', async () => {
    const api = runApi('operator', { 'GET /api/projects/1': { body: { id: 1, slug: 'p', name: 'Platform', description: '', admins_manage_groups: false, role: 'operator', created_at: '', emergency_stop: { engaged_at: '2026-12-19T00:00:00Z', engaged_by: 1, engaged_by_name: 'Admin', reason: 'maintenance', revision: 7 } } } })
    await mount('/projects/1/tasks/2/run', api)
    await click($('input[data-server="2"]'))
    expect(($('button[type="submit"]') as HTMLButtonElement).disabled).toBe(true)
    await submit('#run-form')
    expect(api.calls.some((c) => c.method === 'POST')).toBe(false)
  })
  test('opens filled from my latest run, and names what could not be filled in', async () => {
    await mount('/projects/1/tasks/1/run', runApi('admin'))
    expect(picked()).toEqual(['web-1'])
    expect(($('#v-reboot') as HTMLInputElement).checked).toBe(true)
    expect(($('#v-window') as HTMLInputElement).value).toBe('night')
    expect(($('#v-level') as HTMLSelectElement).value).toBe('debug')
    expect($$('#fill option').length).toBe(3)
    expect(text($('.pick-note'))).toContain('web-9, no longer offered; old_field, no longer on the form')
    await setValue('#fill', '30')
    expect(picked()).toEqual(['web-2'])
    expect(($('#v-window') as HTMLInputElement).value).toBe('noon')
    expect(($('#v-reboot') as HTMLInputElement).checked).toBe(false)
    expect(($('#dry') as HTMLInputElement).checked).toBe(true)
    await setValue('#fill', '')
    expect(picked()).toEqual([])
    expect(($('#v-window') as HTMLInputElement).value).toBe('')
  })

  test('opening a suggestion uses task defaults and pins, not the latest run', async () => {
    const api = runApi('admin', {
      'GET /api/projects/1/favorites': { body: { favorites: [], suggested: [{ id: 1, name: patch.name }] } },
      'GET /api/projects/1/tasks/1/targets': { body: { ...targets, pinned_server_ids: [2] } },
      'GET /api/projects/1/tasks/1/recent-runs': { body: { runs: [{ ...recent[0], dry_run: true, show_diff: true }] } },
    })
    await mount('/projects/1', api)
    await click($('.ov-suggested a.name-link'))
    expect(at.path).toBe('/projects/1/tasks/1/run')
    expect(($('#fill') as HTMLSelectElement).value).toBe('')
    expect(picked()).toEqual(['web-2'])
    expect(($('#v-level') as HTMLSelectElement).value).toBe('info')
    expect(($('#v-window') as HTMLInputElement).value).toBe('')
    expect(($('#dry') as HTMLInputElement).checked).toBe(false)
    expect(($('#diff') as HTMLInputElement).checked).toBe(false)
    expect(api.calls.every((c) => c.method === 'GET')).toBe(true)

    await setValue('#fill', '41')
    expect(picked()).toEqual(['web-1'])
    expect(($('#v-window') as HTMLInputElement).value).toBe('night')
  })

  test('offers only the servers the playbook targets, and folds the rest away', async () => {
    await mount('/projects/1/tasks/1/run', runApi('admin'))
    expect($$('input[data-server]').map((e) => e.closest('label')!.textContent!.trim())).toEqual(['web-1', 'web-2'])
    expect(text($('details.nt summary'))).toBe('Not targeted by this playbook 1')
    expect(text($('details.nt'))).toContain('db-1')
    expect(text($('.runform'))).not.toContain('old-1')
    expect(text($('.runform'))).toContain('cannot tell which of the servers added by hand')
    expect($$('.env-h').map(text)).toEqual(['Production protected', 'Staging'])
  })

  test('holds Start until the protected list is ticked, then sends exactly what the check showed', async () => {
    const api = runApi('admin', { 'POST /api/projects/1/tasks/1/runs': { status: 202, body: runDetail(77, { status: 'running' }) } })
    await mount('/projects/1/tasks/1/run', api)
    await click($('input[data-group="Staging web"]'))
    expect(picked()).toEqual(['web-1', 'web-2'])
    expect(text($('.cf-list'))).toContain('deploy@192.0.2.1')
    expect(($('#run-btn') as HTMLButtonElement).disabled).toBe(true)
    expect(text($('.summary'))).toContain('Tick the box')
    await click($('#cf-ack'))
    expect(text($('#run-btn'))).toBe('Start on 2 servers')
    await submit('#run-form')
    const body = api.calls.find((c) => c.method === 'POST')!.body
    expect(body).toEqual({ values: { reboot: true, window: 'night', level: 'debug' }, server_ids: [1, 2], dry_run: false, show_diff: false, confirm_protected: true, use_last_commit: false })
    expect(at.path).toBe('/projects/1/runs/77')
  })

  test('never fills in the tick, and a dry run needs none', async () => {
    await mount('/projects/1/tasks/1/run', runApi('admin'))
    expect(($('#cf-ack') as HTMLInputElement).checked).toBe(false)
    await click($('#dry'))
    expect($('#cf-ack')).toBeNull()
    expect(($('#run-btn') as HTMLButtonElement).disabled).toBe(false)
  })

  test('of a task that only reads needs no tick on a protected server', async () => {
    await mount('/projects/1/tasks/2/run', runApi('admin'))
    await click($('input[data-server="1"]'))
    expect($('#cf-ack')).toBeNull()
    expect(text($('.check-step'))).toContain('only reads')
    expect(($('#run-btn') as HTMLButtonElement).disabled).toBe(false)
  })

  test('waits for a required field', async () => {
    await mount('/projects/1/tasks/1/run', runApi('admin'))
    await setValue('#v-window', '')
    expect(text($('.summary'))).toBe('Fill in Window.')
    expect(($('#run-btn') as HTMLButtonElement).disabled).toBe(true)
  })

  test('opens the request a run needs, and names one that existed instead of making a second', async () => {
    const words = 'This run changes servers in Production, so a second person has to approve it. Request #10 is waiting for them.'
    // The waiting requests read just before Start tell a new request from one that existed.
    const made = (before: number[]) => ({
      'POST /api/projects/1/tasks/1/runs': apiError(409, 'approval_required', words, { approval_id: 10, environments: ['Production'] }),
      'GET /api/projects/1/approvals?status=pending': { body: { approvals: before.map((id) => ({ id, status: 'pending', may_decide: false })) } },
    })
    await mount('/projects/1/tasks/1/run', runApi('admin', made([])))
    await click($('input[data-group="Staging web"]'))
    await click($('#cf-ack'))
    await submit('#run-form')
    expect(at.path).toBe('/projects/1/approvals/10/sent')
    await mount('/projects/1/tasks/1/run', runApi('admin', made([10])))
    await click($('input[data-group="Staging web"]'))
    await click($('#cf-ack'))
    await submit('#run-form')
    expect(at.path).toBe('/projects/1/approvals/10/sent/again')
  })

  test('after a failed sync, offers the copy mangest has and sends use_last_commit', async () => {
    let n = 0
    const api = runApi('admin', {
      'POST /api/projects/1/tasks/1/runs': () => (++n === 1 ? apiError(409, 'sync_failed', 'mangest could not update ops-playbooks.') : { status: 202, body: runDetail(78) }),
    })
    await mount('/projects/1/tasks/1/run', api)
    await click($('#dry'))
    await submit('#run-form')
    expect(text($('.problem'))).toBe('mangest could not update ops-playbooks.')
    await click($('#use-last'))
    await submit('#run-form')
    expect((api.calls.filter((c) => c.method === 'POST')[1].body as { use_last_commit: boolean }).use_last_commit).toBe(true)
    expect(at.path).toBe('/projects/1/runs/78')
  })

  test('from a server', async () => {
    const api = runApi('operator', {
      'GET /api/projects/1/tasks': { body: { tasks: [patch, fetchTask] } },
      'GET /api/projects/1/tags': { body: { tags: [] } },
      'GET /api/projects/1/runs': { body: { runs: [] } },
      'GET /api/projects/1/tasks/2/targets': {
        body: {
          ...targets,
          servers: [
            { id: 1, name: 'web-1', targeted: true },
            { id: 2, name: 'web-2', targeted: false },
            { id: 3, name: 'db-1', targeted: false },
          ],
          notes: [],
        },
      },
    })
    await mount('/projects/1/tasks?server_id=2', api, 'operator')
    expect(text($('.title-row .sub'))).toContain('web-2')
    // Only Patch servers targets web-2 (Fetch a file has targeted=false for id 2).
    expect($$('tbody tr .name-link').map(text)).toEqual(['Patch servers'])

    await click($('[aria-label="Run Patch servers"]'))
    expect(at.path).toBe('/projects/1/tasks/1/run')
    expect(at.search).toBe('?server_id=2')
    expect(picked()).toEqual(['web-2'])

    // Switching the "Filled from" run (or task defaults) keeps server 2 ticked.
    await setValue('#fill', '30')
    expect(picked()).toEqual(['web-2'])
    await setValue('#fill', '')
    expect(picked()).toEqual(['web-2'])
  })
})

describe('a form opened from a run', () => {
  const posts = (api: ReturnType<typeof runApi>) => api.calls.filter((c) => c.method === 'POST').map((c) => c.body)
  const field = (sel: string) => $(sel) as HTMLInputElement
  const pinned = { 'GET /api/projects/1/tasks/1/targets': { body: { ...targets, pinned_server_ids: [2] } } }

  test('fills from the run the link names, not the latest, and starts nothing until Start', async () => {
    const api = runApi('admin', { 'POST /api/projects/1/tasks/1/runs': { status: 202, body: runDetail(77) } })
    await mount('/projects/1/tasks/1/run?from_run=30', api)
    expect(($('#fill') as HTMLSelectElement).value).toBe('30')
    expect(picked()).toEqual(['web-2'])
    expect(field('#v-window').value).toBe('noon')
    expect(field('#v-reboot').checked).toBe(false)
    expect(field('#dry').checked).toBe(true)
    expect(field('#diff').checked).toBe(true)
    expect(text($('#from-run-note'))).toBe(
      'Filled from your run 30 with what still applies. The task as it is now and your access now decide what runs, so this is not an exact replay. Nothing starts until you press Start.',
    )
    expect(posts(api)).toEqual([])
    await submit('#run-form')
    expect(posts(api)).toEqual([{ values: { reboot: false, window: 'noon', level: 'info' }, server_ids: [2], dry_run: true, show_diff: true, confirm_protected: false, use_last_commit: false }])
    expect(at.path).toBe('/projects/1/runs/77')

    // The latest run, named, fills the same as plain entry does, and its tick is never filled in.
    const again = runApi('admin')
    await mount('/projects/1/tasks/1/run?from_run=41', again)
    expect(($('#fill') as HTMLSelectElement).value).toBe('41')
    expect(picked()).toEqual(['web-1'])
    expect(field('#v-window').value).toBe('night')
    expect(field('#dry').checked).toBe(false)
    expect(field('#cf-ack').checked).toBe(false)
    expect(($('#run-btn') as HTMLButtonElement).disabled).toBe(true)
    expect(posts(again)).toEqual([])
  })

  const refused: [string, string][] = [
    ['?from_run=99', 'This form cannot be filled from run 99.'],
    ['?from_run=abc', 'This form cannot be filled from the run the link names.'],
    ['?from_run=0', 'This form cannot be filled from the run the link names.'],
    ['?from_run=30&from_run=41', 'This form cannot be filled from the run the link names.'],
    ['?from_run=30&from_run=30', 'This form cannot be filled from the run the link names.'],
    ['?from_run=30&server_id=2', 'The link names both a run and a server, so this form is filled from neither.'],
    // A repeated or unreadable server_id is as ambiguous as a repeated from_run: neither the first
    // server nor the latest run stands in for it.
    ['?server_id=2&server_id=1', 'The link names more than one server, so no server is picked from it.'],
    ['?server_id=2&server_id=2', 'The link names more than one server, so no server is picked from it.'],
    ['?server_id=abc', 'The link names a server this form cannot read, so no server is picked from it.'],
  ]
  for (const [query, first] of refused) {
    test(`a link it cannot use (${query}) fills the current defaults, no servers, no dry run, and says so`, async () => {
      const api = runApi('admin', pinned)
      await mount(`/projects/1/tasks/1/run${query}`, api)
      const note = text($('#from-run-note'))
      expect(note.startsWith(first)).toBe(true)
      expect(note).toContain('It shows the task’s current defaults and no servers.')
      expect(note).not.toMatch(/someone|another person|owner|belongs|started by/i)
      expect(($('#fill') as HTMLSelectElement).value).toBe('')
      expect(picked()).toEqual([])
      expect(field('#v-window').value).toBe('')
      expect(field('#v-reboot').checked).toBe(false)
      expect(($('#v-level') as HTMLSelectElement).value).toBe('info')
      expect(field('#dry').checked).toBe(false)
      expect(field('#diff').checked).toBe(false)
      expect(text($('.runform'))).not.toContain('Pre-selected from this task’s pinned server groups')
      expect($('#from-run-dropped')).toBeNull()
      expect(posts(api)).toEqual([])
    })
  }

  test('a refused link still lets the person fill from a run of their own by hand', async () => {
    await mount('/projects/1/tasks/1/run?from_run=99', runApi('admin', pinned))
    await setValue('#fill', '41')
    expect($('#from-run-note')).toBeNull()
    expect(picked()).toEqual(['web-1'])
    expect(field('#v-window').value).toBe('night')
  })

  test('plain entry still opens from the latest run, or from the pins when there is none', async () => {
    await mount('/projects/1/tasks/1/run', runApi('admin', pinned))
    expect($('#from-run-note')).toBeNull()
    expect(picked()).toEqual(['web-1'])
    await mount('/projects/1/tasks/1/run', runApi('admin', { ...pinned, 'GET /api/projects/1/tasks/1/recent-runs': { body: { runs: [] } } }))
    expect(picked()).toEqual(['web-2'])
    expect(text($('.runform'))).toContain('Pre-selected from this task’s pinned server groups')
  })

  test('takes only what still applies, and names what it left out without naming a server the person may not run on', async () => {
    const old: RecentRun = {
      run_id: 60,
      started_at: '2026-12-04T02:20:00Z',
      dry_run: false,
      show_diff: true,
      server_ids: [1, 2, 3],
      values: { window: 'late', level: 'trace' },
      dropped_servers: [{ id: 9, name: 'web-9' }],
      dropped_values: ['old_field'],
    }
    const api = runApi('operator', {
      'GET /api/projects/1/tasks/1/recent-runs': { body: { runs: [recent[0], old] } },
      'GET /api/projects/1/tasks/1/targets': {
        body: {
          ...targets,
          servers: [
            { id: 1, name: 'web-1', targeted: true, may_run: false },
            { id: 2, name: 'web-2', targeted: null },
            { id: 3, name: 'db-1', targeted: false },
          ],
        },
      },
    })
    await mount('/projects/1/tasks/1/run?from_run=60', api, 'operator')
    expect(picked()).toEqual(['web-2'])
    expect(field('#diff').checked).toBe(true)
    expect(field('#v-window').value).toBe('late')
    expect(($('#v-level') as HTMLSelectElement).value).toBe('info')
    expect(facts('.check-step')).toMatchObject({ Window: 'late, from your run 60', Level: 'info, the task’s default' })
    const dropped = text($('#from-run-dropped'))
    expect(dropped).toBe(
      'Not filled in from run 60: web-9, no longer offered; db-1, not targeted by the playbook now; 1 server you may not run on now; old_field, no longer on the form; trace for Level, no longer a choice.',
    )
    expect(dropped).not.toContain('web-1')
    expect(posts(api)).toEqual([])
  })
})

describe('the check names where each value comes from', () => {
  const busy = apiError(409, 'server_busy', 'web-2 is busy.')
  const values = (api: ReturnType<typeof runApi>) => api.calls.filter((c) => c.method === 'POST').map((c) => (c.body as { values: unknown }).values)

  test('a remembered value says which run it is from, and the current default beside it when they differ', async () => {
    const api = runApi('admin', { 'POST /api/projects/1/tasks/1/runs': busy })
    await mount('/projects/1/tasks/1/run', api)
    expect(facts('.check-step')).toMatchObject({
      'Restart if needed': 'Yes, from your run 41 (the task’s default is now No)',
      Window: 'night, from your run 41',
      Level: 'debug, from your run 41 (the task’s default is now info)',
    })
    // A value changed here says so; one cleared is left out and the current default applies.
    await setValue('#v-window', 'day')
    await setValue('#v-level', '')
    expect(facts('.check-step')).toMatchObject({
      'Restart if needed': 'Yes, from your run 41 (the task’s default is now No)',
      Window: 'day, edited here',
      Level: 'info, left empty: the task’s default applies',
    })
    await click($('#cf-ack'))
    await submit('#run-form')
    expect(values(api)).toEqual([{ reboot: true, window: 'day' }])

    // Another fill starts the sources again: nothing is still "edited here".
    await setValue('#fill', '30')
    expect(facts('.check-step')).toMatchObject({
      'Restart if needed': 'No, the task’s default',
      Window: 'noon, from your run 30',
      Level: 'info, the task’s default',
    })
    await setValue('#fill', '')
    await click($('input[data-server="2"]'))
    expect(facts('.check-step')).toMatchObject({
      'Restart if needed': 'No, the task’s default',
      Window: 'Not supplied',
      Level: 'info, the task’s default',
    })
  })

  test('a remembered value whose type no longer fits its field is left to the default and named, never sent', async () => {
    // The task's fields changed kind since run 50: count is a number now, verbose yes or no, note text.
    const scale = task(5, 'Scale app', {
      fields: [
        { variable: 'count', label: 'Count', kind: 'number', default: 5, choices: [], help: '', required: false },
        { variable: 'verbose', label: 'Verbose', kind: 'yes_no', default: true, choices: [], help: '', required: false },
        { variable: 'note', label: 'Note', kind: 'text', default: null, choices: [], help: '', required: false },
        { variable: 'size', label: 'Size', kind: 'number', default: 1, choices: [], help: '', required: false },
      ],
    })
    const api = runApi('admin', {
      'GET /api/projects/1/tasks/5': { body: scale },
      'GET /api/projects/1/tasks/5/targets': { body: { ...targets, notes: [] } },
      'GET /api/projects/1/tasks/5/recent-runs': {
        body: { runs: [{ run_id: 50, started_at: '2026-12-07T02:20:00Z', dry_run: false, show_diff: false, server_ids: [2], values: { count: 'many', verbose: 'yes', note: 7, size: 3 }, dropped_servers: [], dropped_values: [] }] },
      },
      'POST /api/projects/1/tasks/5/runs': busy,
    })
    await mount('/projects/1/tasks/5/run', api)
    expect(($('#v-count') as HTMLInputElement).value).toBe('5')
    expect(($('#v-verbose') as HTMLInputElement).checked).toBe(true)
    expect(($('#v-note') as HTMLInputElement).value).toBe('')
    expect(facts('.check-step')).toMatchObject({
      Count: '5, the task’s default',
      Verbose: 'Yes, the task’s default',
      Note: 'Not supplied',
      Size: '3, from your run 50 (the task’s default is now 1)',
    })
    expect(text($('#from-run-dropped'))).toBe(
      'Not filled in from run 50: many for Count, no longer fits the field; yes for Verbose, no longer fits the field; 7 for Note, no longer fits the field.',
    )
    expect($$('#fill option').map(text)[0]).not.toMatch(/many|yes|note=7/)
    await submit('#run-form')
    expect(values(api)).toEqual([{ count: 5, verbose: true, size: 3 }])
  })

  test('keeps no and zero, names a credential only, and never fills a credential from a past run', async () => {
    const scale = task(5, 'Scale app', {
      fields: [
        { variable: 'count', label: 'Count', kind: 'number', default: 5, choices: [], help: '', required: false },
        { variable: 'verbose', label: 'Verbose', kind: 'yes_no', default: true, choices: [], help: '', required: false },
        { variable: 'note', label: 'Note', kind: 'text', default: null, choices: [], help: '', required: false },
        { variable: 'token', label: 'Token', kind: 'credential', default: null, choices: [], help: '', required: false, credential_kind: 'secret', credential_id: 7 },
      ],
    })
    const cred = (id: number, name: string) => ({ id, project_id: 1, name, kind: 'secret', description: '', created_at: '', updated_at: '', used_by: [] })
    const api = runApi('admin', {
      'GET /api/projects/1/tasks/5': { body: scale },
      'GET /api/projects/1/tasks/5/targets': { body: { ...targets, notes: [] } },
      'GET /api/projects/1/tasks/5/recent-runs': {
        body: { runs: [{ run_id: 50, started_at: '2026-12-07T02:20:00Z', dry_run: false, show_diff: false, server_ids: [2], values: { count: 0, verbose: false, token: 8 }, dropped_servers: [], dropped_values: [] }] },
      },
      'GET /api/projects/1/credentials': { body: { items: [cred(7, 'deploy-token'), cred(8, 'old-token')] } },
      'POST /api/projects/1/tasks/5/runs': busy,
    })
    await mount('/projects/1/tasks/5/run', api)
    expect(($('#v-token') as HTMLSelectElement).value).toBe('7')
    expect(facts('.check-step')).toMatchObject({
      Count: '0, from your run 50 (the task’s default is now 5)',
      Verbose: 'No, from your run 50 (the task’s default is now Yes)',
      Note: 'Not supplied',
      Token: 'deploy-token',
    })
    expect(text($('.check-step'))).not.toContain('old-token')
    await submit('#run-form')
    await setValue('#v-count', '')
    expect(facts('.check-step').Count).toBe('5, left empty: the task’s default applies')
    await submit('#run-form')
    expect(values(api)).toEqual([
      { count: 0, verbose: false, token: 7 },
      { verbose: false, token: 7 },
    ])
  })
})

describe('a run that needs a second person', () => {
  test('while stopped only the approval request can be submitted', async () => {
    const api = runApi('operator', {
      'GET /api/projects/1': { body: { id: 1, name: 'Platform', role: 'operator', emergency_stop: stop } },
      'GET /api/projects/1/environments': { body: { environments: [env, twoPerson] } },
      'GET /api/projects/1/approvals': { body: { approvals: [] } },
      'POST /api/projects/1/tasks/2/runs': sent(),
    })
    await mount('/projects/1/tasks/2/run', api, 'operator')
    await click($('input[data-server="1"]'))
    await click($('#cf-ack'))
    expect(($('#run-btn') as HTMLButtonElement).disabled).toBe(false)
    await submit('#run-form')
    expect(at.path).toBe('/projects/1/approvals/12/sent')
  })
  test('a real run of a report on a two-person server asks for the unticked tick, then sends it and opens the request', async () => {
    // The server's own environment says only protected; the project's environments say two people (by id).
    const api = runApi('operator', {
      'GET /api/projects/1/environments': { body: { environments: [env, { ...prod, require_approval: true }] } },
      'GET /api/projects/1/approvals?status=pending': { body: { approvals: [] } },
      'POST /api/projects/1/tasks/2/runs': apiError(409, 'approval_required', 'A second person has to approve this run. Request #12 is waiting for them.', {
        approval_id: 12,
        environments: ['Production'],
      }),
    })
    await mount('/projects/1/tasks/2/run', api, 'operator')
    await click($('input[data-server="1"]'))
    const ack = $('#cf-ack') as HTMLInputElement | null
    expect(ack).not.toBeNull()
    expect(ack!.checked).toBe(false)
    expect(($('#run-btn') as HTMLButtonElement).disabled).toBe(true)
    await click(ack)
    expect(($('#run-btn') as HTMLButtonElement).disabled).toBe(false)
    await submit('#run-form')
    expect(api.calls.filter((c) => c.method === 'POST').map((c) => c.body)).toEqual([
      { values: {}, server_ids: [1], dry_run: false, show_diff: false, confirm_protected: true, use_last_commit: false },
    ])
    expect(at.path).toBe('/projects/1/approvals/12/sent')
  })

  const twoPerson = { ...prod, require_approval: true }
  const restart = task(3, 'Restart app')
  const sent = (approvalId = 12, more: Record<string, unknown> = {}) =>
    apiError(409, 'approval_required', `A second person has to approve this run. Request #${approvalId} is waiting for them.`, {
      approval_id: approvalId,
      environments: ['Production'],
      ...more,
    })
  const policyApi = (environments: unknown, more: Record<string, Answer> = {}) =>
    runApi('operator', {
      'GET /api/projects/1/tasks/3': { body: restart },
      'GET /api/projects/1/tasks/3/recent-runs': { body: { runs: [] } },
      'GET /api/projects/1/tasks/3/targets': { body: { ...targets, notes: [] } },
      'GET /api/projects/1/environments': typeof environments === 'function' ? (environments as Answer) : { body: { environments } },
      'GET /api/projects/1/approvals?status=pending': { body: { approvals: [] } },
      ...more,
    })
  const posts = (api: ReturnType<typeof runApi>) => api.calls.filter((c) => c.method === 'POST').map((c) => c.body)
  const startBtn = () => $('#run-btn') as HTMLButtonElement
  const ack = () => $('#cf-ack') as HTMLInputElement | null

  // Each policy × dry or real × a report or a task that changes servers.
  const cases = (['ordinary', 'protected', 'two-person'] as const).flatMap((kind) =>
    [false, true].flatMap((dry) => [false, true].map((changes) => ({ kind, dry, changes }))),
  )
  for (const { kind, dry, changes } of cases) {
    const tick = !dry && (kind === 'two-person' || (kind === 'protected' && changes))
    const asks = kind === 'two-person'
    test(`${kind} environment, ${dry ? 'dry' : 'real'} run, task that ${changes ? 'changes servers' : 'only reads'}`, async () => {
      const serverId = kind === 'ordinary' ? 2 : 1
      const api = policyApi([env, kind === 'two-person' ? twoPerson : prod], {
        [`POST /api/projects/1/tasks/${changes ? 3 : 2}/runs`]: asks ? sent(12, dry ? { dry_run: true } : {}) : { status: 202, body: runDetail(77, { status: 'running' }) },
      })
      await mount(`/projects/1/tasks/${changes ? 3 : 2}/run`, api, 'operator')
      await click($(`input[data-server="${serverId}"]`))
      if (dry) await click($('#dry'))
      expect(text($('.check-step'))).toContain(changes ? 'This changes the servers below.' : 'This only reads from the servers below.')
      expect(ack() !== null).toBe(tick)
      expect($('#cf-approval') !== null).toBe(asks)
      if (asks) {
        const note = text($('#cf-approval'))
        expect(note).toContain('second person')
        expect(note).toContain(dry ? 'the preview runs only after they approve it' : 'nothing runs until they approve it')
        expect(note).not.toMatch(/\b(ran|started|has run)\b/)
        if (!changes) expect(text($('.check-step'))).not.toContain('will be changed')
        expect(text(startBtn())).toBe(dry ? 'Ask for a dry run on 1 server' : 'Ask to start on 1 server')
      } else {
        expect(text($('.check-step'))).not.toContain('second person')
        expect(text(startBtn())).toBe(`${dry ? 'Dry run' : 'Start'} on 1 server`)
      }
      if (tick) {
        expect(ack()!.checked).toBe(false)
        expect(startBtn().disabled).toBe(true)
        // The form's own submit (Enter) is held too, not only the button.
        await submit('#run-form')
        expect(posts(api)).toEqual([])
        await click(ack())
      }
      expect(startBtn().disabled).toBe(false)
      await submit('#run-form')
      expect(posts(api)).toEqual([{ values: {}, server_ids: [serverId], dry_run: dry, show_diff: false, confirm_protected: tick, use_last_commit: false }])
      expect(at.path).toBe(asks ? '/projects/1/approvals/12/sent' : '/projects/1/runs/77')
    })
  }

  test('a mixed pick asks once for the two-person server, names it in plain words, and sends every server', async () => {
    const api = policyApi([env, twoPerson], { 'POST /api/projects/1/tasks/2/runs': sent() })
    await mount('/projects/1/tasks/2/run', api, 'operator')
    await click($('#pick-all'))
    expect(text(ack()!.closest('label'))).toBe('I checked the list. 1 server is in Production, where a second person approves every run.')
    expect(text($('#cf-approval'))).toBe(
      'Every run in Production, even one that only reads, needs a second person’s approval. Asking sends them a request; nothing runs until they approve it.',
    )
    expect(startBtn().disabled).toBe(true)
    await click(ack())
    await submit('#run-form')
    expect(posts(api)).toEqual([{ values: {}, server_ids: [1, 2], dry_run: false, show_diff: false, confirm_protected: true, use_last_commit: false }])
    expect(at.path).toBe('/projects/1/approvals/12/sent')
  })

  test('a mixed pick of a changing task names the protected change in the tick', async () => {
    const api = policyApi([env, twoPerson])
    await mount('/projects/1/tasks/3/run', api, 'operator')
    await click($('#pick-all'))
    expect(text(ack()!.closest('label'))).toBe('I checked the list. 1 server in a protected environment will be changed.')
    expect(text($('#cf-approval'))).toContain('Every run in Production needs a second person’s approval.')
  })

  test('when the policy cannot be read, a protected pick waits, says nothing about approval, and offers to try again', async () => {
    let n = 0
    const api = policyApi(() => (++n === 1 ? apiError(500, 'internal', 'Something went wrong.') : { body: { environments: [env, twoPerson] } }), {
      'POST /api/projects/1/tasks/2/runs': sent(),
    })
    await mount('/projects/1/tasks/2/run', api, 'operator')
    // An ordinary server needs no policy.
    await click($('input[data-server="2"]'))
    expect($('#policy-failed')).toBeNull()
    expect(startBtn().disabled).toBe(false)
    await click($('input[data-server="2"]'))
    await click($('input[data-server="1"]'))
    expect(text($('#policy-failed'))).toContain('could not check whether a second person must approve runs in Production')
    expect(ack()).toBeNull()
    expect($('#cf-approval')).toBeNull()
    expect(startBtn().disabled).toBe(true)
    await submit('#run-form')
    expect(posts(api)).toEqual([])
    await click($('#policy-retry'))
    expect($('#policy-failed')).toBeNull()
    expect(ack()!.checked).toBe(false)
    expect(startBtn().disabled).toBe(true)
    await click(ack())
    await submit('#run-form')
    expect(posts(api)).toEqual([{ values: {}, server_ids: [1], dry_run: false, show_diff: false, confirm_protected: true, use_last_commit: false }])
  })

  test('when the policy comes back without the picked environment, Start waits and offers to read it again', async () => {
    let n = 0
    // The first answer is a success that lacks Production (id 2); the second is whole.
    const api = policyApi(() => ({ body: { environments: ++n === 1 ? [env] : [env, twoPerson] } }), {
      'POST /api/projects/1/tasks/2/runs': sent(),
    })
    await mount('/projects/1/tasks/2/run', api, 'operator')
    await click($('input[data-server="1"]'))
    expect(text($('#policy-failed'))).toContain('could not check whether a second person must approve runs in Production')
    expect($('#cf-approval')).toBeNull()
    expect(startBtn().disabled).toBe(true)
    await submit('#run-form')
    expect(posts(api)).toEqual([])
    await click($('#policy-retry'))
    expect(n).toBe(2)
    expect($('#policy-failed')).toBeNull()
    expect(text($('#cf-approval'))).toContain('second person')
    expect(ack()!.checked).toBe(false)
    expect(startBtn().disabled).toBe(true)
    await submit('#run-form')
    expect(posts(api)).toEqual([])
    await click(ack())
    await submit('#run-form')
    expect(posts(api)).toEqual([{ values: {}, server_ids: [1], dry_run: false, show_diff: false, confirm_protected: true, use_last_commit: false }])
  })

  test('a tick given while the policy loads does not confirm a second person it did not know of', async () => {
    let release = () => {}
    const held = new Promise<void>((r) => (release = r))
    const api = policyApi([env, twoPerson], { 'POST /api/projects/1/tasks/3/runs': sent() })
    const get = api.client.get
    const client = { ...api.client, get: <T,>(path: string, o?: Parameters<typeof get>[1]) => (path.endsWith('/environments') ? held.then(() => get<T>(path, o)) : get<T>(path, o)) }
    await mount('/projects/1/tasks/3/run', { ...api, client }, 'operator')
    await click($('input[data-server="1"]'))
    const early = ack()
    if (early) await click(early)
    expect(startBtn().disabled).toBe(true)
    await submit('#run-form')
    expect(posts(api)).toEqual([])
    await act(async () => release())
    await settle()
    expect(text($('#cf-approval'))).toContain('second person')
    expect(ack()!.checked).toBe(false)
    expect(startBtn().disabled).toBe(true)
    await submit('#run-form')
    expect(posts(api)).toEqual([])
  })

  test('the tick is cleared when the pick, the dry run or the filled-in run changes', async () => {
    const api = policyApi([env, twoPerson])
    await mount('/projects/1/tasks/2/run', api, 'operator')
    await click($('input[data-server="1"]'))
    await click(ack())
    expect(startBtn().disabled).toBe(false)
    await click($('input[data-server="1"]'))
    expect(ack()).toBeNull()
    await click($('input[data-server="1"]'))
    expect(ack()!.checked).toBe(false)
    expect(startBtn().disabled).toBe(true)
    await click(ack())
    await click($('#dry'))
    expect(ack()).toBeNull()
    expect(text(startBtn())).toBe('Ask for a dry run on 1 server')
    await click($('#dry'))
    expect(ack()!.checked).toBe(false)
    expect(startBtn().disabled).toBe(true)

    await mount('/projects/1/tasks/1/run', policyApi([env, twoPerson]), 'operator')
    await click(ack())
    await setValue('#fill', '30')
    expect(ack()).toBeNull()
    await setValue('#fill', '41')
    expect(ack()!.checked).toBe(false)
    expect(startBtn().disabled).toBe(true)
  })

  test('names a request this person already had waiting', async () => {
    const api = policyApi([env, twoPerson], {
      'GET /api/projects/1/approvals?status=pending': { body: { approvals: [{ id: 12, status: 'pending', may_decide: false }] } },
      'POST /api/projects/1/tasks/2/runs': sent(),
    })
    await mount('/projects/1/tasks/2/run', api, 'operator')
    await click($('input[data-server="1"]'))
    await click(ack())
    await submit('#run-form')
    expect(at.path).toBe('/projects/1/approvals/12/sent/again')
  })

  test('a refusal for a policy changed since the page opened reads the policy again and sends nothing by itself', async () => {
    let reads = 0
    let n = 0
    const api = policyApi(() => ({ body: { environments: ++reads === 1 ? [env, prod] : [env, twoPerson] } }), {
      'POST /api/projects/1/tasks/2/runs': () =>
        ++n === 1
          ? apiError(422, 'confirmation_needed', 'This run would change servers in the protected environment Production. Check the servers, then start the run again with confirm_protected set to true.', {
              environments: ['Production'],
            })
          : sent(),
    })
    await mount('/projects/1/tasks/2/run', api, 'operator')
    await click($('input[data-server="1"]'))
    expect(ack()).toBeNull()
    await submit('#run-form')
    expect(text($('.problem'))).toContain('Check the servers')
    await settle()
    expect(reads).toBe(2)
    expect(posts(api).length).toBe(1)
    expect(ack()!.checked).toBe(false)
    expect(startBtn().disabled).toBe(true)
    await click(ack())
    await submit('#run-form')
    expect(posts(api)[1]).toEqual({ values: {}, server_ids: [1], dry_run: false, show_diff: false, confirm_protected: true, use_last_commit: false })
    expect(at.path).toBe('/projects/1/approvals/12/sent')
  })
})

describe('the custom run', () => {
  const path = `/projects/1/repositories/1/run?playbook=${encodeURIComponent('playbooks/deploy.yml')}`

  test('checks the arguments as the contract does', () => {
    expect(readArguments('')).toEqual({ value: {} })
    expect(readArguments('{"release": "1"}')).toEqual({ value: { release: '1' } })
    expect('error' in readArguments('[1]')).toBe(true)
    expect('error' in readArguments('{"ansible_user": "root"}')).toBe(true)
    expect('error' in readArguments('{nope')).toBe(true)
  })

  test('sends arguments, steps and the time limit, and shows mangest’s refusal in its words', async () => {
    let n = 0
    const api = runApi('operator', {
      'POST /api/projects/1/runs': () =>
        ++n === 1 ? apiError(403, 'kept_for_groups', 'Every task on this playbook is kept for groups you are not in.') : { status: 202, body: runDetail(80, { task_id: null, task_name: '' }) },
    })
    await mount(path, api, 'operator')
    expect(text($('h1'))).toBe('Custom run: playbooks/deploy.yml')
    await setValue('#o-args', '{"ansible_user": "root"}')
    expect(text($('#o-args-e'))).toContain('kept for mangest')
    await setValue('#o-args', '{"release": "2026.12.1"}')
    await setValue('#o-only', 'deploy, restart')
    await setValue('#o-limit', '3600')
    await click($('input[data-server="2"]'))
    expect(text($('.check-step'))).toContain('release')
    await submit('#run-form')
    expect(text($('.problem'))).toBe('Every task on this playbook is kept for groups you are not in.')
    await submit('#run-form')
    expect(api.calls.find((c) => c.method === 'POST')!.body).toEqual({
      repository_id: 1,
      playbook: 'playbooks/deploy.yml',
      arguments: { release: '2026.12.1' },
      tags: ['deploy', 'restart'],
      skip_tags: [],
      timeout_seconds: 3600,
      server_ids: [2],
      dry_run: false,
      show_diff: false,
      confirm_protected: false,
      use_last_commit: false,
    })
    expect(at.path).toBe('/projects/1/runs/80')
  })

  test('shows a refused dry run in plain words: a dry run needs a second person too (D11)', async () => {
    const words =
      "Every run on servers in Production needs a second person's approval, a dry run too, and a playbook run on its own cannot be approved. Save the playbook as a task and run the task."
    const api = runApi('operator', {
      'POST /api/projects/1/runs': apiError(409, 'approval_required', words, {
        approval_id: null,
        environments: ['Production'],
        dry_run: true,
      }),
    })
    await mount(path, api, 'operator')
    await click($('input[data-server="2"]'))
    await click($('#dry'))
    await submit('#run-form')
    expect(text($('.problem'))).toBe(words)
    expect($('details.found')).toBeNull()
  })

  test('never says it makes a request: it reads no approval policy and keeps its own tick and Start', async () => {
    const api = runApi('operator', {
      'GET /api/projects/1/environments': { body: { environments: [env, { ...prod, require_approval: true }] } },
    })
    await mount(path, api, 'operator')
    await click($('input[data-server="1"]'))
    expect(text($('#cf-ack')!.closest('label'))).toBe('I checked the list. 1 server in a protected environment will be changed.')
    expect($('#cf-approval')).toBeNull()
    expect(text($('.check-step'))).not.toContain('second person')
    expect(text($('#run-btn'))).toBe('Start on 1 server')
    await click($('#dry'))
    expect($('#cf-ack')).toBeNull()
    expect(text($('#run-btn'))).toBe('Dry run on 1 server')
    expect(api.calls.some((c) => c.path.startsWith('/api/projects/1/environments'))).toBe(false)
  })

  test('is not offered to a viewer', async () => {
    await mount(path, runApi('viewer'), 'viewer')
    expect($('#run-form')).toBeNull()
    expect(text($('.empty'))).toContain('not start a custom run')
  })
})

describe('a run', () => {
  test('shows each server’s result, the files to download and the output', async () => {
    const api = runApi('admin', {
      'GET /api/projects/1/runs/77': { body: runDetail(77) },
      'GET /api/projects/1/runs/77/output': { body: undefined },
      'GET /api/projects/1/runs/77/artifacts': { body: { artifacts: [{ path: 'web-1/report.txt', size: 2048, modified_at: '' }] } },
    })
    await mount('/projects/1/runs/77', api)
    expect(text($('#run-status'))).toBe('Succeeded')
    expect($$('[data-result]').map(text)).toEqual(['web-1Changed', 'web-2Could not be reached'])
    expect(byText('a', 'web-1/report.txt')!.getAttribute('href')).toBe('/api/projects/1/runs/77/artifacts/web-1/report.txt')
    // Run #8: one compact grid of pairs under conventional headings.
    expect(text($('.run-meta'))).toContain('Patch servers, version 3')
    expect(facts('.card')).toMatchObject({ 'Started by': 'Rina Halim', Duration: '9 s', Timeout: '30 minutes', Mode: 'Real run' })
    expect($$('.run-detail h2').map(text)).toEqual(['Servers 2', 'Files', 'Terminal output', 'Run details'])
    expect($$('dl.run-meta dt').map(text)).not.toContain('Took')
    // "Run again" only opens a form filled from this run; nothing starts from this page.
    expect(byText('a', 'Open a form from this run')).toBeNull()
    const again = byText('a', 'Run again')!
    expect(again.getAttribute('href')).toBe('/projects/1/tasks/1/run?from_run=77')
    expect(again.getAttribute('title')).toBe('Opens the run form filled from this run. Nothing starts until you press Start.')
    expect(api.calls.filter((c) => c.method === 'POST')).toEqual([])
    expect(byText('button', 'Cancel run')).toBeNull()
  })

  test('to a viewer who may not see its results, keeps the status and asks for no output or files', async () => {
    const api = runApi('viewer', {
      'GET /api/projects/1/runs/77': { body: runDetail(77, { started_by_user_id: 2, may_see_results: false }) },
    })
    await mount('/projects/1/runs/77', api, 'viewer')
    expect(text($('#run-status'))).toBe('Succeeded')
    expect($$('[data-result]').length).toBe(2)
    expect($('#out')).toBeNull()
    expect(text($('#out-hidden'))).toContain('can see this run’s status, but not its output or files')
    expect(byText('a', 'web-1/report.txt')).toBeNull()
    expect(api.calls.map((c) => c.path).filter((p) => /\/(output|artifacts)/.test(p))).toEqual([])
  })

  test('someone else’s run links to the task’s form with nothing from the run, and a custom run to none', async () => {
    const answers = (more: Partial<RunDetail>) => ({
      'GET /api/projects/1/runs/77': { body: runDetail(77, more) },
      'GET /api/projects/1/runs/77/output': { body: undefined },
      'GET /api/projects/1/runs/77/artifacts': { body: { artifacts: [] } },
    })
    await mount('/projects/1/runs/77', runApi('admin', answers({ started_by: 'Putu Arta', started_by_user_id: 2 })))
    const again = byText('a', 'Run again')!
    expect(again.getAttribute('href')).toBe('/projects/1/tasks/1/run')
    expect(again.getAttribute('title')).toBe('Opens the task’s run form. Nothing starts until you press Start.')
    await mount('/projects/1/runs/77', runApi('admin', answers({ task_id: null, task_name: '', task_version: null })))
    expect($$('.title-row a').length).toBe(0)
  })

  test('a task run’s parameters say the defaults are filled in; a custom run’s are as sent', async () => {
    const answers = (more: Partial<RunDetail>) => ({
      'GET /api/projects/1/runs/77': { body: runDetail(77, more) },
      'GET /api/projects/1/runs/77/output': { body: undefined },
      'GET /api/projects/1/runs/77/artifacts': { body: { artifacts: [] } },
    })
    await mount('/projects/1/runs/77', runApi('admin', answers({})))
    expect(facts('.card')).toMatchObject({ Parameters: 'window=night includes task defaults' })
    // Parameters spans the grid, its values beside the label rather than pushed to the far edge.
    expect(text($('dl.run-meta > .wide:last-child dt'))).toBe('Parameters')
    await mount('/projects/1/runs/77', runApi('admin', answers({ task_id: null, task_name: '', task_version: null, dry_run: true })))
    expect(facts('.card')).toMatchObject({ Parameters: 'window=night as sent', Mode: 'Dry run' })
  })

  describe('its evidence', () => {
    const rina = { user_id: 1, name: 'Rina Halim' }
    const putu = { user_id: 2, name: 'Putu Arta' }
    const manifest = (more: Partial<RunManifest> = {}): RunManifest => ({
      v: 1,
      mangest_version: '0.7.0',
      trigger: { kind: 'approval', by: putu, schedule: null },
      runs_as: rina,
      approval: {
        id: 12,
        kind: 'run',
        role: 'request',
        requested_by: rina,
        requested_at: '2026-12-07T02:10:00Z',
        approved_by: putu,
        approved_at: '2026-12-07T02:19:00Z',
        independent: true,
        fallback: null,
      },
      revision: {
        bound: true,
        source: 'approved_snapshot',
        repository_id: 1,
        commit: targets.commit,
        playbook: 'playbooks/t1.yml',
        task: { id: 1, name: 'Patch servers', version: 3 },
        revision_role: 'approved',
        inventory: null,
      },
      inputs: {
        values: [
          { name: 'api_token', credential: { id: 7, name: 'deploy-token', kind: 'secret', value_version: 2 } },
          { name: 'window', credential: null },
        ],
        dry_run: false,
        show_diff: false,
        tags: [],
        skip_tags: [],
        timeout_seconds: 1800,
        confirmed_protected: true,
      },
      servers: [
        {
          id: 1,
          name: 'web-1',
          environment: 'Production',
          protected: true,
          connection: 'ssh',
          address: '192.0.2.1',
          port: 22,
          user: 'deploy',
          key_file: 'set',
          become: true,
          groups: ['web'],
          from_file: null,
          ssh_credential: null,
          become_credential: null,
          host_key: { state: 'confirmed', fingerprint: 'SHA256:abc' },
        },
      ],
      ...more,
    })
    const execution: RunExecution = {
      v: 1,
      at: '2026-12-07T02:20:01Z',
      versions: { ansible_core: '2.18.1', python: '3.13.1', jinja: '3.1.5' },
      config: 'repository',
      inventory: 'mangest',
      environment_passed: ['HOME', 'PATH'],
      settings_by_mangest: ['ANSIBLE_HOST_KEY_CHECKING'],
      isolation: { sandbox: 'none', os_user: 'mangest', network: 'not_restricted', note: 'No sandbox: Ansible ran as mangest’s own OS user.', detail: '' },
    }
    const limits = {
      not_recorded: ['The servers’ own state before and after the run.'],
      reproducible: 'partial' as const,
      reproduction: 'Not an exact replay.',
      isolation: 'No sandbox: Ansible ran as mangest’s own OS user.',
      note: '',
    }
    const evidence = (more: Partial<RunEvidence> = {}): RunEvidence => ({
      run_id: 77,
      recorded: true,
      manifest: manifest(),
      execution,
      handed_at: '2026-12-07T02:20:01Z',
      limits,
      ...more,
    })
    const answers = (ev: Answer) => ({
      'GET /api/projects/1/runs/77': { body: runDetail(77) },
      'GET /api/projects/1/runs/77/output': { body: undefined },
      'GET /api/projects/1/runs/77/artifacts': { body: { artifacts: [] } },
      'GET /api/projects/1/runs/77/evidence': ev,
    })

    test('names who started it, whom it ran as, who asked and approved, what ran, and claims no isolation', async () => {
      await mount('/projects/1/runs/77', runApi('admin', answers({ body: evidence() })))
      const f = facts('#evidence')
      expect(f).toMatchObject({
        Trigger: 'Approval: request 12',
        'Started by': 'Putu Arta',
        'Ran as': 'Rina Halim',
        'Approved by': expect.stringContaining('Putu Arta, a second person') as unknown as string,
        Source: expect.stringContaining('Approved snapshot · 9f2c1e7a') as unknown as string,
        'Input names': 'api_token: credential deploy-token, value version 2; window',
        Runtime: 'Ansible Core 2.18.1 · Python 3.13.1 · Jinja 3.1.5',
        Configuration: 'Repository ansible.cfg',
      })
      expect(f['Requested by']).toContain('Rina Halim')
      expect(f.Servers).toContain('web-1 in Production: ssh to 192.0.2.1:22 as deploy, key file set, become, host key confirmed')
      expect(text($('#evidence-isolation'))).toContain('No sandbox')
      expect(text($('#evidence'))).toContain('The servers’ own state before and after the run.')
      expect(text($('#evidence'))).toContain('Not an exact replay.')
      // A self-review is never called a second person's.
      const self = manifest()
      self.approval = { ...self.approval!, approved_by: rina, independent: false }
      await mount('/projects/1/runs/77', runApi('admin', answers({ body: evidence({ manifest: self }) })))
      expect(facts('#evidence')['Approved by']).toContain('Rina Halim, a self-review, not a second person')
    })

    test('a schedule’s fallback start says what it stands in for, and never that the servers were rolled back', async () => {
      const m = manifest({
        trigger: { kind: 'schedule', by: null, schedule: { id: 4, name: 'Nightly' } },
        revision: { ...manifest().revision, revision_role: 'fallback' },
      })
      m.approval = { ...m.approval!, kind: 'schedule', fallback: { instead_of_approval_id: 15, after_run_id: 76, note: 'Running the previous revision does not undo what the failed run changed on the servers.' } }
      await mount('/projects/1/runs/77', runApi('admin', answers({ body: evidence({ manifest: m }) })))
      const f = facts('#evidence')
      expect(f['Started by']).toBe('mangest')
      expect(f.Trigger).toBe('Schedule: Nightly')
      expect(f.Fallback).toContain('instead of request 15, after run 76')
      expect(f.Fallback).toContain('does not undo')
      expect(byText('#evidence a', 'run 76')!.getAttribute('href')).toBe('/projects/1/runs/76')
      expect(text($('#evidence'))).not.toMatch(/rolled back|restored/i)
    })

    test('says when nothing reached Ansible, when a run predates evidence, and when it cannot be read', async () => {
      await mount('/projects/1/runs/77', runApi('admin', answers({ body: evidence({ execution: null, handed_at: null }) })))
      expect(facts('#evidence').Runtime).toBe('Not started.')
      await mount('/projects/1/runs/77', runApi('admin', answers({ body: evidence({ recorded: false, manifest: null, execution: null, limits: { ...limits, note: 'This run started before mangest recorded evidence.' } }) })))
      expect(text($('#evidence'))).toContain('This run started before mangest recorded evidence.')
      expect(facts('#evidence')['Started by']).toBeUndefined()
      await mount('/projects/1/runs/77', runApi('admin', answers(apiError(500, 'internal_error', 'broken'))))
      expect(text($('#evidence'))).toContain('mangest could not read this run’s evidence.')
      expect(text($('#run-status'))).toBe('Succeeded')
    })
  })

  test('follows a running run until it ends, and its starter may cancel it', async () => {
    let n = 0
    const api = runApi('viewer', {
      'GET /api/projects/1/runs/79': () => ({ body: ++n < 3 ? runDetail(79, { status: 'running', results: [], finished_at: null, message: '' }) : runDetail(79) }),
      'GET /api/projects/1/runs/79/output': () => ({ body: undefined }),
      'GET /api/projects/1/runs/79/artifacts': { body: { artifacts: [] } },
      'POST /api/projects/1/runs/79/cancel': { status: 202, body: runDetail(79, { status: 'cancelled' }) },
    })
    await mount('/projects/1/runs/79', api, 'viewer')
    expect(text($('#run-status'))).toBe('Running')
    expect(byText('button', 'Cancel run')).not.toBeNull()
    for (let i = 0; i < 30 && text($('#run-status')) === 'Running'; i++) {
      await new Promise((r) => setTimeout(r, 100))
      await settle()
    }
    expect(text($('#run-status'))).toBe('Succeeded')
    expect(byText('button', 'Cancel run')).toBeNull()
  })
})

describe('a run’s live output', () => {
  test('comes from the event stream while the run goes on, not the whole text each second', async () => {
    type Listener = (e: { data: string }) => void
    class FakeEventSource {
      static last: FakeEventSource | null = null
      static CLOSED = 2
      url: string
      closed = false
      onerror: (() => void) | null = null
      listeners: Record<string, Listener[]> = {}
      constructor(url: string) {
        this.url = url
        FakeEventSource.last = this
      }
      addEventListener(type: string, f: Listener) {
        ;(this.listeners[type] ??= []).push(f)
      }
      close() {
        this.closed = true
      }
      emit(type: string, data: unknown) {
        for (const f of this.listeners[type] ?? []) f({ data: JSON.stringify(data) })
      }
    }
    const g = globalThis as { EventSource?: unknown }
    const before = g.EventSource
    g.EventSource = FakeEventSource
    try {
      const api = runApi('admin', {
        'GET /api/projects/1/runs/81': { body: runDetail(81, { status: 'running', results: [], finished_at: null, message: '' }) },
        'GET /api/projects/1/runs/81/output': { body: undefined },
        'GET /api/projects/1/runs/81/artifacts': { body: { artifacts: [] } },
      })
      await mount('/projects/1/runs/81', api)
      expect(FakeEventSource.last?.url).toBe('/api/projects/1/runs/81/output')
      await act(async () => {
        FakeEventSource.last!.emit('line', { n: 1, text: 'PLAY [Patch] ****' })
        FakeEventSource.last!.emit('line', { n: 2, text: 'ok: [web-1]' })
      })
      await settle()
      expect($('#out')!.textContent).toBe('PLAY [Patch] ****\nok: [web-1]')
      await new Promise((r) => setTimeout(r, 1300))
      await settle()
      const texts = api.calls.filter((c) => c.path.startsWith('/api/projects/1/runs/81/output')).length
      expect(texts).toBe(1)
      expect(api.calls.filter((c) => c.path === '/api/projects/1/runs/81').length).toBeGreaterThan(1)
    } finally {
      g.EventSource = before
    }
  })
})

describe('a run refused for a host key', () => {
  const sentence = 'The host key of web-1 is not confirmed, so nothing ran. Confirm the key on the Servers page, then start the run again.'
  const refusal = apiError(409, 'host_key_untrusted', sentence, { servers: [{ id: 1, name: 'web-1' }, { id: 3, name: 'db-1' }] })
  const links = () => $$('.refused .hk-links a').map((a) => [text(a), a.getAttribute('href')])

  test('on a task’s run page says that nothing ran and why, and an admin gets a link to each named server’s dialog', async () => {
    await mount('/projects/1/tasks/2/run', runApi('admin', { 'POST /api/projects/1/tasks/2/runs': refusal }))
    await click($('input[data-server="2"]'))
    await submit('#run-form')
    expect($('.problem')).toBeNull()
    expect(text($('.refused p'))).toBe('Nothing ran. The host keys of web-1 and db-1 are not confirmed, so mangest stopped before it started. Confirm the key, then start the run again.')
    expect(links()).toEqual([
      ['Review the key of web-1', '/projects/1/servers/1/host-key'],
      ['Review the key of db-1', '/projects/1/servers/3/host-key'],
    ])
    await click($('.refused .hk-links a'))
    expect(at.path).toBe('/projects/1/servers/1/host-key')
  })

  test('an operator is told who reviews the key, with no link', async () => {
    await mount('/projects/1/tasks/2/run', runApi('operator', { 'POST /api/projects/1/tasks/2/runs': refusal }), 'operator')
    await click($('input[data-server="2"]'))
    await submit('#run-form')
    expect($$('.refused p').map(text)[1]).toBe('A project admin reviews the key on the Servers page.')
    expect(links()).toEqual([])
  })

  test('on the custom run page does the same, and names the git host when the repository was refused', async () => {
    const path = `/projects/1/repositories/1/run?playbook=${encodeURIComponent('playbooks/deploy.yml')}`
    const gitSentence = 'The host key of the git host git.example is not confirmed, so mangest did not reach the repository. Confirm the key in the repository’s settings, then try again.'
    const git = apiError(409, 'host_key_untrusted', gitSentence, {
      servers: [],
      git_host: { host: 'git.example', port: 22 },
      repository: { id: 1, name: 'ops-playbooks' },
    })
    let n = 0
    await mount(path, runApi('admin', { 'POST /api/projects/1/runs': () => (++n === 1 ? refusal : git) }))
    await click($('input[data-server="2"]'))
    await submit('#run-form')
    expect(links()).toEqual([
      ['Review the key of web-1', '/projects/1/servers/1/host-key'],
      ['Review the key of db-1', '/projects/1/servers/3/host-key'],
    ])
    await submit('#run-form')
    expect(text($('.refused p'))).toBe(`Nothing ran. ${gitSentence}`)
    expect(links()).toEqual([['Review the key of git.example', '/projects/1/repositories/1/host-key']])
  })

  test('shows no links for another refusal', async () => {
    await mount('/projects/1/tasks/2/run', runApi('operator', { 'POST /api/projects/1/tasks/2/runs': apiError(409, 'server_busy', 'web-2 is busy.') }), 'operator')
    await click($('input[data-server="2"]'))
    await submit('#run-form')
    expect(text($('.problem'))).toBe('web-2 is busy.')
    expect($('.refused')).toBeNull()
  })
})

describe('a run refused for a changed host key', () => {
  test('says the sentence and links to the dialog', async () => {
    const sentence = 'The host key of web-1 changed, so nothing ran. Look at the new key on the Servers page, then start the run again.'
    const refusal = apiError(409, 'host_key_changed', sentence, { servers: [{ id: 1, name: 'web-1' }] })
    await mount('/projects/1/tasks/2/run', runApi('admin', { 'POST /api/projects/1/tasks/2/runs': refusal }))
    await click($('input[data-server="2"]'))
    await submit('#run-form')
    expect(text($('.refused p'))).toBe('Nothing ran. The host key of web-1 changed, so mangest stopped before it started. Review the new key, then start the run again.')
    expect($$('.refused .hk-links a').map((a) => [text(a), a.getAttribute('href')])).toEqual([['Review the key of web-1', '/projects/1/servers/1/host-key']])
  })
})
