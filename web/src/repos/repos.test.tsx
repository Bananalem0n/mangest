// The Repositories pages against a stubbed API:
// repositories with tags, sync and the task-files switch, and one
// repository's playbooks with descriptions, tags, their task, "Make a task"
// and the custom run.

import { describe, expect, test } from 'bun:test'
import type { PlaybookNote } from '../api/types.ts'
import { at as time } from '../app/time.ts'
import { domForThisFile, $, $$, at, byText, click, mount, setValue, stub, submit, task, text, type Answer } from '../test/harness.tsx'

domForThisFile()

const repo = (id: number, name: string, more = {}) => ({
  id,
  name,
  url: `/srv/${name}`,
  branch: 'main',
  commit: 'abcdef0123456789',
  synced_at: '2026-12-08T01:00:00Z',
  sync_status: 'synced',
  sync_error: '',
  task_files: false,
  auto_tasks: true,
  ...more,
})
const note: PlaybookNote = {
  repository_id: 1,
  playbook: 'playbooks/reboot.yml',
  description: 'Ask Lucia first.',
  tags: [{ key: 'risk', value: 'high' }],
  updated_by_user_id: 1,
  updated_by: 'Rina Halim',
  updated_at: '2026-12-08T01:00:00Z',
}

function reposApi(role: 'admin' | 'operator' | 'viewer', extra: Record<string, Answer> = {}) {
  return stub({
    'GET /api/projects/1': { body: { id: 1, slug: 'p', name: 'Platform', description: '', admins_manage_groups: false, role, created_at: '' } },
    'GET /api/projects/1/repositories': { body: { repositories: [repo(1, 'ops-playbooks'), repo(2, 'web-platform')] } },
    'GET /api/projects/1/tags': { body: { tags: [{ kind: 'repository', id: 2, playbook: '', key: 'owner', value: 'web' }] } },
    'GET /api/projects/1/repositories/1/scan': {
      body: {
        commit: 'abcdef0123456789',
        playbooks: [
          { path: 'playbooks/patch.yml', plays: [{ name: 'Patch servers', hosts: 'all' }] },
          { path: 'playbooks/reboot.yml', plays: [{ name: 'Restart one at a time', hosts: 'web' }] },
          { path: 'site.yml', plays: [{ name: 'playbooks/patch.yml', hosts: '' }] },
        ],
      },
    },
    'GET /api/projects/1/repositories/1/playbook-notes': { body: { playbook_notes: [note] } },
    'GET /api/projects/1/tasks': { body: { tasks: [task(1, 'Patch servers', { playbook: 'playbooks/patch.yml' })] } },
    ...extra,
  })
}
const sent = (api: ReturnType<typeof stub>, method: string) => api.calls.filter((c) => c.method === method)

describe('the repositories', () => {
  test('are listed with their tags and narrowed by a tag', async () => {
    await mount('/projects/1/repositories', reposApi('admin'))
    expect($$('tbody .name-link').map(text)).toEqual(['ops-playbooks', 'web-platform'])
    expect(text($('tbody tr[data-repo="2"] .tag'))).toBe('owner: web')
    await setValue('#repo-tag', 'owner:web')
    expect($$('tbody .name-link').map(text)).toEqual(['web-platform'])
  })

  test('tag filter', async () => {
    const extTags = [
      { kind: 'repository', id: 1, playbook: '', key: 'canary', value: '' },
      { kind: 'repository', id: 2, playbook: '', key: 'owner', value: 'web' },
    ]
    const allRepos = [repo(1, 'ops-playbooks'), repo(2, 'web-platform')]
    const api = reposApi('admin', {
      'GET /api/projects/1/tags': { body: { tags: extTags } },
      'GET /api/projects/1/repositories': (_b, url) => {
        const tg = url.searchParams.get('tag')
        if (tg === 'missing') return { body: { repositories: [] } }
        return { body: { repositories: allRepos } }
      },
    })
    await mount('/projects/1/repositories', api)

    await setValue('#repo-tag', 'owner')
    expect($$('tbody .name-link').map(text)).toEqual(['web-platform'])
    expect(at.search).toBe('?tag=owner')
    expect(api.calls.some((c) => c.path === '/api/projects/1/repositories?tag=owner')).toBe(true)

    await setValue('#repo-tag', 'owner:web')
    expect($$('tbody .name-link').map(text)).toEqual(['web-platform'])
    expect(at.search).toBe('?tag=owner%3Aweb')

    await setValue('#repo-tag', 'canary:')
    expect($$('tbody .name-link').map(text)).toEqual(['ops-playbooks'])
    expect(at.search).toBe('?tag=canary%3A')

    await mount('/projects/1/repositories?tag=missing', api)
    expect(text($('.empty'))).toBe('No repository matches these filters.')
  })

  test('connect a repository', async () => {
    const api = reposApi('admin', {
      'POST /api/projects/1/repositories': { status: 201, body: repo(3, 'new-pack') },
      'GET /api/projects/1/repositories/3/scan': { body: { commit: 'abcdef0123456789', playbooks: [] } },
      'GET /api/projects/1/repositories/3/playbook-notes': { body: { playbook_notes: [] } },
      'GET /api/projects/1/tasks': { body: { tasks: [] } },
      'DELETE /api/projects/1/repositories/1': { status: 204 },
    })
    await mount('/projects/1/repositories/new', api)
    // Before anything is connected, the page says plainly what trusting a repository means.
    const trust = text($('#cr-trust'))
    expect(trust).toContain('as mangest’s own user on this machine, with no sandbox')
    expect(trust).toContain('Whoever can push to it can read every credential mangest holds')
    expect(trust).not.toMatch(/isolated|sandboxed|safe to/i)
    await setValue('#cr-name', 'new-pack')
    await setValue('#cr-url', 'https://example.test/team/new-pack.git')
    await setValue('#cr-branch', 'main')
    await submit('#connect-repo-form')
    expect(api.calls.find((c) => c.method === 'POST' && c.path === '/api/projects/1/repositories')?.body).toEqual({
      name: 'new-pack',
      url: 'https://example.test/team/new-pack.git',
      branch: 'main',
      auto_tasks: true,
    })
    expect(at.path).toBe('/projects/1/repositories/3')
  })
})

