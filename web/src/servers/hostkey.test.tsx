// Host keys on the page (docs/api-slice-7.md, "Host keys"): the panel's Host key row, the dialog at its own address, the
// list's notice, refused runs, the git host of a repository, and History.

import { describe, expect, test } from 'bun:test'
import type { HostKey, HostKeyState, Server } from '../api/types.ts'
import { at as timeOf } from '../app/time.ts'
import { domForThisFile, act, $, $$, apiError, at, byText, click, hang, mount, setValue, settle, stub, submit, text, type Answer } from '../test/harness.tsx'

domForThisFile()

const fp = (c: string) => `SHA256:${c.repeat(43)}`
const ED = fp('E')
const RSA = fp('R')
const ECDSA = fp('C')
const OLD = fp('O')

const env = { id: 1, name: 'Staging', protected: false }

function server(id: number, name: string, state: HostKeyState, more: Partial<Server> = {}): Server {
  return {
    id,
    name,
    connection: 'ssh',
    address: `192.0.2.${id}`,
    ssh_user: 'deploy',
    ssh_port: 22,
    ssh_key_path: '',
    groups: ['web'],
    uses_sudo: false,
    created_at: '2026-12-06T02:15:04Z',
    test: null,
    environment: env,
    origin: 'manual',
    inventory_source_id: null,
    in_inventory: true,
    left_inventory_at: null,
    status: 'not_tested',
    status_reason: '',
    host_key_state: state,
    host_key_trusted: state === 'confirmed',
    host_key_type: state === 'none' ? '' : 'ssh-ed25519',
    host_key_fingerprint: state === 'none' ? '' : OLD,
    host_key_confirmed_at: state === 'confirmed' ? '2026-12-10T09:30:00Z' : null,
    host_key_confirmed_by: state === 'confirmed' ? 'Rina Halim' : '',
    ...more,
  }
}

const web1 = server(1, 'web-1', 'confirmed')
const web2 = server(2, 'web-2', 'none')
const web3 = server(3, 'web-3', 'seen')
const web4 = server(4, 'web-4', 'none', { ssh_port: 2222 })
const box = server(5, 'box', 'none', { connection: 'local', address: '', host_key_type: '', host_key_fingerprint: '' })
const all = [web1, web2, web3, web4, box]

const keys = [
  { type: 'ssh-ed25519', fingerprint: ED },
  { type: 'rsa-sha2-512', fingerprint: RSA },
  { type: 'ecdsa-sha2-nistp256', fingerprint: ECDSA },
]

function probeOf(s: Server, k: HostKey[] = keys) {
  return {
    server_id: s.id,
    host: s.address,
    port: s.ssh_port,
    keys: k,
    confirmed_fingerprint: s.host_key_state === 'confirmed' || s.host_key_state === 'changed' ? s.host_key_fingerprint : '',
    seen_fingerprint: s.host_key_state === 'seen' ? s.host_key_fingerprint : '',
  }
}

function serversApi(role: 'admin' | 'operator' | 'viewer', list: Server[] = all, extra: Record<string, Answer> = {}) {
  const routes: Record<string, Answer> = {
    'GET /api/projects/1': { body: { id: 1, slug: 'p', name: 'Platform', description: '', admins_manage_groups: false, role, created_at: '' } },
    'GET /api/projects/1/servers': { body: { servers: list } },
    'GET /api/projects/1/inventory-sources': { body: { inventory_sources: [] } },
    'GET /api/projects/1/repositories': { body: { repositories: [] } },
    'GET /api/projects/1/environments': { body: { environments: [env] } },
    'GET /api/projects/1/tags': { body: { tags: [] } },
    'GET /api/projects/1/credentials': { body: { items: [] } },
    'GET /api/projects/1/runs': { body: { runs: [] } },
  }
  for (const s of list) routes[`POST /api/projects/1/servers/${s.id}/host-key-probe`] = { body: probeOf(s) }
  return stub({ ...routes, ...extra })
}

