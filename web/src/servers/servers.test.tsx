// The Servers page against a stubbed API, in a DOM made by happy-dom.
// Each test mounts the whole app at an address, so the routes, the frame
// and the page are exercised together.

import { GlobalRegistrator } from '@happy-dom/global-registrator'
import { afterEach, describe, expect, test } from 'bun:test'
import type { Root } from 'react-dom/client'
import type { InventorySource, Project, Role, Run, Server, ServerStatus } from '../api/types.ts'
import type { FrameState } from '../app/frame-data.ts'

// React decides at load time which events the page has, so the DOM must be
// there before react-dom is first imported.
// One DOM for the whole test process: React keeps the timers of the DOM it
// first loaded with, so a DOM taken down after this file would leave the
// next file's React without them. src/test/harness.tsx does the same.
if (!GlobalRegistrator.isRegistered) GlobalRegistrator.register({ url: 'http://127.0.0.1/' })
;(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true
const { act, useEffect } = await import('react')
const { createRoot } = await import('react-dom/client')
const { MemoryRouter, useLocation } = await import('react-router')
const { createClient } = await import('../api/client.ts')
const { AppRoutes } = await import('../app/App.tsx')
const { ClientContext } = await import('../app/client-context.ts')


// ---------- data ----------

const env = { id: 1, name: 'default', protected: false }
const prod = { id: 2, name: 'Production', protected: true }

function server(id: number, name: string, status: ServerStatus, more: Partial<Server> = {}): Server {
  return {
    id,
    name,
    connection: 'ssh',
    address: `192.0.2.${id}`,
    ssh_user: 'deploy',
    ssh_port: 22,
    ssh_key_path: '/home/mangest/.ssh/id_ed25519',
    groups: ['web'],
    uses_sudo: true,
    created_at: '2026-12-06T02:15:04Z',
    test:
      status === 'not_tested'
        ? null
        : {
            status: status === 'ready' ? 'passed' : 'failed',
            tested_at: '2026-12-06T02:15:09Z',
            checks:
              status === 'ready'
                ? [{ name: 'login', status: 'passed', message: 'mangest logged in.', detail: '' }]
                : [{ name: 'login', status: 'failed', message: `${name} did not pass.`, detail: 'ssh: timed out' }],
          },
    environment: env,
    origin: 'manual',
    inventory_source_id: null,
    in_inventory: true,
    left_inventory_at: null,
    status,
    status_reason: status === 'ready' || status === 'not_tested' ? '' : `${name} did not pass.`,
    // These tests are about status; the host key is confirmed so it says nothing (hostkey.test.tsx is about it).
    host_key_state: 'confirmed',
    host_key_trusted: true,
    host_key_type: 'ssh-ed25519',
    host_key_fingerprint: `SHA256:${'K'.repeat(43)}`,
    ...more,
  }
}

const source: InventorySource = {
  id: 7,
  repository_id: 3,
  path: 'inventories/lab.ini',
  environment: env,
  ssh_user: '',
  ssh_key_path: '',
  uses_sudo: false,
  status: 'read',
  error: '',
  read_at: '2026-12-06T02:16:00Z',
  server_count: 1,
  skipped: [],
}

const servers: Server[] = [
  server(1, 'web-1', 'ready'),
  server(2, 'web-2', 'unreachable'),
  server(3, 'db-1', 'login_failed', { groups: ['db'], environment: prod }),
  server(4, 'db-2', 'sudo_failed', { groups: ['db'], environment: prod }),
  server(5, 'cache-1', 'failed', { groups: ['cache'] }),
  server(6, 'edge-1', 'not_tested', {
    origin: 'inventory',
    inventory_source_id: 7,
    groups: ['edge'],
    ssh_user: '',
  }),
]

function project(role: Role, id = 1): Project {
  return { id, slug: 'p', name: id === 1 ? 'Platform' : 'Warehouse pilot', description: '', admins_manage_groups: false, role, created_at: '2026-12-06T02:15:04Z' }
}

function frame(role: Role): FrameState {
  const projects = [project(role), project(role, 2)]
  return {
    status: 'ready',
    me: {
      user: { id: 1, email: 'admin@localhost', display_name: 'Rina Halim', is_owner: true, disabled: false, created_at: '2026-12-06T02:15:04Z' },
      projects: projects.map(({ id, slug, name, role }) => ({ id, slug, name, role })),
    },
    projects,
  }
}

function run(id: number, serverId: number, status: string): Run {
  return {
    id,
    playbook: `playbooks/p${id}.yml`,
    status: 'succeeded',
    dry_run: false,
    started_at: '2026-12-06T02:20:00Z',
    results: [{ server_id: serverId, server_name: `s${serverId}`, status }],
  }
}

// ---------- the stubbed API ----------

type Answer = { status?: number; body?: unknown } | ((body: unknown, url: URL) => { status?: number; body?: unknown })
type Call = { method: string; path: string; body: unknown }

/**
 * stub answers "METHOD /path" from routes; the query is matched only when
 * the route names one. Every call is recorded, and an unknown one fails the
 * test with a 599 so it cannot pass by accident.
 */
function stub(routes: Record<string, Answer>) {
  const calls: Call[] = []
  const fetcher = async (input: string, init: RequestInit) => {
    const url = new URL(input, 'http://127.0.0.1')
    const method = init.method ?? 'GET'
    const body = typeof init.body === 'string' ? JSON.parse(init.body) : undefined
    calls.push({ method, path: url.pathname + url.search, body })
    const a = routes[`${method} ${url.pathname}${url.search}`] ?? routes[`${method} ${url.pathname}`]
    if (!a) return new Response(JSON.stringify({ error: { code: 'stub', message: `no stub for ${method} ${input}` } }), { status: 599 })
    const { status = 200, body: out } = typeof a === 'function' ? a(body, url) : a
    return new Response(out === undefined ? '' : JSON.stringify(out), { status })
  }
  return { client: createClient(fetcher), calls }
}

function apiError(status: number, code: string, message: string) {
  return { status, body: { error: { code, message, details: {} } } }
}

function serversApi(role: Role, extra: Record<string, Answer> = {}) {
  return stub({
    'GET /api/projects/1': { body: project(role) },
    'GET /api/projects/1/servers': { body: { servers } },
    'GET /api/projects/1/inventory-sources': { body: { inventory_sources: [source] } },
    'GET /api/projects/1/repositories': { body: { repositories: [{ id: 3, name: 'web-platform' }] } },
    'GET /api/projects/1/environments': { body: { environments: [env, prod] } },
    'GET /api/projects/1/tags': { body: { tags: [] } },
    'GET /api/projects/1/runs': (_b, url) => {
      const id = Number(url.searchParams.get('server_id'))
      return { body: { runs: [run(40 + id, id, id === 1 ? 'changed' : 'failed')] } }
    },
    ...extra,
  })
}

// ---------- mounting ----------

let root: Root | null = null
let host: HTMLElement | null = null
const locAt = { path: '', search: '' }

function Where() {
  const loc = useLocation()
  useEffect(() => {
    locAt.path = loc.pathname
    locAt.search = loc.search
  }, [loc.pathname, loc.search])
  return null
}

afterEach(async () => {
  await act(async () => root?.unmount())
  root = null
  host?.remove()
  host = null
})

/** settle lets every pending call answer and React render what it brought. */
async function settle() {
  for (let i = 0; i < 6; i++) {
    await act(async () => {
      await new Promise((r) => setTimeout(r, 0))
    })
  }
}

async function mount(path: string, api: ReturnType<typeof stub>, role: Role = 'admin') {
  if (root) {
    await act(async () => root?.unmount())
    host?.remove()
  }
  host = document.createElement('div')
  document.body.append(host)
  root = createRoot(host)
  await act(async () => {
    root!.render(
      <ClientContext.Provider value={api.client}>
        <MemoryRouter initialEntries={[path]}>
          <Where />
          <AppRoutes state={frame(role)} onRetry={() => {}} />
        </MemoryRouter>
      </ClientContext.Provider>,
    )
  })
  await settle()
  return host
}

const $ = (sel: string) => host!.querySelector(sel) as HTMLElement | null
const $$ = (sel: string) => [...host!.querySelectorAll(sel)] as HTMLElement[]
const text = (e: Element | null) => (e?.textContent ?? '').replace(/\s+/g, ' ').trim()
const rowNames = () => $$('tbody tr .name-link').map(text)
const byText = (sel: string, t: string) => $$(sel).find((e) => text(e) === t) ?? null
/** facts reads the panel's list of facts as term: description. */
const facts = () => Object.fromEntries($$('.rail dl.st > div').map((d) => [text(d.querySelector('dt')), text(d.querySelector('dd'))]))

async function click(e: Element | null) {
  if (!e) throw new Error('nothing to click')
  await act(async () => {
    ;(e as HTMLElement).click()
  })
  await settle()
}

async function choose(sel: string, value: string) {
  const e = $(sel) as HTMLSelectElement
  await act(async () => {
    const set = Object.getOwnPropertyDescriptor(HTMLSelectElement.prototype, 'value')!.set!
    set.call(e, value)
    e.dispatchEvent(new Event('change', { bubbles: true }))
  })
  await settle()
}

async function submit(sel: string) {
  await act(async () => {
    $(sel)!.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }))
  })
  await settle()
}

