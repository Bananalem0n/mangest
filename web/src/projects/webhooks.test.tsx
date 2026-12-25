import { describe, expect, test } from 'bun:test'
import type { ProjectWebhook } from '../api/types.ts'
import { $, $$, apiError, at, bar, byText, click, domForThisFile, facts, hang, labelled, mount, opened, setValue, stub, submit, summaries, text, type Answer } from '../test/harness.tsx'

domForThisFile()

function hook(id: number, more: Partial<ProjectWebhook> = {}): ProjectWebhook {
  return {
    id,
    project_id: 1,
    name: 'Ops channel',
    kind: 'slack',
    url_credential_id: 9,
    url_credential_name: 'slack-url',
    signing_credential_id: null,
    signing_credential_name: '',
    on_succeeded: false,
    on_failed: true,
    on_cancelled: true,
    protected_only: false,
    enabled: true,
    last_sent_at: null,
    last_status_code: null,
    last_error: '',
    created_by: 1,
    created_at: '2026-12-10T01:00:00Z',
    updated_at: '2026-12-10T01:00:00Z',
    attempts: [],
    ...more,
  }
}

function page(webhooks: Answer): Record<string, Answer> {
  return {
    'GET /api/projects/1': { body: { id: 1, slug: 'platform', name: 'Platform', description: '', admins_manage_groups: false, role: 'admin', created_at: '' } },
    'GET /api/projects/1/environments': { body: { environments: [{ id: 1, name: 'default', protected: false, require_approval: false, position: 0 }] } },
    'GET /api/projects/1/credentials?kind=secret': {
      body: { items: [{ id: 9, project_id: 1, name: 'slack-url', kind: 'secret', description: '', created_at: '', updated_at: '', used_by: [] }] },
    },
    'GET /api/projects/1/webhooks': webhooks,
    'GET /api/projects/1/access': { body: { people: [{ user: { id: 1, email: 'admin@localhost', display_name: 'Rina Halim', is_owner: true, disabled: false, created_at: '' }, role: 'admin', own_role: 'admin', groups: [] }], groups: [] } },
  }
}

const card = () => $('section[aria-label="Webhooks"]')

