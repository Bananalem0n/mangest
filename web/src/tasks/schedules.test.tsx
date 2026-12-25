import { describe, expect, test } from 'bun:test'
import type { TaskSchedule } from '../api/types.ts'
import { act } from 'react'
import { $, $$, apiError, at, bar, byText, click, domForThisFile, facts, hang, labelled, mount, opened, setValue, stub, submit, summaries, task, text, type Answer } from '../test/harness.tsx'
import { repeatCron, repeatWords, toRepeat } from './repeat.ts'
import { inZone, ownZone, zoneChoices } from './schedule-words.ts'

domForThisFile()

function schedule(id: number, more: Partial<TaskSchedule> = {}): TaskSchedule {
  return {
    id,
    project_id: 1,
    task_id: 1,
    task_name: 'Nightly backup',
    name: 'Nightly',
    cron_expr: '0 2 * * *',
    server_ids: [1],
    values: {},
    dry_run: false,
    show_diff: false,
    use_last_commit: false,
    enabled: true,
    next_run_at: '2026-12-12T19:00:00Z',
    last_run_at: null,
    last_run_id: null,
    last_error: '',
    created_by: 1,
    created_at: '2026-12-10T01:00:00Z',
    updated_at: '2026-12-10T01:00:00Z',
    time_zone: 'Asia/Jakarta',
    next_runs: ['2026-12-12T19:00:00Z', '2026-12-13T19:00:00Z', '2026-12-14T19:00:00Z'],
    paused_reason: '',
    last_skip_at: null,
    last_skip_reason: '',
    run_as_user_id: 1,
    run_as_name: 'Rina Halim',
    approval: { status: 'not_needed', approval_id: null, task_version: null, decided_by: null, decider_name: null, decided_at: null },
    ...more,
  }
}

const srv = (id: number, name: string, env: { id: number; name: string; protected: boolean }) => ({
  id, name, connection: 'local', address: '', ssh_user: '', ssh_port: 0, ssh_key_path: '', groups: [], uses_sudo: false, created_at: '', test: null,
  environment: env, origin: 'manual', inventory_source_id: null, in_inventory: true, left_inventory_at: null, status: 'ready', status_reason: '',
})
const defaultEnv = { id: 1, name: 'default', protected: false }
const production = { id: 2, name: 'Production', protected: true }
// A skipped start is named in the list for a week after it.
const yesterday = new Date(Date.now() - 864e5).toISOString()

function page(schedules: Answer): Record<string, Answer> {
  return {
    'GET /api/projects/1/environments': { body: { environments: [{ ...defaultEnv, require_approval: false, position: 0 }, { ...production, require_approval: true, position: 1 }] } },
    'GET /api/projects/1': { body: { id: 1, slug: 'platform', name: 'Platform', description: '', admins_manage_groups: false, role: 'admin', created_at: '' } },
    'GET /api/projects/1/tasks/1': { body: task(1, 'Nightly backup') },
    'GET /api/projects/1/repositories': { body: { repositories: [] } },
    'GET /api/projects/1/tags': { body: { tags: [] } },
    'GET /api/projects/1/credentials': { body: { items: [] } },
    'GET /api/projects/1/servers': {
      body: { servers: [srv(1, 'db-1', defaultEnv), srv(2, 'web-1', production), srv(3, 'web-2', production)] },
    },
    'GET /api/projects/1/tasks/1/schedules': schedules,
  }
}

const card = () => $('section[aria-label="Schedules"]')
const dialog = () => $('dialog')