async function type(sel: string, value: string) {
  const e = $(sel) as HTMLInputElement
  await act(async () => {
    const set = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value')!.set!
    set.call(e, value)
    e.dispatchEvent(new Event('input', { bubbles: true }))
  })
  await settle()
}

// ---------- tests ----------

describe('the status tabs', () => {
  test('are named by the six words, one per status a server is in', async () => {
    await mount('/projects/1/servers', serversApi('admin'))
    const tabs = $$('[role="tab"]').map((t) => [t.childNodes[0].textContent, text(t.querySelector('.n'))])
    expect(tabs).toEqual([
      ['All', '6'],
      ['Ready', '1'],
      ['Unreachable', '1'],
      ['Login refused', '1'],
      ['sudo failed', '1'],
      ['Failed', '1'],
      ['Not tested', '1'],
    ])
  })

  test('filter the table to the status picked, and All shows every row again', async () => {
    await mount('/projects/1/servers', serversApi('admin'))
    // Grouped: the followed file's servers first, then those added by hand.
    expect(rowNames()).toEqual(['edge-1', 'web-1', 'web-2', 'db-1', 'db-2', 'cache-1'])
    await click($('[data-tab="unreachable"]'))
    expect(rowNames()).toEqual(['web-2'])
    expect($('[data-tab="unreachable"]')!.getAttribute('aria-selected')).toBe('true')
    expect(text($('.toolbar .meta'))).toBe('1 of 6')
    await click($('[data-tab="sudo_failed"]'))
    expect(rowNames()).toEqual(['db-2'])
    await click($('[data-tab="all"]'))
    expect(rowNames()).toHaveLength(6)
  })

  test('count what the environment filter and the search leave', async () => {
    await mount('/projects/1/servers', serversApi('admin'))
    await choose('#srv-e', '2')
    expect(rowNames()).toEqual(['db-1', 'db-2'])
    expect(text($('[data-tab="all"] .n'))).toBe('2')
    expect(text($('[data-tab="ready"] .n'))).toBe('0')
    await type('input[type="search"]', '192.0.2.4')
    expect(rowNames()).toEqual(['db-2'])
  })

  test('show a ready server with no pill and no colour, and the others by their word', async () => {
    await mount('/projects/1/servers', serversApi('admin'))
    const status = (name: string) => $(`tr[aria-label="Show ${name}"] td.k2`)!
    expect(status('web-1').innerHTML).toBe('<span class="faint">Ready</span>')
    expect(text(status('web-2').querySelector('.state'))).toBe('Unreachable')
    expect(status('web-2').querySelector('.state')!.className).toBe('state negative')
    expect(text(status('db-1').querySelector('.state'))).toBe('Login refused')
    expect(text(status('cache-1').querySelector('.state'))).toBe('Failed')
    expect(status('edge-1').querySelector('.state')!.className).toBe('state warning')
  })
})

