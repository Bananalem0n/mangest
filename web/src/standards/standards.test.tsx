import { describe, expect, test } from 'bun:test'
import type { StandardCell, StandardsGrid, Task } from '../api/types.ts'
import { $, $$, apiError, at, bar, byText, click, domForThisFile, facts, hang, labelled, mount, opened, setValue, stub, summaries, task, text, type Answer } from '../test/harness.tsx'

domForThisFile()

const defaultEnv = { id: 1, name: 'default', protected: false }
const production = { id: 2, name: 'Production', protected: true }
const hourAgo = new Date(Date.now() - 3600e3).toISOString()
const tenDaysAgo = new Date(Date.now() - 10 * 864e5).toISOString()

const totals = (more: Partial<StandardsGrid['servers'][number]['totals']> = {}) => ({ meets: 0, differs: 0, failed: 0, unreachable: 0, not_checked: 0, stale: 0, ...more })

function cell(task_id: number, server_id: number, state: StandardCell['state'], more: Partial<StandardCell> = {}): StandardCell {
  const checked = state !== 'not_checked'
  return {
    task_id,
    server_id,
    state,
    changes: 0,
    untested_steps: 0,
    run_id: checked ? 40 + server_id : null,
    checked_at: checked ? hourAgo : null,
    dry_run: checked ? true : null,
    stale: false,
    ...more,
  }
}

/** grid: two standards over three servers; Clock does not apply to db-1. */
function grid(more: Partial<StandardsGrid> = {}): StandardsGrid {
  return {
    stale_after_days: 7,
    standards: [
      {
        task_id: 3,
        name: 'Security updates',
        summary: 'Installs pending security updates.',
        version: 2,
        changes_servers: true,
        may_run: true,
        pins: [{ environment_id: 2, environment_name: 'Production', group_name: 'web' }],
        server_ids: [1, 2, 3],
        totals: totals({ meets: 1, differs: 1, failed: 1 }),
      },
      {
        task_id: 4,
        name: 'Clock in sync',
        summary: '',
        version: 1,
        changes_servers: true,
        may_run: true,
        pins: [{ environment_id: 2, environment_name: 'Production', group_name: 'web' }],
        server_ids: [2, 3],
        totals: totals({ meets: 1, not_checked: 1 }),
      },
    ],
    servers: [
      { id: 1, name: 'db-1', environment: defaultEnv, totals: totals({ failed: 1 }) },
      { id: 2, name: 'web-1', environment: production, totals: totals({ differs: 1, meets: 1 }) },
      { id: 3, name: 'web-2', environment: production, totals: totals({ meets: 1, not_checked: 1 }) },
    ],
    cells: [
      cell(3, 1, 'failed', { dry_run: true }),
      cell(3, 2, 'differs', { changes: 3, untested_steps: 2 }),
      cell(3, 3, 'meets', { stale: true, checked_at: tenDaysAgo }),
      cell(4, 2, 'meets', { dry_run: false, changes: 1 }),
      cell(4, 3, 'not_checked'),
    ],
    ...more,
  }
}

function page(standards: Answer, more: Record<string, Answer> = {}): Record<string, Answer> {
  return {
    'GET /api/projects/1': { body: { id: 1, role: 'admin', name: 'Platform', emergency_stop: null } },
    'GET /api/projects/1/standards': standards,
    'GET /api/projects/1/approvals?status=pending': { body: { approvals: [] } },
    ...more,
  }
}

const started = (id: number) => ({ status: 202, body: { id, status: 'running' } })
const cellButton = (label: string) => $(`button[aria-label="${label}"]`)
const words = () => $$('table.std-grid tbody tr').map((tr) => [...tr.querySelectorAll('th, td')].map((c) => text(c)))