describe('the list', () => {
  test('names a key nobody confirmed and a changed key in their rows', async () => {
    await mount('/projects/1/servers', serversApi('admin', [...all, changed]))
    const cell = (id: number) => $(`tr[data-server="${id}"] td.k2`)
    expect(text(cell(2))).toBe('Key not confirmed')
    expect(text(cell(3))).toBe('Key not confirmed')
    expect(cell(2)?.querySelector('.state.warning')).not.toBeNull()
    expect(text(cell(6))).toBe('Key changed')
    expect(cell(6)?.querySelector('.state.negative')).not.toBeNull()
    expect(text(cell(1))).not.toContain('Key')
    expect(text(cell(5))).not.toContain('Key')
  })

  test('counts the servers that will not run, changed first, and opens the dialog for each in turn', async () => {
    const api = serversApi('admin', [...all, changed], {
      'POST /api/projects/1/servers/6/trust-host-key': trusted(6, NEW),
      'POST /api/projects/1/servers/2/trust-host-key': trusted(2, ED),
    })
    await mount('/projects/1/servers', api)
    expect($('.list-notice.bad')).not.toBeNull()
    expect(text($('.list-notice p'))).toBe('4 servers will not run: the host key of web-6 changed; web-2, web-3 and web-4 have host keys nobody confirmed.')
    await click(byText('.list-notice button', 'Review host keys'))
    expect(at.path).toBe('/projects/1/servers/6/host-key')
    await click(byText('dialog button', 'Accept the new key'))
    expect(at.path).toBe('/projects/1/servers/2/host-key')
    expect(text($('dialog h2'))).toBe('Host key of web-2')
    await click(byText('dialog button', 'Confirm this key'))
    expect(at.path).toBe('/projects/1/servers/3/host-key')
    expect(text($('.list-notice p'))).toBe('2 servers will not run: web-3 and web-4 have host keys nobody confirmed.')
  })

  test('says nothing when every server is confirmed', async () => {
    await mount('/projects/1/servers', serversApi('admin', [web1, box]))
    expect($('.list-notice')).toBeNull()
  })

  test('says one server in the singular, and offers no button to someone who may not confirm', async () => {
    await mount('/projects/1/servers', serversApi('operator', [web1, web2]))
    expect(text($('.list-notice p'))).toBe('1 server will not run: web-2 has a host key nobody confirmed. A project admin settles each on this page.')
    expect($('.list-notice button')).toBeNull()
  })
})

const posts = (api: ReturnType<typeof stub>, path: string) => api.calls.filter((c) => c.method === 'POST' && c.path === path)
const trusted = (id: number, f: string, type = 'ssh-ed25519') => ({
  body: { server_id: id, host: `192.0.2.${id}`, port: 22, fingerprints: [ED, RSA, ECDSA], host_key_trusted: true, fingerprint: f, key_type: type, host_key_state: 'confirmed' },
})
const verdict = () => text($('dialog .hk-verdict'))
const columns = () =>
  $$('dialog .hkc').map((c) => ({
    title: text(c.querySelector('h3')),
    rows: [...c.querySelectorAll('dt')].map((dt) => `${text(dt)}: ${text(dt.nextElementSibling)}`),
    fp: text(c.querySelector('code.lv')),
    outlined: c.classList.contains('new'),
  }))
const buttons = () => $$('dialog .sheet-foot button').map(text)
const typed = () => $$('dialog input, dialog textarea, dialog select')
const checkLine = (verb: string, which: string) =>
  `To check it, open the server’s own console (not over SSH), run ssh-keygen -lf /etc/ssh/ssh_host_ed25519_key.pub and ${verb} only if it prints ${which}.`

const NEW = fp('N')
const changed = server(6, 'web-6', 'changed', {
  host_key_changed_fingerprint: NEW,
  host_key_changed_type: 'ssh-ed25519',
  host_key_changed_at: '2026-12-13T02:00:00Z',
  host_key_confirmed_at: '2026-12-10T09:30:00Z',
  host_key_confirmed_by: 'Rina Halim',
})
const changedProbe = {
  server_id: 6,
  host: '192.0.2.6',
  port: 22,
  keys: [
    { type: 'ssh-ed25519', fingerprint: NEW, same_as_confirmed: false },
    { type: 'rsa-sha2-512', fingerprint: RSA, same_as_confirmed: false },
  ],
  confirmed_fingerprint: OLD,
  seen_fingerprint: '',
}