describe('followed file settings', () => {
  test('file settings', async () => {
    let failNext = true
    const emptySource: InventorySource = { ...source, id: 8, path: 'inventories/empty.ini', server_count: 0 }
    let currentServers = [...servers]
    let currentSources = [source, emptySource]
    const api = serversApi('admin', {
      'GET /api/projects/1/inventory-sources': () => ({ body: { inventory_sources: currentSources } }),
      'GET /api/projects/1/servers': () => ({ body: { servers: currentServers } }),
      'PATCH /api/projects/1/inventory-sources/8': (body) => {
        if (failNext) {
          failNext = false
          return apiError(422, 'validation_error', 'ssh_key_path must be an absolute path.')
        }
        const ch = body as { environment_id?: number; ssh_user?: string; ssh_key_path?: string; uses_sudo?: boolean }
        const updated: InventorySource = {
          ...emptySource,
          environment: ch.environment_id === 2 ? prod : env,
          ssh_user: ch.ssh_user ?? '',
          ssh_key_path: ch.ssh_key_path ?? '',
          uses_sudo: ch.uses_sudo ?? false,
        }
        currentSources = [source, updated]
        return { body: updated }
      },
      'PATCH /api/projects/1/inventory-sources/7': (body) => {
        const ch = body as { environment_id?: number; ssh_user?: string; ssh_key_path?: string; uses_sudo?: boolean }
        const updated: InventorySource = {
          ...source,
          environment: ch.environment_id === 2 ? prod : env,
          ssh_user: ch.ssh_user ?? '',
          ssh_key_path: ch.ssh_key_path ?? '',
          uses_sudo: ch.uses_sudo ?? false,
        }
        currentSources = [updated, emptySource]
        currentServers = currentServers.map((s) =>
          s.inventory_source_id === 7
            ? { ...s, environment: updated.environment, ssh_user: updated.ssh_user, ssh_key_path: updated.ssh_key_path, uses_sudo: updated.uses_sudo }
            : s,
        )
        return { body: updated }
      },
    })

    await mount('/projects/1/servers/6', api)

    // Edit the 0-server source from SourcesCard, in its dialog (shows refusal first, then saves).
    await click($('.rail [aria-label="Settings of inventories/empty.ini"]'))
    expect(locAt.path).toBe('/projects/1/servers/6/file/8')
    await choose('#src-8-env', '2')
    await type('#src-8-user', 'ops')
    await type('#src-8-key', '/tmp/key')
    await click($('#src-8-sudo'))
    await submit('dialog form')
    expect(text($('dialog [role="alert"].problem'))).toBe('ssh_key_path must be an absolute path.')
    await submit('dialog form')
    expect(text(document.querySelector('#toast'))).toBe('Saved settings for inventories/empty.ini.')
    expect($('dialog')).toBeNull()

    // Edit source 7 from the panel of edge-1, then edge-1 shows the new settings.
    await click($('.rail .abar [aria-label="Edit how mangest reaches the servers of inventories/lab.ini"]'))
    await choose('#src-7-env', '2')
    await type('#src-7-user', 'deploy2')
    await click($('#src-7-sudo'))
    await submit('dialog form')
    expect(facts().Environment).toBe('Production')
    expect(facts().User).toBe('deploy2')
    expect(facts()['Admin rights']).toBe('Yes, with sudo')

    // Operator and viewer get no settings at all.
    await mount('/projects/1/servers/6', serversApi('operator'), 'operator')
    expect($('[aria-label^="Settings of"]')).toBeNull()
    expect($('[aria-label^="Edit how mangest reaches"]')).toBeNull()
    await mount('/projects/1/servers/6/file/7', serversApi('viewer'), 'viewer')
    expect($('dialog')).toBeNull()
  })

  test('file settings SSH key picker shows empty state when none exist and selects existing SSH key', async () => {
    const emptyCredsApi = stub({
      'GET /api/projects/2': { body: project('admin', 2) },
      'GET /api/projects/2/servers': { body: { servers } },
      'GET /api/projects/2/inventory-sources': { body: { inventory_sources: [source] } },
      'GET /api/projects/2/repositories': { body: { repositories: [{ id: 3, name: 'web-platform' }] } },
      'GET /api/projects/2/environments': { body: { environments: [env, prod] } },
      'GET /api/projects/2/tags': { body: { tags: [] } },
      'GET /api/projects/2/runs': { body: { runs: [] } },
      'GET /api/projects/2/credentials': { body: { items: [{ id: 9, project_id: 2, name: 'gh-pat', kind: 'git_token', fingerprint: '', created_by: 1, created_at: '', updated_at: '' }] } },
    })
    await mount('/projects/2/servers/6/file/7', emptyCredsApi)
    expect($('dialog select#src-7-ssh-cred')).toBeNull()
    expect(text($('dialog'))).toMatch(/no ssh key/i)
    expect($('dialog a[href="/projects/2/credentials"]')).not.toBeNull()

    const withKeyApi = stub({
      'GET /api/projects/2': { body: project('admin', 2) },
      'GET /api/projects/2/servers': { body: { servers } },
      'GET /api/projects/2/inventory-sources': { body: { inventory_sources: [source] } },
      'GET /api/projects/2/repositories': { body: { repositories: [{ id: 3, name: 'web-platform' }] } },
      'GET /api/projects/2/environments': { body: { environments: [env, prod] } },
      'GET /api/projects/2/tags': { body: { tags: [] } },
      'GET /api/projects/2/runs': { body: { runs: [] } },
      'GET /api/projects/2/credentials': {
        body: {
          items: [
            { id: 9, project_id: 2, name: 'gh-pat', kind: 'git_token', fingerprint: '', created_by: 1, created_at: '', updated_at: '' },
            { id: 11, project_id: 2, name: 'prod-ssh', kind: 'ssh_key', fingerprint: 'SHA256:xyz', created_by: 1, created_at: '', updated_at: '' },
          ],
        },
      },
      'PATCH /api/projects/2/inventory-sources/7': (body) => ({
        body: { ...source, ...(body as object) },
      }),
    })
    await mount('/projects/2/servers/6/file/7', withKeyApi)
    expect($('dialog a[href="/projects/2/credentials"]')).toBeNull()
    expect($$('dialog select#src-7-ssh-cred option').map(text)).toEqual(['None (use path or repository setting)', 'prod-ssh'])
    await choose('#src-7-ssh-cred', '11')
    await submit('dialog form')
    const patch = withKeyApi.calls.find((c) => c.method === 'PATCH' && c.path === '/api/projects/2/inventory-sources/7')
    expect(patch?.body).toMatchObject({ ssh_credential_id: 11 })
  })

  test('file settings hides SSH key empty state and link when GET credentials fails', async () => {
    await mount('/projects/1/servers/6/file/7', serversApi('admin', {
      'GET /api/projects/1/credentials': apiError(500, 'internal', 'boom'),
    }))
    expect($('dialog form')).not.toBeNull()
    expect($('dialog select#src-7-env')).not.toBeNull()
    expect($('dialog select#src-7-ssh-cred')).toBeNull()
    expect(text($('dialog'))).not.toMatch(/no ssh key/i)
    expect($('dialog a[href="/projects/1/credentials"]')).toBeNull()
    expect(text($('dialog'))).not.toMatch(/add an ssh key/i)
  })
})