describe('the Standards page', () => {
  test('is in the menu, after Tasks', async () => {
    await mount('/projects/1/standards', stub(page({ body: grid() })))
    const menu = $$('nav a').map(text)
    expect(menu.slice(menu.indexOf('Tasks'), menu.indexOf('Tasks') + 3)).toEqual(['Tasks', 'Standards', 'Approvals'])
    expect(text($('main h1'))).toBe('Standards')
    expect($('nav a[aria-current="page"]')?.textContent).toBe('Standards')
  })

  test('says it is loading, and says so when the call fails', async () => {
    await mount('/projects/1/standards', stub(page(hang)))
    expect(text($('main .card'))).toBe('Loading the standards…')
    await mount('/projects/1/standards', stub(page(apiError(500, 'internal_error', 'Something went wrong in mangest.'))))
    expect(text($('main .card'))).toContain('mangest could not load the standards. Something went wrong in mangest.')
    expect(byText('main button', 'Try again')).not.toBeNull()
  })

  test('says how to make one when there is none', async () => {
    await mount('/projects/1/standards', stub(page({ body: grid({ standards: [], servers: [], cells: [] }) })))
    expect(text($('main .card'))).toBe(
      'No standard yet. A standard is a task every server it pins should always meet. Open a task that has pinned servers, choose Edit, and switch on “This is a standard”. Go to Tasks',
    )
    expect($('main .card a[href="/projects/1/tasks"]')).not.toBeNull()
    expect($('table')).toBeNull()
  })

  test('says so when no server matches the pins of any standard', async () => {
    const g = grid()
    await mount('/projects/1/standards', stub(page({ body: { ...g, servers: [], cells: [], standards: g.standards.map((s) => ({ ...s, server_ids: [], totals: totals() })) } })))
    expect(text($('main .card'))).toContain('No server matches the pinned groups of any standard.')
  })

  test('draws servers down and standards across, one named word and a mark per cell', async () => {
    await mount('/projects/1/standards', stub(page({ body: grid() })))
    expect($$('table.std-grid thead th').map(text)).toEqual(['Server', 'Security updates', 'Clock in sync'])
    expect(words()).toEqual([
      ['db-1 default', 'Failed', 'Does not apply'],
      ['web-1 Production', 'Differs 3', 'Meets'],
      ['web-2 Production', 'Meets Old check', 'Not checked'],
    ])
    // Never colour alone: every cell has a mark and a word, and its button names the server and the standard.
    for (const b of $$('table.std-grid td button')) expect(b.querySelector('.mark')).not.toBeNull()
    expect(cellButton('Security updates on web-1: Differs, 3 changes')).not.toBeNull()
    expect(cellButton('Security updates on web-2: Meets, old check')).not.toBeNull()
    expect(cellButton('Clock in sync on web-2: Not checked')).not.toBeNull()
    expect(text($('main .std-honest'))).toBe('“Meets” describes the last task result, not full compliance. Open the run for exceptions and untested checks.')
  })

  test('review includes unresolved evidence across standards, never an absent cell', async () => {
    const names = () => $$('table.std-grid tbody tr th').map((th) => th.querySelector('.strong')?.textContent)
    const g = grid()
    await mount('/projects/1/standards', stub(page({ body: g })))
    expect(text($('.toolbar'))).toContain('Needs review (any standard)')
    await click($('#std-review'))
    expect(names()).toEqual(['db-1', 'web-1', 'web-2'])
    for (const c of [cell(3, 1, 'failed'), cell(3, 1, 'differs'), cell(3, 1, 'unreachable'), cell(3, 1, 'not_checked'),
      cell(3, 1, 'meets', { stale: true }), cell(3, 1, 'meets', { untested_steps: 1 }), cell(3, 1, 'meets', { dry_run: false, changes: 1 })]) {
      const cells = g.cells.map((v) => v.server_id === 1 ? c : cell(v.task_id, v.server_id, 'meets'))
      await mount('/projects/1/standards', stub(page({ body: grid({ cells }) })))
      await click($('#std-review'))
      expect(names()).toEqual(['db-1'])
    }
    const cells = g.cells.map((v) => cell(v.task_id, v.server_id, 'meets'))
    await mount('/projects/1/standards', stub(page({ body: grid({ cells }) })))
    await click($('#std-review'))
    expect(text($('main .card'))).toContain('No checks need review in this grid.')
    await click($('#std-review'))
    expect(names()).toHaveLength(3)
  })

  test('a chosen cell opens its panel at its own address, in a sentence', async () => {
    await mount('/projects/1/standards', stub(page({ body: grid() })))
    await click(cellButton('Security updates on web-1: Differs, 3 changes'))
    expect(at.path).toBe('/projects/1/standards/3/2')
    expect(text($('aside.rail h2'))).toBe('Security updates on web-1')
    expect(text($('aside.rail .ph-line'))).toMatch(/^Would change 3 things on web-1, checked Today, \d\d:\d\d\.$/)
    expect(text($('aside.rail .untested'))).toBe('The dry run could not test 2 steps, so they may change something too.')
    expect($('aside.rail a[href="/projects/1/runs/42"]')).not.toBeNull()
    expect(labelled('aside.rail')).toEqual(['Bring to standard'])
    expect(bar('aside.rail')).toEqual(['Bring to standard', 'Check Security updates on web-1 now', 'Open run 42, the last check', 'Open the task Security updates'])
    expect(Object.keys(summaries('aside.rail'))).toEqual(['Last check'])
    expect($('aside.rail .folds-h .pib')).toBeNull()
    expect(facts('aside.rail')['Environment']).toBe('Production')
  })

  test('says a failed, stale or unchecked cell in words, never as meeting', async () => {
    await mount('/projects/1/standards/3/1', stub(page({ body: grid() })))
    expect(text($('aside.rail .ph-line'))).toContain('Open the run to see whether it found a problem or could not finish.')
    await mount('/projects/1/standards/3/3', stub(page({ body: grid() })))
    expect(text($('aside.rail .ph-line'))).toMatch(/^Nothing to change on web-2, checked .+\.$/)
    expect(text($('aside.rail .stale'))).toBe('This check is more than 7 days old, so it may no longer be true. Check again.')
    await mount('/projects/1/standards/4/3', stub(page({ body: grid() })))
    expect(text($('aside.rail .ph-line'))).toBe('web-2 has not been checked against this standard yet.')
    await mount('/projects/1/standards/4/2', stub(page({ body: grid() })))
    expect(text($('aside.rail .ph-line'))).toContain('The run changed 1 thing on web-1')
    expect(text($('aside.rail .ph-line'))).toContain('Check again to verify the result.')
    const report = grid()
    report.cells[3] = cell(4, 2, 'meets', { dry_run: false })
    await mount('/projects/1/standards/4/2', stub(page({ body: report })))
    expect(text($('aside.rail .ph-line'))).toContain('The run reported no changes on web-1')
    const g = grid()
    g.cells[2] = cell(3, 3, 'meets', { stale: true })
    await mount('/projects/1/standards/3/3', stub(page({ body: g })))
    expect(text($('aside.rail .stale'))).toBe('The task has a newer version than this check used, so it may no longer be true. Check again.')
  })

  test('a stop blocks direct checks and the bring confirmation but not a two-person request', async () => {
    const routes = page({ body: grid() }, {
      'GET /api/projects/1': { body: { id: 1, role: 'admin', name: 'Platform', emergency_stop: { engaged_at: hourAgo, revision: 1 } } },
      'GET /api/projects/1/environments': { body: { environments: [defaultEnv, production] } },
    })
    const api = stub(routes)
    await mount('/projects/1/standards/3/2/bring', api)
    await click($('#std-tick'))
    expect((byText('dialog button', 'Bring to standard') as HTMLButtonElement).disabled).toBe(true)
    expect(($('aside.rail .abar [aria-label^="Check Security updates on"]') as HTMLButtonElement).disabled).toBe(true)
    expect(api.calls.some(c => c.method === 'POST')).toBe(false)
    await mount('/projects/1/standards/3/2', stub({
      ...routes,
      'GET /api/projects/1/environments': { body: { environments: [{ ...production, require_approval: true }] } },
      'POST /api/projects/1/tasks/3/runs': apiError(409, 'approval_required', 'Approval required.', { approval_id: 15 }),
    }))
    await click($('aside.rail .abar [aria-label^="Check Security updates on"]'))
    expect(at.path).toBe('/projects/1/approvals/15/sent')
  })

  test('Check now is the existing run call, a dry run on that server', async () => {
    const api = stub(page({ body: grid() }, { 'POST /api/projects/1/tasks/3/runs': started(77) }))
    await mount('/projects/1/standards/3/2', api)
    await click($('aside.rail .abar [aria-label^="Check Security updates on"]'))
    expect(api.calls.find((c) => c.method === 'POST')?.body).toEqual({
      values: {},
      server_ids: [2],
      dry_run: true,
      show_diff: false,
      confirm_protected: false,
      use_last_commit: false,
    })
    expect(at.path).toBe('/projects/1/runs/77')
  })

  test('Bring to standard lists the server first, asks for the protected tick, then runs for real', async () => {
    const api = stub(page({ body: grid() }, { 'POST /api/projects/1/tasks/3/runs': started(78) }))
    await mount('/projects/1/standards/3/2', api)
    await click(byText('aside.rail .btn', 'Bring to standard'))
    expect(at.path).toBe('/projects/1/standards/3/2/bring')
    expect(text($('dialog h2'))).toBe('Bring web-1 to Security updates?')
    expect($$('dialog li').map(text)).toEqual(['web-1 Production'])
    const go = byText('dialog button', 'Bring to standard') as HTMLButtonElement
    expect(go.disabled).toBe(true)
    await click($('#std-tick'))
    await click(go)
    expect(api.calls.find((c) => c.method === 'POST')?.body).toEqual({
      values: {},
      server_ids: [2],
      dry_run: false,
      show_diff: false,
      confirm_protected: true,
      use_last_commit: false,
    })
    expect(at.path).toBe('/projects/1/runs/78')
  })

  test('a direct Bring link cannot turn a report or an uncertain result into a fix', async () => {
    for (const [path, patch, result] of [
      ['3/1', {}, cell(3, 1, 'failed')], ['3/2', {}, cell(3, 2, 'meets')],
      ['3/2', {}, cell(3, 2, 'differs', { stale: true })],
      ['3/2', { changes_servers: false }, cell(3, 2, 'differs')],
      ['3/2', { may_run: false }, cell(3, 2, 'differs')],
      ['3/2', { server_ids: [1, 3] }, cell(3, 2, 'differs')],
    ] as const) {
      const g = grid()
      Object.assign(g.standards[0]!, patch)
      g.cells = g.cells.map((c) => c.task_id === 3 && c.server_id === result.server_id ? result : c)
      const api = stub(page({ body: g }))
      await mount(`/projects/1/standards/${path}/bring`, api)
      expect($('dialog')).toBeNull()
      expect(labelled('aside.rail')).not.toContain('Bring to standard')
      expect(api.calls.some((c) => c.method === 'POST')).toBe(false)
    }
  })

  test('bulk Bring counts and runs only eligible servers and warns about untested steps', async () => {
    const g = grid()
    g.cells[2] = cell(3, 3, 'differs', { stale: true, changes: 2 })
    g.standards[0]!.totals = totals({ differs: 2, failed: 1, stale: 1 })
    const api = stub(page({ body: g }, { 'POST /api/projects/1/tasks/3/runs': started(79) }))
    await mount('/projects/1/standards/3', api)
    await click(byText('aside.rail .btn', 'Bring 1 to standard'))
    expect($$('dialog li').map(text)).toEqual(['web-1 Production'])
    expect(text($('dialog'))).toContain('Some steps were not tested and may make additional changes.')
    await click($('#std-tick'))
    await click(byText('dialog button', 'Bring to standard'))
    expect(api.calls.find((c) => c.method === 'POST')?.body).toMatchObject({ server_ids: [2], dry_run: false, confirm_protected: true })
    g.standards[0]!.changes_servers = false
    await mount('/projects/1/standards/3/bring', stub(page({ body: g })))
    expect($('dialog')).toBeNull()
    expect($('aside.rail [aria-label^="Bring"]')).toBeNull()
  })

  test('a chosen standard opens its panel: totals, Check all, and Bring all that differ', async () => {
    const api = stub(page({ body: grid() }, { 'POST /api/projects/1/tasks/3/runs': started(79) }))
    await mount('/projects/1/standards', api)
    await click(byText('table.std-grid thead button', 'Security updates'))
    expect(at.path).toBe('/projects/1/standards/3')
    expect(text($('aside.rail h2'))).toBe('Security updates')
    expect($$('aside.rail .std-totals li').map(text)).toEqual(['1 meets', '1 differs', '1 failed'])
    expect($('aside.rail a[href="/projects/1/tasks/3/schedules/new/daily-check"]')?.getAttribute('aria-label')).toBe('Check Security updates every day')
    expect(bar('aside.rail')).toEqual(['Bring 1 to standard', 'Check Security updates on every server', 'Open the task Security updates', 'Check Security updates every day'])
    expect(opened('aside.rail')).toEqual(['Its servers'])
    await click(byText('aside.rail .btn', 'Bring 1 to standard'))
    expect(at.path).toBe('/projects/1/standards/3/bring')
    expect($$('dialog li').map(text)).toEqual(['web-1 Production'])
    await click(byText('dialog button', 'Cancel'))
    expect(at.path).toBe('/projects/1/standards/3')
    await click($('aside.rail [aria-label="Check Security updates on every server"]'))
    expect(api.calls.find((c) => c.method === 'POST')?.body).toMatchObject({ server_ids: [1, 2, 3], dry_run: true, confirm_protected: false })
  })

  test('shows the rule’s own words when it refuses, with links for host keys', async () => {
    const busy = apiError(409, 'server_busy', 'web-1 is busy with run #12. Wait for it to end, then start again.')
    const api = stub(page({ body: grid() }, { 'POST /api/projects/1/tasks/3/runs': busy }))
    await mount('/projects/1/standards/3/2', api)
    await click($('aside.rail .abar [aria-label^="Check Security updates on"]'))
    expect(text($('aside.rail .problem'))).toBe('web-1 is busy with run #12. Wait for it to end, then start again.')
    expect(at.path).toBe('/projects/1/standards/3/2')

    const key = apiError(409, 'host_key_untrusted', 'The host key of web-1 is not confirmed, so nothing ran.', { servers: [{ id: 2, name: 'web-1' }] })
    await mount('/projects/1/standards/3/2', stub(page({ body: grid() }, { 'POST /api/projects/1/tasks/3/runs': key })))
    await click($('aside.rail .abar [aria-label^="Check Security updates on"]'))
    expect(text($('aside.rail .refused p'))).toBe('Nothing ran. The host key of web-1 is not confirmed, so mangest stopped before it started. Confirm the key, then start the run again.')
    expect($('aside.rail a[href="/projects/1/servers/2/host-key"]')).not.toBeNull()

    const appr = apiError(409, 'approval_required', 'A second person must approve this run.', { approval_id: 15, environments: ['Production'], dry_run: true })
    await mount('/projects/1/standards/3/2', stub(page({ body: grid() }, { 'POST /api/projects/1/tasks/3/runs': appr })))
    await click($('aside.rail .abar [aria-label^="Check Security updates on"]'))
    expect(at.path).toBe('/projects/1/approvals/15/sent')
  })

  test('a viewer reads the grid but has no buttons', async () => {
    const g = grid()
    g.standards = g.standards.map((s) => ({ ...s, may_run: false }))
    await mount('/projects/1/standards/3', stub(page({ body: g })), 'viewer')
    expect($('aside.rail [aria-label="Check Security updates on every server"]')).toBeNull()
    expect($('aside.rail a[href="/projects/1/tasks/3/schedules/new/daily-check"]')).toBeNull()
    await mount('/projects/1/standards/3/2', stub(page({ body: g })), 'viewer')
    expect($$('aside.rail .abar button').length).toBe(0)
    expect(text($('aside.rail .ph-line'))).toMatch(/^Would change 3 things on web-1/)
  })

  test('at phone width the grid shows one standard at a time', async () => {
    await mount('/projects/1/standards', stub(page({ body: grid() })))
    expect($$('#std-pick option').map(text)).toEqual(['Security updates', 'Clock in sync'])
    expect($$('table.std-grid .col.on').length).toBe(4)
    await setValue('#std-pick', '4')
    expect($$('table.std-grid thead .col.on').map(text)).toEqual(['Clock in sync'])
  })
})