describe('the host-key dialog', () => {
  test('has its own address and scans as it opens, saying what it asks', async () => {
    const api = serversApi('admin', all, { 'POST /api/projects/1/servers/4/host-key-probe': hang })
    await mount('/projects/1/servers/4/host-key', api)
    expect(text($('dialog h2'))).toBe('Host key of web-4')
    expect(text($('dialog .sheet-head p'))).toBe('192.0.2.4, port 2222.')
    expect(text($('dialog .hk-scan'))).toBe('Asking 192.0.2.4 for the key it sends now…')
    expect(posts(api, '/api/projects/1/servers/4/host-key-probe')).toHaveLength(1)
    expect(typed()).toEqual([])
  })

  test('opens from the panel and closes on Cancel, Esc, a click outside and a change of address', async () => {
    await mount('/projects/1/servers/2', serversApi('admin'))
    const open = () => click($('.rail .needs a'))
    await open()
    expect(at.path).toBe('/projects/1/servers/2/host-key')
    await click(byText('dialog button', 'Cancel'))
    expect(at.path).toBe('/projects/1/servers/2')
    expect($('dialog')).toBeNull()

    await open()
    await act(async () => {
      $('dialog')!.dispatchEvent(new Event('cancel', { cancelable: true }))
    })
    await settle()
    expect(at.path).toBe('/projects/1/servers/2')

    await open()
    await click($('dialog'))
    expect(at.path).toBe('/projects/1/servers/2')

    await open()
    await click($('.rail .abar [aria-label="Runs on web-2"]'))
    expect(at.path).toBe('/projects/1/history')
    expect($('dialog')).toBeNull()
  })

  test('nothing confirmed before: shows the ed25519 key sent now, says what else was sent, and confirms that key', async () => {
    const api = serversApi('admin', all, { 'POST /api/projects/1/servers/2/trust-host-key': trusted(2, ED) })
    await mount('/projects/1/servers/2/host-key', api)
    expect(verdict()).toBe('Nothing confirmed before Scanned just now.')
    expect(columns()).toEqual([{ title: 'Sent now', rows: ['Type: ed25519'], fp: ED, outlined: false }])
    expect(text($('dialog .hk-also'))).toBe('The server also sent an rsa and an ecdsa key. mangest uses the ed25519 one.')
    expect(text($('dialog .hk-check'))).toBe(checkLine('confirm', 'this fingerprint'))
    expect(buttons()).toEqual(['Cancel', 'Confirm this key'])
    expect(typed()).toEqual([])
    await click(byText('dialog button', 'Confirm this key'))
    expect(posts(api, '/api/projects/1/servers/2/trust-host-key').map((c) => c.body)).toEqual([{ fingerprint: ED }])
    expect($('dialog')).toBeNull()
    expect(at.path).toBe('/projects/1/servers/2')
    expect(text($('#toast'))).toBe('The host key of web-2 is confirmed. Test it to see that it is ready.')
    expect(text($('.rail .ph .state'))).toBe('Not tested')
  })

  test('seen before and the same: says so and confirms the key it showed', async () => {
    const api = serversApi('admin', all, {
      'POST /api/projects/1/servers/3/host-key-probe': { body: probeOf(web3, [{ type: 'ssh-rsa', fingerprint: RSA }, { type: 'ssh-ed25519', fingerprint: OLD }]) },
      'POST /api/projects/1/servers/3/trust-host-key': trusted(3, OLD),
    })
    await mount('/projects/1/servers/3/host-key', api)
    expect(verdict()).toBe('Same as the key seen before Scanned just now. Nobody confirmed it yet.')
    expect(columns()).toEqual([{ title: 'Sent now', rows: ['Type: ed25519', 'Seen: Before keys had to be confirmed'], fp: OLD, outlined: false }])
    expect(buttons()).toEqual(['Cancel', 'Confirm this key'])
    await click(byText('dialog button', 'Confirm this key'))
    expect(posts(api, '/api/projects/1/servers/3/trust-host-key').map((c) => c.body)).toEqual([{ fingerprint: OLD }])
  })

  test('seen before but different: shows both, the new one outlined', async () => {
    await mount('/projects/1/servers/3/host-key', serversApi('admin'))
    expect(verdict()).toBe('Different from the key seen before Scanned just now.')
    expect(columns().map((c) => [c.title, c.fp, c.outlined])).toEqual([
      ['Seen before', OLD, false],
      ['Sent now', ED, true],
    ])
    expect(buttons()).toEqual(['Cancel', 'Confirm this key'])
  })

  test('already confirmed and the same: nothing to do, and nothing is sent', async () => {
    const api = serversApi('admin', all, {
      'POST /api/projects/1/servers/1/host-key-probe': { body: { ...probeOf(web1, [{ type: 'ssh-ed25519', fingerprint: OLD, same_as_confirmed: true }]) } },
    })
    await mount('/projects/1/servers/1/host-key', api)
    expect(verdict()).toBe('Same as the confirmed key Scanned just now. Nothing to do.')
    expect(columns()).toEqual([{ title: 'Sent now', rows: ['Type: ed25519', `Confirmed: Rina Halim ${timeOf('2026-12-10T09:30:00Z')}`], fp: OLD, outlined: false }])
    expect(buttons()).toEqual(['Close'])
    await click(byText('dialog button', 'Close'))
    expect($('dialog')).toBeNull()
    expect(api.calls.filter((c) => c.path.endsWith('/trust-host-key'))).toHaveLength(0)
  })

  test('changed: the confirmed key beside the key sent now, two decisions and no Cancel', async () => {
    await mount('/projects/1/servers/6/host-key', changedApi())
    expect(verdict()).toBe('Different from the confirmed key Scanned just now.')
    expect(columns()).toEqual([
      { title: 'Confirmed key', rows: ['Type: ed25519', `Confirmed: Rina Halim ${timeOf('2026-12-10T09:30:00Z')}`], fp: OLD, outlined: false },
      { title: 'Sent now', rows: ['Type: ed25519', `First seen: ${timeOf('2026-12-13T02:00:00Z')}`], fp: NEW, outlined: true },
    ])
    expect(text($('dialog .hk-why'))).toBe('A key changes when the server was reinstalled or its keys were replaced. It can also mean something else is answering at this address.')
    expect(text($('dialog .hk-check'))).toBe(checkLine('accept', 'the fingerprint under Sent now'))
    expect(text($('dialog .hk-also'))).toBe('Until you decide, runs and tests on web-6 are stopped. Keeping the old key keeps them stopped.')
    expect(buttons()).toEqual(['Keep the old key', 'Accept the new key'])
    expect(typed()).toEqual([])
  })

  test('changed: Accept the new key sends the fingerprint it showed, and runs can start again', async () => {
    const api = changedApi({ 'POST /api/projects/1/servers/6/trust-host-key': trusted(6, NEW) })
    await mount('/projects/1/servers/6/host-key', api)
    await click(byText('dialog button', 'Accept the new key'))
    expect(posts(api, '/api/projects/1/servers/6/trust-host-key').map((c) => c.body)).toEqual([{ fingerprint: NEW }])
    expect($('dialog')).toBeNull()
    expect(text($('#toast'))).toBe('The new key of web-6 is confirmed. Runs can start on it again.')
    expect($('.rail .needs')).toBeNull()
  })

  test('changed: Keep the old key sends the confirmed fingerprint, and the server stays stopped', async () => {
    const api = changedApi({
      'POST /api/projects/1/servers/6/trust-host-key': { body: { server_id: 6, host: '192.0.2.6', port: 22, fingerprints: [], host_key_trusted: false, fingerprint: OLD, key_type: 'ssh-ed25519', host_key_state: 'changed' } },
    })
    await mount('/projects/1/servers/6/host-key', api)
    await click(byText('dialog button', 'Keep the old key'))
    expect(posts(api, '/api/projects/1/servers/6/trust-host-key').map((c) => c.body)).toEqual([{ fingerprint: OLD }])
    expect($('dialog')).toBeNull()
    expect(text($('#toast'))).toBe('You kept the old key. Runs on web-6 stay stopped.')
    expect(text($('.rail .ph .state'))).toBe('Key changed')
    expect(text($('.rail .ph-line'))).toStartWith('You kept the old key, Today, ')
    expect(text($('.rail .needs p'))).toBe('Ask whoever runs web-6 why its key changed. Test it again once it sends the confirmed key.')
    expect($$('.rail .pnl .btn').map(text)).toEqual(['Test again'])
    const runIcon = $('.rail .abar .pib')!
    expect(runIcon.getAttribute('aria-disabled')).toBe('true')
    expect(runIcon.getAttribute('title')).toBe('Run a task on web-6: stopped until its host key is settled')
    expect($('.rail .abar [aria-label="Test the connection to web-6"]')?.getAttribute('aria-disabled')).toBeNull()
  })

  test('a scan that sees a different key shows the change behind the dialog too', async () => {
    let n = 0
    const nowChanged = server(1, 'web-1', 'changed', { host_key_changed_fingerprint: ED, host_key_changed_type: 'ssh-ed25519', host_key_changed_at: '2026-12-13T02:00:00Z' })
    const api = serversApi('admin', all, {
      'GET /api/projects/1/servers': () => ({ body: { servers: ++n === 1 ? all : [nowChanged, ...all.slice(1)] } }),
    })
    await mount('/projects/1/servers/1/host-key', api)
    expect(verdict()).toBe('Different from the confirmed key Scanned just now.')
    expect(text($('.rail .ph .state'))).toBe('Key changed')
    expect(columns()[1].rows).toEqual(['Type: ed25519', `First seen: ${timeOf('2026-12-13T02:00:00Z')}`])
  })

  test('no answer: says so in a sentence and scans again on request', async () => {
    let n = 0
    const api = serversApi('admin', all, {
      'POST /api/projects/1/servers/2/host-key-probe': () =>
        ++n === 1 ? apiError(422, 'validation_error', 'web-2 sent no host key.', { field: 'host_key', output: 'timeout' }) : { body: probeOf(web2) },
    })
    await mount('/projects/1/servers/2/host-key', api)
    expect(text($('dialog .notice.bad'))).toBe('No answer from 192.0.2.2 port 22 within 15 seconds. Check that the server is on, then scan again.')
    expect(buttons()).toEqual(['Cancel', 'Scan again'])
    await click(byText('dialog button', 'Scan again'))
    expect(verdict()).toBe('Nothing confirmed before Scanned just now.')
  })

  test('another failure shows mangest’s own words', async () => {
    const api = serversApi('admin', all, { 'POST /api/projects/1/servers/2/host-key-probe': apiError(503, 'tool_missing', 'ssh-keyscan is not installed on the mangest machine.') })
    await mount('/projects/1/servers/2/host-key', api)
    expect(text($('dialog .notice.bad'))).toBe('ssh-keyscan is not installed on the mangest machine.')
  })

  test('shows mangest’s refusal and stays open when the server no longer sends the key', async () => {
    const api = serversApi('admin', all, {
      'POST /api/projects/1/servers/2/trust-host-key': apiError(409, 'host_key_mismatch', 'web-2 did not send that key. Nothing was confirmed.', { expected: ED, actual: [RSA] }),
    })
    await mount('/projects/1/servers/2/host-key', api)
    await click(byText('dialog button', 'Confirm this key'))
    expect(text($('dialog .problem'))).toBe('web-2 did not send that key. Nothing was confirmed.')
    expect(at.path).toBe('/projects/1/servers/2/host-key')
  })

  test('is not opened for someone who may not confirm', async () => {
    const api = serversApi('operator')
    await mount('/projects/1/servers/2/host-key', api, 'operator')
    expect($('dialog')).toBeNull()
    expect(posts(api, '/api/projects/1/servers/2/host-key-probe')).toHaveLength(0)
  })
})

