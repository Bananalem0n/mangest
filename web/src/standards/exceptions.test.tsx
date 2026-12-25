import { describe, expect, setSystemTime, test } from 'bun:test'
import type { Control, ControlException, ControlsReply, StandardCell, StandardsGrid } from '../api/types.ts'
import { $, $$, apiError, byText, click, domForThisFile, mount, setValue, stub, text, type Answer } from '../test/harness.tsx'
import { checkForm, endsWord } from './controls-words.ts'

domForThisFile()

const hourAgo = new Date(Date.now() - 3600e3).toISOString()
const counts = { not_met: 1, accepted: 1, check_failed: 0, unknown: 1, not_reported: 0, not_applicable: 0, met: 2 }
const evidence = (more: Partial<NonNullable<StandardCell['evidence']>> = {}) => ({ status: 'accepted' as const, current: true, counts, ...more })

function cell(more: Partial<StandardCell> = {}): StandardCell {
  return { task_id: 3, server_id: 2, state: 'failed', changes: 0, untested_steps: 0, run_id: 42, checked_at: hourAgo, dry_run: true, stale: false, evidence: evidence(), ...more }
}

function grid(c: StandardCell = cell()): StandardsGrid {
  const totals = { meets: 0, differs: 0, failed: 1, unreachable: 0, not_checked: 0, stale: 0 }
  return {
    stale_after_days: 7,
    standards: [{ task_id: 3, name: 'Sign-in report', summary: '', version: 2, changes_servers: false, may_run: true, pins: [], server_ids: [2], totals }],
    servers: [{ id: 2, name: 'web-1', environment: { id: 1, name: 'default', protected: false }, totals }],
    cells: [c],
  }
}

const control = (id: string, title: string, shown: Control['shown'], more: Partial<Control> = {}): Control => ({
  id, title, shown, outcome: null, observed: '', expected: '', exception: null, references: [], ...more,
})

const dana = { id: 7, name: 'Dana' }
const exc = (id: number, control_id: string, state: ControlException['state'], expires_at: string, more: Partial<ControlException> = {}): ControlException => ({
  id,
  control_id,
  server_id: 2,
  reason: `Reason ${id}`,
  owner: dana,
  expires_at,
  created_at: '2026-12-01T10:00:00Z',
  created_by: dana,
  state,
  ...more,
})

function reply(more: Partial<ControlsReply['report']> = {}): ControlsReply {
  return {
    report: { status: 'accepted', message: '', run_id: 42, task_version: 2, commit_hash: 'abc1234', observed_at: hourAgo, current: true, earlier: false, ...more },
    controls: [
      control('ssh-maxauthtries', 'SSH allows 4 tries or fewer', 'not_met', {
        outcome: 'not_met',
        observed: 'MaxAuthTries is 6',
        expected: '4 or fewer',
        references: [{ source: 'CIS', edition: 'v1.0.0', profile: 'Level 1', reference: '5.1.6', status: 'unverified', limitations: 'Ubuntu 24.04 only.' }],
      }),
      control('sudo-password', 'sudo asks for a password', 'accepted_exception', { outcome: 'not_met', observed: 'not for ubuntu', expected: 'always', exception: exc(11, 'sudo-password', 'active', '2027-01-10T12:00:00Z') }),
      control('root-path', 'root has a safe PATH', 'not_judged', { outcome: 'unknown', observed: 'Needs a person' }),
      control('ssh-ciphers', 'SSH uses strong ciphers', 'meets', { outcome: 'met', observed: 'Ciphers are strong' }),
    ],
  }
}

const controlsPath = 'GET /api/projects/1/standards/3/servers/2/controls'
const exceptionsPath = 'GET /api/projects/1/tasks/3/control-exceptions'

function page(c: StandardCell = cell(), exceptions: Answer = { body: { exceptions: [] } }, controls: Answer = { body: reply() }, more: Record<string, Answer> = {}): Record<string, Answer> {
  return {
    'GET /api/projects/1/standards': { body: grid(c) },
    'GET /api/projects/1/approvals?status=pending': { body: { approvals: [] } },
    [controlsPath]: controls,
    [exceptionsPath]: exceptions,
    ...more,
  }
}

