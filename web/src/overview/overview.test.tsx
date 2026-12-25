import { describe, expect, test } from 'bun:test'
import type { ProjectWebhook, RunApproval, Server, StandardsGrid, TaskRun, TaskSchedule } from '../api/types.ts'
import { $, $$, act, apiError, at, byText, click, domForThisFile, frame, hang, mount, mountNode, settle, stub, text, type Answer, type Call } from '../test/harness.tsx'
import { AppRoutes } from '../app/App.tsx'
import { ClientContext } from '../app/client-context.ts'

domForThisFile()

const now = Date.now()
const ago = (ms: number) => new Date(now - ms).toISOString()
const ahead = (ms: number) => new Date(now + ms).toISOString()
const H = 3600e3

const defaultEnv = { id: 1, name: 'default', protected: false }

function server(id: number, name: string, more: Partial<Server> = {}): Server {
  return {
    id,
    name,
    connection: 'ssh',
    address: `10.0.0.${id}`,
    ssh_user: 'deploy',
    ssh_port: 22,
    ssh_key_path: '',
    host_key_state: 'confirmed',
    host_key_trusted: true,
    groups: ['web'],
    uses_sudo: false,
    created_at: '2026-12-06T02:15:04Z',
    test: { status: 'ready', tested_at: ago(2 * H), checks: [] },
    environment: defaultEnv,
    origin: 'manual',
    inventory_source_id: null,
    in_inventory: true,
    left_inventory_at: null,
    status: 'ready',
    status_reason: '',
    facts: null,
    ...more,
  }
}

function facts(percent: number, collected = ago(H)) {
  return {
    collected_at: collected,
    system: 'Ubuntu',
    system_version: '22.04',
    family: 'Debian',
    kernel: '',
    architecture: 'x86_64',
    cpus: 2,
    memory_mb: 4096,
    root_disk: { size_bytes: 100, used_bytes: percent, used_percent: percent },
    up_since: null,
    python_version: '',
    package_manager: 'apt',
    virtualization: '',
    time_zone: 'WIB',
    utc_offset: '+0700',
  }
}

function run(id: number, status: string, more: Partial<TaskRun> & { task_name?: string } = {}): TaskRun {
  return {
    id,
    playbook: `playbooks/r${id}.yml`,
    status,
    dry_run: false,
    started_at: ago(H),
    results: [],
    task_id: 3,
    task_version: 1,
    started_by: 'Rina Halim',
    finished_at: ago(H - 60e3),
    task_name: 'Security updates',
    ...more,
  } as TaskRun
}

function approval(id: number, more: Partial<RunApproval> = {}): RunApproval {
  return {
    id,
    project_id: 1,
    kind: 'run',
    task_id: 3,
    task_name: 'Security updates',
    task_version: 2,
    current_task_version: 2,
    schedule_id: null,
    schedule_name: '',
    dry_run: false,
    expires_at: ahead(5 * H),
    may_decide: true,
    server_ids: [1, 2],
    server_names: ['web-1', 'web-2'],
    values: {},
    show_diff: false,
    use_last_commit: false,
    commit: 'abc',
    status: 'pending',
    requested_by: 2,
    requester_name: 'Budi Santoso',
    decided_by: null,
    decider_name: '',
    note: '',
    run_id: null,
    created_at: ago(H),
    decided_at: null,
    ...more,
  }
}

function schedule(id: number, name: string, more: Partial<TaskSchedule> = {}): TaskSchedule {
  return {
    id,
    project_id: 1,
    task_id: 3,
    task_name: 'Security updates',
    name,
    cron_expr: '0 6 * * *',
    server_ids: [1],
    values: {},
    dry_run: false,
    show_diff: false,
    use_last_commit: false,
    enabled: true,
    next_run_at: null,
    last_run_at: null,
    last_run_id: null,
    last_error: '',
    created_by: 1,
    created_at: '2026-12-06T02:15:04Z',
    updated_at: '2026-12-06T02:15:04Z',
    time_zone: 'Asia/Jakarta',
    next_runs: [],
    paused_reason: '',
    last_skip_at: null,
    last_skip_reason: '',
    run_as_user_id: 1,
    run_as_name: 'Rina Halim',
    approval: { status: 'not_needed', approval_id: null, task_version: null, decided_by: null, decider_name: null, decided_at: null },
    ...more,
  }
}

function webhook(id: number, name: string, more: Partial<ProjectWebhook> = {}): ProjectWebhook {
  return {
    id,
    project_id: 1,
    name,
    kind: 'slack',
    url_credential_id: 1,
    url_credential_name: 'Slack address',
    signing_credential_id: null,
    signing_credential_name: '',
    on_succeeded: false,
    on_failed: true,
    on_cancelled: false,
    protected_only: false,
    enabled: true,
    last_sent_at: null,
    last_status_code: null,
    last_error: '',
    created_by: 1,
    created_at: '2026-12-06T02:15:04Z',
    updated_at: '2026-12-06T02:15:04Z',
    attempts: [],
    ...more,
  }
}

const zero = { meets: 0, differs: 0, failed: 0, unreachable: 0, not_checked: 0, stale: 0 }