describe('marking a task as a standard', () => {
  const editPage = (t: Task, more: Record<string, Answer> = {}): Record<string, Answer> => ({
    'GET /api/projects/1': { body: { id: 1, slug: 'platform', name: 'Platform', description: '', admins_manage_groups: false, role: 'admin', created_at: '' } },
    'GET /api/projects/1/tasks/3': { body: t },
    'GET /api/projects/1/repositories': { body: { repositories: [] } },
    'GET /api/projects/1/repositories/1/scan': { body: { commit: 'abc', playbooks: [] } },
    'GET /api/projects/1/environments': { body: { environments: [] } },
    'GET /api/projects/1/servers': { body: { servers: [] } },
    'GET /api/projects/1/credentials': { body: { items: [] } },
    'GET /api/projects/1/access': { body: { members: [], groups: [] } },
    'GET /api/groups?project_id=1': { body: { groups: [] } },
    'GET /api/groups': { body: { groups: [] } },
    ...more,
  })
  const pinned = { pins: [{ environment_id: 2, environment_name: 'Production', group_name: 'web' }], pinned_server_ids: [2] }

  test('an admin switches it on, and the body says only that', async () => {
    const api = stub(editPage(task(3, 'Security updates', pinned), { 'PUT /api/projects/1/tasks/3/standard': { body: task(3, 'Security updates', { ...pinned, standard: true }) } }))
    await mount('/projects/1/tasks/3/edit', api)
    const box = $('#std-mark') as HTMLInputElement
    expect(box.checked).toBe(false)
    expect(text($('section[aria-labelledby="std-h"] .help'))).toBe(
      'Its pinned servers should always meet it. They show on the Standards page, checked by the runs mangest keeps. Switching this does not make a new version.',
    )
    await click(box)
    expect(api.calls.find((c) => c.method === 'PUT')?.body).toEqual({ standard: true })
    expect(($('#std-mark') as HTMLInputElement).checked).toBe(true)
    expect($('section[aria-labelledby="std-h"] a[href="/projects/1/standards/3"]')).not.toBeNull()
  })

  test('it cannot be switched on without pinned servers, and says why', async () => {
    await mount('/projects/1/tasks/3/edit', stub(editPage(task(3, 'Security updates'))))
    expect(($('#std-mark') as HTMLInputElement).disabled).toBe(true)
    expect(text($('section[aria-labelledby="std-h"] .std-why'))).toBe('Pin the task to a server group first: the pins say which servers it applies to.')
  })
})