describe('standard exceptions list and controls layout', () => {
  test('does not ask for exceptions while folded, nor when the cell has no evidence', async () => {
    const apiNoEv = stub(page(cell({ evidence: null })))
    await mount('/projects/1/standards/3/2', apiNoEv)
    expect($('.ctl-exceptions')).toBeNull()
    expect(apiNoEv.calls.some((c) => c.path.includes('control-exceptions'))).toBe(false)

    const api = stub(page())
    await mount('/projects/1/standards/3/2', api)
    expect($('.ctl-exceptions')).not.toBeNull()
    expect(api.calls.some((c) => c.path.includes('control-exceptions'))).toBe(false)
    await click($('.ctl-exceptions .fold-btn'))
    expect(api.calls.filter((c) => c.path.includes('control-exceptions'))).toHaveLength(1)
    expect(text($('.ctl-exceptions'))).toContain('No exceptions have been recorded for this standard.')
  })

  test('groups exceptions in order Active, Ended, Revoked and marks expiring ones', async () => {
    setSystemTime(new Date(2026, 11, 21, 10, 0, 0))
    try {
      const list = [
        exc(1, 'sudo-password', 'active', '2026-12-21T12:00:00Z'),
        exc(2, 'ssh-maxauthtries', 'active', '2027-01-20T12:00:00Z'),
        exc(3, 'far-future', 'active', '2027-01-21T12:00:00Z'),
        exc(4, 'old-one', 'expired', '2026-12-01T12:00:00Z'),
        exc(5, 'revoked-one', 'revoked', '2027-02-01T12:00:00Z', { revoked_at: '2026-12-10T12:00:00Z', revoked_by: dana }),
      ]
      expect(endsWord(list[0]!)).toBe('Ends today')
      expect(endsWord(list[1]!)).toBe('Ends in 30 days')
      expect(endsWord(list[2]!)).toBe('')

      await mount('/projects/1/standards/3/2', stub(page(cell(), { body: { exceptions: list } })))
      await click($('.ctl-exceptions .fold-btn'))
      expect($$('.ctl-exceptions .ctl-group h3').map(text)).toEqual(['Active (3)', 'Ended (1)', 'Revoked (1)'])
      expect(text($('[data-exception="1"]'))).toContain('Ends today')
      expect(text($('[data-exception="2"]'))).toContain('Ends in 30 days')
      expect(text($('[data-exception="3"]'))).not.toContain('Ends in')
      expect(text($('[data-exception="1"]'))).toContain('sudo asks for a password')
      expect(text($('[data-exception="4"]'))).toContain('old-one')
    } finally {
      setSystemTime()
    }
  })

  test('viewer sees no Revoke in the list; admin revokes and reloads list and panel', async () => {
    const list = [exc(11, 'sudo-password', 'active', '2027-03-01T12:00:00Z')]
    const viewerApi = stub(page(cell(), { body: { exceptions: list } }))
    await mount('/projects/1/standards/3/2', viewerApi, 'viewer')
    await click($('.ctl-exceptions .fold-btn'))
    expect(byText('.ctl-exceptions button', 'Revoke')).toBeNull()

    const adminApi = stub(page(cell(), { body: { exceptions: list } }, { body: reply() }, {
      'POST /api/projects/1/tasks/3/control-exceptions/11/revoke': { body: { ...list[0], state: 'revoked' } },
    }))
    await mount('/projects/1/standards/3/2', adminApi, 'admin')
    await click($('.ctl-exceptions .fold-btn'))
    await click(byText('.ctl-exceptions button', 'Revoke'))
    expect(adminApi.calls.filter((c) => c.method === 'POST').map((c) => c.path)).toEqual(['/api/projects/1/tasks/3/control-exceptions/11/revoke'])
    expect(adminApi.calls.filter((c) => c.method === 'GET' && c.path.includes('control-exceptions'))).toHaveLength(2)
    expect(adminApi.calls.filter((c) => c.method === 'GET' && c.path.includes('/controls'))).toHaveLength(2)
  })

  test('shows error and Try again when loading exceptions fails', async () => {
    let fail = true
    const api = stub(page(cell(), () => (fail ? apiError(500, 'internal_error', 'Database busy.') : { body: { exceptions: [] } })))
    await mount('/projects/1/standards/3/2', api)
    await click($('.ctl-exceptions .fold-btn'))
    expect(text($('.ctl-exceptions'))).toContain('Database busy.')
    fail = false
    await click(byText('.ctl-exceptions button', 'Try again'))
    expect(text($('.ctl-exceptions'))).toContain('No exceptions have been recorded for this standard.')
  })

  test('controls panel comes before action bar, Current appears only when current, and each fold opens only itself', async () => {
    await mount('/projects/1/standards/3/2', stub(page()))
    const ctl = $('aside.rail .ctl')!
    const abar = $('aside.rail .abar')!
    expect(ctl.compareDocumentPosition(abar) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()
    expect(text(ctl)).toContain('Current.')
    expect(text($('[data-control="ssh-maxauthtries"] .ctl-refs'))).toContain('Ubuntu 24.04 only.')

    await click(byText('aside.rail .ctl-counts button', 'Show'))
    expect($('[data-control="root-path"]')).not.toBeNull()
    expect($('[data-control="ssh-ciphers"]')).toBeNull()

    await mount('/projects/1/standards/3/2', stub(page(cell(), { body: { exceptions: [] } }, { body: reply({ current: false }) })))
    expect(text($('aside.rail .ctl'))).not.toContain('Current.')
  })

  test('reason limit counts UTF-8 bytes and shows remaining count below 50', async () => {
    const threeByte = '€'
    expect(checkForm({ reason: threeByte.repeat(167), owner: '7', expires: '2027-01-01' }, new Date(2026, 11, 21)).reason).toBe('Keep the reason to 500 bytes or fewer.')
    expect(checkForm({ reason: threeByte.repeat(166), owner: '7', expires: '2027-01-01' }, new Date(2026, 11, 21))).toEqual({})

    await mount('/projects/1/standards/3/2', stub(page()))
    await click(byText('[data-control="ssh-maxauthtries"] button', 'Accept on this server'))
    await setValue('#ctl-reason', 'a'.repeat(450))
    expect($('.ctl-bytes')).toBeNull()
    await setValue('#ctl-reason', 'a'.repeat(451))
    expect(text($('.ctl-bytes'))).toBe('49 bytes left')
    await setValue('#ctl-reason', threeByte.repeat(166))
    expect(text($('.ctl-bytes'))).toBe('2 bytes left')
  })

  test('no percent sign or banned words appear in rendered exceptions or controls', async () => {
    const list = [exc(1, 'sudo-password', 'active', '2027-01-10T12:00:00Z')]
    await mount('/projects/1/standards/3/2', stub(page(cell(), { body: { exceptions: list } })))
    await click($('.ctl-exceptions .fold-btn'))
    const said = text($('aside.rail')).toLowerCase()
    for (const banned of ['compliant', 'compliance score', 'pass rate', 'certified', '%']) expect(said).not.toContain(banned)
  })
})
