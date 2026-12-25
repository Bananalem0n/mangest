// Named run presets on the run form (UX-06b) against a stubbed API: a preset
// fills the form as a past run does, never starts a run, and is saved,
// replaced and deleted by the person who keeps it.

import { describe, expect, test } from 'bun:test'
import type { Preset, RecentRun, Server, Targets } from '../api/types.ts'
import { domForThisFile, act, $, $$, apiError, at, byText, click, mount, setValue, stub, submit, task, text, type Answer } from '../test/harness.tsx'

domForThisFile()

const staging = { id: 1, name: 'Staging', protected: false }
const prod = { id: 2, name: 'Production', protected: true }

const server = (id: number, name: string, environment = staging): Server => ({
  id,
  name,
  connection: 'ssh',
  address: `192.0.2.${id}`,
  ssh_user: 'deploy',
  ssh_port: 22,
  ssh_key_path: '',
  groups: ['web'],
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
})

const servers = [server(1, 'web-1', prod), server(2, 'web-2'), server(3, 'db-1', prod)]
const patch = task(1, 'Patch servers', {
  fields: [
    { variable: 'reboot', label: 'Restart if needed', kind: 'yes_no', default: false, choices: [], help: '', required: false },
    { variable: 'window', label: 'Window', kind: 'text', default: null, choices: [], help: '', required: true },
    { variable: 'level', label: 'Level', kind: 'choice', default: 'info', choices: ['info', 'debug'], help: '', required: false },
    { variable: 'token', label: 'Token', kind: 'credential', default: null, choices: [], help: '', required: false, credential_kind: 'secret', credential_id: 7 },
  ],
})
const recent: RecentRun[] = [
  { run_id: 41, started_at: '2026-12-07T02:20:00Z', dry_run: false, show_diff: false, server_ids: [2], values: { window: 'night' }, dropped_servers: [], dropped_values: [] },
  { run_id: 30, started_at: '2026-12-05T02:20:00Z', dry_run: true, show_diff: false, server_ids: [2], values: { window: 'dawn' }, dropped_servers: [], dropped_values: [] },
]
const targets: Targets = {
  playbook: 'playbooks/t1.yml',
  commit: '9f2c1e7a4b0d3c5e6f708192a3b4c5d6e7f80910',
  servers: [
    { id: 1, name: 'web-1', targeted: true },
    { id: 2, name: 'web-2', targeted: null },
    { id: 3, name: 'db-1', targeted: false },
  ],
  notes: [],
}
const webTier: Preset = {
  id: 3,
  name: 'Web tier',
  server_ids: [1],
  values: { reboot: true, window: 'late', level: 'trace' },
  dry_run: false,
  show_diff: true,
  dropped_servers: [{ id: 9, name: 'web-9' }],
  dropped_values: ['old_field'],
  updated_at: '2026-12-19T02:20:00Z',
}
const dbOnly: Preset = { id: 5, name: 'DB only', server_ids: [2], values: { window: 'noon' }, dry_run: true, show_diff: false, dropped_servers: [], dropped_values: [], updated_at: '2026-12-19T02:20:00Z' }

const base = '/api/projects/1/tasks/1/presets'

function api(role: 'admin' | 'operator' | 'viewer' = 'operator', extra: Record<string, Answer> = {}) {
  return stub({
    'GET /api/projects/1': { body: { id: 1, slug: 'p', name: 'Platform', description: '', admins_manage_groups: false, role, created_at: '' } },
    'GET /api/projects/1/servers': { body: { servers } },
    'GET /api/projects/1/tasks/1': { body: patch },
    'GET /api/projects/1/tasks/1/recent-runs': { body: { runs: recent } },
    'GET /api/projects/1/tasks/1/targets': { body: targets },
    'GET /api/projects/1/environments': { body: { environments: [staging, prod] } },
    [`GET ${base}`]: { body: { presets: [dbOnly, webTier] } },
    ...extra,
  })
}

const picked = () => $$('input[data-server]:checked').map((e) => e.closest('label')!.textContent!.trim())
const field = (sel: string) => $(sel) as HTMLInputElement
const button = (words: string) => byText('button', words)
const sent = (a: ReturnType<typeof api>, method: string) => a.calls.filter((c) => c.method === method)

