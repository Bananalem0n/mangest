import { describe, expect, test } from 'bun:test'
import type { Control, ControlsReply, StandardCell, StandardsGrid } from '../api/types.ts'
import { $, $$, apiError, bar, byText, click, domForThisFile, hang, mount, setValue, stub, submit, text, type Answer } from '../test/harness.tsx'
import { checkForm, countsLine, expiresAt, expiryRange } from './controls-words.ts'
import { sentence } from './words.ts'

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

const ref = { source: 'CIS Ubuntu Linux 24.04 LTS Benchmark', edition: 'v1.0.0', profile: 'Level 1 - Server', reference: '5.1.6', status: 'unverified' as const, limitations: '' }
const control = (id: string, title: string, shown: Control['shown'], more: Partial<Control> = {}): Control => ({
  id, title, shown, outcome: null, observed: '', expected: '', exception: null, references: [], ...more,
})
const dana = { id: 7, name: 'Dana' }
const exception = { id: 11, control_id: 'sudo-password', server_id: 2, reason: 'mangest signs in this way.', owner: dana, expires_at: '2027-03-01T12:00:00Z', created_at: hourAgo, created_by: dana, state: 'active' as const }

function reply(more: Partial<ControlsReply['report']> = {}): ControlsReply {
  return {
    report: { status: 'accepted', message: '', run_id: 42, task_version: 2, commit_hash: 'abc1234', observed_at: hourAgo, current: true, earlier: false, ...more },
    controls: [
      control('ssh-maxauthtries', 'SSH allows 4 tries or fewer', 'not_met', { outcome: 'not_met', observed: 'MaxAuthTries is 6', expected: '4 or fewer', references: [ref] }),
      control('sudo-password', 'sudo asks for a password', 'accepted_exception', { outcome: 'not_met', observed: 'not for ubuntu', expected: 'always', exception }),
      control('root-path', 'root has a safe PATH', 'not_judged', { outcome: 'unknown', observed: 'Needs a person to check root’s PATH' }),
      control('ssh-ciphers', 'SSH uses strong ciphers', 'meets', { outcome: 'met', observed: 'Ciphers are strong' }),
      control('ssh-macs', 'SSH uses strong MACs', 'meets', { outcome: 'met' }),
    ],
  }
}

const controlsPath = 'GET /api/projects/1/standards/3/servers/2/controls'
function page(c: StandardCell = cell(), controls: Answer = { body: reply() }, more: Record<string, Answer> = {}): Record<string, Answer> {
  return {
    'GET /api/projects/1/standards': { body: grid(c) },
    'GET /api/projects/1/approvals?status=pending': { body: { approvals: [] } },
    [controlsPath]: controls,
    'GET /api/projects/1/access': { body: { people: [{ user: { id: 7, email: 'dana@example.test', display_name: 'Dana', is_owner: false, disabled: false, created_at: '' }, role: 'admin', own_role: 'admin', groups: [] }], groups: [] } },
    ...more,
  }
}

const gets = (api: ReturnType<typeof stub>, path: string) => api.calls.filter((c) => c.method === 'GET' && c.path === path).length
const usualBar = ['Check Sign-in report on web-1 now', 'Open run 42, the last check', 'Open the task Sign-in report']