describe('the Schedules tab', () => {
  test('says it is loading', async () => {
    await mount('/projects/1/tasks/1/schedules', stub(page(hang)))
    expect(text($('main'))).toContain('Loading the schedules')
  })

  test('says when there is none yet', async () => {
    await mount('/projects/1/tasks/1/schedules', stub(page({ body: { schedules: [] } })))
    expect(text(card())).toContain('No schedules yet.')
  })

  test('shows a failed load', async () => {
    await mount('/projects/1/tasks/1/schedules', stub(page(apiError(500, 'internal_error', 'The database is busy.'))))
    expect(text($('main'))).toContain('The database is busy.')
    expect(byText('button', 'Try again')).not.toBeNull()
  })

  test('sends the browser time zone on create, or the one chosen', async () => {
    const list: TaskSchedule[] = []
    const api = stub({
      ...page(() => ({ body: { schedules: list } })),
      'POST /api/projects/1/tasks/1/schedules': (body) => {
        const created = schedule(7 + list.length, { name: (body as { name: string }).name, time_zone: (body as { time_zone: string }).time_zone })
        list.push(created)
        return { status: 201, body: created }
      },
    })
    await mount('/projects/1/tasks/1/schedules', api)
    await click(byText('button', 'Add schedule'))
    expect(($('#sch-tz') as HTMLSelectElement).value).toBe(ownZone())
    await setValue('#sch-name', 'Nightly 2am')
    await click($('input[name="srv"][value="1"]'))
    await submit('dialog form')
    const posts = () => api.calls.filter((c) => c.method === 'POST').map((c) => (c.body as { time_zone?: string } | undefined)?.time_zone)
    expect(posts()[0]).toBe(ownZone())

    await click(byText('button', 'Add schedule'))
    await setValue('#sch-name', 'In Makassar')
    await click($('input[name="srv"][value="1"]'))
    await setValue('#sch-tz', 'Asia/Makassar')
    await submit('dialog form')
    expect(posts()[1]).toBe('Asia/Makassar')
  })

  test('opens the chosen schedule in the panel beside a quiet list', async () => {
    const other = schedule(4, { name: 'Weekly report', cron_expr: '30 6 * * 1', time_zone: 'Asia/Makassar', run_as_name: 'Bayu Pratama' })
    await mount('/projects/1/tasks/1/schedules', stub(page({ body: { schedules: [schedule(1), other] } })))
    // The first row shows until one is chosen; at phone width the panel then hides.
    expect($('aside.rail')!.className).toBe('rail auto')
    expect(text($('aside.rail h2'))).toBe('Nightly')
    const row = text($('tbody tr'))
    expect(row).not.toContain('Runs as')
    // The faint cron line under the repeat.
    expect(row).toContain('Every day at 02:00')
    expect($('tbody tr .sub2.mono')?.textContent).toBe('0 2 * * *')

    await click($('tr[aria-label="Show Weekly report"]'))
    expect(at.path).toBe('/projects/1/tasks/1/schedules/4')
    expect($('aside.rail')!.className).toBe('rail')
    expect($('tr[aria-label="Show Weekly report"]')!.getAttribute('aria-current')).toBe('true')
    expect(text($('aside.rail h2'))).toBe('Weekly report')
    const f = facts('aside.rail')
    expect(f['Repeats']).toContain('Mondays at 06:30')
    expect(f['Runs as']).toBe('Bayu Pratama')
    expect(f['Servers']).toContain('db-1')
    const starts = $('aside.rail ul[aria-label="Next starts of Weekly report"]')
    expect(starts?.children.length).toBe(3)
    expect(text(starts?.children[0] ?? null)).toContain(inZone('2026-12-12T19:00:00Z', ownZone()))
  })

  test('says the repeat in plain words in the list and the panel', async () => {
    const odd = schedule(5, { name: 'Odd one', cron_expr: '*/15 9-17 * * 1-5' })
    await mount('/projects/1/tasks/1/schedules', stub(page({ body: { schedules: [schedule(1), odd] } })))
    const [nightly, oddRow] = $$('tbody tr').map(text)
    expect(nightly).toContain('Every day at 02:00')
    expect(nightly).toContain('0 2 * * *')
    // Words would be guesswork here, so the expression itself shows.
    expect(oddRow).toContain('*/15 9-17 * * 1-5')
    expect(facts('aside.rail')['Repeats']).toContain('Every day at 02:00')
  })

  test('shows why mangest paused it, the last skipped start, and nobody to run as, in the panel', async () => {
    const paused = schedule(2, {
      name: 'Orphan',
      enabled: false,
      next_runs: [],
      paused_reason: 'Paused because the account of Tomas Varga, whom this schedule runs as, is disabled.',
      run_as_user_id: null,
      run_as_name: '',
    })
    const skipped = schedule(3, {
      name: 'Daily',
      last_skip_at: yesterday,
      last_skip_reason: 'The start due at 2026-12-12 02:00 WIB was skipped because it was one period late or more when mangest looked for it.',
    })
    await mount('/projects/1/tasks/1/schedules', stub(page({ body: { schedules: [paused, skipped] } })))
    const [orphan, daily] = $$('tbody tr').map(text)
    expect(orphan).toContain('Paused by mangest')
    expect(orphan).not.toContain('is disabled.')
    expect(daily).toContain('Skipped a start')
    expect(text($('aside.rail'))).toContain('is disabled.')
    expect(facts('aside.rail')['Runs as']).toContain('Nobody')
    await click($('tr[aria-label="Show Daily"]'))
    expect(text($('aside.rail'))).toContain('one period late')
  })

  // Repair (Low): under while_review_pending suspend every start may be
  // skipped, so the panel says a start ran after the skip only when one did.
  test('says the next start ran only when one ran after the skip', async () => {
    const reason = 'This start was skipped because newer content waits for review.'
    const stillSkipping = schedule(3, { name: 'Daily', last_skip_at: yesterday, last_skip_reason: reason, last_run_at: null })
    await mount('/projects/1/tasks/1/schedules', stub(page({ body: { schedules: [stillSkipping] } })))
    expect(text($('aside.rail'))).toContain(reason)
    expect(text($('aside.rail'))).not.toContain('ran as usual')
    expect(text($('aside.rail'))).toContain('The next start tries again.')
  })

  test('says the next start ran as usual when one ran after the skip', async () => {
    const reason = 'This start was skipped because newer content waits for review.'
    const later = new Date(Date.parse(yesterday) + 36e5).toISOString()
    const ranSince = schedule(3, { name: 'Daily', last_skip_at: yesterday, last_skip_reason: reason, last_run_at: later })
    await mount('/projects/1/tasks/1/schedules', stub(page({ body: { schedules: [ranSince] } })))
    expect(text($('aside.rail'))).toContain('The next one ran as usual.')
  })

  test('pauses and deletes a schedule by its row buttons', async () => {
    let list = [schedule(7)]
    const api = stub({
      ...page(() => ({ body: { schedules: list } })),
      'PATCH /api/projects/1/schedules/7': () => {
        list = [schedule(7, { enabled: false, next_runs: [] })]
        return { body: list[0] }
      },
      'DELETE /api/projects/1/schedules/7': () => {
        list = []
        return { status: 204 }
      },
    })
    await mount('/projects/1/tasks/1/schedules', api)
    await click($('button[aria-label="Pause Nightly"]'))
    expect(text($('tbody tr'))).toContain('Paused')
    expect($('button[aria-label="Turn on Nightly"]')).not.toBeNull()
    expect(text($('aside.rail'))).toContain('None while it is paused')
    await click($('button[aria-label="Delete Nightly"]'))
    expect(at.path).toBe('/projects/1/tasks/1/schedules/7/delete')
    expect(text(dialog())).toContain('Its past runs stay in History.')
    expect(api.calls.some((c) => c.method === 'DELETE')).toBe(false)
    await click(byText('dialog button', 'Delete schedule'))
    expect(api.calls.some((c) => c.method === 'DELETE')).toBe(true)
    expect(at.path).toBe('/projects/1/tasks/1/schedules')
    expect(text(card())).toContain('No schedules yet.')
  })

  test('offers the short list of zones, with the schedule’s own', () => {
    const zones = zoneChoices('America/New_York').map(([z]) => z)
    for (const z of ['Asia/Jakarta', 'Asia/Makassar', 'Asia/Jayapura', 'Asia/Singapore', 'UTC', 'America/New_York', ownZone()]) {
      expect(zones).toContain(z)
    }
  })

  test('offers a copy that runs as you for a schedule mangest paused', async () => {
    const paused = schedule(2, { name: 'Orphan', enabled: false, next_runs: [], paused_reason: 'Paused because Tomas Varga may no longer run this task.', run_as_user_id: 9, run_as_name: 'Tomas Varga' })
    const list: TaskSchedule[] = [paused]
    const api = stub({
      ...page(() => ({ body: { schedules: list } })),
      'POST /api/projects/1/tasks/1/schedules': (body) => {
        const created = schedule(8, { name: (body as { name: string }).name, run_as_name: 'Rina Halim' })
        list.push(created)
        return { status: 201, body: created }
      },
    })
    await mount('/projects/1/tasks/1/schedules', api)
    expect($('button[aria-label="Make a copy of Nightly that runs as you"]')).toBeNull()
    await click($('button[aria-label="Make a copy of Orphan that runs as you"]'))
    // The copy is the schedule dialog in copy mode (…/6/copy).
    expect(at.path).toBe('/projects/1/tasks/1/schedules/2/copy')
    expect(text(dialog())).toContain('Copy Orphan')
    expect(text(dialog())).toContain('A copy of Orphan, which ran as Tomas Varga. The copy runs as you; the paused schedule stays until you delete it.')
    await setValue('#sch-name', 'Orphan, as Rina')
    await submit('dialog form')
    const sent = api.calls.find((c) => c.method === 'POST')?.body as { name?: string; time_zone?: string; cron_expr?: string } | undefined
    expect(sent?.name).toBe('Orphan, as Rina')
    expect(sent?.time_zone).toBe('Asia/Jakarta')
    expect(sent?.cron_expr).toBe('0 2 * * *')
    expect(at.path).toBe('/projects/1/tasks/1/schedules/8')
    expect(text($('main'))).toContain('Orphan, as Rina')
  })
})