describe('the details panel', () => {
  test('shows the first row until another is picked, then follows the pick', async () => {
    const api = serversApi('admin')
    await mount('/projects/1/servers', api)
    expect(text($('.rail .ph h2'))).toBe('web-1')
    expect($('aside.rail')!.className).toBe('rail auto')
    expect(api.calls.some((c) => c.path === '/api/projects/1/runs?server_id=1&limit=3')).toBe(true)
    expect(text($('.rail .plist'))).toContain('playbooks/p41.yml')

    await click($('tr[aria-label="Show db-1"]'))
    expect(text($('.rail .ph h2'))).toBe('db-1')
    expect($('tr[aria-label="Show db-1"]')!.className).toBe('click sel')
    expect($('tr[aria-label="Show web-1"]')!.className).toBe('click')
    expect($('aside.rail')!.className).toBe('rail')
    expect(api.calls.some((c) => c.path === '/api/projects/1/runs?server_id=3&limit=3')).toBe(true)
    expect(facts()).toMatchObject({
      Address: '192.0.2.3, port 22',
      Environment: 'Production',
      Groups: 'db',
    })
    expect(facts().Source).toStartWith('Added by hand')
    expect(text($('.rail .plist'))).toContain('playbooks/p43.yml')
    expect(text($('.rail .plist'))).toContain('Failed')
  })

  test('opens on the server the address names, and Enter on a row picks it', async () => {
    await mount('/projects/1/servers/5', serversApi('admin'))
    expect(text($('.rail .ph h2'))).toBe('cache-1')
    const row = $('tr[aria-label="Show web-2"]')!
    await act(async () => {
      row.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', bubbles: true }))
    })
    await settle()
    expect(text($('.rail .ph h2'))).toBe('web-2')
  })

  test('says where a server from a file comes from, and offers no edit', async () => {
    await mount('/projects/1/servers/6', serversApi('admin'))
    expect(facts()['Source']).toBe('web-platform / inventories/lab.ini')
    expect(text($('.rail'))).toContain('Change them there.')
    expect($('.rail [aria-label^="Remove"]')).toBeNull()
    const acts = $$('tr[aria-label="Show edge-1"] td.act button').map((b) => b.getAttribute('aria-label'))
    expect(acts).toEqual(['Test the connection to edge-1', 'Runs on edge-1', 'Open inventories/lab.ini'])
    expect($('tr[aria-label="Show edge-1"] td.act [aria-label^="Edit"]')).toBeNull()
  })
})

describe('the row buttons', () => {
  test('are the same three on every row, each with a title and a spoken label', async () => {
    await mount('/projects/1/servers', serversApi('admin'))
    for (const row of $$('tbody tr')) {
      const bs = [...row.querySelectorAll('td.act button')]
      expect(bs).toHaveLength(3)
      for (const b of bs) {
        expect(b.getAttribute('aria-label')).toBeTruthy()
        expect(b.getAttribute('title')).toContain(b.getAttribute('aria-label')!)
      }
    }
    const runs = $('[aria-label="Runs on web-1"]') as HTMLButtonElement
    expect(runs.disabled).toBe(false)
    expect(runs.title).toBe('Runs on web-1')
    expect(($('[aria-label="Test the connection to web-1"]') as HTMLButtonElement).disabled).toBe(false)
  })

  test('links to built pages', async () => {
    const api = serversApi('admin', {
      'GET /api/projects/1/tasks': { body: { tasks: [] } },
      'GET /api/projects/1/events': { body: { events: [] } },
      'GET /api/projects/1/repositories/3': { body: { id: 3, name: 'web-platform' } },
      'GET /api/projects/1/repositories/3/scan': { body: { commit: 'abc12345', playbooks: [] } },
      'GET /api/projects/1/repositories/3/playbook-notes': { body: { playbook_notes: [] } },
      'GET /api/projects/1/tags': { body: { tags: [] } },
    })
    await mount('/projects/1/servers', api)
    expect($$('[title*="has no page yet"]')).toHaveLength(0)

    expect(byText('.rail a', 'Run a task')?.getAttribute('href')).toBe('/projects/1/tasks?server_id=1')
    expect($('.rail .abar [aria-label="Runs on web-1"]')?.getAttribute('href')).toBe('/projects/1/history?server_id=1')

    await click($('[aria-label="Runs on web-1"]'))
    expect(text($('h1'))).toBe('History')

    await mount('/projects/1/servers/6', api)
    expect($('.rail .abar [aria-label="Open inventories/lab.ini"]')?.getAttribute('href')).toBe('/projects/1/repositories/3')
    await click($('[aria-label="Open inventories/lab.ini"]'))
    expect(text($('h1'))).toContain('web-platform')

    // Viewer gets no Run a task button.
    await mount('/projects/1/servers', serversApi('viewer'), 'viewer')
    expect(byText('.rail a', 'Run a task')).toBeNull()
    expect($('.rail .abar [aria-label="Runs on web-1"]')?.getAttribute('href')).toBe('/projects/1/history?server_id=1')
  })

  test('test the connection and show the new status', async () => {
    const api = serversApi('admin', {
      'POST /api/projects/1/servers/2/test': { body: server(2, 'web-2', 'ready') },
    })
    await mount('/projects/1/servers', api)
    await click($('[aria-label="Test the connection to web-2"]'))
    expect(api.calls.filter((c) => c.method === 'POST').map((c) => c.path)).toEqual(['/api/projects/1/servers/2/test'])
    expect($('tr[aria-label="Show web-2"] td.k2')!.innerHTML).toBe('<span class="faint">Ready</span>')
    expect(text(document.querySelector('#toast'))).toBe('web-2 is ready.')
  })
})