function standards(differsOn: number[] = []): StandardsGrid {
  return {
    stale_after_days: 7,
    standards: [
      {
        task_id: 7,
        name: 'Clock in sync',
        summary: '',
        version: 1,
        changes_servers: true,
        may_run: true,
        pins: [],
        server_ids: [1, 2],
        totals: { ...zero, differs: differsOn.length, meets: 2 - differsOn.length },
      },
    ],
    servers: [
      { id: 1, name: 'web-1', environment: defaultEnv, totals: zero },
      { id: 2, name: 'web-2', environment: defaultEnv, totals: zero },
    ],
    cells: [1, 2].map((sid) => ({
      task_id: 7,
      server_id: sid,
      state: differsOn.includes(sid) ? ('differs' as const) : ('meets' as const),
      changes: differsOn.includes(sid) ? 2 : 0,
      untested_steps: 0,
      run_id: 50 + sid,
      checked_at: ago(H),
      dry_run: true,
      stale: false,
    })),
  }
}

type Data = {
  approvals?: Answer
  failed?: Answer
  lately?: Answer
  schedules?: Answer
  servers?: Answer
  webhooks?: Answer
  standards?: Answer
  favorites?: Answer
  savedFavorites?: Answer
  orderedFavorites?: Answer
  /** A run's file list, by run id. */
  artifacts?: Record<number, Answer>
}

const ok = (body: unknown): Answer => ({ body })

/** api answers each call of the page; nothing in it means a quiet project. */
function api(d: Data = {}) {
  const runs = (_: unknown, url: URL) => {
    const a = url.searchParams.has('since') ? (d.failed ?? ok({ runs: [] })) : (d.lately ?? ok({ runs: [] }))
    return typeof a === 'function' ? a(undefined, url) : (a as { status?: number; body?: unknown })
  }
  return stub({
    'GET /api/projects/1/approvals?status=pending': d.approvals ?? ok({ approvals: [] }),
    'GET /api/projects/1/runs': runs,
    'GET /api/projects/1/schedules': d.schedules ?? ok({ schedules: [] }),
    'GET /api/projects/1/servers': d.servers ?? ok({ servers: [server(1, 'web-1'), server(2, 'web-2')] }),
    'GET /api/projects/1/webhooks': d.webhooks ?? ok({ webhooks: [] }),
    'GET /api/projects/1/standards': d.standards ?? ok(standards()),
    'GET /api/projects/1/favorites': d.favorites ?? ok({ favorites: [] }),
    ...(d.savedFavorites ? { 'PUT /api/projects/1/favorites': d.savedFavorites } : {}),
    ...(d.orderedFavorites ? { 'PUT /api/projects/1/favorites/order': d.orderedFavorites } : {}),
    ...Object.fromEntries(Object.entries(d.artifacts ?? {}).map(([id, a]) => [`GET /api/projects/1/runs/${id}/artifacts`, a])),
  })
}

const needs = () => $$('.ov-needs li.ov-item')
const needWords = () => needs().map((li) => text(li.querySelector('.state')))
const linkOf = (li: Element) => li.querySelector('a')?.getAttribute('href')
const section = (title: string) => $$('section.card').find((s) => text(s.querySelector('h2')) === title) ?? null
const pageCalls = (calls: Call[]) => calls.filter((c) => c.method === 'GET')

/** Everything that needs a person, one of each kind. */
function busy(): Data {
  return {
    approvals: ok({ approvals: [approval(15)] }),
    failed: ok({ runs: [run(41, 'failed'), run(40, 'succeeded'), run(39, 'timed_out', { task_name: 'Disk space', dry_run: true })] }),
    schedules: ok({
      schedules: [
        schedule(6, 'Nightly', { enabled: false, paused_reason: 'Rina Halim is no longer an admin of this project.' }),
        schedule(8, 'Hourly', { last_error: 'web-9 has no confirmed host key.' }),
      ],
    }),
    servers: ok({
      servers: [
        server(1, 'web-1'),
        server(2, 'web-2', { status: 'unreachable' }),
        server(3, 'web-9', { host_key_state: 'none', host_key_trusted: false, status: 'not_tested' }),
        server(4, 'db-1', { facts: facts(91) }),
      ],
    }),
    webhooks: ok({ webhooks: [webhook(2, 'Ops Slack', { attempts: [{ at: ago(H), run_id: 41, delivery_id: 'd1', attempt: 3, status_code: 500, error: 'The address answered 500.' }] })] }),
    standards: ok(standards([1, 2])),
  }
}