describe('the repeat picker', () => {
  test('writes the cron expression for each choice', () => {
    const base = toRepeat('0 2 * * *')
    expect(base.kind).toBe('daily')
    expect(repeatCron({ ...base, kind: 'hourly', minute: '15' })).toEqual({ cron: '15 * * * *' })
    expect(repeatCron({ ...base, kind: 'daily', at: '02:30' })).toEqual({ cron: '30 2 * * *' })
    expect(repeatCron({ ...base, kind: 'weekdays', at: '07:05' })).toEqual({ cron: '5 7 * * 1-5' })
    expect(repeatCron({ ...base, kind: 'weekly', at: '18:00', dow: '5' })).toEqual({ cron: '0 18 * * 5' })
    expect(repeatCron({ ...base, kind: 'monthly', at: '01:00', dom: '15' })).toEqual({ cron: '0 1 15 * *' })
    expect(repeatCron({ ...base, kind: 'cron', cron: ' */10 * * * * ' })).toEqual({ cron: '*/10 * * * *' })
  })

  test('refuses what it cannot write, in plain words', () => {
    const base = toRepeat('0 2 * * *')
    expect(repeatCron({ ...base, kind: 'hourly', minute: '60' })).toEqual({ problem: 'Choose a minute from 0 to 59.' })
    expect(repeatCron({ ...base, kind: 'monthly', dom: '32' })).toEqual({ problem: 'Choose a day of the month from 1 to 31.' })
    expect(repeatCron({ ...base, kind: 'daily', at: '' })).toEqual({ problem: 'Choose the time of day it starts.' })
    expect('problem' in repeatCron({ ...base, kind: 'cron', cron: '  ' })).toBe(true)
  })

  test('reads an expression back into the choice that writes it, or as advanced', () => {
    expect(toRepeat('15 * * * *')).toMatchObject({ kind: 'hourly', minute: '15' })
    expect(toRepeat('5 7 * * 1-5')).toMatchObject({ kind: 'weekdays', at: '07:05' })
    expect(toRepeat('0 18 * * 5')).toMatchObject({ kind: 'weekly', at: '18:00', dow: '5' })
    expect(toRepeat('0 1 15 * *')).toMatchObject({ kind: 'monthly', at: '01:00', dom: '15' })
    expect(toRepeat('@daily')).toMatchObject({ kind: 'daily', at: '00:00' })
    for (const odd of ['*/15 9-17 * * 1-5', '0 2 * 6 *', '0 2 1 * 1', '0 25 * * *', '0,30 * * * *', 'nonsense']) {
      expect(toRepeat(odd)).toMatchObject({ kind: 'cron', cron: odd })
      expect(repeatWords(odd)).toBeNull()
    }
  })

  test('says each choice in words', () => {
    expect(repeatWords('5 * * * *')).toBe('Every hour at :05')
    expect(repeatWords('0 2 * * *')).toBe('Every day at 02:00')
    expect(repeatWords('5 7 * * 1-5')).toBe('Weekdays at 07:05')
    expect(repeatWords('0 18 * * 5')).toBe('Fridays at 18:00')
    expect(repeatWords('0 18 * * 7')).toBe('Sundays at 18:00')
    expect(repeatWords('0 1 15 * *')).toBe('Day 15 of each month at 01:00')
  })

  test('makes a schedule without a cron expression typed', async () => {
    const list: TaskSchedule[] = []
    const api = stub({
      ...page(() => ({ body: { schedules: list } })),
      'POST /api/projects/1/tasks/1/schedules': (body) => {
        const b = body as { name: string; cron_expr: string }
        const created = schedule(7, { name: b.name, cron_expr: b.cron_expr })
        list.push(created)
        return { status: 201, body: created }
      },
    })
    await mount('/projects/1/tasks/1/schedules', api)
    await click(byText('button', 'Add schedule'))
    expect($('#sch-cron')).toBeNull()
    expect(($('#sch-kind') as HTMLSelectElement).value).toBe('daily')
    await setValue('#sch-name', 'Friday evening')
    await click($('input[name="srv"][value="1"]'))
    await setValue('#sch-kind', 'weekly')
    await setValue('#sch-dow', '5')
    await setValue('#sch-at', '18:30')
    expect(text(dialog())).toContain('As cron: 30 18 * * 5')
    await submit('dialog form')
    const sent = api.calls.find((c) => c.method === 'POST')?.body as { cron_expr?: string; time_zone?: string } | undefined
    expect(sent?.cron_expr).toBe('30 18 * * 5')
    expect(sent?.time_zone).toBe(ownZone())
    expect(text($('tbody'))).toContain('Fridays at 18:30')
  })

  test('keeps a way to type an expression, starting from the choice made', async () => {
    const api = stub({
      ...page({ body: { schedules: [] } }),
      'POST /api/projects/1/tasks/1/schedules': (body) => ({ status: 201, body: schedule(7, { cron_expr: (body as { cron_expr: string }).cron_expr }) }),
    })
    await mount('/projects/1/tasks/1/schedules', api)
    await click(byText('button', 'Add schedule'))
    await setValue('#sch-name', 'Quarter hours')
    await click($('input[name="srv"][value="1"]'))
    await setValue('#sch-kind', 'hourly')
    await setValue('#sch-minute', '15')
    await setValue('#sch-kind', 'cron')
    expect(($('#sch-cron') as HTMLInputElement).value).toBe('15 * * * *')
    await setValue('#sch-cron', '*/15 * * * *')
    await submit('dialog form')
    expect((api.calls.find((c) => c.method === 'POST')?.body as { cron_expr?: string } | undefined)?.cron_expr).toBe('*/15 * * * *')
  })

  test('opens a schedule the picker cannot say as advanced, and loses nothing on save', async () => {
    const odd = schedule(5, { name: 'Odd one', cron_expr: '*/15 9-17 * * 1-5' })
    const api = stub({
      ...page({ body: { schedules: [odd] } }),
      'PATCH /api/projects/1/schedules/5': (body) => ({ body: { ...odd, ...(body as object) } }),
    })
    await mount('/projects/1/tasks/1/schedules', api)
    await click($('button[aria-label="Edit Odd one"]'))
    expect(($('#sch-kind') as HTMLSelectElement).value).toBe('cron')
    expect(($('#sch-cron') as HTMLInputElement).value).toBe('*/15 9-17 * * 1-5')
    await setValue('#sch-name', 'Office hours')
    await submit('dialog form')
    const sent = api.calls.find((c) => c.method === 'PATCH')?.body as Record<string, unknown>
    // Only what changed is sent, so the schedule's approval stays where only the name changed.
    expect(sent).toEqual({ name: 'Office hours' })
    expect(text($('tbody'))).toContain('Office hours')
  })

  test('opens a schedule it can say in the picker, and sends the new expression when changed', async () => {
    const api = stub({
      ...page({ body: { schedules: [schedule(1, { cron_expr: '@daily' })] } }),
      'PATCH /api/projects/1/schedules/1': (body) => ({ body: schedule(1, body as Partial<TaskSchedule>) }),
    })
    await mount('/projects/1/tasks/1/schedules', api)
    await click($('button[aria-label="Edit Nightly"]'))
    expect(($('#sch-kind') as HTMLSelectElement).value).toBe('daily')
    expect(($('#sch-at') as HTMLInputElement).value).toBe('00:00')
    await setValue('#sch-at', '03:15')
    await submit('dialog form')
    expect(api.calls.find((c) => c.method === 'PATCH')?.body).toEqual({ cron_expr: '15 3 * * *' })
  })
})