describe('a failed call', () => {
  test("shows the API's message and leaves the table as it was", async () => {
    const api = serversApi('admin', {
      'POST /api/projects/1/servers/2/test': apiError(409, 'server_busy', 'web-2 is in run 12. Wait for it to finish or cancel it.'),
    })
    await mount('/projects/1/servers', api)
    const before = $('tbody')!.innerHTML
    await click($('[aria-label="Test the connection to web-2"]'))
    expect(text($('[role="alert"].problem'))).toBe('web-2 is in run 12. Wait for it to finish or cancel it.')
    expect($('tbody')!.innerHTML).toBe(before)
  })

  test('removing a server that cannot go shows why and keeps the row', async () => {
    const api = serversApi('admin', {
      'DELETE /api/projects/1/servers/1': apiError(409, 'server_busy', 'web-1 is in run 3. Wait for it to finish or cancel it.'),
    })
    await mount('/projects/1/servers', api)
    await click($('.rail [aria-label="Remove web-1"]'))
    await click(document.querySelector('dialog.confirm .danger-primary'))
    expect(text($('[role="alert"].problem'))).toBe('web-1 is in run 3. Wait for it to finish or cancel it.')
    expect(rowNames()).toContain('web-1')
  })

  test('loading the list shows its message instead of a table', async () => {
    const api = stub({
      'GET /api/projects/1': { body: project('admin') },
      'GET /api/projects/1/servers': apiError(500, 'internal', 'mangest could not read its database. Restart it, then try again.'),
      'GET /api/projects/1/inventory-sources': { body: { inventory_sources: [] } },
      'GET /api/projects/1/repositories': { body: { repositories: [] } },
      'GET /api/projects/1/environments': { body: { environments: [env] } },
      'GET /api/projects/1/tags': { body: { tags: [] } },
    })
    await mount('/projects/1/servers', api)
    expect(text($('[role="alert"]'))).toBe('mangest could not read its database. Restart it, then try again.')
    expect($('table')).toBeNull()
  })
})

describe('a viewer', () => {
  test('sees no control that would answer forbidden', async () => {
    await mount('/projects/1/servers', serversApi('viewer'), 'viewer')
    expect(byText('a', 'Add servers')).toBeNull()
    expect($('[aria-label^="Test the connection"]')).toBeNull()
    expect($('[aria-label^="Edit"]')).toBeNull()
    expect($('[aria-label="Follow another inventory file"]')).toBeNull()
    expect(byText('button', 'Test')).toBeNull()
    expect(byText('button', 'Remove')).toBeNull()
    // The columns still line up: each row keeps three places.
    for (const row of $$('tbody tr')) expect(row.querySelectorAll('td.act > *')).toHaveLength(3)
    // What a viewer may do is still there.
    expect($('[aria-label="Runs on web-1"]')).not.toBeNull()
  })

  test('takes the role from GET /api/projects/{id}, not from the list', async () => {
    // The frame says admin; the project itself says viewer.
    await mount('/projects/1/servers', serversApi('viewer'), 'admin')
    expect($('[aria-label^="Test the connection"]')).toBeNull()
    expect(byText('a', 'Add servers')).toBeNull()
  })

  test('is told that only an admin adds servers, with nothing to submit', async () => {
    await mount('/projects/1/servers/new/import', serversApi('viewer', { 'GET /api/projects/1/environments': { body: { environments: [env] } } }), 'viewer')
    expect(text($('.title-row .sub'))).toBe('Only a project admin can change the set-up.')
    expect($('form')).toBeNull()
  })

  test('an operator may test but not add, edit or remove', async () => {
    await mount('/projects/1/servers', serversApi('operator'), 'operator')
    expect($('[aria-label="Test the connection to web-1"]')).not.toBeNull()
    expect($('.rail .abar [aria-label="Test the connection to web-1"]')).not.toBeNull()
    expect(byText('a', 'Add servers')).toBeNull()
    expect($('[aria-label^="Edit"]')).toBeNull()
    expect(byText('button', 'Remove')).toBeNull()
  })
})

