// The Tasks pages against a stubbed API: the list with tags, the
// panel, a task's History with restore, editing with versions, a file task,
// a new task, and what a viewer sees.

import { describe, expect, test } from 'bun:test'
import { act } from 'react'
import type { Role, TaskVersion } from '../api/types.ts'
import { domForThisFile, $, $$, apiError, at, bar, byText, click, facts, labelled, mount, opened, project, rowNames, setValue, stub, submit, summaries, task, text, type Answer } from '../test/harness.tsx'

domForThisFile()

const { parseTags } = await import('./words.ts')

// ---------- data ----------

function version(v: number, more: Partial<TaskVersion> = {}): TaskVersion {
  return { version: v, note: '', source_commit: '', saved_by_user_id: 1, saved_by: 'Rina Halim', saved_at: '2026-12-0' + v + 'T02:00:00Z', ...more }
}

const patch = task(1, 'Patch servers', {
  version: 3,
  fields: [{ variable: 'reboot', label: 'Restart if needed', kind: 'yes_no', default: false, choices: [], help: '', required: false }],
})
const fetch = task(2, 'Fetch a file', { changes_servers: false, playbook_hosts: ['web'] })
const agent = task(3, 'Install the agent', {
  origin: 'file',
  source_path: '.mangest/tasks/agent.yml',
  source_error: 'line 9: unknown key “timout”.',
  version: 2,
  repository_id: 2,
})
const tasks = [patch, fetch, agent]

const tags = [
  { kind: 'task', id: 1, playbook: '', key: 'risk', value: 'high' },
  { kind: 'task', id: 1, playbook: '', key: 'team', value: 'ops' },
  { kind: 'task', id: 2, playbook: '', key: 'team', value: 'web' },
]

function tasksApi(role: Role, extra: Record<string, Answer> = {}) {
  return stub({
    'GET /api/projects/1': { body: project(role) },
    'GET /api/projects/1/tasks': { body: { tasks } },
    'GET /api/projects/1/repositories': { body: { repositories: [{ id: 1, name: 'ops-playbooks' }, { id: 2, name: 'monitoring' }] } },
    'GET /api/projects/1/tags': { body: { tags } },
    'GET /api/projects/1/runs': { body: { runs: [] } },
    'GET /api/projects/1/tasks/1': { body: patch },
    'GET /api/projects/1/tasks/3': { body: agent },
    'GET /api/projects/1/tasks/1/versions': { body: { versions: [version(3, { note: 'Restored version 1' }), version(2, { note: 'Longer time limit' }), version(1)] } },
    'GET /api/projects/1/tasks/1/versions/3': { body: { ...version(3), definition: patch, changes: {} } },
    'GET /api/projects/1/tasks/1/versions/2': {
      body: { ...version(2, { note: 'Longer time limit' }), definition: { ...patch, timeout_seconds: 3600 }, changes: { timeout_seconds: [1800, 3600] } },
    },
    'GET /api/projects/1/tasks/3/versions': { body: { versions: [version(2, { saved_by: 'mangest', saved_by_user_id: null, source_commit: 'abcdef0123456789' }), version(1)] } },
    'GET /api/projects/1/tasks/3/versions/2': {
      body: { ...version(2, { saved_by: 'mangest', source_commit: 'abcdef0123456789' }), definition: agent, changes: { summary: ['old', 'new'] } },
    },
    ...extra,
  })
}

// ---------- tests ----------

