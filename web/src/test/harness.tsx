// The page against a stubbed API, in a DOM made by happy-dom: what the
// page tests share. Importing it registers the DOM before React loads.

import { GlobalRegistrator } from '@happy-dom/global-registrator'
import { afterEach, beforeAll } from 'bun:test'
import type { ReactNode } from 'react'
import type { Root } from 'react-dom/client'
import type { Project, Role, Task } from '../api/types.ts'
import type { FrameState } from '../app/frame-data.ts'

// React decides at load time which events the page has, so the DOM must be
// there before react-dom is first imported.
if (!GlobalRegistrator.isRegistered) GlobalRegistrator.register({ url: 'http://127.0.0.1/' })
;(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true
const { act, useEffect } = await import('react')
/** act is React's, loaded after the DOM, for a test that changes state from outside the page. */
export { act }
const { createRoot } = await import('react-dom/client')
const { MemoryRouter, useLocation } = await import('react-router')
const { createClient } = await import('../api/client.ts')
const { AppRoutes } = await import('../app/App.tsx')
const { ClientContext } = await import('../app/client-context.ts')

/**
 * domForThisFile makes sure the calling test file has the DOM. There is one
 * DOM for the whole test process, never taken down: React keeps the timers
 * of the DOM it first loaded with, so swapping it between files would leave
 * the next file's React without them.
 */
export function domForThisFile() {
  beforeAll(() => {
    if (!GlobalRegistrator.isRegistered) GlobalRegistrator.register({ url: 'http://127.0.0.1/' })
  })
}

/** serverVersion is the version the server reports: the repository's VERSION file. */
export const serverVersion = (await Bun.file(new URL('../../../VERSION', import.meta.url)).text()).trim()

export function task(id: number, name: string, more: Partial<Task> = {}): Task {
  return {
    id,
    project_id: 1,
    repository_id: 1,
    playbook: `playbooks/t${id}.yml`,
    slug: name.toLowerCase().replace(/\W+/g, '-'),
    name,
    summary: `${name}, in one line.`,
    guidance: '',
    changes_servers: true,
    timeout_seconds: 1800,
    fields: [],
    origin: 'app',
    source_path: '',
    source_error: '',
    version: 1,
    playbook_status: 'present',
    playbook_hosts: ['all'],
    run_access: 'operators',
    groups: [],
    may_run: true,
    updated_at: '2026-12-07T02:20:00Z',
    archived_at: null,
    ...more,
  }
}

export function project(role: Role): Project {
  return { id: 1, slug: 'p', name: 'Platform', description: '', admins_manage_groups: false, role, created_at: '2026-12-06T02:15:04Z' }
}

export function frame(role: Role, owner = role === 'admin'): FrameState {
  const projects = [project(role)]
  return {
    status: 'ready',
    me: {
      user: { id: 1, email: 'admin@localhost', display_name: 'Rina Halim', is_owner: owner, disabled: false, created_at: '2026-12-06T02:15:04Z' },
      projects: projects.map(({ id, slug, name, role }) => ({ id, slug, name, role })),
    },
    projects,
  }
}


export type Answer = { status?: number; body?: unknown } | { hang: true } | ((body: unknown, url: URL) => { status?: number; body?: unknown })

/** hang is an answer that never comes, to see a page while it loads. */
export const hang: Answer = { hang: true }
export type Call = { method: string; path: string; body: unknown }

export function stub(routes: Record<string, Answer>) {
  const calls: Call[] = []
  const fetcher = async (input: string, init: RequestInit) => {
    const url = new URL(input, 'http://127.0.0.1')
    const method = init.method ?? 'GET'
    const body = typeof init.body === 'string' ? JSON.parse(init.body) : undefined
    calls.push({ method, path: url.pathname + url.search, body })
    const a = routes[`${method} ${url.pathname}${url.search}`] ?? routes[`${method} ${url.pathname}`]
    if (!a) return new Response(JSON.stringify({ error: { code: 'stub', message: `no stub for ${method} ${input}` } }), { status: 599 })
    if (typeof a === 'object' && 'hang' in a) return new Promise<Response>(() => {})
    const { status = 200, body: out } = typeof a === 'function' ? a(body, url) : a
    return new Response(out === undefined ? '' : JSON.stringify(out), { status })
  }
  return { client: createClient(fetcher), calls }
}

export const apiError = (status: number, code: string, message: string, details: Record<string, unknown> = {}) => ({
  status,
  body: { error: { code, message, details } },
})

// ---------- mounting ----------

let root: Root | null = null
let host: HTMLElement | null = null
// where is the address the router is at, read after each step.
export const at = { path: '', search: '' }

afterEach(async () => {
  await act(async () => root?.unmount())
  root = null
  host?.remove()
  host = null
})

// A test helper, never hot-reloaded, so the fast-refresh rule does not apply.
// oxlint-disable-next-line react/only-export-components
function Where() {
  const loc = useLocation()
  useEffect(() => {
    at.path = loc.pathname
    at.search = loc.search
  }, [loc.pathname, loc.search])
  return null
}

export async function settle() {
  for (let i = 0; i < 8; i++) {
    await act(async () => {
      await new Promise((r) => setTimeout(r, 0))
    })
  }
}

export async function mount(path: string, api: ReturnType<typeof stub>, role: Role = 'admin', owner = role === 'admin') {
  // A test that mounts twice leaves nothing of the first page behind.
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
          <AppRoutes state={frame(role, owner)} onRetry={() => {}} />
        </MemoryRouter>
      </ClientContext.Provider>,
    )
  })
  await settle()
}