describe('the Overview', () => {
  test('is the page at a project’s own address, first in the menu, with no redirect', async () => {
    const a = api()
    await mount('/projects/1', a)
    expect(at.path).toBe('/projects/1')
    expect(text($('h1'))).toBe('Overview')
    const menu = $$('nav.nav a').map((x) => [text(x), x.getAttribute('href')])
    expect(menu[0]).toEqual(['Overview', '/projects/1'])
    expect(menu[1]).toEqual(['Tasks', '/projects/1/tasks'])
    expect($('nav.nav a[aria-current="page"]')?.textContent).toContain('Overview')
  })

  test('old bookmarks to a section still open that section, and / opens the Overview', async () => {
    await mount('/projects/1/approvals', api())
    expect(at.path).toBe('/projects/1/approvals')
    expect(text($('h1'))).toBe('Approvals')
    const current = $$('nav.nav a[aria-current="page"]').map(text)
    expect(current.length).toBe(1)
    expect(current[0]).toContain('Approvals')

    await mount('/', api())
    expect(at.path).toBe('/projects/1')
    expect(text($('h1'))).toBe('Overview')
  })

  test('makes eight calls, the runs of the last 24 hours and the last eight', async () => {
    const a = api()
    await mount('/projects/1', a)
    // The frame asks for /api/health and the menu's approval count itself; the page's own calls are the rest.
    const gets = pageCalls(a.calls).filter((c) => c.path.startsWith('/api/projects/1/'))
    expect(new Set(gets.map((c) => c.path)).size).toBe(8)
    const runs = gets.filter((c) => c.path.startsWith('/api/projects/1/runs')).map((c) => new URL(c.path, 'http://x').searchParams)
    expect(runs.length).toBe(2)
    const recent = runs.find((q) => q.has('since'))!
    expect(Math.abs(Date.parse(recent.get('since')!) - (now - 24 * H))).toBeLessThan(60e3)
    expect(recent.get('limit')).toBe('500')
    expect(runs.find((q) => !q.has('since'))!.get('limit')).toBe('8')
  })

  test('says all clear in words when nothing needs the person', async () => {
    await mount('/projects/1', api())
    expect(needs().length).toBe(0)
    expect(text($('.ov-needs .ov-clear'))).toBe('No alerts or approvals.')
  })

  test('cards read Quick operations, Alerts and approvals, Recent results, Recent runs, Upcoming runs: own tasks first, then attention, results, recent, upcoming', async () => {
    await mount('/projects/1', api(busy()))
    expect($$('.ov-page section.card h2').map(text)).toEqual(['Quick operations', 'Alerts and approvals', 'Recent results', 'Recent runs', 'Upcoming runs'])
    const page = text($('.ov-page'))
    for (const old of ['Needs you', 'Coming up', 'Lately', 'What needs you', 'All clear']) expect(page).not.toContain(old)
    expect($$('.ov-layout > section').map((s) => s.className.split(' ').pop())).toEqual(['ov-quick', 'ov-needs', 'ov-results', 'ov-recent', 'ov-upcoming'])
    expect(text($('h1 + .sub'))).toBe('Platform')
  })

  test('a failed run a schedule started says which schedule started it', async () => {
    await mount(
      '/projects/1',
      api({
        failed: ok({ runs: [run(41, 'failed'), run(40, 'timed_out')] }),
        schedules: ok({ schedules: [schedule(6, 'Nightly', { last_run_id: 41, last_run_at: ago(H) })] }),
      }),
    )
    const [scheduled, own] = needs()
    expect(text(scheduled.querySelector('.ov-alert-meta'))).toMatch(/^(Today|Yesterday), \d\d:\d\d · Started by the schedule Nightly$/)
    expect(linkOf(scheduled)).toBe('/projects/1/runs/41')
    expect(text(own.querySelector('.ov-alert-meta'))).toMatch(/· Rina Halim$/)
  })

  test('each kind of item has a named word and a link to where it is fixed, most urgent first', async () => {
    await mount('/projects/1', api(busy()))
    expect($('.ov-clear')).toBeNull()
    expect(needWords()).toEqual([
      'Pending',
      'Failed',
      'Timed out',
      'Unreachable',
      'Host key not confirmed',
      'Disk nearly full',
      'Paused by mangest',
      'Start refused',
      'Webhook failing',
      'Differs',
    ])
    const [appr, failed, timedOut, unreach, key, disk, paused, refused, hook, differs] = needs()
    expect(text(appr)).toContain('Budi Santoso asks to run Security updates on web-1, web-2. It expires in 5 h.')
    expect(linkOf(appr)).toBe('/projects/1/approvals/15')
    // A failed run is its task name, a separate status, compact time and actor, and a link to the run; not a sentence.
    expect(text(failed.querySelector('.ov-alert-name'))).toBe('Security updates')
    expect(text(failed.querySelector('.state'))).toBe('Failed')
    expect(text(failed.querySelector('.ov-alert-meta'))).toMatch(/^(Today|Yesterday), \d\d:\d\d · Rina Halim$/)
    expect(text(failed.querySelector('a'))).toBe('Run #41')
    expect(text(failed)).not.toContain('failed.')
    expect(linkOf(failed)).toBe('/projects/1/runs/41')
    expect(text(timedOut.querySelector('.ov-alert-name'))).toBe('Disk space')
    expect(text(timedOut.querySelector('.state'))).toBe('Timed out')
    expect(text(timedOut.querySelector('.ov-alert-meta'))).toMatch(/^Dry run · .+ · Rina Halim$/)
    expect(text(timedOut.querySelector('a'))).toBe('Run #39')
    expect(linkOf(timedOut)).toBe('/projects/1/runs/39')
    expect(text(unreach)).toContain('web-2 could not be reached at its last test.')
    expect(linkOf(unreach)).toBe('/projects/1/servers/2')
    expect(text(key)).toContain('web-9 will not run until its host key is confirmed.')
    expect(linkOf(key)).toBe('/projects/1/servers/3/host-key')
    expect(text(disk)).toContain('The disk of db-1 is 91% used.')
    expect(linkOf(disk)).toBe('/projects/1/servers/4')
    expect(text(paused)).toContain('The schedule Nightly of Security updates is paused: Rina Halim is no longer an admin of this project.')
    expect(linkOf(paused)).toBe('/projects/1/tasks/3/schedules/6')
    expect(text(refused)).toContain('The last start of Hourly (Security updates) did not begin: web-9 has no confirmed host key.')
    expect(linkOf(refused)).toBe('/projects/1/tasks/3/schedules/8')
    expect(text(hook)).toContain('The webhook Ops Slack could not deliver its last message.')
    expect(linkOf(hook)).toBe('/projects/1/settings/webhooks/2')
    expect(text(differs)).toContain('Clock in sync differs on 2 servers: web-1, web-2.')
    expect(linkOf(differs)).toBe('/projects/1/standards/7')
    // Each link names what it opens, not only "Open".
    expect(needs().every((li) => (li.querySelector('a')?.textContent ?? '').length > 4)).toBe(true)
  })

  test('the other schedule states, and a schedule’s approval shown once', async () => {
    await mount(
      '/projects/1',
      api({
        approvals: ok({ approvals: [approval(20, { kind: 'schedule', schedule_id: 9, schedule_name: 'Weekly' })] }),
        schedules: ok({
          schedules: [
            schedule(5, 'Off', { enabled: false }),
            schedule(9, 'Weekly', { approval: { status: 'pending', approval_id: 20, task_version: 2, decided_by: null, decider_name: null, decided_at: null } }),
            schedule(10, 'Monthly', { approval: { status: 'pending', approval_id: 21, task_version: 2, decided_by: null, decider_name: null, decided_at: null } }),
            schedule(11, 'Daily', { approval: { status: 'rejected', approval_id: 22, task_version: 2, decided_by: 3, decider_name: 'Sari Dewi', decided_at: ago(H) } }),
            schedule(12, 'Early', { approval: { status: 'expired', approval_id: 23, task_version: 2, decided_by: null, decider_name: null, decided_at: null } }),
            schedule(13, 'Skips', { last_skip_at: ago(H), last_skip_reason: 'web-1 was busy.' }),
          ],
        }),
      }),
    )
    expect(needWords()).toEqual(['Pending', 'Paused', 'Waiting for approval', 'Approval refused', 'Approval expired'])
    const [appr, off, waiting, refused, expired] = needs()
    expect(text(appr)).toContain('Budi Santoso asks to approve the schedule Weekly of Security updates.')
    expect(linkOf(appr)).toBe('/projects/1/approvals/20')
    expect(text(off)).toContain('The schedule Off of Security updates is paused, so it does not start.')
    expect(text(waiting)).toContain('The schedule Monthly of Security updates waits for a second person to approve it.')
    expect(linkOf(waiting)).toBe('/projects/1/approvals/21')
    expect(text(refused)).toContain('Sari Dewi refused the schedule Daily of Security updates.')
    expect(linkOf(refused)).toBe('/projects/1/tasks/3/schedules/11')
    expect(text(expired)).toContain('Nobody approved the schedule Early of Security updates in time, so it does not start.')
  })

  test('leaves out what does not need anyone', async () => {
    await mount(
      '/projects/1',
      api({
        approvals: ok({ approvals: [approval(15, { may_decide: false })] }),
        failed: ok({ runs: [run(41, 'succeeded'), run(42, 'cancelled'), run(43, 'running')] }),
        servers: ok({
          servers: [
            server(1, 'web-1', { facts: facts(84) }),
            server(2, 'gone-1', { status: 'unreachable', in_inventory: false, host_key_state: 'none' }),
            server(3, 'local-1', { connection: 'local', host_key_state: 'none', host_key_trusted: false }),
          ],
        }),
        webhooks: ok({
          webhooks: [
            webhook(1, 'Off hook', { enabled: false, attempts: [{ at: ago(H), run_id: 1, delivery_id: 'a', attempt: 1, status_code: 500, error: 'x' }] }),
            webhook(2, 'Mended', {
              attempts: [
                { at: ago(H), run_id: 2, delivery_id: 'b', attempt: 2, status_code: 200, error: '' },
                { at: ago(2 * H), run_id: 2, delivery_id: 'b', attempt: 1, status_code: 500, error: 'x' },
              ],
            }),
          ],
        }),
      }),
    )
    expect(needs().length).toBe(0)
    expect(text($('.ov-clear'))).toBe('No alerts or approvals.')
  })

  test('more than five failed runs end with a link to History', async () => {
    const many = Array.from({ length: 7 }, (_, i) => run(60 - i, 'failed'))
    await mount('/projects/1', api({ failed: ok({ runs: many }) }))
    expect(needWords()).toEqual(['Failed', 'Failed', 'Failed', 'Failed', 'Failed', 'Failed'])
    const last = needs()[5]
    expect(text(last)).toContain('2 more runs failed in the last 24 hours.')
    expect(linkOf(last)).toBe('/projects/1/history?status=failed&period=24h')
  })

  test('a call that fails says so in its own place, and the rest still shows', async () => {
    const d = busy()
    d.webhooks = apiError(500, 'internal_error', 'mangest could not read its database.')
    await mount('/projects/1', api(d))
    expect(needWords()).not.toContain('Webhook failing')
    expect(needWords()).toContain('Differs')
    expect(text($('.ov-needs'))).toContain('mangest could not load the webhooks. mangest could not read its database.')
    expect($('.ov-clear')).toBeNull()

    await mount('/projects/1', api({ webhooks: apiError(500, 'internal_error', 'Broken.') }))
    // With nothing found but one source unread, the page does not claim all clear.
    expect($('.ov-clear')).toBeNull()
    expect(text($('.ov-needs'))).toContain('No other alerts in what mangest could read.')
  })

  test('a failed call is tried again from its own place', async () => {
    let n = 0
    const flaky: Answer = () => (n++ === 0 ? apiError(500, 'internal_error', 'Broken.') : { body: { webhooks: [webhook(2, 'Ops Slack', { last_error: 'The address answered 500.' })] } })
    await mount('/projects/1', api({ webhooks: flaky }))
    await click(byText('.ov-needs button', 'Try again'))
    expect(needWords()).toEqual(['Webhook failing'])
  })

  test('the schedules failing leaves Upcoming runs saying so, and Recent runs still shows', async () => {
    await mount('/projects/1', api({ schedules: apiError(500, 'internal_error', 'Broken.'), lately: ok({ runs: [run(41, 'succeeded')] }) }))
    expect(text(section('Upcoming runs'))).toContain('mangest could not load the schedules. Broken.')
    expect(text(section('Alerts and approvals'))).toContain('mangest could not load the schedules. Broken.')
    expect($$('.ov-lately li').length).toBe(1)
  })

  test('says it is loading while the calls are out', async () => {
    await mount('/projects/1', api({ standards: hang }))
    expect(text(section('Alerts and approvals'))).toContain('Loading')
    expect($('.ov-clear')).toBeNull()
  })

  test('a viewer sees only what a viewer may see', async () => {
    const d = busy()
    d.approvals = ok({ approvals: [approval(15, { may_decide: false })] })
    await mount('/projects/1', api(d), 'viewer')
    expect(needWords()).not.toContain('Pending')
    const key = needs().find((li) => text(li.querySelector('.state')) === 'Host key not confirmed')!
    expect(text(key)).toContain('web-9 will not run until its host key is confirmed. A project admin confirms it.')
    expect(linkOf(key)).toBe('/projects/1/servers/3')
  })

  test('an operator may decide what mangest says they may', async () => {
    await mount('/projects/1', api({ approvals: ok({ approvals: [approval(15, { may_decide: true }), approval(16, { may_decide: false })] }) }), 'operator')
    expect(needs().map(linkOf)).toEqual(['/projects/1/approvals/15'])
  })
})

