// The Access and Groups pages against a stubbed API: people and
// their roles, groups with a role in the project, the owner's switch, a
// project's own groups, who can run a task, and the Groups page.

import { describe, expect, test } from 'bun:test'
import type { Group, ProjectAccess, User } from '../api/types.ts'
import { domForThisFile, $, $$, at, bar, byText, click, mount, setValue, stub, submit, summaries, task, text, type Answer } from '../test/harness.tsx'

domForThisFile()

const user = (id: number, name: string, owner = false): User => ({ id, email: `${name.split(' ')[0].toLowerCase()}@example.test`, display_name: name, is_owner: owner, disabled: false, created_at: '' })
const rina = user(1, 'Rina Halim', true)
const bayu = user(2, 'Bayu Santoso')
const dewi = user(3, 'Dewi Lestari')
const mei = user(4, 'Mei Tan')

const group = (id: number, name: string, project_id: number | null, member_count: number): Group => ({ id, project_id, slug: name.toLowerCase().replace(/\W+/g, '-'), name, description: '', member_count, created_at: '' })
const techs = group(1, 'Field technicians', null, 1)
const siteA = group(2, 'Site A crew', 1, 0)
const auditors = group(3, 'Auditors', null, 0)
const otherOwn = group(4, 'Warehouse crew', 2, 0)

const access: ProjectAccess = {
  people: [
    { user: rina, role: 'admin', own_role: 'admin', groups: [] },
    { user: bayu, role: 'operator', own_role: 'operator', groups: [] },
    { user: dewi, role: 'viewer', own_role: null, groups: [{ id: 1, name: 'Field technicians', role: 'viewer' }] },
  ],
  groups: [
    { ...techs, role: 'viewer' },
    { ...siteA, role: 'viewer' },
  ],
}

const edge = task(1, 'Update the edge settings', { groups: [{ id: 1, name: 'Field technicians' }] })
const kept = task(2, 'Back up a database', { run_access: 'groups', groups: [] })

function accessApi(role: 'admin' | 'operator' | 'viewer', manage: boolean, extra: Record<string, Answer> = {}) {
  return stub({
    'GET /api/projects/1': { body: { id: 1, slug: 'p', name: 'Field sites', description: '', admins_manage_groups: manage, role, created_at: '' } },
    'GET /api/projects/1/access': { body: access },
    'GET /api/projects/1/tasks': { body: { tasks: [edge, kept] } },
    'GET /api/users': { body: { users: [rina, bayu, dewi, mei] } },
    'GET /api/groups': { body: { groups: [techs, siteA, auditors, otherOwn] } },
    'GET /api/groups/1': { body: { ...techs, members: [dewi] } },
    'GET /api/groups/2': { body: { ...siteA, members: [] } },
    'GET /api/groups/3': { body: { ...auditors, members: [] } },
    ...extra,
  })
}

const put = (api: ReturnType<typeof stub>, method = 'PUT') => api.calls.filter((c) => c.method === method)

describe('the People tab', () => {
  test('lists each person with the role that counts and where it comes from', async () => {
    await mount('/projects/1/members', accessApi('admin', false))
    const rows = $$('tbody tr').map(text)
    expect(rows[1]).toContain('operator')
    expect(rows[2]).toContain('Field technicians')
    expect(text($('h1'))).toBe('Access')
  })

  test('says what each person can run, by the contract’s rule', async () => {
    await mount('/projects/1/members', accessApi('admin', false))
    await click($('tbody tr[data-person="2"]'))
    expect($$('.rail .fold[aria-label="Can run"] .plist li').map(text)).toEqual(['Update the edge settings'])
    await click($('tbody tr[data-person="3"]'))
    expect($$('.rail .fold[aria-label="Can run"] .plist li').map(text)).toEqual(['Update the edge settings'])
    await click($('tbody tr[data-person="1"]'))
    expect(text($('.rail'))).toContain('Every task in Field sites')
  })

  test('lets an admin change a role given by name, and add a person', async () => {
    const api = accessApi('admin', false, {
      'PUT /api/projects/1/members/2': { body: access },
      'PUT /api/projects/1/members/4': { body: access },
    })
    await mount('/projects/1/members', api)
    expect($('#role-1')).toBeNull()
    expect($('#role-3')).toBeNull()
    await setValue('#role-2', 'admin')
    expect(put(api)[0]).toEqual({ method: 'PUT', path: '/api/projects/1/members/2', body: { role: 'admin' } })
    expect($$('#ap-user option').map(text)).toEqual(['Mei Tan'])
    await setValue('#ap-role', 'operator')
    await submit('#person-form')
    expect(put(api)[1]).toEqual({ method: 'PUT', path: '/api/projects/1/members/4', body: { role: 'operator' } })
    expect(text($('#toast'))).toContain('Mei Tan is now an operator')
  })

  test('shows a viewer no role menus and no form', async () => {
    await mount('/projects/1/members', accessApi('viewer', false), 'viewer')
    expect($$('tbody select').length).toBe(0)
    expect($('#person-form')).toBeNull()
  })
})