/** mountNode draws one piece of the page, inside a router, without the frame or the API. */
export async function mountNode(node: ReactNode, path = '/') {
  if (root) {
    await act(async () => root?.unmount())
    host?.remove()
  }
  host = document.createElement('div')
  document.body.append(host)
  root = createRoot(host)
  await act(async () => {
    root!.render(
      <MemoryRouter initialEntries={[path]}>
        <Where />
        {node}
      </MemoryRouter>,
    )
  })
  await settle()
}

export const $ = (sel: string) => host!.querySelector(sel) as HTMLElement | null
export const $$ = (sel: string) => [...host!.querySelectorAll(sel)] as HTMLElement[]
export const text = (e: Element | null) => (e?.textContent ?? '').replace(/\s+/g, ' ').trim()
export const rowNames = () => $$('tbody tr .name-link').map(text)
export const byText = (sel: string, t: string) => $$(sel).find((e) => text(e) === t) ?? null
/** facts reads a panel's labels and values: the pairs (dl.st), or an older list of facts. */
export const facts = (scope = '.rail') =>
  Object.fromEntries([
    ...$$(`${scope} dl.facts dt`).map((dt) => [text(dt), text(dt.nextElementSibling)]),
    ...$$(`${scope} dl.st > div`).map((d) => [text(d.querySelector('dt')), text(d.querySelector('dd'))]),
  ])
/** summaries reads each folded group's heading and its summary phrase. */
export const summaries = (scope = '.rail') => Object.fromEntries($$(`${scope} .fold-btn`).map((b) => [text(b.querySelector('.fold-t')), text(b.querySelector('.fold-s'))]))
/** opened lists the groups that are open. */
export const opened = (scope = '.rail') => $$(`${scope} .fold-btn`).filter((b) => b.getAttribute('aria-expanded') === 'true').map((b) => text(b.querySelector('.fold-t')))
/** bar reads the action bar: a labelled button by its words, an icon by its aria-label, "|" for the gap before the destructive one. */
export const bar = (scope = '.rail') => $$(`${scope} .abar > *`).map((e) => (e.classList.contains('sep') ? '|' : (e.getAttribute('aria-label') ?? text(e))))
/** labelled lists a panel's labelled buttons; there is at most one. */
export const labelled = (scope = '.rail') => $$(`${scope} .pnl .btn`).map(text)

export async function click(e: Element | null) {
  if (!e) throw new Error('nothing to click')
  await act(async () => {
    ;(e as HTMLElement).click()
  })
  await settle()
}

export async function setValue(sel: string, value: string) {
  const e = $(sel) as HTMLInputElement | HTMLSelectElement
  const proto = e instanceof HTMLSelectElement ? HTMLSelectElement.prototype : e instanceof HTMLTextAreaElement ? HTMLTextAreaElement.prototype : HTMLInputElement.prototype
  await act(async () => {
    Object.getOwnPropertyDescriptor(proto, 'value')!.set!.call(e, value)
    e.dispatchEvent(new Event(e instanceof HTMLSelectElement ? 'change' : 'input', { bubbles: true }))
  })
  await settle()
}

export async function submit(sel: string) {
  const f = $(sel) as HTMLFormElement
  await act(async () => {
    f.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }))
  })
  await settle()
}

