// Server facts on the Servers page (docs/api-slice-8.md, "Server facts"):
// the System block in the panel, the quiet second line, the filter by
// system, and the words.

import { describe, expect, test } from 'bun:test'
import type { Role, Server, ServerFacts } from '../api/types.ts'
import { at as when } from '../app/time.ts'
import { $, $$, apiError, byText, click, domForThisFile, mount, setValue, stub, text, type Answer } from '../test/harness.tsx'
import { diskFull, factsLine, factsOld, systemOf } from './facts-words.ts'

domForThisFile()

const env = { id: 1, name: 'default', protected: false }
const now = Date.parse('2026-12-13T06:00:00Z')
const hourAgo = new Date(Date.now() - 3600e3).toISOString()
const tenDaysAgo = new Date(Date.now() - 10 * 864e5).toISOString()

function ubuntu(more: Partial<ServerFacts> = {}): ServerFacts {
  return {
    collected_at: hourAgo,
    system: 'Ubuntu',
    system_version: '22.04',
    family: 'Debian',
    kernel: '5.15.0-91-generic',
    architecture: 'x86_64',
    cpus: 4,
    memory_mb: 7951,
    root_disk: { size_bytes: 52521566208, used_bytes: 32038170624, used_percent: 61 },
    up_since: new Date(Date.parse(hourAgo) - 12 * 864e5).toISOString(),
    python_version: '3.10.12',
    package_manager: 'apt',
    virtualization: 'kvm',
    time_zone: 'WIB',
    utc_offset: '+0700',
    ...more,
  }
}

function server(id: number, name: string, facts: ServerFacts | null, more: Partial<Server> = {}): Server {
  return {
    id,
    name,
    connection: 'ssh',
    address: `192.0.2.${id}`,
    ssh_user: 'deploy',
    ssh_port: 22,
    ssh_key_path: '/k',
    groups: ['web'],
    uses_sudo: false,
    created_at: '2026-12-06T02:15:04Z',
    test: { status: 'passed', tested_at: hourAgo, checks: [] },
    environment: env,
    origin: 'manual',
    inventory_source_id: null,
    in_inventory: true,
    left_inventory_at: null,
    status: 'ready',
    status_reason: '',
    host_key_state: 'confirmed',
    host_key_trusted: true,
    host_key_type: 'ssh-ed25519',
    host_key_fingerprint: `SHA256:${'K'.repeat(43)}`,
    facts,
    ...more,
  }
}

const list = [
  server(1, 'web-1', ubuntu()),
  server(2, 'web-2', ubuntu({ root_disk: { size_bytes: 100, used_bytes: 91, used_percent: 91 } })),
  server(3, 'db-1', ubuntu({ system: 'Rocky', system_version: '9.3', family: 'RedHat', collected_at: tenDaysAgo })),
  server(4, 'edge-1', null),
]

function api(role: Role, extra: Record<string, Answer> = {}) {
  return stub({
    'GET /api/projects/1': { body: { id: 1, slug: 'p', name: 'Platform', description: '', admins_manage_groups: false, role, created_at: '2026-12-06T02:15:04Z' } },
    'GET /api/projects/1/servers': { body: { servers: list } },
    'GET /api/projects/1/inventory-sources': { body: { inventory_sources: [] } },
    'GET /api/projects/1/repositories': { body: { repositories: [] } },
    'GET /api/projects/1/environments': { body: { environments: [env] } },
    'GET /api/projects/1/tags': { body: { tags: [] } },
    'GET /api/projects/1/credentials': { body: { credentials: [] } },
    'GET /api/projects/1/runs': { body: { runs: [] } },
    ...extra,
  })
}

const system = () => $('.rail .fold[aria-label="System"]')
const refresh = () => $('.rail .fold[aria-label="System"] .fold-h > .pib')
const rowOf = (name: string) => $$('tbody tr').find((r) => text(r.querySelector('.name-link')) === name) ?? null

describe('the words', () => {
  test('one line: system, CPUs, memory, disk and uptime', () => {
    const f = ubuntu({ collected_at: new Date(now).toISOString(), up_since: new Date(now - 12 * 864e5).toISOString() })
    expect(factsLine(f, now)).toBe('Ubuntu 22.04 · 4 CPU · 8 GB · disk 61% used · up 12 days')
  })
  test('leaves out what the server did not say, and says a small memory in MB', () => {
    const f = ubuntu({ system_version: '', cpus: null, memory_mb: 512, root_disk: null, up_since: new Date(now - 5 * 3600e3).toISOString() })
    expect(factsLine(f, now)).toBe('Ubuntu · 512 MB · up 5 hours')
    expect(factsLine(ubuntu({ cpus: 1, up_since: new Date(now - 864e5 - 60e3).toISOString(), root_disk: null }), now)).toBe('Ubuntu 22.04 · 1 CPU · 8 GB · up 1 day')
  })
  test('a disk at or over 85% is said in words', () => {
    const f = (p: number) => ubuntu({ root_disk: { size_bytes: 100, used_bytes: p, used_percent: p }, up_since: null })
    expect(diskFull(f(84))).toBe(false)
    expect(diskFull(f(85))).toBe(true)
    expect(factsLine(f(85), now)).toBe('Ubuntu 22.04 · 4 CPU · 8 GB · disk 85% used, nearly full')
  })
  test('facts read more than 7 days ago are old', () => {
    expect(factsOld(ubuntu({ collected_at: new Date(now - 7 * 864e5 + 60e3).toISOString() }), now)).toBe(false)
    expect(factsOld(ubuntu({ collected_at: new Date(now - 7 * 864e5 - 60e3).toISOString() }), now)).toBe(true)
  })
  test('the system is its name and version', () => {
    expect(systemOf(server(1, 'a', ubuntu()))).toBe('Ubuntu 22.04')
    expect(systemOf(server(1, 'a', null))).toBe('')
  })
})