describe('the task list', () => {
  test('shows the favorite before the task and tags without a file badge or description', async () => {
    await mount('/projects/1/tasks', tasksApi('admin', {
      'GET /api/projects/1/favorites': { body: { favorites: [] } },
    }))
    expect(rowNames()).toEqual(['Patch servers', 'Fetch a file', 'Install the agent'])
    const first = $('tbody tr[data-task="1"]')!
    expect($$('tbody tr[data-task="1"] .tag').map(text)).toEqual(['risk: high', 'team: ops'])
    expect(first.closest('.task-group')!.querySelector('.task-group-h')!.textContent).toBe('ops-playbooks 2')
    expect($$('.task-group-h').map(text)).toEqual(['ops-playbooks 2', 'monitoring 1'])
    expect(text($('tbody tr[data-task="3"]'))).toContain('Install the agent')
    expect(text($('tbody tr[data-task="3"]'))).not.toContain('file')
    expect(first.firstElementChild?.querySelector('.star')).toBeTruthy()
    expect(first.querySelector('.name-link')?.nextElementSibling?.className).toBe('tags')
    expect(text(first)).not.toContain(patch.summary)
  })

  test('distinguishes legacy history, no runs and the relative start of a recorded run', async () => {
    const started_at = new Date(Date.now() - 7 * 60000).toISOString()
    const list = [patch, { ...fetch, last_run: null }, { ...agent, last_run: { status: 'timed_out', started_at } }]
    await mount('/projects/1/tasks', tasksApi('admin', {
      'GET /api/projects/1/tasks': { body: { tasks: list } },
    }))
    expect($$('tbody .last-run').map(text)).toEqual(['Unavailable', 'Never run', 'Timed out, 7 min ago'])
  })

  test('keeps the full description and guidance searchable and in the sidebar only', async () => {
    const summary = 'Collect the reports. '.repeat(12) + 'Include the final manifest.'
    const guidance = 'Check available space first.'
    await mount('/projects/1/tasks', tasksApi('admin', {
      'GET /api/projects/1/tasks': { body: { tasks: [patch, { ...fetch, summary, guidance }] } },
    }))
    await setValue('input[type="search"]', 'final manifest')
    expect(rowNames()).toEqual([fetch.name])
    expect(text($('.rail .ph-line'))).toContain(summary)
    expect(text($('.rail .ph-line'))).toContain(guidance)
    expect(text($('tbody'))).not.toContain('manifest')
    await setValue('input[type="search"]', 'available space')
    expect(rowNames()).toEqual([fetch.name])
  })

  test('Enter and Space select rows without starting a run; folded rows lose sidebar actions', async () => {
    localStorage.clear()
    const api = tasksApi('admin')
    await mount('/projects/1/tasks', api)
    for (const [key, t] of [['Enter', agent], [' ', fetch]] as const) {
      const row = $(`tr[data-task="${t.id}"]`) as HTMLElement
      row.focus()
      await act(async () => {
        row.dispatchEvent(new window.KeyboardEvent('keydown', { key, bubbles: true, cancelable: true }))
      })
      expect(text($('.rail h2'))).toBe(t.name)
      expect(row.getAttribute('aria-current')).toBe('true')
    }
    expect(api.calls.some((c) => c.method === 'POST')).toBe(false)
    await click($('[data-group-key="repo-1"] .fold'))
    expect(text($('.rail h2'))).toBe(agent.name)
    expect($('.rail [aria-label="Run Fetch a file"]')).toBeNull()
    await click(byText('button', 'Collapse all'))
    expect($('.rail h2')).toBeNull()
    expect($('.rail a, .rail button, tr[aria-current]')).toBeNull()
    await click(byText('button', 'Expand all'))
    expect(text($('.rail h2'))).toBe(fetch.name)
  })

  test('narrows to a tag, and the search finds a tag too', async () => {
    await mount('/projects/1/tasks', tasksApi('admin'))
    await setValue('#task-tag', 'team:web')
    expect(rowNames()).toEqual(['Fetch a file'])
    expect(text($('.meta'))).toBe('1 of 3')
    await setValue('#task-tag', '')
    await setValue('input[type="search"]', 'risk: high')
    expect(rowNames()).toEqual(['Patch servers'])
  })

  test('tag filter', async () => {
    const extTags = [
      ...tags,
      { kind: 'task', id: 3, playbook: '', key: 'canary', value: '' },
    ]
    const api = tasksApi('admin', {
      'GET /api/projects/1/tags': { body: { tags: extTags } },
      'GET /api/projects/1/tasks': (_b, url) => {
        const tg = url.searchParams.get('tag')
        if (tg === 'missing') return { body: { tasks: [] } }
        return { body: { tasks } }
      },
    })
    await mount('/projects/1/tasks', api)

    // Key-only form: matches team:ops and team:web.
    await setValue('#task-tag', 'team')
    expect(rowNames()).toEqual(['Patch servers', 'Fetch a file'])
    expect(at.search).toBe('?tag=team')
    expect(api.calls.some((c) => c.path === '/api/projects/1/tasks?tag=team')).toBe(true)

    // Key:value form.
    await setValue('#task-tag', 'team:ops')
    expect(rowNames()).toEqual(['Patch servers'])
    expect(at.search).toBe('?tag=team%3Aops')

    // Empty-value form (canary:).
    await setValue('#task-tag', 'canary:')
    expect(rowNames()).toEqual(['Install the agent'])
    expect(at.search).toBe('?tag=canary%3A')

    // Unmatched URL tag filter shows empty-filter message instead of "No tasks yet".
    await mount('/projects/1/tasks?tag=missing', api)
    expect(text($('.empty'))).toBe('No task matches these filters.')
  })

  test('keeps arbitrary tags, untagged tasks, playbook search, and row actions', async () => {
    const extTags = [...tags, { kind: 'task', id: 3, playbook: '', key: 'owner', value: 'security' }]
    await mount('/projects/1/tasks', tasksApi('admin', {
      'GET /api/projects/1/tags': { body: { tags: extTags } },
    }))
    await setValue('#task-tag', 'owner:security')
    expect(rowNames()).toEqual(['Install the agent'])
    await setValue('#task-tag', '')
    await setValue('input[type="search"]', agent.playbook)
    expect(rowNames()).toEqual(['Install the agent'])
    await setValue('input[type="search"]', 'Patch servers')
    expect(rowNames()).toEqual(['Patch servers'])
    await setValue('input[type="search"]', '')
    expect(rowNames()).toEqual(['Patch servers', 'Fetch a file', 'Install the agent'])
    expect($('tbody tr[data-task="1"] [aria-label="Run Patch servers"]')).not.toBeNull()
  })

  test('keeps the panel on the first row, then on the row picked', async () => {
    await mount('/projects/1/tasks', tasksApi('admin'))
    expect(text($('.rail .ph h2'))).toBe('Patch servers')
    await click($('tbody tr[data-task="2"]'))
    expect(text($('.rail .ph h2'))).toBe('Fetch a file')
    expect(text($('.rail'))).toContain(fetch.summary)
    expect(facts()['Changes the server']).toBe('No, it only reads')
    expect(facts()['Runs on']).toBe('the web group')
    await click($('tbody tr[data-task="3"]'))
    expect(text($('.rail .needs.negative'))).toContain('line 9')
    expect(facts()['Kept in']).toContain('.mangest/tasks/agent.yml')
  })

  test('does not offer Run for archived, missing or unauthorized tasks in rows or details', async () => {
    const list = [{ ...patch, archived_at: patch.updated_at }, { ...fetch, playbook_status: 'missing' }, { ...agent, may_run: false }]
    await mount('/projects/1/tasks', tasksApi('admin', {
      'GET /api/projects/1/tasks': { body: { tasks: list } },
    }))
    expect(rowNames()).toHaveLength(3)
    for (const row of $$('tr[data-task]')) {
      await click(row)
      expect(bar()).not.toContain('Run')
      expect($('tbody [aria-label^="Run "]')).toBeNull()
    }
  })

  test('shows a viewer no New task, no Edit and no tag editor', async () => {
    await mount('/projects/1/tasks', tasksApi('viewer'), 'viewer')
    expect(byText('a', 'New task')).toBeNull()
    expect($('tbody [aria-label^="Run "]')).toBeNull()
    expect($('.rail [aria-label="Edit Patch servers"]')).toBeNull()
    expect($('.rail [aria-label^="Edit the tags"]')).toBeNull()
    expect($('[aria-label="Edit Patch servers"]')).toBeNull()
  })
})

