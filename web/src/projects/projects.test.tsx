import { describe, expect, test } from 'bun:test'
import { $, $$, at, byText, click, domForThisFile, mount, setValue, stub, submit, text, type Answer } from '../test/harness.tsx'

domForThisFile()

function settingsApi(role: 'admin' | 'operator' | 'viewer', extra: Record<string, Answer> = {}) {
  return stub({
    'GET /api/projects/1': { body: { id: 1, slug: 'platform', name: 'Platform', description: 'Core infra', admins_manage_groups: false, role, created_at: '' } },
    'GET /api/projects/1/environments': {
      body: {
        environments: [
          { id: 1, name: 'default', protected: false, position: 0 },
          { id: 2, name: 'production', protected: true, position: 1 },
        ],
      },
    },
    ...extra,
  })
}

describe('New project page', () => {
  test('lets an owner create a project and opens its Servers page', async () => {
    const api = stub({
      'POST /api/projects': { status: 201, body: { id: 2, slug: 'edge', name: 'Edge', description: 'PoPs', admins_manage_groups: false, role: 'admin', created_at: '' } },
    })
    await mount('/projects/new', api, 'admin', true)
    await setValue('#np-name', 'Edge')
    await setValue('#np-slug', 'edge')
    await setValue('#np-desc', 'PoPs')
    await submit('#new-project-form')

    expect(api.calls.find((c) => c.method === 'POST')).toEqual({ method: 'POST', path: '/api/projects', body: { name: 'Edge', slug: 'edge', description: 'PoPs' } })
    expect(at.path).toBe('/projects/2/servers')
  })

  test('refuses non-owners with a plain message', async () => {
    await mount('/projects/new', stub({}), 'admin', false)
    expect($('#new-project-form')).toBeNull()
    expect(text($('.notice'))).toContain('Only an owner')
  })
})