describe('the Webhooks tab of Settings', () => {
  test('is a tab of its own; General keeps the project and environments', async () => {
    await mount('/projects/1/settings', stub(page({ body: { webhooks: [] } })))
    expect(card()).toBeNull()
    expect($('[role="tab"][href="/projects/1/settings/webhooks"]')).not.toBeNull()
  })

  test('says it is loading', async () => {
    await mount('/projects/1/settings/webhooks', stub(page(hang)))
    expect(text($('main'))).toContain('Loading the webhooks')
  })

  test('says when there is none yet', async () => {
    await mount('/projects/1/settings/webhooks', stub(page({ body: { webhooks: [] } })))
    expect(text(card())).toContain('No webhooks yet.')
  })

  test('shows a failed load', async () => {
    await mount('/projects/1/settings/webhooks', stub(page(apiError(500, 'internal_error', 'The database is busy.'))))
    expect(text($('main'))).toContain('The database is busy.')
  })

  test('adds a webhook from a secret saved under Credentials', async () => {
    const list: ProjectWebhook[] = []
    const api = stub({
      ...page(() => ({ body: { webhooks: list } })),
      'POST /api/projects/1/webhooks': (body) => {
        const created = hook(4, { name: (body as { name: string }).name })
        list.push(created)
        return { status: 201, body: created }
      },
    })
    await mount('/projects/1/settings/webhooks', api)
    await click(byText('button', 'Add webhook'))
    expect(at.path).toBe('/projects/1/settings/webhooks/new')
    expect(text($('dialog h2'))).toBe('Add a webhook')
    await setValue('#wh-name', 'Ops Slack')
    await submit('dialog form')
    // The address must be chosen: nothing is sent until it is.
    expect(text($('#wh-url-e'))).toBe('Choose the credential that holds the address.')
    expect(api.calls.some((c) => c.method === 'POST')).toBe(false)
    await setValue('#wh-url', '9')
    await setValue('#wh-kind', 'generic')
    expect(JSON.parse($('#wh-payload')!.textContent!)).toEqual({ event: 'run.finished', result: 'failed', link: 'http://127.0.0.1/projects/1/runs/41' })
    await setValue('#wh-kind', 'slack')
    expect(JSON.parse($('#wh-payload')!.textContent!)).toEqual({ text: 'mangest: a run failed. http://127.0.0.1/projects/1/runs/41' })
    await submit('dialog form')
    expect(api.calls.find((c) => c.method === 'POST')?.body).toEqual({
      name: 'Ops Slack',
      kind: 'slack',
      url_credential_id: 9,
      signing_credential_id: null,
      on_failed: true,
      on_cancelled: true,
      on_succeeded: false,
      protected_only: false,
    })
    expect(at.path).toBe('/projects/1/settings/webhooks/4')
    expect(text($('tbody'))).toContain('Ops Slack')
  })

  test('sends a test, and the attempt joins the deliveries', async () => {
    const api = stub({
      ...page({ body: { webhooks: [hook(2)] } }),
      'POST /api/projects/1/webhooks/2/test': { body: { at: '2026-12-12T04:00:00Z', run_id: null, delivery_id: 'd-1', attempt: 1, status_code: 503, error: 'The webhook\'s address answered HTTP 503.' } },
    })
    await mount('/projects/1/settings/webhooks', api)
    await click($('button[aria-label="Send a test to Ops channel"]'))
    expect(api.calls.some((c) => c.method === 'POST' && c.path === '/api/projects/1/webhooks/2/test')).toBe(true)
    const deliveries = text($('aside.rail ul[aria-label="Last deliveries of Ops channel"]'))
    expect(deliveries).toContain('Test')
    expect(deliveries).toContain('try 1 of 1')
    expect(deliveries).toContain('answered HTTP 503')
    expect(text($('#toast'))).toContain('The test to Ops channel failed')
  })

  test('lists each try of the last deliveries and names a failing webhook', async () => {
    const failing = hook(2, {
      last_error: "The webhook's address answered HTTP 500.",
      last_sent_at: '2026-12-12T03:00:00Z',
      attempts: [
        { at: '2026-12-12T03:01:00Z', run_id: 41, delivery_id: 'd-2', attempt: 2, status_code: 500, error: "The webhook's address answered HTTP 500." },
        { at: '2026-12-12T03:00:00Z', run_id: 41, delivery_id: 'd-2', attempt: 1, status_code: 500, error: "The webhook's address answered HTTP 500." },
      ],
    })
    await mount('/projects/1/settings/webhooks', stub(page({ body: { webhooks: [failing] } })))
    expect(text($('tbody tr'))).toContain('Failed after 2 tries')
    expect(text($('aside.rail .ph'))).toContain('Last delivery failed')
    expect(text($('aside.rail'))).toContain('The last delivery failed after 2 tries')
    const rows = [...document.querySelectorAll('ul[aria-label="Last deliveries of Ops channel"] li')].map((r) => text(r))
    expect(rows).toHaveLength(2)
    expect(rows[0]).toContain('Run #41')
    expect(rows[0]).toContain('try 2 of 4')
  })

  test('opens the chosen webhook in the panel beside a quiet list', async () => {
    const failing = hook(3, {
      name: 'Incident bridge',
      kind: 'generic',
      url_credential_name: 'bridge-url',
      signing_credential_id: 10,
      signing_credential_name: 'bridge-key',
      protected_only: true,
      last_error: "The webhook's address answered HTTP 503.",
      last_sent_at: '2026-12-12T03:00:00Z',
      attempts: [{ at: '2026-12-12T03:00:00Z', run_id: 41, delivery_id: 'd-2', attempt: 1, status_code: 503, error: "The webhook's address answered HTTP 503." }],
    })
    await mount('/projects/1/settings/webhooks', stub(page({ body: { webhooks: [hook(2), failing] } })))
    expect($('aside.rail')!.className).toBe('rail auto')
    expect(text($('aside.rail h2'))).toBe('Ops channel')
    // The deliveries are in the panel, not under each row.
    expect($$('section[aria-label="Webhooks"] [aria-label^="Last deliveries"]')).toHaveLength(0)
    expect(text($('section[aria-label="Webhooks"] .toolbar .meta'))).toBe('When a run ends, mangest tells another system its result and a link to it, nothing else.')

    await click($('tr[aria-label="Show Incident bridge"]'))
    expect(at.path).toBe('/projects/1/settings/webhooks/3')
    expect($('aside.rail')!.className).toBe('rail')
    expect(text($('aside.rail h2'))).toBe('Incident bridge')
    expect(text($('aside.rail'))).toContain('Check the receiving system, then send a test.')
    const f = facts('aside.rail')
    expect(f['Format']).toBe('Generic JSON')
    expect(f['Address']).toContain('bridge-url')
    expect(f['Signed']).toContain('bridge-key')
    expect(f['Which runs']).toBe('Only runs on protected servers')
    expect(f['Sends when a run']).toBe('failed or timed out, cancelled')
    expect(f['Made by']).toBe('Rina Halim')
    // What it sends (D4): the result and a link, nothing else.
    expect(JSON.parse($('aside.rail pre.payload')!.textContent!)).toEqual({ event: 'run.finished', result: 'failed', link: 'http://127.0.0.1/projects/1/runs/41' })
    expect($('aside.rail [aria-label="Edit Incident bridge"]')).not.toBeNull()
    expect($('aside.rail ul[aria-label="Last deliveries of Incident bridge"]')).not.toBeNull()
    expect(labelled('aside.rail')).toEqual(['Send a test'])
    expect(bar('aside.rail')).toEqual(['Send a test to Incident bridge', 'Pause Incident bridge', 'Edit Incident bridge', '|', 'Delete Incident bridge'])
    expect(Object.keys(summaries('aside.rail'))).toEqual(['What it sends', 'Where it sends', 'The message, for a failed run', 'Last deliveries'])
    expect(opened('aside.rail')).toEqual(['Last deliveries'])
  })

  test('pauses and deletes a webhook by its row buttons', async () => {
    let list = [hook(2)]
    const api = stub({
      ...page(() => ({ body: { webhooks: list } })),
      'PATCH /api/projects/1/webhooks/2': () => {
        list = [hook(2, { enabled: false })]
        return { body: list[0] }
      },
      'DELETE /api/projects/1/webhooks/2': () => {
        list = []
        return { status: 204 }
      },
    })
    await mount('/projects/1/settings/webhooks', api)
    await click($('button[aria-label="Pause Ops channel"]'))
    expect(text($('tbody tr'))).toContain('Paused')
    await click($('button[aria-label="Delete Ops channel"]'))
    expect(at.path).toBe('/projects/1/settings/webhooks/2/delete')
    expect(text($('dialog'))).toContain('It sends nothing more, and its last deliveries go with it. The secret slack-url stays under Credentials.')
    await click(byText('dialog button', 'Delete webhook'))
    expect(text(card())).toContain('No webhooks yet.')
  })

  test('edits a webhook in its dialog, sending only what changed, from the row and the panel', async () => {
    const api = stub({
      ...page({ body: { webhooks: [hook(2)] } }),
      'PATCH /api/projects/1/webhooks/2': (b) => ({ body: hook(2, b as Partial<ProjectWebhook>) }),
    })
    await mount('/projects/1/settings/webhooks/2/edit', api)
    expect(text($('dialog h2'))).toBe('Edit Ops channel')
    expect(($('#wh-url') as HTMLSelectElement).value).toBe('9')
    await click($('#wh-s'))
    await click($('#wh-p'))
    await submit('dialog form')
    expect(api.calls.find((c) => c.method === 'PATCH')?.body).toEqual({ on_succeeded: true, protected_only: true })
    expect(at.path).toBe('/projects/1/settings/webhooks/2')
    expect(text($('tbody tr'))).toContain('Failed, Cancelled, Succeeded')
    await click($('button[aria-label="Edit Ops channel"]'))
    expect(at.path).toBe('/projects/1/settings/webhooks/2/edit')
    await click(byText('dialog button', 'Cancel'))
    expect(at.path).toBe('/projects/1/settings/webhooks/2')
  })

  test('shows a refused address under the field', async () => {
    const api = stub({
      ...page({ body: { webhooks: [] } }),
      'POST /api/projects/1/webhooks': apiError(422, 'validation_error', 'The address points at this machine, so mangest will not send to it.', { field: 'url_credential_id' }),
    })
    await mount('/projects/1/settings/webhooks/new', api)
    await setValue('#wh-name', 'Local')
    await setValue('#wh-url', '9')
    await submit('dialog form')
    expect(text($('#wh-url-e'))).toBe('The address points at this machine, so mangest will not send to it.')
  })

  test('counts the webhooks on the tab', async () => {
    await mount('/projects/1/settings/webhooks', stub(page({ body: { webhooks: [hook(2), hook(3, { name: 'Bridge' })] } })))
    expect(text(byText('[role="tab"]', 'Webhooks2') ?? $('[role="tab"][aria-selected="true"]'))).toBe('Webhooks2')
  })
})