function changedApi(extra: Record<string, Answer> = {}) {
  return serversApi('admin', [...all, changed], { 'POST /api/projects/1/servers/6/host-key-probe': { body: changedProbe }, ...extra })
}

const sshRepo = {
  id: 5,
  name: 'ops-playbooks',
  url: 'git@git.example:team/ops.git',
  branch: 'main',
  commit: 'abc1234',
  ssh_host: 'git.example',
  ssh_port: 22,
  host_key_state: 'seen',
  host_key_type: 'ssh-ed25519',
  host_key_fingerprint: OLD,
}
const httpsRepo = { id: 6, name: 'public', url: 'https://git.example/team/public.git', branch: 'main', commit: 'def5678', ssh_host: '', ssh_port: 0, host_key_state: 'none', host_key_type: '', host_key_fingerprint: '' }
const gitProbe = { repository_id: 5, host: 'git.example', port: 22, keys, confirmed_fingerprint: '', seen_fingerprint: OLD }
const gitTrusted = { body: { repository_id: 5, host: 'git.example', port: 22, fingerprints: [ED, RSA, ECDSA], host_key_trusted: true, fingerprint: ED, key_type: 'ssh-ed25519' } }

function reposApi(role: 'admin' | 'operator', extra: Record<string, Answer> = {}) {
  return stub({
    'GET /api/projects/1': { body: { id: 1, slug: 'p', name: 'Platform', description: '', admins_manage_groups: false, role, created_at: '' } },
    'GET /api/projects/1/repositories': { body: { repositories: [sshRepo, httpsRepo] } },
    'GET /api/projects/1/tags': { body: { tags: [] } },
    'GET /api/projects/1/credentials': { body: { items: [] } },
    'POST /api/projects/1/repositories/5/host-key-probe': { body: gitProbe },
    ...extra,
  })
}

