import { $, domForThisFile, mount, serverVersion, stub } from '../test/harness.tsx'
import { describe, expect, test } from 'bun:test'
import { renderToString } from 'react-dom/server'
import { MemoryRouter } from 'react-router'
import { ApiError } from '../api/client.ts'
import type { Me, Project } from '../api/types.ts'
import { AppRoutes } from './App.tsx'
import { initials, type FrameState } from './frame-data.ts'

domForThisFile()

const projects: Project[] = [
  { id: 1, slug: 'default', name: 'Default project', description: '', admins_manage_groups: false, role: 'admin', created_at: '2026-12-06T02:15:04Z' },
  { id: 2, slug: 'field', name: 'Field sites', description: 'Shops and depots', admins_manage_groups: false, role: 'viewer', created_at: '2026-12-06T02:15:04Z' },
]

const me: Me = {
  user: { id: 1, email: 'admin@localhost', display_name: 'Rina Halim', is_owner: true, disabled: false, created_at: '2026-12-06T02:15:04Z' },
  projects: projects.map(({ id, slug, name, role }) => ({ id, slug, name, role })),
}

const ready: FrameState = { status: 'ready', me, projects }

function render(path: string, state: FrameState = ready): string {
  return renderToString(
    <MemoryRouter initialEntries={[path]}>
      <AppRoutes state={state} onRetry={() => {}} />
    </MemoryRouter>,
  )
}