describe('Project Settings page', () => {
  test('execution policy preserves raw JSON and requires explicit disable', async () => {
    const path = '/api/projects/1/iam/execution-policy'
    const policy = { Version: '1', Statement: [] }
    const api = settingsApi('admin', {
      [`GET ${path}`]: { body: { revision: 0, policy: null } },
      [`PUT ${path}`]: (b) => ({ body: (b as { revision: number }).revision === 0 ? { revision: 1, policy } : { revision: 2, policy: null } }),
    })
    await mount('/projects/1/settings', api)
    await click($('#iam-load'))
    const raw = JSON.stringify(policy, null, 2)
    await setValue('#iam-json', raw)
    await click($('#iam-save'))
    expect(api.calls.some((c) => c.method === 'PUT')).toBe(false)
    await click($('#iam-confirm'))
    await click($('#iam-disable'))
    await click($('#iam-confirm'))
    expect(api.calls.filter((c) => c.method === 'PUT').map((c) => c.body)).toEqual([{ revision: 0, policy_json: raw }, { revision: 1, policy: null }])
    await mount('/projects/1/settings', settingsApi('viewer'), 'viewer')
    expect($('#iam-load')).toBeNull()
  })
  test('lets an admin update project details and add, edit, and remove environments', async () => {
    const api = settingsApi('admin', {
      'PATCH /api/projects/1': (b) => ({ body: { id: 1, slug: 'platform', ...(b as object), admins_manage_groups: false, role: 'admin', created_at: '' } }),
      'POST /api/projects/1/environments': { status: 201, body: { id: 3, name: 'staging', protected: false, position: 2 } },
      'PATCH /api/projects/1/environments/3': { body: { id: 3, name: 'stage', protected: true, position: 2 } },
      'DELETE /api/projects/1/environments/3': { status: 204 },
    })
    await mount('/projects/1/settings', api)

    await setValue('#ps-name', 'Platform 2')
    await submit('#project-form')
    expect(api.calls.find((c) => c.method === 'PATCH' && c.path === '/api/projects/1')?.body).toEqual({
      name: 'Platform 2',
      description: 'Core infra',
    })

    await setValue('#en-name', 'staging')
    await submit('#env-form')
    expect($$('tbody tr').length).toBe(3)

    // The environment dialog has its own address, …/settings/env/3.
    await click($('tr[data-env="3"] button[aria-label="Edit staging"]'))
    expect(at.path).toBe('/projects/1/settings/env/3')
    expect(text($('dialog h2'))).toBe('Edit staging')
    expect(($('#env-two') as HTMLInputElement).disabled).toBe(true)
    expect(text($('#env-two-h'))).toBe('Only a protected environment can ask for a second person.')
    await setValue('#env-name', 'stage')
    await click($('#env-prot'))
    await submit('dialog form')
    expect(api.calls.find((c) => c.method === 'PATCH' && c.path === '/api/projects/1/environments/3')?.body).toEqual({ name: 'stage', protected: true, require_approval: false })
    expect(at.path).toBe('/projects/1/settings')
    expect(text($('tr[data-env="3"]'))).toContain('stage')
    expect(text($('tr[data-env="3"]'))).toContain('Protected')

    await click($('tr[data-env="3"] button[aria-label="Remove stage"]'))
    await click(byText('dialog button', 'Remove'))
    expect($$('tbody tr').length).toBe(2)
  })

  test('says whom two-person approval guards against, in plain words (D10)', async () => {
    await mount('/projects/1/settings', settingsApi('admin'))
    const general = text($('main'))
    expect(general).toContain('Two-person approval guards against mistakes and against operators acting alone, not against an admin')
    expect(general).toContain('recorded in History and sent to the project’s webhooks')
  })

  // docs/api-execution.md, 8.7 and 19: what a schedule does while newer content waits for review, and who may review, set per environment and only
  // where a second person is required. The defaults are the conservative ones: keep running the approved revision, and a second person reviews.
  test('lets an admin choose, per two-person environment, what waits for review and who reviews', async () => {
    const two = { id: 2, name: 'production', protected: true, require_approval: true, position: 1, while_review_pending: 'continue', review_by: 'second_person' }
    const api = settingsApi('admin', {
      'GET /api/projects/1/environments': { body: { environments: [{ id: 1, name: 'default', protected: false, position: 0 }, two] } },
      'PATCH /api/projects/1/environments/2': (b) => ({ body: { ...two, ...(b as object) } }),
    })
    await mount('/projects/1/settings', api)
    expect(text($('tr[data-env="2"]'))).toContain('Protected, two people')
    await click($('tr[data-env="2"] button[aria-label="Edit production"]'))
    const keep = $('input[name="env-wrp"][value="continue"]') as HTMLInputElement
    expect(keep.checked).toBe(true)
    expect(($('input[name="env-rb"][value="second_person"]') as HTMLInputElement).checked).toBe(true)
    expect(text($('dialog'))).toContain('Keep running the approved revision')
    expect(text($('dialog'))).toContain('recorded as a self-review, never as a second person’s approval')
    await click($('input[name="env-wrp"][value="suspend"]'))
    await click($('input[name="env-rb"][value="self"]'))
    await submit('dialog form')
    expect(api.calls.find((c) => c.method === 'PATCH')?.body).toEqual({
      name: 'production',
      protected: true,
      require_approval: true,
      while_review_pending: 'suspend',
      review_by: 'self',
    })
    expect(text($('tr[data-env="2"]'))).toContain('self-review allowed')
    expect(text($('tr[data-env="2"]'))).toContain('newer content waits')
  })

  // docs/api-execution.md, 19 and 22: a host that locks self-review refuses any save that chooses self, even where the
  // environment already says self. The page sends review_by only when the person changes it, so other saves still go.
  test('sends review_by only when the person changes it', async () => {
    const two = { id: 2, name: 'production', protected: true, require_approval: true, position: 1, while_review_pending: 'continue', review_by: 'self' }
    const api = settingsApi('admin', {
      'GET /api/projects/1/environments': { body: { environments: [{ id: 1, name: 'default', protected: false, position: 0 }, two] } },
      'PATCH /api/projects/1/environments/2': (b) => ({ body: { ...two, ...(b as object) } }),
    })
    await mount('/projects/1/settings', api)
    await click($('tr[data-env="2"] button[aria-label="Edit production"]'))
    expect(($('input[name="env-rb"][value="self"]') as HTMLInputElement).checked).toBe(true)
    await submit('dialog form')
    expect(api.calls.find((c) => c.method === 'PATCH')?.body).toEqual({
      name: 'production',
      protected: true,
      require_approval: true,
      while_review_pending: 'continue',
    })
  })

  test('hides the review choices where no second person is required, and sends none', async () => {
    await mount('/projects/1/settings/env/2', settingsApi('admin'))
    expect($('input[name="env-wrp"]')).toBeNull()
    expect($('input[name="env-rb"]')).toBeNull()
  })

  test('shows a viewer read-only details and no edit controls', async () => {
    await mount('/projects/1/settings', settingsApi('viewer'), 'viewer')
    expect($('#project-form')).toBeNull()
    expect($('#env-form')).toBeNull()
    expect(text($('tbody'))).toContain('production')
  })
})