describe('Upcoming runs', () => {
  test('the next five starts, soonest first, with time and task', async () => {
    await mount(
      '/projects/1',
      api({
        schedules: ok({
          schedules: [
            schedule(1, 'Nightly', { next_runs: [ahead(3 * H), ahead(27 * H), ahead(51 * H)] }),
            schedule(2, 'Hourly', { task_id: 4, task_name: 'Disk space', dry_run: true, next_runs: [ahead(H), ahead(2 * H), ahead(4 * H)] }),
            schedule(3, 'Off', { enabled: false, next_runs: [ahead(H / 2)] }),
          ],
        }),
      }),
    )
    const rows = $$('.ov-coming li')
    expect(rows.length).toBe(5)
    expect(rows.map((r) => text(r.querySelector('.ov-what')))).toEqual([
      'Disk space Hourly · Dry run',
      'Disk space Hourly · Dry run',
      'Security updates Nightly',
      'Disk space Hourly · Dry run',
      'Security updates Nightly',
    ])
    expect(text(rows[0].querySelector('time'))).toMatch(/^(Today|Tomorrow), \d\d:\d\d$/)
    expect(linkOf(rows[0])).toBe('/projects/1/tasks/4/schedules/2')
  })

  test('says when nothing is scheduled', async () => {
    await mount('/projects/1', api())
    expect(text(section('Upcoming runs'))).toContain('No scheduled runs.')
  })
})