/** The text of the element with the class, or of the first tag matched. */
function part(html: string, re: RegExp): string {
  const m = re.exec(html)
  if (!m) throw new Error(`no ${re} in ${html}`)
  return m[1].replace(/<[^>]+>/g, ' ').replace(/&#x27;/g, "'").replace(/\s+/g, ' ').trim()
}

const summary = (html: string) => part(html, /<summary[^>]*>([\s\S]*?)<\/summary>/)
const canvas = (html: string) => part(html, /<main[^>]*>([\s\S]*?)<\/main>/)
const account = (html: string) => part(html, /<div class="account">([\s\S]*?)<\/div><\/div>/)

describe('the project switcher', () => {
  test('shows the project the address names', () => {
    expect(summary(render('/projects/2/servers'))).toBe('Project Field sites')
    expect(summary(render('/projects/1/members'))).toBe('Project Default project')
  })

  test('lists every project from GET /api/projects, each leading to the same section', () => {
    const html = render('/projects/2/history')
    const pop = /<nav class="pop"[\s\S]*?<\/nav>/.exec(html)?.[0] ?? ''
    const links = [...pop.matchAll(/<a [^>]*href="([^"]+)"[^>]*><span><b>([^<]+)<\/b>/g)].map((m) => [m[1], m[2]])
    expect(links).toEqual([
      ['/projects/1/history', 'Default project'],
      ['/projects/2/history', 'Field sites'],
    ])
    expect(pop).toContain('<small>Shops and depots</small>')
    expect(pop).toContain('<a aria-current="true" href="/projects/2/history"')
    expect(pop).not.toMatch(/aria-current="true" href="\/projects\/1\//)
  })

  test('leaves a record of the old project behind when switching', () => {
    const html = render('/projects/2/servers/7')
    expect(html).toContain('href="/projects/1/servers"')
    expect(html).not.toContain('href="/projects/1/servers/7"')
  })
})

describe('the sidebar', () => {
  test("has the mockup's sections, in its groups, for the project on screen", () => {
    const html = render('/projects/2/repositories')
    const nav = part(html, /<nav class="nav"[^>]*>([\s\S]*?)<\/nav>/)
    expect(nav).toBe('Operate Overview Tasks Standards Approvals History Set-up Servers Repositories Credentials Access Settings All projects Groups')
    for (const s of ['tasks', 'approvals', 'history', 'servers', 'repositories', 'credentials', 'members', 'settings']) {
      expect(html).toContain(`href="/projects/2/${s}"`)
    }
    expect(html).toContain('href="/projects/2"')
    expect(html).toMatch(/<a aria-current="page" class="active" href="\/projects\/2\/repositories"/)
    // The Overview's address is the project's own, so it must not light up on every section.
    expect(html).not.toMatch(/aria-current="page"[^>]*href="\/projects\/2"/)
  })

  test('routes history to the History page', () => {
    expect(canvas(render('/projects/1/history'))).toContain('History')
    expect(canvas(render('/projects/2/history'))).toContain('History')
  })
})

describe('the signed-in person', () => {
  test('comes from GET /api/me, with their role in the project on screen', () => {
    expect(account(render('/projects/1/servers'))).toBe('RH Rina Halim Admin in Default project')
    expect(account(render('/projects/2/servers'))).toBe('RH Rina Halim Viewer in Field sites')
  })

  test('has initials from their name, or their email without one', () => {
    expect(initials({ ...me.user, display_name: 'admin' })).toBe('A')
    expect(initials({ ...me.user, display_name: 'Sari  Ayu Dewi' })).toBe('SD')
    expect(initials({ ...me.user, display_name: ' ', email: 'ops@localhost' })).toBe('O')
  })
})

describe('an address that names nothing', () => {
  test('a project the person has no role in', () => {
    const html = render('/projects/9/servers')
    expect(canvas(html)).toBe('No such project You have no project at this address. Pick one from the Project menu at the top.')
    expect(summary(html)).toBe('Project Pick one')
    // The sidebar still leads somewhere real.
    expect(html).toContain('href="/projects/1/servers"')
  })

  test('a section the sidebar does not have', () => {
    expect(canvas(render('/projects/1/nope'))).toBe('No such page There is no page at this address. Go to the first page')
  })

  test('a path outside the projects', () => {
    expect(canvas(render('/nope/at/all'))).toBe('No such page There is no page at this address. Go to the first page')
  })

  test('a person with no project', () => {
    const nonOwner = { ...me, user: { ...me.user, is_owner: false }, projects: [] }
    const html = render('/', { status: 'ready', me: nonOwner, projects: [] })
    expect(canvas(html)).toBe('No projects yet You are not in any project yet. Ask the owner of this mangest to add you to one.')
    expect(html).not.toContain('<summary')

    const ownerHtml = render('/', { status: 'ready', me: { ...me, projects: [] }, projects: [] })
    expect(canvas(ownerHtml)).toContain('Create a project')
    expect(ownerHtml).toContain('href="/projects/new"')
  })
})

describe('while the frame loads', () => {
  test('says it is loading', () => {
    expect(canvas(render('/projects/1/servers', { status: 'loading' }))).toBe('Loading…')
  })

  test("shows the API's message when a call failed", () => {
    const error = new ApiError(500, 'internal_error', 'mangest could not read its database. Check the log, then try again.')
    const html = render('/projects/1/servers', { status: 'failed', error })
    expect(canvas(html)).toBe('mangest could not read its database. Check the log, then try again. Try again')
    expect(html).toContain('role="alert"')
  })
})

describe('health warnings', () => {
  test('health line', async () => {
    let healthPayload: unknown = {
      status: 'ok',
      version: serverVersion,
      git_version: '2.54.0',
      ansible_version: '2.21.4',
      ansible_playbook_present: true,
      stuck_runs: [],
    }
    let failHealth = false
    const baseProject = {
      'GET /api/projects/1': { body: projects[0] },
      'GET /api/projects/1/servers': { body: { servers: [] } },
      'GET /api/projects/1/inventory-sources': { body: { inventory_sources: [] } },
      'GET /api/projects/1/repositories': { body: { repositories: [] } },
      'GET /api/projects/1/environments': { body: { environments: [] } },
      'GET /api/projects/1/tasks': { body: { tasks: [] } },
      'GET /api/projects/1/credentials': { body: { items: [] } },
      'GET /api/projects/1/runs?status=running': { body: { runs: [{ id: 12 }] } },
    }
    const api = stub({
      ...baseProject,
      'GET /api/health': () =>
        failHealth ? { status: 500, body: { error: { code: 'down', message: 'down', details: {} } } } : { status: 200, body: healthPayload },
    })

    // status=ok shows no banner
    await mount('/projects/1/servers', api)
    expect(api.calls.some((c) => c.path === '/api/health')).toBe(true)
    expect(document.querySelectorAll('.health-warn')).toHaveLength(0)

    // Failed health call shows nothing
    failHealth = true
    await mount('/projects/1/servers', api)
    expect(document.querySelectorAll('.health-warn')).toHaveLength(0)

    // Missing tools + stuck_runs (only same-project stuck run linked)
    failHealth = false
    healthPayload = {
      status: 'degraded',
      version: serverVersion,
      git_version: null,
      ansible_version: '2.21.4',
      ansible_playbook_present: false,
      stuck_runs: [12, 99],
    }
    await mount('/projects/1/servers', api)
    const warns = [...document.querySelectorAll('.health-warn')].map((e) => e.textContent ?? '')
    expect(warns).toHaveLength(2)
    expect(warns[0]).toContain('git, ansible-playbook')
    expect(warns[0]).toContain('runs and connection tests will fail until installed')
    expect(warns[1]).toContain('could not stop')
    expect($('a[href="/projects/1/runs/12"]')).not.toBeNull()
    expect($('a[href="/projects/1/runs/99"]')).toBeNull()
  })
})
