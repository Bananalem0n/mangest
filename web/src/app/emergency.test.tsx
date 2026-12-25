import { GlobalRegistrator } from '@happy-dom/global-registrator'
import { afterEach, describe, expect, test } from 'bun:test'
import type { Root } from 'react-dom/client'
import type { Project, Role } from '../api/types.ts'
import type { FrameState } from './frame-data.ts'

if (!GlobalRegistrator.isRegistered) GlobalRegistrator.register({ url: 'http://127.0.0.1/' })
;(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true
const { act } = await import('react')
const { createRoot } = await import('react-dom/client')
const { MemoryRouter } = await import('react-router')
const { createClient } = await import('../api/client.ts')
const { AppRoutes } = await import('./App.tsx')
const { ClientContext } = await import('./client-context.ts')

type Reply = { status?: number; body?: unknown }
type Answer = Reply | ((body: unknown) => Reply | Promise<Reply>)
type Call = { method: string; path: string; body: unknown }
function stub(routes: Record<string, Answer>) {
  const calls: Call[] = []
  const fetcher = async (input: string, init: RequestInit) => {
    const url = new URL(input, 'http://127.0.0.1')
    const method = init.method ?? 'GET'
    const body = typeof init.body === 'string' ? JSON.parse(init.body) : undefined
    calls.push({ method, path: url.pathname + url.search, body })
    const answer = routes[`${method} ${url.pathname}`]
    if (!answer) return new Response(JSON.stringify({ error: { message: `missing ${method} ${url.pathname}` } }), { status: 599 })
    const result = await (typeof answer === 'function' ? answer(body) : answer)
    return new Response(JSON.stringify(result.body ?? {}), { status: result.status ?? 200 })
  }
  return { client: createClient(fetcher), calls }
}
const base = (role: Role, id = 1, stop: Project['emergency_stop'] = null): Project => ({
  id, slug: `p${id}`, name: `Project ${id}`, role, description: '', admins_manage_groups: false,
  created_at: '2026-12-06T02:15:04Z', emergency_stop: stop,
})
function state(projects: Project[], _role: Role): FrameState {
  return { status: 'ready', me: { user: { id: 1, email: 'operator@localhost', display_name: 'Operator', is_owner: false, disabled: false, created_at: '' }, projects: projects.map(({ id, slug, name, role }) => ({ id, slug, name, role })) }, projects }
}
let root: Root | null = null
let host: HTMLDivElement | null = null
afterEach(async () => { await act(async () => root?.unmount()); host?.remove(); root = null; host = null })
async function mount(projects: Project[], role: Role, api: ReturnType<typeof stub>, path = `/projects/${projects[0].id}/overview`) {
  if (root) await act(async () => root?.unmount())
  host?.remove()
  host = document.createElement('div'); document.body.append(host); root = createRoot(host)
  await act(async () => { root!.render(<ClientContext.Provider value={api.client}><MemoryRouter initialEntries={[path]}><AppRoutes state={state(projects, role)} onRetry={() => {}} /></MemoryRouter></ClientContext.Provider>) })
  await act(async () => { await new Promise((r) => setTimeout(r, 0)) })
}
const button = (name: string) => [...host!.querySelectorAll('button')].find((e) => e.textContent?.trim() === name) as HTMLButtonElement | undefined
const click = async (e: HTMLElement) => { await act(async () => e.click()); await act(async () => { await new Promise((r) => setTimeout(r, 0)) }) }

describe('emergency stop frame flow', () => {
  const stop = { engaged_at: '2026-12-19T00:00:00Z', engaged_by: 1, engaged_by_name: 'Admin', reason: 'Disk full', revision: 7 }
  test('a late project read cannot replace the next project’s stop', async () => {
    let finish!: (reply: Reply) => void
    const late = new Promise<Reply>(resolve => { finish = resolve })
    const api = stub({ 'GET /api/projects/1': () => late, 'GET /api/projects/2': { body: base('viewer', 2, stop) } })
    await mount([base('admin'), base('viewer', 2)], 'admin', api)
    await click(host!.querySelector('.proj a[href^="/projects/2"]')!)
    await act(async () => finish({ body: base('admin') }))
    expect(host!.textContent).toContain('Disk full')
    expect(button('Release emergency stop')).toBeUndefined()
  })
  test('direct run URL shows the current stop and navigation picks up an external release', async () => {
    let current = base('viewer', 1, stop)
    const api = stub({ 'GET /api/projects/1': () => ({ body: current }) })
    await mount([base('viewer')], 'viewer', api, '/projects/1/runs/41')
    expect(host!.textContent).toContain('Disk full')
    current = base('viewer')
    await click(host!.querySelector('a[href="/projects/1/history"]')!)
    expect(host!.textContent).not.toContain('Disk full')
    expect(api.calls.filter(c => c.path === '/api/projects/1').length).toBeGreaterThanOrEqual(2)
  })
  test('operator can engage, viewer sees no engage control, active warning remains', async () => {
    const api = stub({ 'GET /api/health': { body: { status: 'ok', stuck_runs: [] } }, 'GET /api/projects/1/approvals': { body: { approvals: [] } }, 'POST /api/projects/1/emergency-stop': { body: {} } })
    await mount([base('operator')], 'operator', api)
    expect(button('Emergency stop')).toBeTruthy()
    await click(button('Emergency stop')!)
    expect(host!.textContent).toContain('Engage emergency stop')
    await click(button('Engage stop')!)
    expect(api.calls.find((c) => c.method === 'POST')?.body).toEqual({})
    const stopped = base('viewer', 1, { engaged_at: '2026-12-19T00:00:00Z', engaged_by: 1, engaged_by_name: 'Operator', reason: 'maintenance', revision: 7 })
    await mount([stopped], 'viewer', api)
    expect(host!.textContent).toContain('Emergency stop is on.')
    expect(button('Emergency stop')).toBeUndefined()
  })

  test('admin release sends exact viewed revision and nonblank reason; stale conflict reloads', async () => {
    const stopped = base('admin', 1, { engaged_at: '2026-12-19T00:00:00Z', engaged_by: 1, engaged_by_name: 'Admin', reason: 'maintenance', revision: 7 })
    const api = stub({ 'GET /api/health': { body: { status: 'ok', stuck_runs: [] } }, 'GET /api/projects/1/approvals': { body: { approvals: [] } }, 'POST /api/projects/1/emergency-stop/release': { status: 409, body: { error: { message: 'Emergency stop changed; review the current state.' } } } })
    await mount([stopped], 'admin', api)
    await click(button('Release emergency stop')!)
    const textarea = host!.querySelector('textarea') as HTMLTextAreaElement
    await act(async () => {
      Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, 'value')!.set!.call(textarea, 'safe now')
      textarea.dispatchEvent(new Event('input', { bubbles: true }))
    })
    await act(async () => {
      host!.querySelector('form')!.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }))
      await new Promise((r) => setTimeout(r, 0))
    })
    expect(api.calls.find((c) => c.method === 'POST')?.body).toEqual({ reason: 'safe now', revision: 7 })
    expect(host!.textContent).toContain('Emergency stop changed; review the current state.')
  })

  test('project switch does not reuse reason or dialog state', async () => {
    const api = stub({ 'GET /api/health': { body: { status: 'ok', stuck_runs: [] } }, 'GET /api/projects/1/approvals': { body: { approvals: [] } }, 'GET /api/projects/2/approvals': { body: { approvals: [] } } })
    await mount([base('operator', 1), base('operator', 2)], 'operator', api)
    await click(button('Emergency stop')!)
    expect(host!.querySelector('textarea')).toBeTruthy()
    await click(host!.querySelector('.proj a[href^="/projects/2"]')!)
    expect(host!.querySelector('.proj summary b')?.textContent).toBe('Project 2')
    expect(host!.querySelector('dialog[open]')).toBeNull()
    expect((host!.querySelector('textarea') as HTMLTextAreaElement | null)?.value ?? '').toBe('')
  })
})