describe('Recent runs', () => {
  test('the last eight runs, one aligned row each: task, run number, status, dry run, time', async () => {
    const runs = Array.from({ length: 8 }, (_, i) => run(80 - i, i === 1 ? 'failed' : 'succeeded', i === 2 ? { dry_run: true } : {}))
    await mount('/projects/1', api({ lately: ok({ runs }) }))
    const rows = $$('.ov-lately li')
    expect(rows.length).toBe(8)
    expect(text(rows[0])).toContain('Security updates')
    expect(text(rows[0])).toContain('Succeeded')
    expect(text(rows[1])).toContain('Failed')
    expect(text(rows[2])).toContain('Dry run')
    expect(linkOf(rows[0])).toBe('/projects/1/runs/80')
    expect(Array.from(rows[0].children).map(text)).toEqual(['Security updates', '#80', 'Succeeded', '', text(rows[0].querySelector('time'))])
    expect(Array.from(rows[2].children).map(text).slice(0, 4)).toEqual(['Security updates', '#78', 'Succeeded', 'Dry run'])
    expect(text(rows[0].querySelector('time'))).toMatch(/^(Today|Yesterday), \d\d:\d\d$/)
    expect(text(section('Recent runs'))).toContain('All runs')
    expect(section('Recent runs')?.querySelector('a[href="/projects/1/history"]')).not.toBeNull()
  })

  test('a run of a playbook is named by its playbook', async () => {
    await mount('/projects/1', api({ lately: ok({ runs: [run(5, 'succeeded', { task_id: null, task_name: '', playbook: 'playbooks/site.yml' })] }) }))
    expect(text($('.ov-lately li'))).toContain('playbooks/site.yml')
  })

  test('says when nothing has run yet, and when the call fails', async () => {
    await mount('/projects/1', api())
    expect(text(section('Recent runs'))).toContain('Nothing has run yet.')
    await mount('/projects/1', api({ lately: apiError(500, 'internal_error', 'Broken.') }))
    expect(text(section('Recent runs'))).toContain('mangest could not load the runs. Broken.')
  })
})