describe('following an inventory file', () => {
  const secret = 'hunter2-not-for-the-page'
  function followApi(followed: InventorySource[], extra: Record<string, Answer> = {}) {
    return stub({
      'GET /api/projects/1': { body: project('admin') },
      'GET /api/projects/1/environments': { body: { environments: [env, prod] } },
      'GET /api/projects/1/servers': { body: { servers: servers.slice(0, 2) } },
      'GET /api/projects/1/inventory-sources': { body: { inventory_sources: followed } },
      'GET /api/projects/1/repositories': { body: { repositories: [{ id: 3, name: 'web-platform' }] } },
      'GET /api/projects/1/tags': { body: { tags: [] } },
      'GET /api/projects/1/repositories/3/scan': { body: { playbooks: [], inventories: ['inventories/lab.ini', 'inventories/prod.ini'] } },
      'GET /api/projects/1/repositories/3/inventory': (_b, url) => ({
        body: {
          path: url.searchParams.get('path'),
          hosts: [
            // Fields beyond the contract's are dropped before anything shows them.
            { name: 'web-1', address: '192.0.2.1', ssh_port: 22, ssh_user: '', connection: 'ssh', groups: ['web'], ansible_password: secret },
            { name: 'lab-3', address: '192.0.2.33', ssh_port: 2222, ssh_user: 'ops', connection: 'ssh', groups: ['lab', 'web'], vars: { db_password: secret } },
          ],
          skipped: [{ name: 'odd-1', reason: 'Its address is worked out when a playbook runs, so mangest cannot know it.' }],
        },
      }),
      'POST /api/projects/1/inventory-sources': (body) => ({ status: 201, body: { ...source, ...(body as object), server_count: 2 } }),
      'POST /api/projects/1/inventory-sources/7/read': { body: { ...source, server_count: 2 } },
      'DELETE /api/projects/1/inventory-sources/7': { status: 204 },
      ...extra,
    })
  }

  test('picks a file, shows the preview, chooses the environment and follows it', async () => {
    const api = followApi([])
    await mount('/projects/1/servers/new/import', api)
    const options = $$('#i-file option').map(text)
    expect(options).toEqual(['web-platform / inventories/lab.ini', 'web-platform / inventories/prod.ini'])
    expect(api.calls.some((c) => c.path === '/api/projects/1/repositories/3/inventory?path=inventories%2Flab.ini')).toBe(true)
    const rows = $$('table.preview tbody tr').map((r) => [...r.querySelectorAll('td')].map(text))
    expect(rows).toEqual([
      ['lab-3', 'ops@192.0.2.33:2222', 'lab, web', 'New'],
      ['web-1', '192.0.2.1:22', 'web', 'Already here'],
    ])
    expect(text($('.skipped'))).toContain('odd-1: Its address is worked out when a playbook runs')
    expect(document.body.innerHTML).not.toContain(secret)

    await choose('#i-file', '3:inventories/prod.ini')
    expect(api.calls.some((c) => c.path === '/api/projects/1/repositories/3/inventory?path=inventories%2Fprod.ini')).toBe(true)
    await choose('#i-env', '2')
    await type('#i-user', 'deploy')
    await click(byText('button', 'Follow this file'))
    const post = api.calls.find((c) => c.method === 'POST')!
    expect(post.path).toBe('/api/projects/1/inventory-sources')
    expect(post.body).toEqual({
      repository_id: 3,
      path: 'inventories/prod.ini',
      environment_id: 2,
      ssh_user: 'deploy',
      ssh_key_path: '',
      uses_sudo: false,
    })
    // Back on the list, which says what happened.
    expect(text($('h1'))).toContain('Servers')
    expect(text(document.querySelector('#toast'))).toBe('Now following inventories/prod.ini: 2 servers.')
  })

  test('reads a followed file again, and stops following it', async () => {
    const api = followApi([source])
    await mount('/projects/1/servers/new/import', api)
    // The first file not yet followed is picked first.
    expect(($('#i-file') as HTMLSelectElement).value).toBe('3:inventories/prod.ini')
    await choose('#i-file', '3:inventories/lab.ini')
    expect(text($('#i-file option[value="3:inventories/lab.ini"]'))).toBe('web-platform / inventories/lab.ini (followed)')
    expect(byText('button', 'Follow this file')).toBeNull()

    await click(byText('button', 'Read it again'))
    expect(api.calls.some((c) => c.method === 'POST' && c.path === '/api/projects/1/inventory-sources/7/read')).toBe(true)
    expect(text(document.querySelector('#toast'))).toBe('Read inventories/lab.ini again: 2 servers.')

    await click(byText('button', 'Stop following'))
    expect(api.calls.some((c) => c.method === 'DELETE')).toBe(false)
    await click(document.querySelector('dialog.confirm .danger-primary'))
    expect(api.calls.some((c) => c.method === 'DELETE' && c.path === '/api/projects/1/inventory-sources/7')).toBe(true)
    expect(text(document.querySelector('#toast'))).toContain('No longer following inventories/lab.ini.')
  })

  test('a refused follow shows the API message and stays on the form', async () => {
    const api = stub({
      'GET /api/projects/1': { body: project('admin') },
      'GET /api/projects/1/environments': { body: { environments: [env] } },
      'GET /api/projects/1/servers': { body: { servers: [] } },
      'GET /api/projects/1/inventory-sources': { body: { inventory_sources: [] } },
      'GET /api/projects/1/repositories': { body: { repositories: [{ id: 3, name: 'web-platform' }] } },
      'GET /api/projects/1/repositories/3/scan': { body: { inventories: ['inventories/lab.ini'] } },
      'GET /api/projects/1/repositories/3/inventory': { body: { path: 'inventories/lab.ini', hosts: [], skipped: [] } },
      'POST /api/projects/1/inventory-sources': apiError(422, 'inventory_unreadable', 'mangest could not read inventories/lab.ini: it names a plugin.'),
    })
    await mount('/projects/1/servers/new/import', api)
    await click(byText('button', 'Follow this file'))
    expect(text($('form [role="alert"].problem'))).toBe('mangest could not read inventories/lab.ini: it names a plugin.')
    expect($('form')).not.toBeNull()
  })

  test('SSH key picker with no project SSH key shows empty state and direct link to project credentials for admin', async () => {
    const api = stub({
      'GET /api/projects/2': { body: project('admin', 2) },
      'GET /api/projects/2/environments': { body: { environments: [env] } },
      'GET /api/projects/2/servers': { body: { servers: [] } },
      'GET /api/projects/2/inventory-sources': { body: { inventory_sources: [] } },
      'GET /api/projects/2/repositories': { body: { repositories: [{ id: 3, name: 'web-platform' }] } },
      'GET /api/projects/2/repositories/3/scan': { body: { inventories: ['inventories/lab.ini'] } },
      'GET /api/projects/2/repositories/3/inventory': { body: { path: 'inventories/lab.ini', hosts: [], skipped: [] } },
      'GET /api/projects/2/credentials': { body: { items: [] } },
    })
    await mount('/projects/2/servers/new/import', api, 'admin')
    expect($('form select#i-ssh-cred option[value]:not([value=""])')).toBeNull()
    expect(text($('form'))).toMatch(/no .*ssh key/i)
    const link = $('form a[href="/projects/2/credentials"]')
    expect(link).not.toBeNull()
  })

  test('SSH key picker lists existing project SSH keys and sends the chosen key when following', async () => {
    const api = stub({
      'GET /api/projects/2': { body: project('admin', 2) },
      'GET /api/projects/2/environments': { body: { environments: [env] } },
      'GET /api/projects/2/servers': { body: { servers: [] } },
      'GET /api/projects/2/inventory-sources': { body: { inventory_sources: [] } },
      'GET /api/projects/2/repositories': { body: { repositories: [{ id: 3, name: 'web-platform' }] } },
      'GET /api/projects/2/repositories/3/scan': { body: { inventories: ['inventories/lab.ini'] } },
      'GET /api/projects/2/repositories/3/inventory': { body: { path: 'inventories/lab.ini', hosts: [], skipped: [] } },
      'GET /api/projects/2/credentials': {
        body: {
          items: [
            { id: 9, project_id: 2, name: 'gh-pat', kind: 'git_token', fingerprint: '', created_by: 1, created_at: '', updated_at: '' },
            { id: 11, project_id: 2, name: 'prod-ssh', kind: 'ssh_key', fingerprint: 'SHA256:xyz', created_by: 1, created_at: '', updated_at: '' },
          ],
        },
      },
      'POST /api/projects/2/inventory-sources': (body) => ({ status: 201, body: { ...source, ...(body as object), server_count: 0 } }),
    })
    await mount('/projects/2/servers/new/import', api, 'admin')
    expect($('form a[href="/projects/2/credentials"]')).toBeNull()
    expect($$('form select#i-ssh-cred option').map(text)).toEqual(['None (use path or repository setting)', 'prod-ssh'])
    await choose('#i-ssh-cred', '11')
    await click(byText('button', 'Follow this file'))
    const post = api.calls.find((c) => c.method === 'POST' && c.path === '/api/projects/2/inventory-sources')
    expect(post?.body).toMatchObject({ ssh_credential_id: 11 })
  })

  test('hides SSH key empty state and link when GET credentials fails', async () => {
    await mount('/projects/1/servers/new/import', followApi([], {
      'GET /api/projects/1/credentials': apiError(500, 'internal', 'boom'),
    }), 'admin')
    expect($('form')).not.toBeNull()
    expect($('form select#i-env')).not.toBeNull()
    expect($('form select#i-ssh-cred')).toBeNull()
    expect(text($('form'))).not.toMatch(/no .*ssh key/i)
    expect($('form a[href="/projects/1/credentials"]')).toBeNull()
    expect(text($('form'))).not.toMatch(/add an ssh key/i)
  })
})