describe('the controls of one check on one server', () => {
  test('without evidence the rail is as before and asks for no controls', async () => {
    for (const ev of [undefined, null]) {
      const c = cell({ evidence: ev })
      if (ev === undefined) delete c.evidence
      const api = stub(page(c))
      await mount('/projects/1/standards/3/2', api)
      expect(api.calls.some((k) => k.path.includes('/controls'))).toBe(false)
      expect($('aside.rail .ctl')).toBeNull()
      expect(text($('aside.rail .ph-line'))).toContain('Open the run to see whether it found a problem or could not finish.')
      expect(bar('aside.rail')).toEqual(usualBar)
    }
  })

  test('a failed cell with an accepted report says how many settings are not met', async () => {
    await mount('/projects/1/standards/3/2', stub(page(cell({ evidence: evidence({ counts: { ...counts, not_met: 3 } }) }))))
    expect(text($('aside.rail .ph-line'))).toMatch(/^The check found 3 settings not met on web-1, .+\.$/)
    expect(sentence(cell(), 'web-1')).toMatch(/^The check found 1 setting not met on web-1, /)
    for (const status of ['rejected', 'missing', 'none'] as const)
      expect(sentence(cell({ evidence: evidence({ status }) }), 'web-1')).toContain('Open the run to see whether it found a problem or could not finish.')
  })

  test('says it is loading, and says so when the call fails', async () => {
    await mount('/projects/1/standards/3/2', stub(page(cell(), hang)))
    expect(text($('aside.rail .ctl'))).toBe('Loading the settings the check reported…')
    await mount('/projects/1/standards/3/2', stub(page(cell(), apiError(500, 'internal_error', 'Something went wrong in mangest.'))))
    expect(text($('aside.rail .ctl'))).toContain('mangest could not load the settings the check reported. Something went wrong in mangest.')
    expect(byText('aside.rail .ctl button', 'Try again')).not.toBeNull()
  })

  test('groups controls: not met, accepted exception, the counts, then Meets folded', async () => {
    await mount('/projects/1/standards/3/2', stub(page()))
    expect($$('aside.rail .ctl > *').map((e) => e.getAttribute('data-group') ?? e.className)).toEqual(['pg-foot', 'Not met', 'Accepted exception', 'pg-foot ctl-counts', 'ctl-meets'])
    expect(text($('[data-control="ssh-maxauthtries"] .ctl-row'))).toBe('SSH allows 4 tries or fewer: MaxAuthTries is 6 (wants 4 or fewer)')
    expect(text($('[data-control="sudo-password"]'))).toContain('Accepted until 2027-03-01, owner Dana: “mangest signs in this way.”')
    expect(text($('aside.rail .ctl-counts'))).toBe('Could not read 0 · Not judged 1 Show · Not reported 0 · Not applicable 0')
    expect(text($('aside.rail .ctl-meets'))).toBe('Meets 2 Show')
    expect($('[data-control="ssh-ciphers"]')).toBeNull()
    await click(byText('aside.rail .ctl-meets button', 'Show'))
    expect(text($('[data-control="ssh-ciphers"]'))).toBe('SSH uses strong ciphers: Ciphers are strong')
    expect($$('aside.rail .ctl h3').map(text)).toEqual(['Not met (1)', 'Accepted exception (1)', 'Meets (2)'])
    expect(bar('aside.rail')).toEqual(usualBar)
  })

  test('says old, earlier and refused reports in words, never blended', async () => {
    await mount('/projects/1/standards/3/2', stub(page(cell(), { body: reply({ current: false }) })))
    expect(text($('aside.rail .ctl'))).toContain('These findings are from an older check. Check again to refresh them.')
    await mount('/projects/1/standards/3/2', stub(page(cell(), { body: reply({ earlier: true }) })))
    expect(text($('aside.rail .ctl'))).toMatch(/From an earlier run, .+\./)
    expect(text($('aside.rail .ctl'))).not.toContain('older check')
    const message = 'The check wrote its findings in a form mangest does not read, so they are not shown. Open the run’s artifacts to see what it wrote.'
    for (const status of ['rejected', 'missing'] as const) {
      await mount('/projects/1/standards/3/2', stub(page(cell({ evidence: evidence({ status }) }), { body: reply({ status, message }) })))
      expect(text($('aside.rail .ctl'))).toBe(message)
      expect($('aside.rail [data-control]')).toBeNull()
    }
  })

  test('lists each reference with its status in words, and nothing without one', async () => {
    await mount('/projects/1/standards/3/2', stub(page()))
    expect($$('[data-control="ssh-maxauthtries"] .ctl-refs li').map(text)).toEqual(['CIS Ubuntu Linux 24.04 LTS Benchmark v1.0.0, Level 1 - Server, 5.1.6 (unverified)'])
    expect($('[data-control="sudo-password"] .ctl-refs')).toBeNull()
  })

  test('an admin accepts a not-met control on this server, then both lists load again', async () => {
    const posted = { status: 201, body: { ...exception, id: 12, control_id: 'ssh-maxauthtries' } }
    const api = stub(page(cell(), { body: reply() }, { 'POST /api/projects/1/tasks/3/control-exceptions': posted }))
    await mount('/projects/1/standards/3/2', api)
    await click(byText('[data-control="ssh-maxauthtries"] button', 'Accept on this server'))
    expect(text($('dialog h2'))).toBe('Accept on web-1?')
    const { min } = expiryRange()
    await setValue('#ctl-reason', '  The firewall allows only the bastion.  ')
    await setValue('#ctl-owner', '7')
    await setValue('#ctl-expires', min)
    await submit('dialog form')
    expect(api.calls.find((c) => c.method === 'POST')?.body).toEqual({
      control_id: 'ssh-maxauthtries', server_id: 2, reason: 'The firewall allows only the bastion.', owner_user_id: 7, expires_at: expiresAt(min),
    })
    expect($('dialog')).toBeNull()
    expect(gets(api, '/api/projects/1/standards/3/servers/2/controls')).toBe(2)
    expect(gets(api, '/api/projects/1/standards')).toBe(2)
  })

  test('the dialog refuses an empty reason or no date without sending, and shows the server’s refusal', async () => {
    const refusal = apiError(422, 'exception_owner_not_member', 'Dana is no longer in this project. Choose someone who is.')
    const api = stub(page(cell(), { body: reply() }, { 'POST /api/projects/1/tasks/3/control-exceptions': refusal }))
    await mount('/projects/1/standards/3/2', api)
    await click(byText('[data-control="ssh-maxauthtries"] button', 'Accept on this server'))
    await submit('dialog form')
    expect(text($('#ctl-reason-e'))).toBe('Say why this setting may stay as it is.')
    expect(text($('#ctl-expires-e'))).toBe('Choose the day this exception ends.')
    await setValue('#ctl-reason', 'Bastion only.')
    await setValue('#ctl-owner', '7')
    await submit('dialog form')
    expect(api.calls.some((c) => c.method === 'POST')).toBe(false)
    await setValue('#ctl-expires', expiryRange().max)
    await submit('dialog form')
    expect(api.calls.filter((c) => c.method === 'POST')).toHaveLength(1)
    expect(text($('dialog .problem'))).toBe('Dana is no longer in this project. Choose someone who is.')
  })

  test('the expiry must be after today and at most 365 days ahead', () => {
    const now = new Date(2026, 11, 21, 10)
    const ok = { reason: 'x', owner: '7' }
    expect(expiryRange(now)).toEqual({ min: '2026-12-22', max: '2027-12-21' })
    expect(checkForm({ ...ok, expires: '2026-12-21' }, now).expires).toBe('Choose a day after today and at most 365 days ahead.')
    expect(checkForm({ ...ok, expires: '2027-12-22' }, now).expires).toBe('Choose a day after today and at most 365 days ahead.')
    expect(checkForm({ ...ok, expires: '2027-12-21' }, now)).toEqual({})
    expect(checkForm({ ...ok, reason: 'x'.repeat(501), expires: '2027-01-01' }, now).reason).toBe('Keep the reason to 500 bytes or fewer.')
  })

  test('an admin revokes an exception after one confirm step, then both lists load again', async () => {
    const api = stub(page(cell(), { body: reply() }, { 'POST /api/projects/1/tasks/3/control-exceptions/11/revoke': { body: { ...exception, state: 'revoked' } } }))
    await mount('/projects/1/standards/3/2', api)
    await click(byText('[data-control="sudo-password"] button', 'Revoke'))
    expect(api.calls.some((c) => c.method === 'POST')).toBe(false)
    await click(byText('dialog button', 'Revoke'))
    expect(api.calls.filter((c) => c.method === 'POST').map((c) => c.path)).toEqual(['/api/projects/1/tasks/3/control-exceptions/11/revoke'])
    expect(gets(api, '/api/projects/1/standards/3/servers/2/controls')).toBe(2)
    expect(gets(api, '/api/projects/1/standards')).toBe(2)
  })

  test('a viewer or an operator sees no Accept and no Revoke', async () => {
    for (const role of ['viewer', 'operator'] as const) {
      const api = stub(page())
      await mount('/projects/1/standards/3/2', api, role)
      expect($('[data-control="ssh-maxauthtries"]')).not.toBeNull()
      expect(byText('aside.rail button', 'Accept on this server')).toBeNull()
      expect(byText('aside.rail button', 'Revoke')).toBeNull()
      expect(api.calls.some((c) => c.path.endsWith('/access'))).toBe(false)
    }
  })

  test('says no score, percentage or claim of compliance', async () => {
    await mount('/projects/1/standards/3/2', stub(page()))
    await click(byText('aside.rail .ctl-meets button', 'Show'))
    const said = text($('aside.rail .ctl')).toLowerCase()
    for (const banned of ['compliant', 'score', 'pass rate', 'certified', '%']) expect(said).not.toContain(banned)
    expect(countsLine(reply().controls)).not.toContain('%')
  })
})