describe('the Groups tab', () => {
  test('offers shared groups and this project’s own, never another project’s', async () => {
    await mount('/projects/1/members/groups', accessApi('admin', false))
    expect($$('#pg-group option').map(text)).toEqual(['Auditors'])
    expect(text($('tbody tr[data-group="2"]'))).toContain("this project's own")
    expect(text($('tbody tr[data-group="1"]'))).toContain('1')
  })

  test('gives a group a role and takes it out', async () => {
    const api = accessApi('admin', false, {
      'PUT /api/projects/1/groups/3': { body: access },
      'PUT /api/projects/1/groups/1': { body: access },
      'DELETE /api/projects/1/groups/1': { status: 204 },
    })
    await mount('/projects/1/members/groups', api)
    await setValue('#pg-role', 'operator')
    await submit('#pgroup-form')
    expect(put(api)[0]).toEqual({ method: 'PUT', path: '/api/projects/1/groups/3', body: { role: 'operator' } })
    await setValue('#grole-1', 'admin')
    expect(put(api)[1].body).toEqual({ role: 'admin' })
    await click($('[aria-label="Take Field technicians out of this project"]'))
    expect(put(api, 'DELETE')[0].path).toBe('/api/projects/1/groups/1')
    expect(text($('#toast'))).toContain('no longer runs 1 task')
  })

  test('shows the owner the switch, which sends admins_manage_groups', async () => {
    const api = accessApi('admin', false, { 'PATCH /api/projects/1': { body: { id: 1, slug: 'p', name: 'Field sites', description: '', admins_manage_groups: true, role: 'admin', created_at: '' } } })
    await mount('/projects/1/members/groups', api)
    expect($('#pgnew-form')).toBeNull()
    await click($('#adm-groups'))
    expect(put(api, 'PATCH')[0].body).toEqual({ admins_manage_groups: true })
    expect(($('#adm-groups') as HTMLInputElement).checked).toBe(true)
    expect($('#pgnew-form')).not.toBeNull()
  })

  test('lets a project admin, not the owner, make the project’s own group when allowed', async () => {
    const api = accessApi('admin', true, {
      'POST /api/groups': (body) => ({ status: 201, body: { ...group(9, 'Night shift', 1, 0), ...(body as object) } }),
      'PUT /api/projects/1/groups/9': { body: access },
    })
    await mount('/projects/1/members/groups', api, 'admin', false)
    expect($('#adm-groups')).toBeNull()
    await setValue('#pgn-name', 'Night shift')
    await submit('#pgnew-form')
    expect(put(api, 'POST')[0].body).toEqual({ name: 'Night shift', project_id: 1 })
    expect(put(api)[0]).toEqual({ method: 'PUT', path: '/api/projects/1/groups/9', body: { role: 'viewer' } })
  })

  test('lets the keeper of a group change who is in it, and nobody else', async () => {
    const api = accessApi('admin', true, { 'PUT /api/groups/2/members/2': { status: 204 } })
    await mount('/projects/1/members/groups', api, 'admin', false)
    // A shared group: kept by the owner, so a project admin may not change it.
    expect(text($('.rail'))).toContain('Dewi Lestari')
    expect($('.rail .gperson')).toBeNull()
    await click($('tbody tr[data-group="2"]'))
    expect(text($('.rail'))).toContain('Admins of Field sites')
    await submit('.rail .gperson')
    expect(put(api)[0].path).toBe('/api/groups/2/members/1')
  })
})

describe('who can run a task', () => {
  test('is set on the task’s edit page, for an app task and a file task', async () => {
    const file = task(5, 'From a file', { origin: 'file', source_path: '.mangest/tasks/x.yml' })
    const api = accessApi('admin', false, {
      'GET /api/projects/1/tasks/2': { body: kept },
      'GET /api/projects/1/tasks/5': { body: file },
      'PUT /api/projects/1/tasks/2/access': (b) => ({ body: { ...kept, run_access: (b as { run_access: string }).run_access, groups: [{ id: 2, name: 'Site A crew' }] } }),
      'PUT /api/projects/1/tasks/5/access': { body: file },
    })
    await mount('/projects/1/tasks/2/edit', api)
    expect((byText('section[aria-labelledby="ra-h"] button', 'Save') as HTMLButtonElement).disabled).toBe(true)
    await click($('input[name="run-access"][value="operators"]'))
    await click($('.tick-list input[data-group="2"]'))
    await click(byText('section[aria-labelledby="ra-h"] button', 'Save'))
    expect(put(api)[0]).toEqual({ method: 'PUT', path: '/api/projects/1/tasks/2/access', body: { run_access: 'operators', group_ids: [2] } })
    expect(text($('#toast'))).toContain('Saved who can run Back up a database')
    await mount('/projects/1/tasks/5/edit', api)
    expect($('#task-form')).toBeNull()
    expect(byText('h2', 'Who can run it')).not.toBeNull()
  })
})