describe('Recent results', () => {
  const files = (...paths: string[]) => ok({ artifacts: paths.map((path) => ({ path, size: 10, modified_at: ago(H) })) })
  const seen = { may_see_results: true }
  const rows = () => $$('.ov-results li')
  const artifactCalls = (calls: Call[]) => calls.filter((c) => c.path.endsWith('/artifacts')).map((c) => c.path)

  test('lists finished runs that made files, with at most three downloads and a link to the rest', async () => {
    const a = api({
      lately: ok({
        runs: [
          run(90, 'running', seen),
          run(89, 'succeeded', seen),
          run(88, 'failed', { ...seen, task_name: 'Disk space' }),
          run(87, 'succeeded', { may_see_results: false }),
          run(86, 'succeeded'),
          run(85, 'succeeded', seen),
          run(84, 'succeeded', seen),
          run(83, 'succeeded', seen),
          run(82, 'succeeded', seen),
        ],
      }),
      artifacts: {
        89: files('web-1/a.txt', 'web-1/b.txt', 'web-1/c.txt', 'web-1/d.txt', 'web-1/e.txt'),
        88: files('db-1/dump.sql'),
        85: files(),
        84: files('x.txt'),
        83: files('y.txt'),
        82: files('z.txt'),
      },
    })
    await mount('/projects/1', a)
    // Only finished runs the person may see the results of, five at most, are asked about.
    expect(artifactCalls(a.calls)).toEqual([89, 88, 85, 84, 83].map((id) => `/api/projects/1/runs/${id}/artifacts`))
    expect(rows().length).toBe(4)
    const [first, second] = rows()
    expect(text(first)).toContain('Security updates')
    expect(text(first)).toContain('Succeeded')
    expect(text(first.querySelector('time'))).toMatch(/^(Today|Yesterday), \d\d:\d\d$/)
    const downloads = Array.from(first.querySelectorAll('a[download]'))
    expect(downloads.map(text)).toEqual(['web-1/a.txt', 'web-1/b.txt', 'web-1/c.txt'])
    expect(downloads[0].getAttribute('href')).toBe('/api/projects/1/runs/89/artifacts/web-1/a.txt')
    const more = byText('.ov-results a', 'and 2 more')!
    expect(more.getAttribute('href')).toBe('/projects/1/runs/89')
    expect(text(second)).toContain('Disk space')
    expect(text(second)).toContain('Failed')
    expect(text(second)).not.toContain('more')
    expect(text(section('Recent results'))).not.toContain('#87')
  })

  test('a file list that cannot be read leaves its row with a link to the run, and no error for the page', async () => {
    await mount(
      '/projects/1',
      api({ lately: ok({ runs: [run(89, 'succeeded', seen)] }), artifacts: { 89: apiError(500, 'internal_error', 'Broken.') } }),
    )
    expect(rows().length).toBe(1)
    expect(text(rows()[0])).toContain('Security updates')
    expect(byText('.ov-results a', 'Open run #89')!.getAttribute('href')).toBe('/projects/1/runs/89')
    expect(text($('.ov-page'))).not.toContain('Broken.')
    expect($$('.ov-page button').some((b) => text(b) === 'Try again')).toBe(false)
  })

  test('asks for nothing and says what shows here when no run made files', async () => {
    const a = api({ lately: ok({ runs: [run(87, 'succeeded', { may_see_results: false }), run(86, 'succeeded')] }) })
    await mount('/projects/1', a)
    expect(artifactCalls(a.calls)).toEqual([])
    expect(rows().length).toBe(0)
    expect(text(section('Recent results'))).toContain('Results of runs that produce files appear here.')
  })
})