describe('adding a server by hand', () => {
  test('sends the form and opens the new server', async () => {
    const added = server(9, 'web-5', 'ready', { address: '192.0.2.14', groups: ['web', 'blue'] })
    const api = serversApi('admin', {
      'GET /api/projects/1/environments': { body: { environments: [env, prod] } },
      'POST /api/projects/1/servers': { status: 201, body: added },
      'GET /api/projects/1/servers': { body: { servers: [...servers, added] } },
    })
    await mount('/projects/1/servers/new', api)
    await type('#s-name', 'web-5')
    await choose('#s-env', '2')
    await type('#s-addr', '192.0.2.14')
    await type('#s-user', 'deploy')
    await type('#s-key', '/home/mangest/.ssh/id_ed25519')
    await type('#s-groups', 'web, blue')
    await click(byText('button', 'Add and test'))
    const post = api.calls.find((c) => c.method === 'POST')!
    expect(post.body).toEqual({
      name: 'web-5',
      connection: 'ssh',
      groups: ['web', 'blue'],
      uses_sudo: true,
      environment_id: 2,
      address: '192.0.2.14',
      ssh_user: 'deploy',
      ssh_port: 22,
      ssh_key_path: '/home/mangest/.ssh/id_ed25519',
    })
    expect(text($('.rail .ph h2'))).toBe('web-5')
    expect(text(document.querySelector('#toast'))).toBe('Added web-5. It is ready.')
  })

  test('puts a refused field next to its input', async () => {
    const api = serversApi('admin', {
      'GET /api/projects/1/environments': { body: { environments: [env] } },
      'POST /api/projects/1/servers': { status: 422, body: { error: { code: 'validation_error', message: 'The name is taken in this project.', details: { field: 'name' } } } },
    })
    await mount('/projects/1/servers/new', api)
    await type('#s-name', 'web-1')
    await click(byText('button', 'Add and test'))
    expect(text($('#s-name-e'))).toBe('The name is taken in this project.')
    expect($('#s-name')!.getAttribute('aria-invalid')).toBe('true')
  })
})

describe('editing a server', () => {
  test('edit a server', async () => {
    const edited = server(1, 'web-1', 'not_tested', { address: '192.0.2.99' })
    let failNext = true
    const api = serversApi('admin', {
      'GET /api/projects/1/environments': { body: { environments: [env, prod] } },
      'PATCH /api/projects/1/servers/1': () => {
        if (failNext) {
          failNext = false
          return apiError(409, 'name_taken', 'A server named web-2 already exists.')
        }
        return { body: edited }
      },
    })
    await mount('/projects/1/servers', api)

    // Inventory server edge-1 offers no edit button in row or panel.
    expect($('tr[aria-label="Show edge-1"] td.act [aria-label^="Edit"]')).toBeNull()
    await click($('tr[aria-label="Show edge-1"]'))
    expect($('.rail [aria-label="Edit edge-1"]')).toBeNull()

    // Manual server web-1 opens pre-filled edit form via its Edit button.
    await click($('tr[aria-label="Show web-1"]'))
    expect($('.rail [aria-label="Edit web-1"]')?.getAttribute('href')).toBe('/projects/1/servers/1/edit')
    await click($('[aria-label="Edit web-1"]'))
    expect(text($('h1'))).toBe('Edit web-1')
    expect(($('#s-name') as HTMLInputElement).value).toBe('web-1')
    expect(($('#s-addr') as HTMLInputElement).value).toBe('192.0.2.1')

    // Refusal shows the API's message and keeps the user on the form.
    await type('#s-addr', '192.0.2.99')
    await click(byText('button', 'Save changes'))
    expect(text($('[role="alert"].problem'))).toBe('A server named web-2 already exists.')
    expect($('form')).not.toBeNull()

    // Second submit succeeds and sends ONLY the changed field.
    await click(byText('button', 'Save changes'))
    const patches = api.calls.filter((c) => c.method === 'PATCH')
    expect(patches).toHaveLength(2)
    expect(patches[1].path).toBe('/api/projects/1/servers/1')
    expect(patches[1].body).toEqual({ address: '192.0.2.99' })
    expect(text(document.querySelector('#toast'))).toContain('Saved web-1.')
  })
})