describe('the schedule dialog', () => {
  test('opens at its own address, and closes on Cancel, Escape and Back', async () => {
    await mount('/projects/1/tasks/1/schedules/new', stub(page({ body: { schedules: [schedule(1)] } })))
    expect(text($('dialog h2'))).toBe('Add a schedule')
    expect(text($('dialog .sheet-head p'))).toContain('Nightly backup, version 1. It runs as you, Rina Halim; your rights are checked at every start.')
    await click(byText('dialog button', 'Cancel'))
    expect(at.path).toBe('/projects/1/tasks/1/schedules')
    expect(dialog()).toBeNull()

    await click(byText('button', 'Add schedule'))
    expect(at.path).toBe('/projects/1/tasks/1/schedules/new')
    await act(async () => {
      dialog()!.dispatchEvent(new Event('cancel', { cancelable: true }))
    })
    await new Promise((r) => setTimeout(r, 0))
    await mount('/projects/1/tasks/1/schedules/1/edit', stub(page({ body: { schedules: [schedule(1)] } })))
    expect(text($('dialog h2'))).toBe('Edit Nightly')
    expect(text($('aside.rail h2'))).toBe('Nightly')
  })

  test('shows the cron it writes and the next three starts as the person types', async () => {
    await mount('/projects/1/tasks/1/schedules/new', stub(page({ body: { schedules: [] } })))
    expect(text($('#sch-cron-h'))).toBe('As cron: 0 2 * * *')
    expect($$('#sch-starts li').length).toBe(3)
    expect(text($('#sch-starts li'))).toMatch(/^(Today|Tomorrow), 02:00/)
    await setValue('#sch-at', '22:15')
    expect(text($('#sch-cron-h'))).toBe('As cron: 15 22 * * *')
    expect(text($('#sch-starts li'))).toContain('22:15')
    const order = $$('dialog .sheet-body > *').map((e) => e.querySelector('legend, label, h3, summary')?.textContent ?? '')
    expect(order.filter(Boolean)).toEqual(['Name', 'Repeats', 'Time zone', 'Next three starts', 'Servers', 'More options'])
  })

  test('names a bad expression under the field, before anything is sent', async () => {
    const api = stub(page({ body: { schedules: [] } }))
    await mount('/projects/1/tasks/1/schedules/new', api)
    await setValue('#sch-name', 'Bad')
    await click($('input[name="srv"][value="1"]'))
    await setValue('#sch-kind', 'cron')
    await setValue('#sch-cron', '61 2 * * *')
    expect(text($('#sch-cron-e'))).toBe('The minute part takes 0 to 59.')
    expect(text($('#sch-starts'))).toBe('None until the time above is fixed.')
    await setValue('#sch-cron', '0 0 31 2 *')
    expect(text($('#sch-cron-e'))).toBe('This matches no time in the next 5 years. Check the day and the month.')
    await submit('dialog form')
    expect(api.calls.some((c) => c.method === 'POST')).toBe(false)
  })

  test('groups servers by environment and asks for approval for a two-person one', async () => {
    const api = stub({
      ...page({ body: { schedules: [] } }),
      'POST /api/projects/1/tasks/1/schedules': (body) => ({
        status: 201,
        body: schedule(9, { ...(body as Partial<TaskSchedule>), next_runs: [], next_run_at: null, approval: { status: 'pending', approval_id: 12, task_version: 1, decided_by: null, decider_name: null, decided_at: null } }),
      }),
    })
    await mount('/projects/1/tasks/1/schedules/new', api)
    expect($$('dialog .env-h').map(text)).toEqual(['default', 'ProductionA second person approves every run on these'])
    expect(text($('#sch-save'))).toBe('Save schedule')
    await click($('input[name="srv"][value="2"]'))
    expect(text($('#sch-save'))).toBe('Save and ask for approval')
    expect(text($('#sch-appr'))).toContain('web-1 is in Production, where a second person approves every run, a dry run too.')
    await setValue('#sch-name', 'Saturday patch window')
    await click($('#sch-diff'))
    await submit('dialog form')
    const sent = api.calls.find((c) => c.method === 'POST')?.body as Record<string, unknown>
    expect(sent).toMatchObject({ name: 'Saturday patch window', cron_expr: '0 2 * * *', server_ids: [2], dry_run: false, show_diff: true })
    expect(at.path).toBe('/projects/1/tasks/1/schedules/9')
    expect(text($('aside.rail'))).toContain('Waiting for approval')
    const f = facts('aside.rail')
    expect(f['Approval']).toBe('Waiting, request #12')
    expect($('aside.rail a[href="/projects/1/approvals/12"]')).not.toBeNull()
  })
})