describe('Quick operations', () => {
  const favs = [
    { task_id: 4, name: 'Security updates', changes_servers: true, position: 0 },
    { task_id: 7, name: 'Show disk use', changes_servers: false, position: 1 },
  ]

  test('lists the person’s favorites in their order, each a link to its task page', async () => {
    await mount('/projects/1', api({ favorites: ok({ favorites: favs }) }))
    const rows = $$('.ov-quick li')
    expect(rows.map((li) => text(li.querySelector('a')))).toEqual(['Security updates', 'Show disk use'])
    expect(rows.map(linkOf)).toEqual(['/projects/1/tasks/4', '/projects/1/tasks/7'])
    expect(text(rows[0])).toContain('Changes servers')
    expect(text(rows[1])).toContain('Only reads')
    expect($('.ov-quick [aria-label="Move Security updates up"]')!.hasAttribute('disabled')).toBe(true)
    expect($('.ov-quick [aria-label="Move Show disk use down"]')!.hasAttribute('disabled')).toBe(true)
  })

  const put = (body: unknown) => {
    const ids = (body as { task_ids: number[] }).task_ids
    return { body: { favorites: ids.map((id, i) => ({ ...favs.find((f) => f.task_id === id)!, position: i })) } }
  }
  const names = () => $$('.ov-quick li a').map(text)
  const orders = (a: ReturnType<typeof api>) => a.calls.filter((c) => c.method === 'PUT').map((c) => `${c.path} ${JSON.stringify(c.body)}`)
  const fire = async (e: Element, ev: Event) => {
    await act(async () => {
      e.dispatchEvent(ev)
    })
    await settle()
  }
  const drag = async (from: Element, to: Element) => {
    await fire(from, new Event('dragstart', { bubbles: true }))
    await fire(to, new Event('dragover', { bubbles: true, cancelable: true }))
    await fire(to, new Event('drop', { bubbles: true, cancelable: true }))
    await fire(from, new Event('dragend', { bubbles: true }))
  }

  test('moves a favorite with its button and sends the whole new order to the order call', async () => {
    const a = api({ favorites: ok({ favorites: favs }), orderedFavorites: put })
    await mount('/projects/1', a)
    await click($('.ov-quick [aria-label="Move Show disk use up"]'))
    expect(orders(a)).toEqual(['/api/projects/1/favorites/order {"task_ids":[7,4]}'])
    expect(names()).toEqual(['Show disk use', 'Security updates'])
    expect(text($('.ov-quick [role="status"]'))).toBe('Show disk use moved to place 1 of 2.')
    expect(a.calls.some((c) => c.method === 'POST')).toBe(false)
  })

  test('the star stays first in each favorite row, before the task', async () => {
    await mount('/projects/1', api({ favorites: ok({ favorites: favs }) }))
    for (const li of $$('.ov-quick .ov-favs li')) {
      expect(li.firstElementChild!.matches('button.star[aria-pressed="true"]')).toBe(true)
    }
  })

  test('dragging a row onto another puts it in that place and saves the order', async () => {
    const a = api({ favorites: ok({ favorites: favs }), orderedFavorites: put })
    await mount('/projects/1', a)
    const rows = $$('.ov-quick .ov-favs li')
    expect(rows.every((li) => li.getAttribute('draggable') === 'true')).toBe(true)
    await drag(rows[1], rows[0])
    expect(orders(a)).toEqual(['/api/projects/1/favorites/order {"task_ids":[7,4]}'])
    expect(names()).toEqual(['Show disk use', 'Security updates'])
  })

  test('dropping a row on itself sends nothing', async () => {
    const a = api({ favorites: ok({ favorites: favs }), orderedFavorites: put })
    await mount('/projects/1', a)
    const rows = $$('.ov-quick .ov-favs li')
    await drag(rows[0], rows[0])
    expect(orders(a)).toEqual([])
  })

  test('Alt with an arrow key moves the focused favorite, and the keys are explained to screen readers', async () => {
    const a = api({ favorites: ok({ favorites: favs }), orderedFavorites: put })
    await mount('/projects/1', a)
    const link = $('.ov-quick .ov-favs li a')!
    expect(text(document.getElementById(link.getAttribute('aria-describedby')!))).toContain('Alt')
    await fire(link, new KeyboardEvent('keydown', { key: 'ArrowDown', bubbles: true }))
    expect(orders(a)).toEqual([])
    await fire(link, new KeyboardEvent('keydown', { key: 'ArrowDown', altKey: true, bubbles: true, cancelable: true }))
    expect(orders(a)).toEqual(['/api/projects/1/favorites/order {"task_ids":[7,4]}'])
    expect(names()).toEqual(['Show disk use', 'Security updates'])
  })

  test('shows the new order at once, before mangest answers, and holds further moves', async () => {
    const a = api({ favorites: ok({ favorites: favs }), orderedFavorites: hang })
    await mount('/projects/1', a)
    await click($('.ov-quick [aria-label="Move Show disk use up"]'))
    expect(names()).toEqual(['Show disk use', 'Security updates'])
    expect($('.ov-quick [aria-label="Move Security updates up"]')!.hasAttribute('disabled')).toBe(true)
    expect($$('.ov-quick .ov-favs li').every((li) => li.getAttribute('draggable') === 'false')).toBe(true)
  })

  test('a refused order puts the list back as it was and says so plainly', async () => {
    const a = api({
      favorites: ok({ favorites: favs }),
      orderedFavorites: apiError(409, 'conflict', 'Your favorites changed in another window. Reload the page and try again.'),
    })
    await mount('/projects/1', a)
    await click($('.ov-quick [aria-label="Move Show disk use up"]'))
    expect(names()).toEqual(['Security updates', 'Show disk use'])
    const alert = text($('.ov-quick [role="alert"]'))
    expect(alert).toContain('The new order was not saved')
    expect(alert).toContain('Reload the page and try again.')
    expect($('.ov-quick [aria-label="Move Show disk use up"]')!.hasAttribute('disabled')).toBe(false)
  })

  test('explains how to star a task when there is none', async () => {
    await mount('/projects/1', api())
    expect(text(section('Quick operations'))).toContain('Star a task on the Tasks page')
  })
})