const bar = () => $$('.rail .abar > *').map((e) => (e.classList.contains('sep') ? '|' : e.getAttribute('aria-label') ?? text(e)))
const summaries = () => Object.fromEntries($$('.rail .fold-btn').map((b) => [text(b.querySelector('.fold-t')), text(b.querySelector('.fold-s'))]))
const opened = () => $$('.rail .fold-btn').filter((b) => b.getAttribute('aria-expanded') === 'true').map((b) => text(b.querySelector('.fold-t')))

describe('the repository panel', () => {
  test('has Playbooks, then sync and settings, with Disconnect last and apart', async () => {
    await mount('/projects/1/repositories', reposApi('admin'))
    expect(text($('.rail .ph h2'))).toBe('ops-playbooks')
    expect($$('.rail .pnl .btn').map(text)).toEqual(['Playbooks'])
    expect(bar()).toEqual(['Playbooks', 'Sync ops-playbooks now', 'Settings of ops-playbooks', '|', 'Disconnect ops-playbooks'])
  })

  test('folds Source, Tasks from it and Tags, each with a summary', async () => {
    await mount('/projects/1/repositories', reposApi('admin'))
    expect(summaries()).toEqual({
      Source: `Branch main; commit abcdef01, synced ${time('2026-12-08T01:00:00Z')}; no sign-in credential`,
      'Tasks from it': 'A task per playbook: made on its own; task files: not read',
      Tags: 'No tags',
    })
    expect(opened()).toEqual([])
    expect(text($('.rail .ph-line'))).toBe(`Synced ${time('2026-12-08T01:00:00Z')}, commit abcdef01.`)
  })

  test('a failed sync is the state, opens Source, and Sync again is the fix', async () => {
    const api = reposApi('operator', {
      'GET /api/projects/1/repositories': { body: { repositories: [repo(1, 'ops-playbooks', { sync_status: 'sync_failed', sync_error: 'The branch main is not on the git server any more.' })] } },
    })
    await mount('/projects/1/repositories', api)
    expect(text($('.rail .ph .state.negative'))).toBe('Sync failed')
    expect(text($('.rail .ph-line'))).toBe(`Runs use commit abcdef01 from ${time('2026-12-08T01:00:00Z')} until a sync works.`)
    expect(text($('.rail .needs.negative p'))).toBe('The branch main is not on the git server any more. Then sync again.')
    expect($$('.rail .pnl .btn').map(text)).toEqual(['Sync again'])
    expect(opened()).toEqual(['Source'])
  })

  test('sync for an operator', async () => {
    const api = reposApi('operator', {
      'POST /api/projects/1/repositories/1/sync': { body: repo(1, 'ops-playbooks', { commit: '1234567890abcdef' }) },
    })
    await mount('/projects/1/repositories', api)
    expect(bar()).toEqual(['Playbooks', 'Sync ops-playbooks now'])
    await click($('.rail [aria-label="Sync ops-playbooks now"]'))
    expect(sent(api, 'POST')[0].path).toBe('/api/projects/1/repositories/1/sync')
    expect(text($('#toast'))).toContain('12345678')
  })

  test('show a viewer no sync, no settings and no tag editor', async () => {
    await mount('/projects/1/repositories', reposApi('viewer'), 'viewer')
    expect(bar()).toEqual(['Playbooks'])
    expect($('.rail .fold[aria-label="Tags"] .fold-h > .pib')).toBeNull()
    expect(byText('a', 'Connect repository')).toBeNull()
  })

  test('disconnect with confirmation', async () => {
    const api = reposApi('admin', { 'DELETE /api/projects/1/repositories/1': { status: 204 } })
    await mount('/projects/1/repositories', api)
    await click($('.rail [aria-label="Disconnect ops-playbooks"]'))
    await click(byText('dialog button', 'Disconnect'))
    expect(api.calls.some((c) => c.method === 'DELETE' && c.path === '/api/projects/1/repositories/1')).toBe(true)
  })
})