const gitGroup = () => $('.rail .fold[aria-label="Host key of the git host"]')
const gitSummary = () => text(gitGroup()?.querySelector('.fold-s') ?? null)

describe('the git host of a repository', () => {
  test('has its own group in the repository panel, for an SSH url only', async () => {
    await mount('/projects/1/repositories', reposApi('admin'))
    expect(gitSummary()).toBe('Seen before, not confirmed: an ed25519 key')
    await click($('tr[data-repo="6"]'))
    expect(gitGroup()).toBeNull()
  })

  test('is decided in the same dialog, at its own address, against the repository’s calls', async () => {
    const api = reposApi('admin', { 'POST /api/projects/1/repositories/5/trust-host-key': gitTrusted })
    await mount('/projects/1/repositories', api)
    await click(gitGroup()!.querySelector('.fold-h > .pib'))
    expect(at.path).toBe('/projects/1/repositories/5/host-key')
    expect(text($('dialog h2'))).toBe('Host key of git.example')
    expect(text($('dialog .sheet-head p'))).toBe('git.example, port 22.')
    expect(verdict()).toBe('Different from the key seen before Scanned just now.')
    expect(typed()).toEqual([])
    await click(byText('dialog button', 'Confirm this key'))
    expect(posts(api, '/api/projects/1/repositories/5/trust-host-key').map((c) => c.body)).toEqual([{ fingerprint: ED }])
    expect(at.path).toBe('/projects/1/repositories')
    expect(gitSummary()).toStartWith('Confirmed ed25519 key')
  })

  test('opens at its address after a reload, and not for an operator', async () => {
    await mount('/projects/1/repositories/5/host-key', reposApi('admin'))
    expect(text($('dialog h2'))).toBe('Host key of git.example')
    await mount('/projects/1/repositories/5/host-key', reposApi('operator'), 'operator')
    expect($('dialog')).toBeNull()
  })

  test('is confirmed by url when a connect was refused, then the person connects again', async () => {
    let n = 0
    const api = stub({
      'GET /api/projects/1': { body: { id: 1, slug: 'p', name: 'Platform', description: '', admins_manage_groups: false, role: 'admin', created_at: '' } },
      'GET /api/projects/1/credentials': { body: { items: [] } },
      'POST /api/projects/1/repositories': () =>
        ++n === 1
          ? apiError(409, 'host_key_untrusted', 'The host key of the git host git.example is not confirmed, so mangest did not reach the repository. Confirm the key in the repository’s settings, then connect the repository again.', {
              servers: [],
              git_host: { host: 'git.example', port: 22 },
              repository: null,
            })
          : { status: 201, body: { ...sshRepo, host_key_state: 'confirmed' } },
      'POST /api/projects/1/repositories/host-key-probe': { body: { ...gitProbe, repository_id: null, seen_fingerprint: '' } },
      'POST /api/projects/1/repositories/trust-host-key': gitTrusted,
    })
    await mount('/projects/1/repositories/new', api)
    await setValue('#cr-name', 'ops-playbooks')
    await setValue('#cr-url', 'git@git.example:team/ops.git')
    await submit('#connect-repo-form')
    await click(byText('a', 'Confirm host key'))
    expect(at.path).toBe('/projects/1/repositories/new/host-key')
    expect(posts(api, '/api/projects/1/repositories/host-key-probe').map((c) => c.body)).toEqual([{ url: 'git@git.example:team/ops.git' }])
    expect(verdict()).toBe('Nothing confirmed before Scanned just now.')
    await click(byText('dialog button', 'Confirm this key'))
    expect(posts(api, '/api/projects/1/repositories/trust-host-key').map((c) => c.body)).toEqual([{ url: 'git@git.example:team/ops.git', fingerprint: ED }])
    expect(at.path).toBe('/projects/1/repositories/new')
    expect(text($('[role="status"].notice'))).toBe('Confirmed the host key of git.example. Connect the repository again.')
    expect(($('#cr-url') as HTMLInputElement).value).toBe('git@git.example:team/ops.git')
    await submit('#connect-repo-form')
    expect(at.path).toBe('/projects/1/repositories/5')
  })
})