describe('favorites', () => {
  const saved = (body: unknown) => ({
    body: { favorites: (body as { task_ids: number[] }).task_ids.map((id, i) => ({ task_id: id, name: tasks.find((t) => t.id === id)!.name, changes_servers: true, position: i })) },
  })

  test('a viewer stars a row: the whole list is sent with this task added, and no run starts', async () => {
    const api = tasksApi('viewer', {
      'GET /api/projects/1/favorites': { body: { favorites: [{ task_id: 2, name: 'Fetch a file', changes_servers: false, position: 0 }] } },
      'PUT /api/projects/1/favorites': saved,
    })
    await mount('/projects/1/tasks', api, 'viewer')
    const star = $('tbody tr[data-task="1"] [aria-label="Favorite Patch servers"]')!
    expect(star.tagName).toBe('BUTTON')
    expect(star.getAttribute('aria-pressed')).toBe('false')
    expect($('tbody tr[data-task="2"] [aria-label="Favorite Fetch a file"]')!.getAttribute('aria-pressed')).toBe('true')
    await click(star)
    expect(api.calls.filter((c) => c.method === 'PUT').map((c) => c.body)).toEqual([{ task_ids: [2, 1] }])
    expect($('tbody tr[data-task="1"] [aria-label="Favorite Patch servers"]')!.getAttribute('aria-pressed')).toBe('true')
    expect(api.calls.some((c) => c.method === 'POST')).toBe(false)
  })

  test('the task page header unstars it, keeping the rest in order', async () => {
    const api = tasksApi('admin', {
      'GET /api/projects/1/favorites': {
        body: { favorites: [{ task_id: 3, name: 'Install the agent', changes_servers: true, position: 0 }, { task_id: 1, name: 'Patch servers', changes_servers: true, position: 1 }, { task_id: 2, name: 'Fetch a file', changes_servers: false, position: 2 }] },
      },
      'PUT /api/projects/1/favorites': saved,
    })
    await mount('/projects/1/tasks/1', api)
    const star = $('.title-row [aria-label="Favorite Patch servers"]')!
    expect(star.getAttribute('aria-pressed')).toBe('true')
    await click(star)
    expect(api.calls.find((c) => c.method === 'PUT')!.body).toEqual({ task_ids: [3, 2] })
    expect($('.title-row [aria-label="Favorite Patch servers"]')!.getAttribute('aria-pressed')).toBe('false')
  })
})