describe('the schedule panel', () => {
  test('has every row, in order, with the cron and who made it', async () => {
    await mount('/projects/1/tasks/1/schedules/1', stub(page({ body: { schedules: [schedule(1, { server_ids: [2, 1] })] } })))
    expect($$('aside.rail dt').map(text)).toEqual(['Repeats', 'As cron', 'Next starts', 'Servers', 'Values', 'Options', 'Runs as', 'Approval', 'Made by', 'Last start'])
    const f = facts('aside.rail')
    expect(f['As cron']).toBe('0 2 * * * Asia/Jakarta')
    expect($$('aside.rail .envs > span').map(text)).toEqual(['default: db-1', 'Production: web-1'])
    expect(f['Made by']).toMatch(/^Rina Halim, /)
    expect(f['Made by']).not.toMatch(/AM|PM/)
  })

  test('offers Ask again for a refused schedule, which turns it on again', async () => {
    const refused = schedule(8, {
      name: 'Monthly',
      next_runs: [],
      approval: { status: 'rejected', approval_id: 2, task_version: 1, decided_by: 2, decider_name: 'Sari Dewi', decided_at: '2026-12-08T05:00:00Z' },
    })
    const api = stub({
      ...page({ body: { schedules: [refused] } }),
      'PATCH /api/projects/1/schedules/8': () => ({ body: { ...refused, approval: { ...refused.approval, status: 'pending', approval_id: 13 } } }),
    })
    await mount('/projects/1/tasks/1/schedules/8', api)
    expect(text($('tbody tr'))).toContain('Approval refused')
    expect(text($('aside.rail'))).toContain('Sari Dewi refused it. Change the schedule and save it, or ask again as it is.')
    expect(facts('aside.rail')['Approval']).toBe('Refused, request #2')
    await click(byText('aside.rail button', 'Ask again'))
    expect(api.calls.find((c) => c.method === 'PATCH')?.body).toEqual({ enabled: true })
    expect(text($('aside.rail'))).toContain('Waiting for approval')
  })

  test('a held schedule says it is held and why, with no next start (docs/api-execution.md)', async () => {
    const held = schedule(6, {
      name: 'Nightly',
      next_runs: [],
      next_run_at: null,
      hold_reason: 'legacy_approval',
      hold_message: 'Held since the upgrade: approvals now cover the exact code and servers. Ask for a fresh review to start it again.',
      approval: { status: 'held', approval_id: 3, task_version: 1, decided_by: 2, decider_name: 'Sari Dewi', decided_at: '2026-12-08T05:00:00Z' },
    })
    await mount('/projects/1/tasks/1/schedules/6', stub(page({ body: { schedules: [held] } })))
    expect(text($('tbody tr'))).toContain('Held for review')
    expect(facts('aside.rail')['Next starts']).toBe(held.hold_message as string)
  })

  test('a held schedule starts again only through a fresh review an admin asks for (docs/api-execution.md, 8.5)', async () => {
    const held = schedule(6, {
      next_runs: [],
      next_run_at: null,
      hold_reason: 'uncertain_state',
      hold_message: 'Held because a run of the newly approved revision did not succeed after Ansible started, so the servers may be partly changed. Check the servers, then ask for a fresh review.',
      approval: { status: 'held', approval_id: 3, task_version: 1, decided_by: 2, decider_name: 'Sari Dewi', decided_at: '2026-12-08T05:00:00Z' },
    })
    const api = stub({
      ...page({ body: { schedules: [held] } }),
      'POST /api/projects/1/schedules/6/request-review': {
        body: { ...held, hold_reason: 'awaiting_approval', approval: { status: 'pending', approval_id: 4, task_version: 1, decided_by: null, decider_name: null, decided_at: null } },
      },
    })
    await mount('/projects/1/tasks/1/schedules/6', api)
    expect(text($('aside.rail'))).toContain('Check the servers, then ask for a fresh review.')
    await click(byText('aside.rail button', 'Ask for a fresh review'))
    expect(api.calls.find((c) => c.method === 'POST')?.path).toBe('/api/projects/1/schedules/6/request-review')
    expect(text($('#toast'))).toContain('Asked for a fresh review of Nightly')
  })

  test('an approved schedule with newer content waiting says it keeps running the approved revision', async () => {
    const s = schedule(6, {
      approval: { status: 'approved', approval_id: 3, task_version: 1, decided_by: 2, decider_name: 'Sari Dewi', decided_at: '2026-12-08T05:00:00Z' },
      revision: {
        in_force: { approval_id: 3, commit: '9f2c4e1a7b3d5f60812c4e6a8b0d2f4a6c8e0b2d', task_version: 1, verified: true },
        candidate: { approval_id: 8, status: 'pending', commit: 'b71d0a3e', task_version: 1 },
        fallback: null,
      },
    })
    await mount('/projects/1/tasks/1/schedules/6', stub(page({ body: { schedules: [s] } })))
    expect(text($('aside.rail'))).toContain('Newer content waits for review in Approvals. Until someone approves it, this schedule keeps running the approved revision, commit 9f2c4e1a7b3d.')
  })

  test('a schedule running its previous revision once says it undoes nothing', async () => {
    const note = 'This schedule runs its previous approved revision once, because the newly approved one failed before Ansible started. Running the previous revision does not undo what the failed run changed on the servers.'
    const s = schedule(6, {
      approval: { status: 'approved', approval_id: 3, task_version: 1, decided_by: 2, decider_name: 'Sari Dewi', decided_at: '2026-12-08T05:00:00Z' },
      revision: { in_force: { approval_id: 3, commit: '9f2c4e1a', task_version: 1, verified: true }, candidate: null, fallback: null, running_fallback: true, note },
    })
    await mount('/projects/1/tasks/1/schedules/6', stub(page({ body: { schedules: [s] } })))
    expect(text($('aside.rail'))).toContain('does not undo what the failed run changed on the servers')
  })

  test('the delete dialog says a waiting request is withdrawn', async () => {
    const waiting = schedule(7, { name: 'Saturday patch window', approval: { status: 'pending', approval_id: 9, task_version: 1, decided_by: null, decider_name: null, decided_at: null } })
    await mount('/projects/1/tasks/1/schedules/7/delete', stub(page({ body: { schedules: [waiting] } })))
    expect(text(dialog())).toContain('It stops starting. Its past runs stay in History, and its waiting request is withdrawn.')
  })
})