describe('Suggested tasks', () => {
  const favs = [
    { task_id: 4, name: 'Security updates', changes_servers: true, position: 0 },
    { task_id: 7, name: 'Show disk use', changes_servers: false, position: 1 },
  ]
  const suggested = () => $$('.ov-suggested li a.name-link')

  test('the Overview reads favorites once, asking for suggestions, and makes no other call for them', async () => {
    const a = api({ favorites: ok({ favorites: favs, suggested: [{ id: 9, name: 'Rotate logs' }] }) })
    await mount('/projects/1', a)
    const favCalls = a.calls.filter((c) => c.path.startsWith('/api/projects/1/favorites'))
    expect(favCalls.map((c) => `${c.method} ${c.path}`)).toEqual(['GET /api/projects/1/favorites?suggestions=true'])
    expect(new Set(pageCalls(a.calls).filter((c) => c.path.startsWith('/api/projects/1/')).map((c) => c.path)).size).toBe(8)
  })

  test('lists suggestions under the favorites, each a plain link to its run form that starts nothing', async () => {
    const a = api({
      favorites: ok({
        favorites: favs,
        suggested: [{ id: 9, name: 'Rotate logs' }, { id: 4, name: 'Security updates' }, { id: 9, name: 'Rotate logs' }, { id: '3', name: 'Bad' }, { id: 11, name: 'Restart web' }],
      }),
    })
    await mount('/projects/1', a)
    const quick = section('Quick operations')!
    expect(text(quick.querySelector('.ov-suggested h3'))).toBe('Suggested tasks')
    // Below the person's own list, which keeps its order.
    expect($$('.ov-favs li a').map(text)).toEqual(['Security updates', 'Show disk use'])
    expect(quick.querySelector('.ov-favs')!.compareDocumentPosition(quick.querySelector('.ov-suggested')!) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()
    expect(suggested().map(text)).toEqual(['Rotate logs', 'Restart web'])
    expect(suggested().map((a) => a.getAttribute('href'))).toEqual(['/projects/1/tasks/9/run?fill=defaults', '/projects/1/tasks/11/run?fill=defaults'])
    expect(a.calls.some((c) => c.method !== 'GET')).toBe(false)
  })

  test('shows nothing when the answer has no suggestions, an empty list or a field of the wrong shape', async () => {
    for (const body of [{ favorites: favs }, { favorites: favs, suggested: [] }, { favorites: favs, suggested: null }, { favorites: favs, suggested: { id: 9 } }]) {
      await mount('/projects/1', api({ favorites: ok(body) }))
      expect($('.ov-suggested')).toBeNull()
      expect(text(section('Quick operations'))).not.toContain('Suggested tasks')
      expect($$('.ov-favs li a').map(text)).toEqual(['Security updates', 'Show disk use'])
    }
  })

  test('shows no suggestions when favorites cannot be read', async () => {
    await mount('/projects/1', api({ favorites: apiError(500, 'internal', 'mangest could not read your favorites.') }))
    expect($('.ov-suggested')).toBeNull()
    expect(text(section('Quick operations'))).toContain('mangest could not read your favorites.')
  })

  test('shows suggestions when the person has no favorite yet', async () => {
    await mount('/projects/1', api({ favorites: ok({ favorites: [], suggested: [{ id: 9, name: 'Rotate logs' }] }) }))
    expect(text(section('Quick operations'))).toContain('Star a task on the Tasks page')
    expect(suggested().map(text)).toEqual(['Rotate logs'])
  })

  test('starring a suggestion adds it after the favorites and drops it from the suggestions', async () => {
    const put = (body: unknown) => {
      const ids = (body as { task_ids: number[] }).task_ids
      const names: Record<number, string> = { 4: 'Security updates', 7: 'Show disk use', 9: 'Rotate logs' }
      return { body: { favorites: ids.map((id, i) => ({ task_id: id, name: names[id], changes_servers: true, position: i })) } }
    }
    const a = api({ favorites: ok({ favorites: favs, suggested: [{ id: 9, name: 'Rotate logs' }, { id: 11, name: 'Restart web' }] }), savedFavorites: put })
    await mount('/projects/1', a)
    await click($('.ov-suggested [aria-label="Favorite Rotate logs"]'))
    expect(a.calls.filter((c) => c.method === 'PUT').map((c) => c.body)).toEqual([{ task_ids: [4, 7, 9] }])
    expect($$('.ov-favs li a').map(text)).toEqual(['Security updates', 'Show disk use', 'Rotate logs'])
    expect(suggested().map(text)).toEqual(['Restart web'])
    expect(a.calls.filter((c) => c.path.startsWith('/api/projects/1/favorites') && c.method === 'GET').length).toBe(1)
    expect(a.calls.some((c) => c.method === 'POST')).toBe(false)
  })

  test('switching project drops the last project’s suggestions and asks the new one for its own', async () => {
    const state = frame('admin')
    if (state.status !== 'ready') throw new Error('frame not ready')
    state.projects.push({ ...state.projects[0], id: 2, slug: 'q', name: 'Billing' })
    state.me.projects.push({ id: 2, slug: 'q', name: 'Billing', role: 'admin' })
    const a = stub({
      'GET /api/projects/1/favorites': ok({ favorites: favs, suggested: [{ id: 9, name: 'Rotate logs' }] }),
      'GET /api/projects/2/favorites': hang,
    })
    await mountNode(
      <ClientContext.Provider value={a.client}>
        <AppRoutes state={state} onRetry={() => {}} />
      </ClientContext.Provider>,
      '/projects/1',
    )
    expect(suggested().map(text)).toEqual(['Rotate logs'])
    await click($('nav[aria-label="Your projects"] a[href="/projects/2"]'))
    expect(at.path).toBe('/projects/2')
    expect($('.ov-suggested')).toBeNull()
    expect(text($('.ov-quick'))).not.toContain('Rotate logs')
    expect(a.calls.filter((c) => c.path.startsWith('/api/projects/2/favorites')).map((c) => c.path)).toEqual(['/api/projects/2/favorites?suggestions=true'])
  })
})