describe('tags', () => {
  test('are read as key: value, lower-cased, and refused by the rules before any call', () => {
    expect(parseTags('Team: web, canary')).toEqual({ tags: [{ key: 'team', value: 'web' }, { key: 'canary', value: '' }] })
    expect('error' in parseTags('mangest: x')).toBe(true)
    expect('error' in parseTags('team: a, team: b')).toBe(true)
    expect('error' in parseTags('my team: a')).toBe(true)
  })

  test('are sent as the whole new list, and the API’s refusal is shown', async () => {
    let n = 0
    const api = tasksApi('admin', {
      'PUT /api/projects/1/tasks/1/tags': (body) =>
        ++n === 1 ? apiError(422, 'validation_error', 'A value is up to 128 characters.', { field: 'tags.0.value' }) : { body },
    })
    await mount('/projects/1/tasks', api)
    await click($('.rail [aria-label="Edit the tags of Patch servers"]'))
    await setValue('#tag-in', 'mangest: no')
    await submit('.tagform')
    expect(text($('#tag-in-e'))).toContain('kept for mangest')
    expect(api.calls.some((c) => c.method === 'PUT')).toBe(false)
    await setValue('#tag-in', 'risk: low, Owner: Rina Halim')
    await submit('.tagform')
    expect(text($('#tag-in-e'))).toBe('A value is up to 128 characters.')
    await submit('.tagform')
    const put = api.calls.filter((c) => c.method === 'PUT')
    expect(put[1].body).toEqual({ tags: [{ key: 'risk', value: 'low' }, { key: 'owner', value: 'Rina Halim' }] })
    expect($$('.rail .tag').map(text)).toEqual(['risk: low', 'owner: Rina Halim'])
    expect($$('tbody tr[data-task="1"] .tag').map(text)).toEqual(['risk: low', 'owner: Rina Halim'])
  })
})

describe('a task’s history', () => {
  test('lists the versions newest first, with notes, and the one in use', async () => {
    await mount('/projects/1/tasks/1/history', tasksApi('admin'))
    expect($$('.vlist li .strong').map(text)).toEqual(['Version 3', 'Version 2', 'Version 1'])
    expect(text($('.vlist li'))).toContain('in use')
    expect(text($('.vlist li'))).toContain('Restored version 1')
    expect(byText('button', 'Restore this version')).toBeNull()
  })

  test('says what changed, and restores an old version as a new one', async () => {
    const api = tasksApi('admin', {
      'POST /api/projects/1/tasks/1/versions/2/restore': { body: { ...patch, version: 4, timeout_seconds: 3600 } },
      'GET /api/projects/1/tasks/1/versions/4': { body: { ...version(4, { note: 'Restored version 2' }), definition: patch, changes: { timeout_seconds: [1800, 3600] } } },
    })
    await mount('/projects/1/tasks/1/history/2', api)
    expect(text($('.diff'))).toBe('Stops after: 30 minutes 1 hour')
    expect(text($('del'))).toBe('30 minutes')
    await click(byText('button', 'Restore this version'))
    expect(api.calls.find((c) => c.method === 'POST')!.body).toEqual({ base_version: 3 })
    expect(at.path).toBe('/projects/1/tasks/1/history/4')
    expect(text($('#toast'))).toContain('Saved version 4, a copy of version 2')
  })

  test('of a file task names the commit and offers no restore', async () => {
    await mount('/projects/1/tasks/3/history/2', tasksApi('admin'))
    expect(text($('.vlist li'))).toContain('Read from commit abcdef01')
    expect(text($('section[aria-labelledby="vh-h"]'))).toContain('revert that commit in git')
    expect(byText('button', 'Restore this version')).toBeNull()
  })
})