describe('a schedule whose servers will not run', () => {
  const sshServer = (id: number, name: string, state: 'confirmed' | 'seen' | 'none' | 'changed') => ({
    ...srv(id, name, defaultEnv),
    connection: 'ssh',
    address: `192.0.2.${id}`,
    ssh_port: 22,
    host_key_state: state,
    host_key_trusted: state === 'confirmed',
  })
  const refused = schedule(4, {
    server_ids: [1, 2, 3],
    last_run_at: '2026-12-12T19:00:00Z',
    last_error: 'The host key of db-1 is not confirmed, so nothing ran. Confirm the key on the Servers page, then start the run again.',
  })
  const changed = { body: { servers: [sshServer(1, 'db-1', 'confirmed'), sshServer(2, 'web-1', 'confirmed'), sshServer(3, 'web-2', 'changed')] } }

  test('says Next start blocked, and reviewing the key is the one labelled button', async () => {
    await mount('/projects/1/tasks/1/schedules/4', stub({ ...page({ body: { schedules: [{ ...refused, last_error: '' }] } }), 'GET /api/projects/1/servers': changed }))
    expect(text($('.rail .ph .state.negative'))).toBe('Next start blocked')
    expect(text($('.rail .needs.negative p'))).toBe('The next start will not begin: the host key of web-2 changed. Review the key, or take web-2 out of this schedule.')
    expect(labelled()).toEqual(['Review the key of web-2'])
    expect($('.rail .needs a')?.getAttribute('href')).toBe('/projects/1/servers/3/host-key')
    expect(opened()).toEqual(['Last start'])
  })

  test('a refusal whose keys are settled since is said in the block, with nothing to link', async () => {
    const fine = { body: { servers: [sshServer(1, 'db-1', 'confirmed'), sshServer(2, 'web-1', 'confirmed'), sshServer(3, 'web-2', 'confirmed')] } }
    await mount('/projects/1/tasks/1/schedules/4', stub({ ...page({ body: { schedules: [refused] } }), 'GET /api/projects/1/servers': fine }))
    expect(text($('.rail .needs'))).toBe('The last start did not begin: The host key of db-1 is not confirmed, so nothing ran. Confirm the key on the Servers page, then start the run again. The next start tries again.')
    expect($('.rail .hk-links')).toBeNull()
    expect(opened()).toEqual(['Last start'])
  })

  test('links nothing when every key is confirmed and the last start began', async () => {
    const fine = { body: { servers: [sshServer(1, 'db-1', 'confirmed'), sshServer(2, 'web-1', 'confirmed'), sshServer(3, 'web-2', 'confirmed')] } }
    await mount('/projects/1/tasks/1/schedules/4', stub({ ...page({ body: { schedules: [{ ...refused, last_error: '' }] } }), 'GET /api/projects/1/servers': fine }))
    expect($('.hk-links')).toBeNull()
    expect($('.rail .needs')).toBeNull()
  })
})

describe('the anatomy of the schedule panel', () => {
  test('has pause, edit and copy, with delete last and apart, and four folded groups', async () => {
    await mount('/projects/1/tasks/1/schedules/4', stub(page({ body: { schedules: [schedule(4)] } })))
    expect(bar()).toEqual(['Pause Nightly', 'Edit Nightly', 'Make a copy of Nightly', '|', 'Delete Nightly'])
    expect(Object.keys(summaries())).toEqual(['When', 'What it runs', 'Who', 'Last start'])
    for (const v of Object.values(summaries())) expect(v).not.toBe('')
    expect(opened()).toEqual([])
  })
})
