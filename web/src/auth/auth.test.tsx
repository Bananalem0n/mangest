import { describe, expect, test } from 'bun:test'
import { createRoot } from 'react-dom/client'
import { MemoryRouter } from 'react-router'
import { ClientContext } from '../app/client-context.ts'
import { AppRoutes } from '../app/App.tsx'
import { act, domForThisFile, frame, settle, stub } from '../test/harness.tsx'

domForThisFile()

describe('sign-in and first-run setup', () => {
  test('renders setup form when needs_setup is true and submits setup token', async () => {
    let retried = 0
    const api = stub({
      'POST /api/auth/setup': { status: 200, body: { user: { id: 1, email: 'owner@example.test', display_name: 'Rina', is_owner: true, disabled: false, created_at: '' }, projects: [] } },
    })
    const host = document.createElement('div')
    document.body.append(host)
    const root = createRoot(host)
    await act(async () => {
      root.render(
        <ClientContext.Provider value={api.client}>
          <MemoryRouter initialEntries={['/']}>
            <AppRoutes
              state={{ status: 'unauthenticated', auth: { auth_enabled: true, needs_setup: true, setup_token_required: true, authenticated: false, remote_enabled: true } }}
              onRetry={() => {
                retried++
              }}
            />
          </MemoryRouter>
        </ClientContext.Provider>,
      )
    })
    await settle()

    expect(host.textContent).toContain('Set up mangest sign-in')
    const set = async (sel: string, val: string) => {
      const el = host.querySelector(sel) as HTMLInputElement
      await act(async () => {
        Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value')!.set!.call(el, val)
        el.dispatchEvent(new Event('input', { bubbles: true }))
      })
      await settle()
    }
    await set('#su-token', 'tok-123')
    await set('#su-email', 'owner@example.test')
    await set('#su-name', 'Rina')
    await set('#su-pw', 'owner-password-1')
    await set('#su-pw2', 'owner-password-1')
    await act(async () => {
      host.querySelector('#setup-form')!.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }))
    })
    await settle()

    expect(api.calls[0]).toEqual({
      method: 'POST',
      path: '/api/auth/setup',
      body: { email: 'owner@example.test', display_name: 'Rina', password: 'owner-password-1', setup_token: 'tok-123' },
    })
    expect(retried).toBe(1)
    await act(async () => root.unmount())
    host.remove()
  })

  test('renders login form when needs_setup is false and shows API refusal', async () => {
    const api = stub({
      'POST /api/auth/login': { status: 401, body: { error: { code: 'invalid_credentials', message: 'The email or password did not match an active account.', details: {} } } },
    })
    const host = document.createElement('div')
    document.body.append(host)
    const root = createRoot(host)
    await act(async () => {
      root.render(
        <ClientContext.Provider value={api.client}>
          <MemoryRouter initialEntries={['/']}>
            <AppRoutes
              state={{ status: 'unauthenticated', auth: { auth_enabled: true, needs_setup: false, setup_token_required: false, authenticated: false, remote_enabled: true } }}
              onRetry={() => {}}
            />
          </MemoryRouter>
        </ClientContext.Provider>,
      )
    })
    await settle()

    const set = async (sel: string, val: string) => {
      const el = host.querySelector(sel) as HTMLInputElement
      await act(async () => {
        Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value')!.set!.call(el, val)
        el.dispatchEvent(new Event('input', { bubbles: true }))
      })
      await settle()
    }
    await set('#li-email', 'sari@example.test')
    await set('#li-pw', 'wrong-password')
    await act(async () => {
      host.querySelector('#login-form')!.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }))
    })
    await settle()

    expect(host.textContent).toContain('did not match an active account')
    await act(async () => root.unmount())
    host.remove()
  })
})

describe('Account page', () => {
  test('offers Turn on sign-in when auth is disabled, and Change password / Sign out when enabled', async () => {
    const api = stub({
      'POST /api/auth/setup': { status: 200, body: { user: { id: 1, email: 'admin@localhost', display_name: 'Rina Halim', is_owner: true, disabled: false, created_at: '' }, projects: [] } },
      'POST /api/auth/password': { status: 204 },
      'POST /api/auth/logout': { status: 204 },
    })

    const offState = frame('admin', true)
    if (offState.status === 'ready') offState.auth = { auth_enabled: false, needs_setup: true, setup_token_required: false, authenticated: true, remote_enabled: false }

    const host = document.createElement('div')
    document.body.append(host)
    const root = createRoot(host)
    await act(async () => {
      root.render(
        <ClientContext.Provider value={api.client}>
          <MemoryRouter initialEntries={['/account']}>
            <AppRoutes state={offState} onRetry={() => {}} />
          </MemoryRouter>
        </ClientContext.Provider>,
      )
    })
    await settle()
    expect(host.textContent).toContain('Turn on sign-in')

    const onState = frame('admin', true)
    if (onState.status === 'ready') onState.auth = { auth_enabled: true, needs_setup: false, setup_token_required: false, authenticated: true, remote_enabled: true }
    let reloaded = 0
    await act(async () => {
      root.render(
        <ClientContext.Provider value={api.client}>
          <MemoryRouter initialEntries={['/account']}>
            <AppRoutes state={onState} onRetry={() => { reloaded++ }} />
          </MemoryRouter>
        </ClientContext.Provider>,
      )
    })
    await settle()
    expect(host.textContent).toContain('Change password')
    const set = async (sel: string, val: string) => {
      const el = host.querySelector(sel) as HTMLInputElement
      await act(async () => {
        Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value')!.set!.call(el, val)
        el.dispatchEvent(new Event('input', { bubbles: true }))
      })
      await settle()
    }
    await set('#cp-cur', 'old-password-1')
    await set('#cp-new', 'new-password-2')
    await set('#cp-new2', 'new-password-2')
    await act(async () => {
      host.querySelector('#change-pw-form')!.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }))
    })
    await settle()
    expect(api.calls.some((c) => c.method === 'POST' && c.path === '/api/auth/password')).toBe(true)

    const outBtn = [...host.querySelectorAll('button')].find((b) => b.textContent?.trim() === 'Sign out')!
    await act(async () => {
      outBtn.click()
    })
    await settle()
    expect(api.calls.some((c) => c.method === 'POST' && c.path === '/api/auth/logout')).toBe(true)
    expect(reloaded).toBe(1)

    await act(async () => root.unmount())
    host.remove()
  })
})