describe('editing a task', () => {
  test('sends the version it started from and the form, keeping a number a number', async () => {
    const api = tasksApi('admin', { 'PATCH /api/projects/1/tasks/1': (body) => ({ body: { ...patch, ...(body as object), version: 4 } }) })
    await mount('/projects/1/tasks/1/edit', api)
    expect(text($('.sub'))).toContain('Saving makes version 4')
    await click(byText('button', 'Add a field'))
    const n = $$('.field-row').length
    await setValue(`.field-row:nth-of-type(${n}) input[aria-label$="sent to the playbook as"]`, 'lines')
    await setValue(`.field-row:nth-of-type(${n}) input[aria-label$="label"]`, 'Lines')
    await setValue(`.field-row:nth-of-type(${n}) select[aria-label$="kind"]`, 'number')
    await setValue(`.field-row:nth-of-type(${n}) input[aria-label$="usual value"]`, '500')
    await setValue('#te-note', 'Add lines')
    await submit('#task-form')
    const body = api.calls.find((c) => c.method === 'PATCH')!.body as Record<string, unknown>
    expect(body.base_version).toBe(3)
    expect(body.note).toBe('Add lines')
    expect((body.fields as unknown[])[1]).toEqual({ variable: 'lines', label: 'Lines', kind: 'number', default: 500, choices: [], help: '', required: false })
    expect(at.path).toBe('/projects/1/tasks/1')
    expect(text($('#toast'))).toContain('version 4')
  })

  test('says when someone else saved first, and saves nothing', async () => {
    const api = tasksApi('admin', {
      'PATCH /api/projects/1/tasks/1': apiError(409, 'task_changed', 'The task changed.', { version: 5 }),
    })
    await mount('/projects/1/tasks/1/edit', api)
    await submit('#task-form')
    expect(text($('.notice.bad'))).toContain('Someone saved version 5')
    expect(at.path).toBe('/projects/1/tasks/1/edit')
  })

  test('of a file task says where to change it, with no form', async () => {
    await mount('/projects/1/tasks/3/edit', tasksApi('admin'))
    expect($('#task-form')).toBeNull()
    expect(text($('.sub'))).toContain('.mangest/tasks/agent.yml')
  })

  test('is refused to a viewer', async () => {
    await mount('/projects/1/tasks/1/edit', tasksApi('viewer'), 'viewer')
    expect($('#task-form')).toBeNull()
    expect(text($('.empty'))).toContain('Only a project admin')
  })
})

describe('a new task', () => {
  test('starts from the playbook a repository page sent', async () => {
    const api = tasksApi('admin', {
      'GET /api/projects/1/repositories/2/scan': { body: { commit: 'abc', playbooks: [{ path: 'playbooks/a.yml', plays: [{ name: 'A', hosts: 'all' }] }, { path: 'playbooks/b.yml', plays: [{ name: 'B', hosts: 'all' }] }] } },
      'GET /api/projects/1/repositories/1/scan': { body: { commit: 'abc', playbooks: [] } },
    })
    await mount('/projects/1/tasks/new?repository=2&playbook=playbooks%2Fb.yml', api)
    expect(($('#nt-repo') as HTMLSelectElement).value).toBe('2')
    expect(($('#nt-pb') as HTMLSelectElement).value).toBe('playbooks/b.yml')
  })

  test('is made from a playbook of the scan and opens for editing', async () => {
    const api = tasksApi('admin', {
      'GET /api/projects/1/repositories/1/scan': {
        body: { commit: 'abc', playbooks: [{ path: 'site.yml', plays: [{ name: 'import', hosts: '' }] }, { path: 'playbooks/reboot.yml', plays: [{ name: 'Restart servers', hosts: 'all' }] }] },
      },
      'POST /api/projects/1/tasks': (body) => ({ status: 201, body: { ...task(9, 'Restart servers'), ...(body as object) } }),
      'GET /api/projects/1/tasks/9': { body: task(9, 'Restart servers') },
    })
    await mount('/projects/1/tasks/new', api)
    expect($$('#nt-pb option').map(text)).toEqual(['playbooks/reboot.yml'])
    await submit('#newtask-form')
    expect(api.calls.find((c) => c.method === 'POST')!.body).toEqual({ repository_id: 1, playbook: 'playbooks/reboot.yml', name: 'Restart servers', summary: '' })
    expect(at.path).toBe('/projects/1/tasks/9/edit')
  })
})