describe('run presets (UX-06b)', () => {
  test('choosing a preset fills values, servers and options, and starts nothing', async () => {
    const a = api()
    await mount('/projects/1/tasks/1/run', a, 'operator')
    expect($$('#fill option').map((o) => o.getAttribute('value'))).toEqual(['41', '30', 'preset-5', 'preset-3', ''])
    await setValue('#fill', 'preset-3')
    expect(picked()).toEqual(['web-1'])
    expect(field('#v-reboot').checked).toBe(true)
    expect(field('#v-window').value).toBe('late')
    expect(field('#dry').checked).toBe(false)
    expect(field('#diff').checked).toBe(true)
    expect(text($('.fillbar'))).toContain('Filled from your preset “Web tier” with what still applies. Nothing starts until you press Start.')
    await setValue('#fill', 'preset-5')
    expect(picked()).toEqual(['web-2'])
    expect(field('#v-window').value).toBe('noon')
    expect(field('#v-reboot').checked).toBe(false)
    expect(field('#dry').checked).toBe(true)
    expect(field('#diff').checked).toBe(false)
    expect(a.calls.filter((c) => c.method !== 'GET')).toEqual([])
  })

  test('a stale value falls back to the default and is named as left out', async () => {
    await mount('/projects/1/tasks/1/run', api(), 'operator')
    await setValue('#fill', 'preset-3')
    expect(($('#v-level') as HTMLSelectElement).value).toBe('info')
    expect(text($('#from-run-dropped'))).toContain('trace for Level, no longer a choice')
    expect(text($('#from-run-dropped'))).toContain('old_field, no longer on the form')
  })

  test('a server in dropped_servers is named as no longer offered', async () => {
    await mount('/projects/1/tasks/1/run', api(), 'operator')
    await setValue('#fill', 'preset-3')
    expect(text($('#from-run-dropped'))).toStartWith('Not filled in from your preset “Web tier”: web-9, no longer offered')
  })

  test('a fill clears the tick and use-last-commit', async () => {
    const a = api('operator', { 'POST /api/projects/1/tasks/1/runs': apiError(409, 'sync_failed', 'mangest could not update ops-playbooks.') })
    await mount('/projects/1/tasks/1/run', a, 'operator')
    await click($('input[data-server="1"]'))
    await click($('#cf-ack'))
    await submit('#run-form')
    await click($('#use-last'))
    expect(field('#cf-ack').checked).toBe(true)
    expect(field('#use-last').checked).toBe(true)
    await setValue('#fill', 'preset-3')
    expect(field('#cf-ack').checked).toBe(false)
    expect(field('#use-last').checked).toBe(false)
  })

  test('save sends exactly the name, servers, non-credential values and options', async () => {
    const saved: Preset = { ...dbOnly, id: 8, name: 'Nightly', server_ids: [2], values: { reboot: false, window: 'night', level: 'info' }, dry_run: false }
    const a = api('operator', { [`POST ${base}`]: { status: 201, body: saved } })
    await mount('/projects/1/tasks/1/run', a, 'operator')
    await setValue('#preset-name', 'Nightly')
    await click(button('Save as preset'))
    expect(sent(a, 'POST').map((c) => [c.path, c.body])).toEqual([
      [base, { name: 'Nightly', server_ids: [2], values: { reboot: false, window: 'night', level: 'info' }, dry_run: false, show_diff: false }],
    ])
    expect(($('#fill') as HTMLSelectElement).value).toBe('preset-8')
    expect(text($('#preset-note'))).toContain('Saved')
  })

  test('a double click on save sends one request', async () => {
    const a = api('operator', { [`POST ${base}`]: { status: 201, body: { ...dbOnly, id: 8, name: 'Nightly' } } })
    await mount('/projects/1/tasks/1/run', a, 'operator')
    await setValue('#preset-name', 'Nightly')
    const b = button('Save as preset')!
    await act(async () => {
      b.click()
      b.click()
    })
    expect(sent(a, 'POST').length).toBe(1)
  })

  test('update sends PUT to the preset’s path, with a new name when renamed', async () => {
    const a = api('operator', { [`PUT ${base}/3`]: (body) => ({ body: { ...webTier, ...(body as object) } }) })
    await mount('/projects/1/tasks/1/run', a, 'operator')
    expect(button('Update preset')).toBeNull()
    await setValue('#fill', 'preset-3')
    expect(field('#preset-name').value).toBe('Web tier')
    await setValue('#v-window', 'later')
    await setValue('#preset-name', 'Web tier, later')
    await click(button('Update preset'))
    expect(sent(a, 'PUT').map((c) => [c.path, c.body])).toEqual([
      [`${base}/3`, { name: 'Web tier, later', server_ids: [1], values: { reboot: true, window: 'later', level: 'info' }, dry_run: false, show_diff: true }],
    ])
  })

  test('delete needs the confirm step, sends DELETE, and keeps what the form shows', async () => {
    const a = api('operator', { [`DELETE ${base}/3`]: { status: 204 } })
    await mount('/projects/1/tasks/1/run', a, 'operator')
    await setValue('#fill', 'preset-3')
    await click(button('Delete preset'))
    expect(sent(a, 'DELETE')).toEqual([])
    await click(button('Keep it'))
    expect(sent(a, 'DELETE')).toEqual([])
    await click(button('Delete preset'))
    await click(button('Delete'))
    expect(sent(a, 'DELETE').map((c) => c.path)).toEqual([`${base}/3`])
    expect(field('#v-window').value).toBe('late')
    expect(picked()).toEqual(['web-1'])
    expect($$('#fill option').map((o) => o.getAttribute('value'))).not.toContain('preset-3')
    expect(button('Update preset')).toBeNull()
  })

  test('after a delete the form does not claim its servers came from the pins', async () => {
    const a = api('operator', { [`DELETE ${base}/3`]: { status: 204 }, 'GET /api/projects/1/tasks/1/targets': { body: { ...targets, pinned_server_ids: [2] } } })
    await mount('/projects/1/tasks/1/run', a, 'operator')
    await setValue('#fill', 'preset-3')
    await click(button('Delete preset'))
    await click(button('Delete'))
    expect(picked()).toEqual(['web-1'])
    expect(text(document.body)).not.toContain('Pre-selected from this task’s pinned server groups')
    // Choosing the defaults fills from the pins again, and then says so.
    await setValue('#fill', 'preset-5')
    await setValue('#fill', '')
    expect(text(document.body)).toContain('Pre-selected from this task’s pinned server groups')
  })

  test('preset_name_taken asks for another name and keeps the form', async () => {
    const a = api('operator', { [`POST ${base}`]: apiError(409, 'preset_name_taken', 'You already have a preset by that name.') })
    await mount('/projects/1/tasks/1/run', a, 'operator')
    await setValue('#v-window', 'evening')
    await setValue('#preset-name', 'web tier')
    await click(button('Save as preset'))
    expect(text($('#preset-problem'))).toBe('You already have a preset of this task by that name. Type another name, then save again.')
    expect($('#preset-problem')!.getAttribute('role')).toBe('alert')
    expect(field('#v-window').value).toBe('evening')
    expect(field('#preset-name').value).toBe('web tier')
  })

  test('validation_error shows the server’s message, and any other failure says nothing was saved', async () => {
    let n = 0
    const a = api('operator', {
      [`POST ${base}`]: () => (++n === 1 ? apiError(422, 'validation_error', 'You keep at most 20 presets of a task.', { field: 'presets' }) : apiError(500, 'internal', 'Something went wrong.')),
    })
    await mount('/projects/1/tasks/1/run', a, 'operator')
    await setValue('#preset-name', 'One more')
    await click(button('Save as preset'))
    expect(text($('#preset-problem'))).toBe('You keep at most 20 presets of a task.')
    await click(button('Save as preset'))
    expect(text($('#preset-problem'))).toBe('Something went wrong. Nothing was saved.')
  })

  test('preset_not_found on update says it was already removed and reloads the list', async () => {
    let lists = 0
    const a = api('operator', {
      [`GET ${base}`]: () => ({ body: { presets: ++lists === 1 ? [dbOnly, webTier] : [dbOnly] } }),
      [`PUT ${base}/3`]: apiError(404, 'preset_not_found', 'No such preset.'),
    })
    await mount('/projects/1/tasks/1/run', a, 'operator')
    await setValue('#fill', 'preset-3')
    await click(button('Update preset'))
    expect(text($('#preset-problem'))).toBe('This preset was already removed, so nothing was saved. The list of your presets is read again.')
    expect(lists).toBe(2)
    expect($$('#fill option').map((o) => o.getAttribute('value'))).not.toContain('preset-3')
    expect(field('#v-window').value).toBe('late')
  })

  test('a failed presets load says so and still lets a run start', async () => {
    const a = api('operator', {
      [`GET ${base}`]: apiError(500, 'internal', 'Something went wrong.'),
      'POST /api/projects/1/tasks/1/runs': { status: 202, body: { id: 77 } },
    })
    await mount('/projects/1/tasks/1/run', a, 'operator')
    expect(text($('.runform'))).toContain('Your presets could not be loaded, so none can fill this form now.')
    await submit('#run-form')
    expect(sent(a, 'POST').map((c) => c.path)).toEqual(['/api/projects/1/tasks/1/runs'])
    expect(at.path).toBe('/projects/1/runs/77')
  })

  test('a person who may not run the task still sees and uses the control', async () => {
    const a = api('viewer', { 'GET /api/projects/1/tasks/1': { body: { ...patch, may_run: false } } })
    await mount('/projects/1/tasks/1/run', a, 'viewer')
    expect($$('#fill option').map((o) => o.getAttribute('value'))).toContain('preset-3')
    expect($('label[for="preset-name"]')).not.toBeNull()
    expect(button('Save as preset')).not.toBeNull()
  })

  test('a ?from_run= link still fills from the run', async () => {
    await mount('/projects/1/tasks/1/run?from_run=30', api(), 'operator')
    expect(($('#fill') as HTMLSelectElement).value).toBe('30')
    expect(field('#v-window').value).toBe('dawn')
    expect(text($('#from-run-note'))).toStartWith('Filled from your run 30')
  })
})