describe('History', () => {
  test('has words for the host key events', async () => {
    const ev = (id: number, action: string, subject_type: string, subject_name: string, changes: Record<string, [unknown, unknown]>) => ({
      id, at: '2026-12-13T02:00:00Z', project_id: 1, actor_user_id: 1, actor: 'Rina Halim', action, subject_type, subject_id: 1, subject_name, changes,
    })
    const api = stub({
      'GET /api/projects/1': { body: { id: 1, slug: 'p', name: 'Platform', description: '', admins_manage_groups: false, role: 'admin', created_at: '' } },
      'GET /api/projects/1/tasks': { body: { tasks: [] } },
      'GET /api/projects/1/servers': { body: { servers: [] } },
      'GET /api/projects/1/runs': { body: { runs: [] } },
      'GET /api/projects/1/events': {
        body: {
          events: [
            ev(3, 'server.host_key_invalidated', 'server', 'web-2', { reason: [null, 'address_changed'], host_key_fingerprint: [OLD, ''] }),
            ev(2, 'project.git_host_key_trusted', 'project', 'Platform', { address: [null, 'git.example'], port: [null, 22] }),
            ev(1, 'project.git_host_key_invalidated', 'project', 'Platform', { reason: [null, 'repository_deleted'] }),
          ],
        },
      },
    })
    await mount('/projects/1/history', api)
    await click(byText('[role="tab"]', 'Changes'))
    expect($$('tbody tr td.k1').map(text)).toEqual(['Server host key no longer confirmed', 'Confirmed git host key', 'Git host key no longer confirmed'])
  })
})

describe('a changed key in History', () => {
  test('has words in History for the change, a kept key and a cleared change', async () => {
    const ev = (id: number, action: string) => ({
      id, at: '2026-12-13T02:00:00Z', project_id: 1, actor_user_id: 1, actor: 'Rina Halim', action, subject_type: 'server', subject_id: 6, subject_name: 'web-6', changes: {},
    })
    const api = stub({
      'GET /api/projects/1': { body: { id: 1, slug: 'p', name: 'Platform', description: '', admins_manage_groups: false, role: 'admin', created_at: '' } },
      'GET /api/projects/1/tasks': { body: { tasks: [] } },
      'GET /api/projects/1/servers': { body: { servers: [] } },
      'GET /api/projects/1/runs': { body: { runs: [] } },
      'GET /api/projects/1/events': {
        body: { events: [ev(3, 'server.host_key_changed'), ev(2, 'server.host_key_kept'), ev(1, 'server.host_key_change_cleared')] },
      },
    })
    await mount('/projects/1/history', api)
    await click(byText('[role="tab"]', 'Changes'))
    expect($$('tbody tr td.k1').map(text)).toEqual(['Server host key changed', 'Kept the old server host key', 'Server host key back to the confirmed one'])
  })
})