describe('Check this every day', () => {
  test('opens the schedule form filled: daily at 06:00, dry run on', async () => {
    const srv = (id: number, name: string) => ({
      id, name, connection: 'local', address: '', ssh_user: '', ssh_port: 0, ssh_key_path: '', groups: ['web'], uses_sudo: false, created_at: '', test: null,
      environment: defaultEnv, origin: 'manual', inventory_source_id: null, in_inventory: true, left_inventory_at: null, status: 'ready', status_reason: '',
    })
    await mount(
      '/projects/1/tasks/3/schedules/new/daily-check',
      stub({
        'GET /api/projects/1': { body: { id: 1, slug: 'platform', name: 'Platform', description: '', admins_manage_groups: false, role: 'admin', created_at: '' } },
        'GET /api/projects/1/tasks/3': { body: task(3, 'Security updates', { standard: true, pinned_server_ids: [1] }) },
        'GET /api/projects/1/tasks/3/schedules': { body: { schedules: [] } },
        'GET /api/projects/1/repositories': { body: { repositories: [] } },
        'GET /api/projects/1/tags': { body: { tags: [] } },
        'GET /api/projects/1/credentials': { body: { items: [] } },
        'GET /api/projects/1/environments': { body: { environments: [{ ...defaultEnv, require_approval: false, position: 0 }] } },
        'GET /api/projects/1/servers': { body: { servers: [srv(1, 'web-1')] } },
      }),
    )
    expect(text($('dialog h2'))).toBe('Add a schedule')
    expect(($('#sch-name') as HTMLInputElement).value).toBe('Check every day')
    expect(text($('#sch-cron-h'))).toBe('As cron: 0 6 * * *')
    expect(($('#sch-dry') as HTMLInputElement).checked).toBe(true)
    expect(($('input[name="srv"][value="1"]') as HTMLInputElement).checked).toBe(true)
  })
})