describe('making an account', () => {
  test('is for the owner, and gives the new person a role here', async () => {
    const api = accessApi('admin', false, {
      'POST /api/users': (b) => ({ status: 201, body: { ...user(9, (b as { display_name: string }).display_name), email: (b as { email: string }).email } }),
      'PUT /api/projects/1/members/9': { body: access },
    })
    await mount('/projects/1/members', api)
    await setValue('#ac-name', 'Putu Arta')
    await setValue('#ac-email', 'putu@example.test')
    await setValue('#ac-pw', 'putu-secret-pw')
    await setValue('#ac-role', 'operator')
    await submit('#account-form')
    expect(put(api, 'POST')[0].body).toEqual({ email: 'putu@example.test', display_name: 'Putu Arta', password: 'putu-secret-pw' })
    expect(put(api)[0]).toEqual({ method: 'PUT', path: '/api/projects/1/members/9', body: { role: 'operator' } })
    expect(text($('#toast'))).toContain('Made an account for Putu Arta, an operator')
  })

  test('lets the owner reset a person password and disable their account', async () => {
    const api = accessApi('admin', false, {
      'POST /api/users/2/password': { status: 204 },
      'PATCH /api/users/2': { body: { ...user(2, 'Sari'), disabled: true } },
    })
    await mount('/projects/1/members', api)
    await click($('tr[data-person="2"]'))
    expect($('.rail input')).toBeNull()
    await click($('.rail [aria-label="Set a new password for Bayu Santoso"]'))
    expect(at.path).toBe('/projects/1/members/2/password')
    await setValue('#up-pw', 'new-sari-pass-1')
    await submit('dialog form')
    expect(put(api, 'POST')[0]).toEqual({ method: 'POST', path: '/api/users/2/password', body: { password: 'new-sari-pass-1' } })
    expect($('dialog')).toBeNull()

    await click($('.rail [aria-label="Turn off Bayu Santoso\'s account"]'))
    expect(api.calls.some((c) => c.method === 'PATCH' && c.path === '/api/users/2')).toBe(true)
  })

  test('is not offered to an admin who is not the owner', async () => {
    await mount('/projects/1/members', accessApi('admin', false), 'admin', false)
    expect($('#account-form')).toBeNull()
  })
})

describe('the Groups page', () => {
  test('lets the owner make, fill and delete a shared group', async () => {
    const api = accessApi('admin', false, {
      'POST /api/groups': { status: 201, body: group(9, 'Night shift', null, 0) },
      'PUT /api/groups/1/members/2': { status: 204 },
      'DELETE /api/groups/1': { status: 204 },
    })
    await mount('/groups', api)
    expect($$('tbody tr .strong').map(text)).toEqual(['Field technicians', 'Site A crew', 'Auditors', 'Warehouse crew'])
    expect(text($('tbody tr[data-group="2"]'))).toContain('Admins of Platform')
    await setValue('#g-name', 'Night shift')
    await submit('#group-form')
    expect(put(api, 'POST')[0].body).toEqual({ name: 'Night shift' })
    await click($('tbody tr[data-group="1"]'))
    await setValue('.rail select', '2')
    await submit('.rail .gperson')
    expect(put(api)[0].path).toBe('/api/groups/1/members/2')
    expect(bar()).toEqual(['|', 'Delete the group Field technicians'])
    expect(Object.keys(summaries())).toEqual(['Where it has a role', 'People'])
    await click($('.rail [aria-label="Delete the group Field technicians"]'))
    await click(byText('dialog button', 'Delete group'))
    expect(put(api, 'DELETE')[0].path).toBe('/api/groups/1')
  })

  test('shows an admin who is not the owner the groups, with nothing to change', async () => {
    await mount('/groups', accessApi('admin', false), 'admin', false)
    expect($('#group-form')).toBeNull()
    expect($('.rail [aria-label^="Delete the group"]')).toBeNull()
  })

  test('is not for someone who is admin nowhere', async () => {
    await mount('/groups', accessApi('viewer', false), 'viewer')
    expect(text($('.empty'))).toContain('Only the owner')
    expect(at.path).toBe('/groups')
  })
})