describe('the System group', () => {
  test('says what is on the server in one summary, when it was read, and offers a refresh', async () => {
    await mount('/projects/1/servers/1', api('operator'))
    const s = system()!
    expect(text(s.querySelector('.fold-t'))).toBe('System')
    expect(text(s.querySelector('.fold-s'))).toBe('Ubuntu 22.04, 4 CPUs, 8 GB memory, disk 61% used, up 12 days')
    expect(text(s.querySelector('.pg-foot'))).toBe(`Read ${when(hourAgo)}.`)
    const btn = refresh()!
    expect(btn.getAttribute('aria-label')).toBe('Read the system facts of web-1 again')
    expect(btn.getAttribute('title')).toBe('Read the system facts of web-1 again')
  })

  test('the refresh reads them again and shows what came back', async () => {
    const fresh = server(1, 'web-1', ubuntu({ system_version: '24.04', collected_at: new Date().toISOString() }))
    const a = api('operator', { 'POST /api/projects/1/servers/1/facts': { body: fresh } })
    await mount('/projects/1/servers/1', a)
    await click(refresh())
    expect(a.calls.filter((c) => c.method === 'POST')).toEqual([{ method: 'POST', path: '/api/projects/1/servers/1/facts', body: {} }])
    expect(text(system()!.querySelector('.fold-s'))).toContain('Ubuntu 24.04')
    expect(text($('#toast'))).toBe('Read the system facts of web-1.')
    expect(text(rowOf('web-1')!.querySelector('.sys-line'))).toBe('Ubuntu 24.04')
  })

  test("a refused refresh shows mangest's own words", async () => {
    const msg = 'The host key of web-1 is not confirmed, so mangest did not read its facts. Confirm the key on the Servers page, then try again.'
    await mount('/projects/1/servers/1', api('operator', { 'POST /api/projects/1/servers/1/facts': apiError(409, 'host_key_untrusted', msg) }))
    await click(refresh())
    expect(text($('.problem'))).toContain(msg)
    expect(text(system())).toContain('Ubuntu 22.04')
  })

  test('a full disk is said in words', async () => {
    await mount('/projects/1/servers/2', api('operator'))
    expect(text(system()!.querySelector('.fold-s .state.warning'))).toBe('disk 91% used')
    expect(text(system()!.querySelector('.fold-b .state.warning'))).toBe('91% used')
    expect(text(system())).toContain('Nearly full. Free some space before it fills up.')
  })

  test('old facts say so', async () => {
    await mount('/projects/1/servers/3', api('operator'))
    expect(text(system()!.querySelector('.pg-foot'))).toBe(`Read ${when(tenDaysAgo)}. Read more than 7 days ago, so this may have changed.`)
  })

  test('a server never read says how it will be', async () => {
    await mount('/projects/1/servers/4', api('operator'))
    expect(text(system()!.querySelector('.fold-s'))).toBe('Not read yet: mangest reads it after a test that works')
  })

  test('a viewer reads it but has no refresh', async () => {
    await mount('/projects/1/servers/1', api('viewer'))
    expect(text(system())).toContain('Ubuntu 22.04')
    expect(refresh()).toBeNull()
  })
})

describe('the list', () => {
  test('a quiet second line names the system, and a full disk in words', async () => {
    await mount('/projects/1/servers', api('operator'))
    expect(text(rowOf('web-1')!.querySelector('.sys-line'))).toBe('Ubuntu 22.04')
    expect(text(rowOf('web-2')!.querySelector('.sys-line'))).toBe('Ubuntu 22.04 · disk 91% used')
    expect(rowOf('web-2')!.querySelector('.sys-line .state.warning')).not.toBeNull()
    expect(rowOf('edge-1')!.querySelector('.sys-line')).toBeNull()
  })

  test('filters by system', async () => {
    await mount('/projects/1/servers', api('operator'))
    const opts = $$('#srv-sys option').map(text)
    expect(opts).toEqual(['Any system', 'Rocky 9.3', 'Ubuntu 22.04'])
    await setValue('#srv-sys', 'Rocky 9.3')
    expect($$('tbody tr .name-link').map(text)).toEqual(['db-1'])
    await setValue('#srv-sys', '')
    expect($$('tbody tr .name-link').map(text)).toEqual(['web-1', 'web-2', 'db-1', 'edge-1'])
  })

  test('has no system filter when no server was read', async () => {
    await mount('/projects/1/servers', api('operator', { 'GET /api/projects/1/servers': { body: { servers: [server(4, 'edge-1', null)] } } }))
    expect($('#srv-sys')).toBeNull()
    expect(byText('tbody tr .name-link', 'edge-1')).not.toBeNull()
  })
})