describe('the repository settings', () => {
  test('leave the panel for a dialog at its own address, and close on Cancel', async () => {
    await mount('/projects/1/repositories', reposApi('admin'))
    expect($('.rail input, .rail select')).toBeNull()
    await click($('.rail [aria-label="Settings of ops-playbooks"]'))
    expect(at.path).toBe('/projects/1/repositories/1/settings')
    expect(text($('dialog h2'))).toBe('Settings of ops-playbooks')
    await click(byText('dialog button', 'Cancel'))
    expect(at.path).toBe('/projects/1/repositories')
    expect($('dialog')).toBeNull()
  })

  test('switch task files on and a task per playbook off, sending only what changed', async () => {
    let now = repo(1, 'ops-playbooks')
    const api = reposApi('admin', {
      'PATCH /api/projects/1/repositories/1': (b) => {
        now = { ...now, ...(b as object) }
        return { body: { ...now, tasks_made: [] } }
      },
    })
    await mount('/projects/1/repositories/1/settings', api)
    expect(($('#task-files') as HTMLInputElement).checked).toBe(false)
    expect(($('#auto-tasks') as HTMLInputElement).checked).toBe(true)
    await click($('#task-files'))
    await click($('#auto-tasks'))
    await click(byText('dialog button', 'Save settings'))
    expect(sent(api, 'PATCH').map((c) => c.body)).toEqual([{ auto_tasks: false }, { task_files: true }])
    expect($('dialog')).toBeNull()
    expect(summaries()['Tasks from it']).toBe('A task per playbook: made by hand; task files: read from .mangest/tasks/')
  })

  test('is not opened for an operator', async () => {
    await mount('/projects/1/repositories/1/settings', reposApi('operator'), 'operator')
    expect($('dialog')).toBeNull()
  })
})

describe('a repository’s playbooks', () => {
  test('show what people wrote, the task, Make a task and the custom run', async () => {
    await mount('/projects/1/repositories/1', reposApi('admin'))
    const reboot = $('li[data-playbook="playbooks/reboot.yml"]')!
    expect(text(reboot)).toContain('Ask Lucia first.')
    expect(text(reboot.querySelector('.tag'))).toBe('risk: high')
    expect(byText('li[data-playbook="playbooks/patch.yml"] a', 'Task: Patch servers')!.getAttribute('href')).toBe('/projects/1/tasks/1')
    expect(byText('li[data-playbook="playbooks/reboot.yml"] a', 'Make a task')!.getAttribute('href')).toBe(
      '/projects/1/tasks/new?repository=1&playbook=playbooks%2Freboot.yml',
    )
    expect(byText('li[data-playbook="playbooks/reboot.yml"] a', 'Custom run')!.getAttribute('href')).toBe(
      '/projects/1/repositories/1/run?playbook=playbooks%2Freboot.yml',
    )
    expect($('li[data-playbook="site.yml"] .qops a')).toBeNull()
  })

  test('take a description and tags, and send them whole', async () => {
    const api = reposApi('admin', {
      'PUT /api/projects/1/repositories/1/playbook-notes': (b) => ({ body: { ...note, ...(b as object), playbook: 'playbooks/patch.yml' } }),
    })
    await mount('/projects/1/repositories/1', api)
    await click(byText('li[data-playbook="playbooks/patch.yml"] button', 'Add notes'))
    await setValue('#pn-desc', 'Monthly, staging first.')
    await setValue('#pn-tags', 'mangest: x')
    await submit('.note-form')
    expect(text($('.note-form .problem'))).toContain('kept for mangest')
    await setValue('#pn-tags', 'Kind: patching')
    await submit('.note-form')
    expect(sent(api, 'PUT')[0].body).toEqual({ playbook: 'playbooks/patch.yml', description: 'Monthly, staging first.', tags: [{ key: 'kind', value: 'patching' }] })
    expect(text($('li[data-playbook="playbooks/patch.yml"]'))).toContain('Monthly, staging first.')
  })

  test('narrow to a tag', async () => {
    await mount('/projects/1/repositories/1', reposApi('admin'))
    await setValue('#pb-tag', 'risk: high')
    expect($$('li[data-playbook]').map((e) => e.getAttribute('data-playbook'))).toEqual(['playbooks/reboot.yml'])
  })

  test('give an operator the custom run but not Make a task or Describe', async () => {
    await mount('/projects/1/repositories/1', reposApi('operator'), 'operator')
    expect(byText('li[data-playbook="playbooks/reboot.yml"] a', 'Custom run')).not.toBeNull()
    expect(byText('a', 'Make a task')).toBeNull()
    expect(byText('button', 'Add notes')).toBeNull()
    expect(at.path).toBe('/projects/1/repositories/1')
  })
})