describe('an empty project', () => {
  test('shows the first-time guide, not an empty table', async () => {
    const api = stub({
      'GET /api/projects/2': { body: project('admin', 2) },
      'GET /api/projects/2/servers': { body: { servers: [] } },
      'GET /api/projects/2/inventory-sources': { body: { inventory_sources: [] } },
      'GET /api/projects/2/repositories': { body: { repositories: [] } },
      'GET /api/projects/2/environments': { body: { environments: [env] } },
      'GET /api/projects/2/tags': { body: { tags: [] } },
      'GET /api/projects/2/tasks': { body: { tasks: [] } },
      'GET /api/projects/2/runs?limit=1': { body: { runs: [] } },
      'GET /api/projects/2/access': { body: { people: [{}], groups: [] } },
    })
    await mount('/projects/2/servers', api)
    expect(text($('h1'))).toBe('Set up Warehouse pilot')
    expect($('table')).toBeNull()
    expect($$('[title*="has no page yet"]')).toHaveLength(0)
    expect($$('.guide h3').map(text)).toEqual([
      'Add a server',
      'Connect a repository',
      'Make a task from a playbook',
      'Run it',
      'Invite your team',
    ])
    const add = byText('.guide a', 'Add a server')!
    expect(add.getAttribute('href')).toBe('/projects/2/servers/new')
    const repo = byText('.guide a', 'Connect a repository')!
    expect(repo.getAttribute('href')).toBe('/projects/2/repositories/new')
    const invite = byText('.guide a', 'Invite people')!
    expect(invite.getAttribute('href')).toBe('/projects/2/members')

    // Once a repository exists, New task opens /tasks/new.
    const withRepo = stub({
      'GET /api/projects/2': { body: project('admin', 2) },
      'GET /api/projects/2/servers': { body: { servers: [] } },
      'GET /api/projects/2/inventory-sources': { body: { inventory_sources: [] } },
      'GET /api/projects/2/repositories': { body: { repositories: [{ id: 1, name: 'ops' }] } },
      'GET /api/projects/2/environments': { body: { environments: [env] } },
      'GET /api/projects/2/tags': { body: { tags: [] } },
      'GET /api/projects/2/tasks': { body: { tasks: [] } },
      'GET /api/projects/2/runs?limit=1': { body: { runs: [] } },
      'GET /api/projects/2/access': { body: { people: [{}], groups: [] } },
    })
    await mount('/projects/2/servers', withRepo)
    expect(byText('.guide a', 'New task')?.getAttribute('href')).toBe('/projects/2/tasks/new')
  })
})

describe('server tags and tag filter', () => {
  test('server tags', async () => {
    const api = serversApi('admin', {
      'GET /api/projects/1/tags': { body: { tags: [{ kind: 'server', id: 1, playbook: '', key: 'tier', value: 'primary' }] } },
      'PUT /api/projects/1/servers/1/tags': (body) => ({ body }),
    })
    await mount('/projects/1/servers', api)
    expect($$('tr[aria-label="Show web-1"] .tag').map(text)).toEqual(['tier: primary'])
    expect($$('.rail .tag').map(text)).toEqual(['tier: primary'])

    await click($('.rail [aria-label="Edit the tags of web-1"]'))
    await type('#tag-in', 'team: web, canary')
    await act(async () => {
      $('.tagform')!.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }))
    })
    await settle()

    const puts = api.calls.filter((c) => c.method === 'PUT' && c.path === '/api/projects/1/servers/1/tags')
    expect(puts).toHaveLength(1)
    expect(puts[0].body).toEqual({
      tags: [
        { key: 'team', value: 'web' },
        { key: 'canary', value: '' },
      ],
    })
    expect($$('tr[aria-label="Show web-1"] .tag').map(text)).toEqual(['team: web', 'canary'])

    // Removing all tags sends empty list.
    await click($('.rail [aria-label="Edit the tags of web-1"]'))
    await type('#tag-in', '')
    await act(async () => {
      $('.tagform')!.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }))
    })
    await settle()
    expect(api.calls.filter((c) => c.method === 'PUT')[1].body).toEqual({ tags: [] })
    expect($$('tr[aria-label="Show web-1"] .tag')).toHaveLength(0)

    // Viewer sees tags read-only without edit control.
    const viewerApi = serversApi('viewer', {
      'GET /api/projects/1/tags': { body: { tags: [{ kind: 'server', id: 1, playbook: '', key: 'tier', value: 'primary' }] } },
    })
    await mount('/projects/1/servers', viewerApi, 'viewer')
    expect($$('tr[aria-label="Show web-1"] .tag').map(text)).toEqual(['tier: primary'])
    expect($('.rail [aria-label^="Edit the tags"]')).toBeNull()
  })

  test('tag filter', async () => {
    const tagEntries = [
      { kind: 'server', id: 1, playbook: '', key: 'team', value: 'web' },
      { kind: 'server', id: 2, playbook: '', key: 'team', value: 'ops' },
      { kind: 'server', id: 3, playbook: '', key: 'canary', value: '' },
    ]
    const api = serversApi('admin', {
      'GET /api/projects/1/tags': { body: { tags: tagEntries } },
      'GET /api/projects/1/servers': (_b, url) => {
        const tg = url.searchParams.get('tag')
        if (tg === 'missing') return { body: { servers: [] } }
        return { body: { servers } }
      },
    })
    await mount('/projects/1/servers', api)

    await choose('#srv-tag', 'team')
    expect(rowNames()).toEqual(['web-1', 'web-2'])
    expect(locAt.search).toBe('?tag=team')
    expect(api.calls.some((c) => c.path === '/api/projects/1/servers?tag=team')).toBe(true)

    await choose('#srv-tag', 'team:web')
    expect(rowNames()).toEqual(['web-1'])
    expect(locAt.search).toBe('?tag=team%3Aweb')

    await choose('#srv-tag', 'canary:')
    expect(rowNames()).toEqual(['db-1'])
    expect(locAt.search).toBe('?tag=canary%3A')

    // Unmatched URL tag filter shows the table empty message, NOT the Guide.
    await mount('/projects/1/servers?tag=missing', api)
    expect($('.guide')).toBeNull()
    expect(text($('.empty'))).toBe('No server matches these filters.')
  })
})

describe('the groups by inventory file', () => {
  test('fold and open, one at a time or all, and stay as left after a reload', async () => {
    localStorage.clear()
    await mount('/projects/1/servers', serversApi('admin'))
    expect($$('.task-group-h .fold').map(text)).toEqual(['web-platform / inventories/lab.ini 1', 'Added by hand 5'])
    await click($('[data-group-key="hand"] .fold'))
    expect($('[data-group-key="hand"] .fold')!.getAttribute('aria-expanded')).toBe('false')
    expect(($('[data-group-key="hand"] > div') as HTMLElement).hidden).toBe(true)
    await mount('/projects/1/servers', serversApi('admin'))
    expect($('[data-group-key="hand"] .fold')!.getAttribute('aria-expanded')).toBe('false')
    await click(byText('button', 'Collapse all'))
    expect($$('.task-group-h .fold').every((b) => b.getAttribute('aria-expanded') === 'false')).toBe(true)
    await click(byText('button', 'Expand all'))
    expect($$('.task-group-h .fold').every((b) => b.getAttribute('aria-expanded') === 'true')).toBe(true)
    localStorage.clear()
  })
})