describe('a task’s page', () => {
  test('shows its facts, its tags and the file download', async () => {
    await mount('/projects/1/tasks/1', tasksApi('admin'))
    expect(text($('h1'))).toBe('Patch servers')
    expect(facts('aside')['Kept in']).toBe('mangest, version 3')
    expect(facts('aside')['Stops after']).toBe('30 minutes')
    expect($$('aside .tag').map(text)).toEqual(['risk: high', 'team: ops'])
    expect(text($('.asks'))).toContain('Restart if needed')
    expect($('.side [aria-label="Download Patch servers as a task file"]')!.getAttribute('href')).toBe('/api/projects/1/tasks/1/file')
    expect(byText('.side a', 'Run')!.getAttribute('href')).toBe('/projects/1/tasks/1/run')
    expect(bar('.title-row .side')).toEqual(['Run', 'Download Patch servers as a task file', 'Edit Patch servers', '|', 'Archive Patch servers'])
    expect(Object.keys(summaries('aside.facts'))).toEqual(['What it does', 'Where it is kept', 'Tags'])
    expect(opened('aside.facts')).toEqual([])
  })

  test('of a file task offers an app copy, which opens for editing', async () => {
    const api = tasksApi('admin', {
      'POST /api/projects/1/tasks/3/copy': { status: 201, body: task(10, 'Install the agent (copy)') },
      'GET /api/projects/1/tasks/10': { body: task(10, 'Install the agent (copy)') },
    })
    await mount('/projects/1/tasks/3', api)
    expect($('[aria-label="Archive Install the agent"]')).toBeNull()
    await click($('.side [aria-label="Make an editable copy of Install the agent"]'))
    expect(at.path).toBe('/projects/1/tasks/10/edit')
  })
})

describe('the groups by repository', () => {
  test('fold and open, and the folding is kept per project', async () => {
    localStorage.clear()
    await mount('/projects/1/tasks', tasksApi('admin'))
    await click($('[data-group-key="repo-1"] .fold'))
    expect($('[data-group-key="repo-1"] .fold')!.getAttribute('aria-expanded')).toBe('false')
    expect(($('[data-group-key="repo-1"] > div') as HTMLElement).hidden).toBe(true)
    expect(($('[data-group-key="repo-2"] > div') as HTMLElement).hidden).toBe(false)
    expect(JSON.parse(localStorage.getItem('mangest.folded.tasks.1') ?? '[]')).toEqual(['repo-1'])
    await click(byText('button', 'Collapse all'))
    expect(byText('button', 'Expand all')).not.toBeNull()
    localStorage.clear()
  })
})

describe('the task panel', () => {
  test('has Run, then runs, open and edit, and four folded groups', async () => {
    await mount('/projects/1/tasks', tasksApi('admin'))
    expect(labelled()).toEqual(['Run'])
    expect(bar()).toEqual(['Run', 'Runs of Patch servers', 'Open Patch servers', 'Edit Patch servers'])
    expect(Object.keys(summaries())).toEqual(['What it does', 'Where it is kept', 'Tags', 'Last runs'])
    expect(summaries()['What it does']).toStartWith('Runs on ')
    expect(opened()).toEqual([])
  })

  test('a viewer has only the looks', async () => {
    await mount('/projects/1/tasks', tasksApi('viewer'), 'viewer')
    expect(bar()).toEqual(['Runs of Patch servers', 'Open Patch servers'])
  })
})
