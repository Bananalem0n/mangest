import { describe, expect, test } from 'bun:test'
import type { ApprovalReview, RunApproval } from '../api/types.ts'
import { $, $$, apiError, at, bar, byText, click, domForThisFile, facts, hang, labelled, mount, opened, project, setValue, stub, summaries, task, text } from '../test/harness.tsx'

domForThisFile()

// The person signed in is user 1, Rina Halim.
function request(id: number, more: Partial<RunApproval> = {}): RunApproval {
  return {
    id,
    project_id: 1,
    kind: 'run',
    task_id: 3,
    task_name: 'Restart the web tier',
    task_version: 4,
    current_task_version: 4,
    schedule_id: null,
    schedule_name: '',
    server_ids: [1],
    server_names: ['web-1'],
    values: {},
    dry_run: false,
    show_diff: false,
    use_last_commit: false,
    status: 'pending',
    requested_by: 2,
    requester_name: 'Sari Dewi',
    created_at: '2026-12-12T02:00:00Z',
    expires_at: '2026-12-13T02:00:00Z',
    decided_by: null,
    decider_name: '',
    decided_at: null,
    note: '',
    run_id: null,
    may_decide: true,
    commit: '9f2c4e1a7b3d5f60812c4e6a8b0d2f4a6c8e0b2d',
    ...more,
  }
}

const srv = (id: number, name: string, env: { id: number; name: string; protected: boolean }) => ({
  id, name, connection: 'local', address: '', ssh_user: '', ssh_port: 0, ssh_key_path: '', groups: [], uses_sudo: false, created_at: '', test: null,
  environment: env, origin: 'manual', inventory_source_id: null, in_inventory: true, left_inventory_at: null, status: 'ready', status_reason: '',
})
const production = { id: 1, name: 'Production', protected: true }

/** pending is the page's stubs: every request (the page splits Waiting and Decided), and the pending ones the menu counts. */
const pending = (list: RunApproval[]) => ({
  'GET /api/projects/1': { body: project('admin') },
  'GET /api/projects/1/approvals': { body: { approvals: list } },
  'GET /api/projects/1/approvals?status=pending': { body: { approvals: list.filter((a) => a.status === 'pending') } },
  'GET /api/projects/1/servers': { body: { servers: [srv(1, 'web-1', production), srv(2, 'web-2', production)] } },
  'GET /api/projects/1/environments': { body: { environments: [{ ...production, require_approval: true, position: 0 }] } },
  'GET /api/projects/1/tasks': {
    body: {
      tasks: [
        task(3, 'Restart the web tier', {
          fields: [
            { variable: 'service', label: 'Service', kind: 'choice', default: 'nginx', choices: ['nginx', 'php-fpm'], help: '', required: false },
            { variable: 'wait_healthy', label: 'Wait for the health check between servers', kind: 'yes_no', default: true, choices: [], help: '', required: false },
          ],
        }),
      ],
    },
  },
})
const hours = (h: number) => new Date(Date.now() + h * 3600e3).toISOString()

/** review is GET …/approvals/{id}/review (docs/api-execution.md, 8.1): a token, and what mangest compared and could not. */
function review(more: Partial<ApprovalReview> = {}): ApprovalReview {
  return {
    review_token: 'r_tok',
    expires_at: '2026-12-12T04:15:00Z',
    as_of_sync: { commit: '9f2c4e1a7b3d5f60812c4e6a8b0d2f4a6c8e0b2d', synced_at: '2026-12-12T01:00:00Z', complete: true },
    baseline: null,
    candidate: { approval_id: 7, commit: '9f2c4e1a7b3d5f60812c4e6a8b0d2f4a6c8e0b2d', task_version: 4 },
    actual: { commit: '9f2c4e1a7b3d5f60812c4e6a8b0d2f4a6c8e0b2d', binding_matches_candidate: true },
    targets: [],
    identity: [],
    sections: [],
    unknown: [],
    not_bound: 'The Ansible version, collections installed on this machine, the process environment and lookups at run time are not part of an approval.',
    not_evaluated: 'mangest compared files and settings. It did not run Ansible, so it cannot say what the playbook will do.',
    decision: { may_approve: true, self_review: false },
    ...more,
  }
}
const reviewOf = (id: number, more: Partial<ApprovalReview> = {}) => ({ [`GET /api/projects/1/approvals/${id}/review`]: { body: review(more) } })

describe('the Approvals page', () => {
  const stopped = { ...project('admin'), emergency_stop: { engaged_at: '2026-12-19T00:00:00Z', engaged_by: 1, engaged_by_name: 'Admin', reason: 'maintenance', revision: 7 } }
  test('an external stop between list and review blocks run approval, not refusal', async () => {
    let active = false
    const api = stub({
      ...pending([request(7)]), ...reviewOf(7),
      'GET /api/projects/1': () => ({ body: active ? stopped : project('admin') }),
    })
    await mount('/projects/1/approvals', api)
    active = true
    await click($('button[aria-label="Approve and start Restart the web tier"]'))
    expect(text($('.emergency-stop'))).toContain('maintenance')
    expect(text($('dialog'))).toContain('Release the emergency stop')
    expect(($('button[aria-label^="Approve and start"]') as HTMLButtonElement).disabled).toBe(true)
    expect(byText('aside.rail button', 'Approve and start')).toBeNull()
    expect(($('button[aria-label^="Refuse"]') as HTMLButtonElement).disabled).toBe(false)
    expect(api.calls.some(c => c.method === 'POST')).toBe(false)
  })
  test('Emergency stop blocks approval-run accept action while stopped', async () => {
    await mount('/projects/1/approvals/7/approve', stub({
      ...pending([request(7)]),
      'GET /api/projects/1': { body: { id: 1, slug: 'p', name: 'Platform', description: '', admins_manage_groups: false, role: 'operator', created_at: '', emergency_stop: { engaged_at: '2026-12-19T00:00:00Z', engaged_by: 1, engaged_by_name: 'Admin', reason: 'maintenance', revision: 7 } } },
      'GET /api/health': { body: { status: 'ok', stuck_runs: [] } },
      ...reviewOf(7),
    }), 'operator')
    expect(text($('dialog'))).toContain('Release the emergency stop before accepting a run.')
    expect($('dialog button[type="submit"]')).toBeNull()
  })
  test('says it is loading, under its heading and tabs', async () => {
    await mount('/projects/1/approvals', stub({ ...pending([]), 'GET /api/projects/1/approvals': hang }))
    expect(text($('main h1'))).toBe('Approvals')
    expect($$('[role="tab"]')).toHaveLength(2)
    expect(text($('main .card'))).toBe('Loading the requests…')
  })

  test('says when nothing waits, in plain words', async () => {
    await mount('/projects/1/approvals', stub(pending([])))
    expect(text($('main .card'))).toBe('Nothing is waiting. When a run needs a second person, the request shows here and its count shows in the menu.')
    expect(text($('main .sub'))).toBe('A run on servers in Production, a dry run too, waits here until a second person approves it. A request expires 24 hours after it is made.')
  })

  test('shows a failed load and tries again', async () => {
    let fail = true
    const api = stub({
      ...pending([]),
      'GET /api/projects/1/approvals': () => (fail ? apiError(500, 'internal_error', 'The database is busy.') : { body: { approvals: [] } }),
    })
    await mount('/projects/1/approvals', api)
    expect(text($('main .card'))).toContain('mangest could not load the requests. The database is busy.')
    fail = false
    await click(byText('button', 'Try again'))
    expect(text($('main'))).toContain('Nothing is waiting')
  })

  test('counts Waiting and Decided on the tabs', async () => {
    await mount('/projects/1/approvals', stub(pending([request(7), request(8), request(5, { status: 'rejected' })])))
    expect($$('[role="tab"]').map(text)).toEqual(['Waiting2', 'Decided1'])
  })

  test('lets the approver approve and start, in the dialog, with a note', async () => {
    const api = stub({
      ...pending([request(7, { server_ids: [1, 2], server_names: ['web-1', 'web-2'], values: { service: 'nginx', wait_healthy: true }, show_diff: true })]),
      ...reviewOf(7),
      'POST /api/projects/1/approvals/7/approve': { status: 202, body: { approval: request(7, { status: 'approved', run_id: 41, decider_name: 'Rina Halim', decided_at: '2026-12-12T04:00:00Z' }), run: { id: 41 } } },
    })
    await mount('/projects/1/approvals', api)
    expect($('button[aria-label="Refuse Sari Dewi\'s request for Restart the web tier"]')).not.toBeNull()
    await click($('button[aria-label="Approve and start Restart the web tier"]'))
    expect(at.path).toBe('/projects/1/approvals/7/approve')
    expect(text($('dialog h2'))).toBe('Approve and start Restart the web tier?')
    expect(text($('dialog .sheet-head p'))).toContain('It starts now, recorded as started by Sari Dewi; you are recorded as the approver.')
    expect(text($('dialog .cf-list h3'))).toBe('Production (2)')
    expect($$('dialog .cf-list li').map(text)).toEqual(['web-1', 'web-2'])
    const f = facts('dialog')
    expect(f['Task']).toBe('Restart the web tier, version 4')
    expect(f['Values']).toBe('Service: nginxWait for the health check between servers: Yes')
    expect(f['Options']).toBe('Real run, shows changes')
    expect(text($('label[for="ap-note"]'))).toBe('Note for Sari (optional)')
    await setValue('#ap-note', 'checked the servers')
    await click(byText('dialog button', 'Approve and start'))
    const call = api.calls.find((c) => c.method === 'POST')
    expect(call?.path).toBe('/api/projects/1/approvals/7/approve')
    // docs/api-execution.md, 8.2: the token of the review the dialog opened, never an empty body.
    expect(call?.body).toEqual({ review_token: 'r_tok', accept_unknown: false, note: 'checked the servers' })
    expect(at.path).toBe('/projects/1/approvals/7')
    expect(text($('aside.rail'))).toContain('It started run #41, recorded as started by Sari Dewi.')
    expect(text($('#toast'))).toBe('Approved. Run #41 started, recorded as started by Sari Dewi.')
  })

  test('opens a request and its dialog at their own address, and closes it on Cancel', async () => {
    await mount('/projects/1/approvals/7/approve', stub(pending([request(7), request(8)])))
    expect(text($('dialog h2'))).toBe('Approve and start Restart the web tier?')
    expect($('tr[aria-label="Show request 7, Restart the web tier"]')!.getAttribute('aria-current')).toBe('true')
    await click(byText('dialog button', 'Cancel'))
    expect(at.path).toBe('/projects/1/approvals/7')
    expect($('dialog')).toBeNull()
  })

  test('shows servers by environment, values by label and the hours left in the panel', async () => {
    await mount('/projects/1/approvals/7', stub(pending([request(7, { values: { service: 'nginx' }, expires_at: hours(20.2) })])))
    const f = facts('aside.rail')
    expect(f['Servers']).toBe('Production: web-1')
    expect(f['Values']).toContain('Service: nginx')
    expect(f['Expires']).toMatch(/20 h left$/)
    expect(text($('tbody tr'))).toContain('20 h left')
    expect(text($('tbody tr'))).toContain('web-1 Production')
  })

  test('shows the count of requests the person may decide in the menu', async () => {
    await mount('/projects/1/approvals', stub(pending([request(7), request(8, { may_decide: false, requested_by: 1 })])))
    expect(text($('nav .nav-count'))).toBe('1')
  })

  test("shows the asker's own request as Yours, with Withdraw and no Approve", async () => {
    const api = stub({
      ...pending([request(7, { requested_by: 1, requester_name: 'Rina Halim', may_decide: false })]),
      'POST /api/projects/1/approvals/7/reject': { body: request(7, { requested_by: 1, requester_name: 'Rina Halim', status: 'cancelled', decided_at: '2026-12-12T04:00:00Z' }) },
    })
    await mount('/projects/1/approvals', api)
    expect(text($('tbody'))).toContain('Yours')
    expect($('button[aria-label="Approve and start Restart the web tier"]')).toBeNull()
    expect(text($('aside.rail'))).toContain('Waiting for a second person. You cannot approve your own request; a project admin, or an operator who may run on Production, can.')
    await click($('button[aria-label="Withdraw your request for Restart the web tier"]'))
    expect(text($('dialog h2'))).toBe('Withdraw your request?')
    expect(byText('dialog button', 'Keep waiting')).not.toBeNull()
    await click(byText('dialog button', 'Withdraw'))
    expect(api.calls.some((c) => c.path === '/api/projects/1/approvals/7/reject')).toBe(true)
    expect(text($('aside.rail'))).toContain('You withdrew this request. Nothing ran.')
  })

  test('refuses with a note the requester sees', async () => {
    const api = stub({
      ...pending([request(7)]),
      'POST /api/projects/1/approvals/7/reject': { body: request(7, { status: 'rejected', decider_name: 'Rina Halim', decided_at: '2026-12-12T04:00:00Z', note: 'Not today.' }) },
    })
    await mount('/projects/1/approvals/7/refuse', api)
    expect(text($('dialog h2'))).toBe("Refuse Sari Dewi's request?")
    expect(text($('label[for="rf-note"]'))).toBe('Why (Sari sees this)')
    await setValue('#rf-note', 'Not today.')
    await click(byText('dialog button', 'Refuse'))
    expect(api.calls.find((c) => c.method === 'POST')?.body).toEqual({ note: 'Not today.' })
    expect(text($('aside.rail'))).toContain('Refused by Rina Halim: “Not today.”')
  })

  test('offers only Refuse when the task changed since the request', async () => {
    await mount('/projects/1/approvals', stub(pending([request(7, { task_version: 3, current_task_version: 4 })])))
    expect($('button[aria-label="Approve and start Restart the web tier"]')).toBeNull()
    expect($('button[aria-label="Refuse Sari Dewi\'s request for Restart the web tier"]')).not.toBeNull()
    expect(text($('tbody'))).toContain('Task changed since')
    expect(text($('aside.rail'))).toContain(
      'Restart the web tier changed since Sari asked: it is at version 4 now, and the request is for version 3. It cannot be approved; refuse it, and Sari can ask again.',
    )
    expect(facts('aside.rail')['Task']).toContain('now version 4')
    expect(byText('aside.rail button', 'Approve and start')).toBeNull()
  })

  test('shows the refusal of task_changed in plain words', async () => {
    const api = stub({
      ...pending([request(7)]),
      ...reviewOf(7),
      'POST /api/projects/1/approvals/7/approve': apiError(409, 'task_changed', 'The task was changed after this request was made, so approving it would run something else.'),
    })
    await mount('/projects/1/approvals/7/approve', api)
    await click(byText('dialog button', 'Approve and start'))
    expect(text($('[role="alert"]'))).toContain('The task was changed after this request was made')
  })

  // D9's "the run uses the commit current when it starts" is no longer true of a bound request (docs/api-execution.md, 6.1), and nothing claims more:
  // the dialog says what mangest compared and that it did not run Ansible.
  test('shows the commit mangest had, and what the review did not evaluate', async () => {
    await mount('/projects/1/approvals/7/approve', stub({ ...pending([request(7)]), ...reviewOf(7) }))
    expect(facts('aside.rail')['Commit']).toBe('9f2c4e1a7b3d')
    expect(text($('dialog'))).toContain('mangest had commit 9f2c4e1a7b3d when this was asked for')
    expect(text($('dialog'))).not.toContain('the run uses the commit current when it starts')
    expect(text($('dialog'))).toContain('It did not run Ansible, so it cannot say what the playbook will do.')
    expect(text($('dialog'))).toContain('are not part of an approval')
  })

  test('offers approve only once the review is open, and never without its token', async () => {
    const api = stub({ ...pending([request(7)]), 'GET /api/projects/1/approvals/7/review': hang })
    await mount('/projects/1/approvals/7/approve', api)
    expect(text($('dialog'))).toContain('Opening the review…')
    expect((byText('dialog button', 'Approve and start') as HTMLButtonElement).disabled).toBe(true)
    await click(byText('dialog button', 'Approve and start'))
    expect(api.calls.some((c) => c.method === 'POST')).toBe(false)
  })

  test('asks to accept the unknown part of a candidate before approve', async () => {
    const api = stub({
      ...pending([request(7, { kind: 'schedule', schedule_id: 3, schedule_name: 'Nightly', role: 'candidate' })]),
      'GET /api/projects/1': { body: stopped },
      'GET /api/projects/1/tasks/3/schedules': { body: { schedules: [] } },
      ...reviewOf(7, {
        baseline: { approval_id: 5, commit: '1111111aaaaaaa', task_version: 3 },
        unknown: [{ what: 'changes since the approved revision', why: 'not compared in this version' }],
      }),
      'POST /api/projects/1/approvals/7/approve': { body: { approval: request(7, { status: 'approved' }), schedule: {} } },
    })
    await mount('/projects/1/approvals/7/approve', api)
    expect(text($('dialog'))).toContain('It replaces the approved revision at commit 1111111')
    expect(text($('dialog'))).toContain('Unknown: changes since the approved revision (not compared in this version).')
    const approve = byText('dialog button', 'Approve') as HTMLButtonElement
    expect(approve.disabled).toBe(true)
    await click($('dialog input[type="checkbox"]'))
    expect(approve.disabled).toBe(false)
    await click(approve)
    expect(api.calls.find((c) => c.method === 'POST')?.body).toEqual({ review_token: 'r_tok', accept_unknown: true })
  })

  test('refuses a binding mismatch even after unknowns are acknowledged and on keyboard submit', async () => {
    const api = stub({
      ...pending([request(7)]),
      ...reviewOf(7, {
        actual: { commit: '9f2c4e1a7b3d5f60812c4e6a8b0d2f4a6c8e0b2d', binding_matches_candidate: false },
        unknown: [{ what: 'the live binding', why: 'not the candidate' }],
      }),
    })
    await mount('/projects/1/approvals/7/approve', api)
    expect(text($('dialog'))).toContain('A server, login, credential or setting changed since this was asked for, so approving it would be refused.')
    const approve = byText('dialog button', 'Approve and start') as HTMLButtonElement
    expect(approve.disabled).toBe(true)
    await click($('dialog input[type="checkbox"]'))
    expect(approve.disabled).toBe(true)
    $('dialog form')!.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }))
    expect(api.calls.some((c) => c.method === 'POST')).toBe(false)
  })

  test('a stale review is not sent again: the person looks again', async () => {
    const api = stub({
      ...pending([request(7)]),
      ...reviewOf(7),
      'POST /api/projects/1/approvals/7/approve': apiError(409, 'review_stale', 'What you reviewed is no longer what this request would run.', { review_token: 'r_new' }),
    })
    await mount('/projects/1/approvals/7/approve', api)
    await click(byText('dialog button', 'Approve and start'))
    expect(text($('[role="alert"]'))).toContain('What you reviewed changed, or your review is too old. Open the request again')
    expect(api.calls.filter((c) => c.method === 'POST')).toHaveLength(1)
    expect($('dialog')).toBeNull()
  })

  test('lets the asker approve their own request as a self-review, where the environments allow it', async () => {
    const api = stub({
      ...pending([request(7, { requested_by: 1, requester_name: 'Rina Halim', may_decide: true })]),
      ...reviewOf(7, { decision: { may_approve: true, self_review: true } }),
      'POST /api/projects/1/approvals/7/approve': {
        status: 202,
        body: { approval: request(7, { requested_by: 1, status: 'approved', independent: false, decider_name: 'Rina Halim', run_id: 41 }), run: { id: 41 } },
      },
    })
    await mount('/projects/1/approvals', api)
    expect(text($('aside.rail'))).toContain('it is recorded as a self-review, not a second person’s approval')
    await click($('button[aria-label="Approve your own request for Restart the web tier as a self-review"]'))
    expect(text($('dialog'))).toContain('This is your own request. It is recorded as a self-review')
    await click(byText('dialog button', 'Approve and start'))
    expect(text($('aside.rail'))).toContain('Approved by Rina Halim as a self-review, not a second person’s approval')
  })

  // docs/api-execution.md, 23: someone who changed what a schedule runs on is not told it is their own request.
  test('tells a changer approving as a self-review why, without calling it their own request', async () => {
    const sched = request(7, { kind: 'schedule', schedule_id: 3, schedule_name: 'Nightly', requested_by: 2, may_decide: true })
    await mount('/projects/1/approvals', stub({
      ...pending([sched]),
      'GET /api/projects/1/tasks/3/schedules': { body: { schedules: [] } },
      ...reviewOf(7, { decision: { may_approve: true, self_review: true } }),
    }))
    await click($('button[aria-label="Approve the schedule Nightly"]'))
    expect(text($('dialog'))).toContain('You saved its task version, or changed a server, login, credential or host key it runs with since it was last approved. It is recorded as a self-review')
    expect(text($('dialog'))).not.toContain('This is your own request')
  })

  test('says a schedule’s request is not approved by whoever changed what it runs on', async () => {
    const sched = request(7, { kind: 'schedule', schedule_id: 3, schedule_name: 'Nightly', may_decide: false })
    await mount('/projects/1/approvals', stub({ ...pending([sched]), 'GET /api/projects/1/tasks/3/schedules': { body: { schedules: [] } } }), 'operator')
    expect(text($('aside.rail'))).toContain('not the person who saved the task version it is for, nor anyone who changed a server, login, credential or host key it runs with since it was last approved')
  })

  test('says when nobody is left who may approve, and loosens nothing', async () => {
    await mount('/projects/1/approvals', stub(pending([request(7, { may_decide: false, eligible_approvers: 0 })])), 'viewer')
    expect(text($('aside.rail'))).toContain('Nobody who may approve it is left. mangest does not loosen the rule')
  })

  test('lets an admin revoke an approval, with a reason, and says a started run keeps running', async () => {
    const approved = request(7, { kind: 'schedule', schedule_id: 3, schedule_name: 'Nightly', status: 'approved', decider_name: 'Tono', decided_at: '2026-12-12T04:00:00Z' })
    const api = stub({
      ...pending([approved]),
      'GET /api/projects/1/tasks/3/schedules': { body: { schedules: [] } },
      'POST /api/projects/1/approvals/7/revoke': {
        body: { approval: { ...approved, status: 'revoked', revoker_name: 'Rina Halim', revoked_at: '2026-12-12T05:00:00Z', revoke_note: 'wrong servers' }, started_runs: [{ run_id: 41, status: 'running' }] },
      },
    })
    await mount('/projects/1/approvals/decided', api)
    await click($('button[aria-label="Revoke the approval of Restart the web tier"]'))
    expect(text($('dialog h2'))).toBe('Revoke the approval of Nightly?')
    expect((byText('dialog button', 'Revoke') as HTMLButtonElement).disabled).toBe(true)
    await setValue('#rv-note', 'wrong servers')
    await click(byText('dialog button', 'Revoke'))
    expect(api.calls.find((c) => c.method === 'POST')?.body).toEqual({ note: 'wrong servers' })
    expect(text($('#toast'))).toContain('Run #41 had already started and keeps running')
    expect(text($('aside.rail'))).toContain('Revoked by Rina Halim')
  })

  test('shows no Revoke to someone who is not an admin', async () => {
    await mount('/projects/1/approvals/decided', stub(pending([request(7, { status: 'approved', decider_name: 'Tono', decided_at: '2026-12-12T04:00:00Z' })])), 'operator')
    expect($('button[aria-label="Revoke the approval of Restart the web tier"]')).toBeNull()
  })

  test('marks a dry run that needs a second person (D11)', async () => {
    await mount('/projects/1/approvals', stub(pending([request(7, { dry_run: true })])))
    expect(text($('tbody'))).toContain('Dry run')
    expect(text($('aside.rail'))).toContain('every run needs a second person, a dry run too')
  })

  test('shows no action to a viewer, and says who may approve', async () => {
    await mount('/projects/1/approvals', stub(pending([request(7, { may_decide: false })])), 'viewer')
    expect($$('tbody button')).toHaveLength(0)
    expect(bar('aside.rail')).toEqual(['Open Restart the web tier'])
    expect(labelled('aside.rail')).toEqual([])
    expect(text($('aside.rail .ph .state'))).toBe('Waiting')
    expect(text($('aside.rail'))).toContain('Waiting for a second person. Only project admins, and operators who may run on Production, approve')
    expect(text($('aside.rail'))).toContain('not the person who saved the task version it is for')
  })

  test('lists decided, refused and expired requests under Decided, with Start it again for the requester', async () => {
    const api = stub(
      pending([
        request(9, { status: 'pending' }),
        request(5, { status: 'rejected', requested_by: 1, requester_name: 'Rina Halim', decided_by: 2, decider_name: 'Sari Dewi', decided_at: '2026-12-12T03:00:00Z', note: 'not today' }),
        request(4, { status: 'expired', requested_by: 1, requester_name: 'Rina Halim' }),
      ]),
    )
    await mount('/projects/1/approvals/decided', api)
    const rows = $$('tbody tr').map(text)
    expect(rows).toHaveLength(2)
    expect(rows[0]).toContain('Refused')
    expect(rows[0]).not.toContain('not today')
    expect(rows[1]).toContain('Expired')
    expect(text($('aside.rail'))).toContain('Refused by Sari Dewi: “not today” Change what you asked for and start the run again.')
    expect(byText('aside.rail a', 'Start it again')?.getAttribute('href')).toBe('/projects/1/tasks/3/run')
    expect($('a[aria-label="Start Restart the web tier again"]')).not.toBeNull()
    await click($('tr[aria-label="Show request 4, Restart the web tier"]'))
    expect(at.path).toBe('/projects/1/approvals/4')
    expect(text($('aside.rail'))).toContain('Nobody decided within 24 hours, so it expired and nothing ran. Start the run again to ask again.')
  })

  test('opens the chosen request in the panel beside the list, with a schedule’s next starts in its dialog', async () => {
    const api = stub({
      ...pending([request(7), request(8, { kind: 'schedule', task_id: 1, task_name: 'Nightly backup', schedule_id: 5, schedule_name: 'Nightly', server_names: ['db-1'], server_ids: [9] })]),
      'GET /api/projects/1/tasks/1/schedules': {
        body: { schedules: [{ id: 5, name: 'Nightly', cron_expr: '0 2 * * 1-5', time_zone: 'Asia/Jakarta', run_as_name: 'Sari Dewi' }] },
      },
    })
    await mount('/projects/1/approvals', api)
    expect($('aside.rail')!.className).toBe('rail auto')
    expect(text($('aside.rail h2'))).toBe('Restart the web tier')
    await click($('tr[aria-label="Show request 8, Nightly"]'))
    expect($('aside.rail')!.className).toBe('rail')
    expect(text($('aside.rail h2'))).toBe('Nightly')
    const f = facts('aside.rail')
    expect(f['Task']).toContain('Nightly backup')
    expect(f['Repeats']).toContain('Weekdays at 02:00')
    expect(f['Servers']).toBe('db-1')
    expect(f['Asked by']).toContain('Sari Dewi')
    await click(byText('aside.rail button', 'Approve'))
    expect(text($('dialog h2'))).toBe('Approve the schedule Nightly?')
    expect(text($('dialog .preview h3'))).toBe('Its next three starts')
    expect($$('dialog .preview li')).toHaveLength(3)
  })

  test('closes the chosen request when the address changes', async () => {
    await mount('/projects/1/approvals', stub(pending([request(7), request(8, { task_name: 'Patch the database' })])))
    await click($('tr[aria-label="Show request 8, Patch the database"]'))
    expect($('aside.rail')!.className).toBe('rail')
    await click(byText('[role="tab"]', 'Decided0'))
    await click(byText('[role="tab"]', 'Waiting2'))
    expect($('aside.rail')!.className).toBe('rail auto')
    expect(text($('aside.rail h2'))).toBe('Restart the web tier')
  })

  test('opens a request just made with its sentence, and names one that existed', async () => {
    await mount('/projects/1/approvals/7/sent', stub(pending([request(7, { requested_by: 1, requester_name: 'Rina Halim' })])))
    expect(text($('main .health-warn'))).toBe(
      'Production needs a second person, so the run has not started. Your request is below; a project admin, or an operator who may run there, can approve it.',
    )
    expect(text($('aside.rail h2'))).toBe('Restart the web tier')
    await mount('/projects/1/approvals/7/sent/again', stub(pending([request(7, { requested_by: 1, requester_name: 'Rina Halim' })])))
    expect(text($('main .health-warn'))).toBe('You had already asked for this run, so no second request was made. It is below.')
  })
})

// docs/api-execution.md, 8.1 (stage S3): the review compares the approved revision, the request and what is live, by path, key name and server field.
// Labels are guesses and say so; nothing is called unused; values and key file paths are never shown, because the API never sends them.
describe('the review of a request (stage S3)', () => {
  const candidate = request(7, { kind: 'schedule', schedule_id: 3, schedule_name: 'Nightly', role: 'candidate' })
  const compared = (more: Partial<ApprovalReview> = {}) =>
    reviewOf(7, {
      baseline: { approval_id: 5, commit: '1111111aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa', task_version: 3, in_force: true },
      candidate: { approval_id: 7, commit: '9f2c4e1a7b3d5f60812c4e6a8b0d2f4a6c8e0b2d', task_version: 4, author_from_git: { name: 'Budi', note: 'from Git, not checked by mangest' } },
      comparison: { compared: true, why_not: '', summary: '2 files changed since the approved revision: 1 code, 1 variables.', labels: ['playbook_changed'], label_note: 'A label is a guess from paths. It never changes what approval needs.' },
      sections: [
        { kind: 'code', title: 'Code', rows: [], files: [{ path: 'playbooks/site.yml', change: 'modified', class: 'code', reach: 'playbook' }, { path: 'scripts/old.yml', change: 'removed', class: 'code', reach: 'not_traced' }] },
        {
          kind: 'variables',
          title: 'Variables',
          rows: [],
          files: [{ path: 'group_vars/web.yml', change: 'modified', class: 'variables', reach: 'implicit', keys: { added: ['tls_min'], removed: [], changed: ['nginx_workers'] } }],
        },
      ],
      targets: [
        {
          server_id: 2,
          name: 'web-2',
          provenance: 'from the inventory file inventory/prod.ini at 9f2c4e1a7b3d',
          flags: ['same_name_different_endpoint'],
          fields: [
            { field: 'address', baseline: '10.0.4.12', candidate: '10.0.4.31', actual: '10.0.4.31', changed: true },
            { field: 'port', baseline: '22', candidate: '22', actual: '22', changed: false },
          ],
        },
        { server_id: 1, name: 'web-1', provenance: 'typed in mangest', flags: [], fields: [{ field: 'address', baseline: '10.0.4.11', candidate: '10.0.4.11', actual: '10.0.4.11', changed: false }] },
      ],
      identity: [{ server_id: 2, credential: 'prod-sudo', role: 'become', since_baseline: 'value_replaced', since_request: 'unchanged' }],
      newer_commits: { commit: 'cccccccccccc', synced_at: '2026-12-12T01:00:00Z', complete: true, message: 'As of the last sync at 2026-12-12 01:00 UTC, Git has newer commits (cccccccccccc); they do not change what this request runs.' },
      not_undone: 'Approving this does not undo anything an earlier run did on the servers.',
      ...more,
    })

  test('shows what changed since the approved revision, by kind, with labels as guesses', async () => {
    const api = stub({
      ...pending([candidate]),
      'GET /api/projects/1/tasks/3/schedules': { body: { schedules: [] } },
      ...compared(),
      'POST /api/projects/1/approvals/7/approve': { body: { approval: request(7, { status: 'approved' }), schedule: {} } },
    })
    await mount('/projects/1/approvals/7/approve', api)
    const d = text($('dialog'))
    expect(d).toContain('It replaces the approved revision at commit 1111111aaaaa, task version 3, which keeps running until this one is approved.')
    expect(d).toContain('2 files changed since the approved revision: 1 code, 1 variables.')
    expect(d).toContain('The playbook changed (a guess). A label is a guess from paths. It never changes what approval needs.')
    expect(d).toContain('playbooks/site.yml changed: the task’s playbook')
    expect(d).toContain('group_vars/web.yml changed: Ansible reads it by its place. Keys added: tls_min. Keys changed: nginx_workers. Values are not shown.')
    expect(d).toContain('As of the last sync at 2026-12-12 01:00 UTC, Git has newer commits')
    expect(d).toContain('Commit 9f2c4e1a7b3d by Budi (from Git, not checked by mangest).')
    expect(d).toContain('prod-sudo (become): its value was replaced since the approved revision. The value is not shown.')
    expect(d).toContain('Approving this does not undo anything an earlier run did on the servers.')
    expect(d).toContain('It did not run Ansible, so it cannot say what the playbook will do.')
    // Nothing unknown: approve needs no tick, and says so in the body.
    await click(byText('dialog button', 'Approve'))
    expect(api.calls.find((c) => c.method === 'POST')?.body).toEqual({ review_token: 'r_tok', accept_unknown: false })
  })

  test('flags a server whose name stayed while its endpoint moved, with the three columns', async () => {
    await mount('/projects/1/approvals/7/approve', stub({ ...pending([candidate]), 'GET /api/projects/1/tasks/3/schedules': { body: { schedules: [] } }, ...compared() }))
    expect($$('dialog table[aria-label="Servers"] thead th').map(text)).toEqual(['Server', 'Field', 'Approved', 'This request', 'Live now'])
    const rows = $$('dialog table[aria-label="Servers"] tbody tr').map(text)
    expect(rows[0]).toContain('web-2Same name, different endpoint')
    expect(rows[0]).toContain('Address10.0.4.1210.0.4.3110.0.4.31')
    // An unchanged field and an unchanged server are not listed field by field.
    expect(rows.join('|')).not.toContain('Port')
    expect(rows[rows.length - 1]).toContain('web-1')
    expect(rows[rows.length - 1]).toContain('Unchanged')
  })

  test('never calls a file mangest did not trace unused', async () => {
    await mount('/projects/1/approvals/7/approve', stub({ ...pending([candidate]), 'GET /api/projects/1/tasks/3/schedules': { body: { schedules: [] } }, ...compared() }))
    const d = text($('dialog'))
    expect(d).toContain('scripts/old.yml removed: mangest found no reference to it from the playbook; Ansible may still read it')
    expect(d.toLowerCase()).not.toContain('unused')
  })

  test('a first request lists what the playbook reaches, and says there is nothing to compare', async () => {
    await mount(
      '/projects/1/approvals/7/approve',
      stub({
        ...pending([request(7)]),
        ...reviewOf(7, {
          comparison: { compared: false, why_not: 'Nothing was approved for this before, so there is nothing to compare with. The files the playbook reaches are listed.', summary: '', labels: [], label_note: '' },
          dependencies: { complete: false, files: ['playbooks/site.yml', 'roles/web/tasks/main.yml'], more: 0, notes: ['playbooks/site.yml names a file through a variable ({{ x }}.yml); mangest cannot tell which file Ansible reads.'] },
        }),
      }),
    )
    const d = text($('dialog'))
    expect(d).toContain('Nothing was approved for this before, so there is nothing to compare with.')
    expect(text($('dialog details summary'))).toBe('What the playbook reaches (2 files, traced in part)')
    expect(d).toContain('roles/web/tasks/main.yml')
    expect(d).toContain('names a file through a variable')
  })

  test('an encrypted file is unknown and must be accepted; its contents are never shown', async () => {
    const api = stub({
      ...pending([candidate]),
      'GET /api/projects/1/tasks/3/schedules': { body: { schedules: [] } },
      ...compared({
        sections: [{ kind: 'variables', title: 'Variables', rows: [], files: [{ path: 'group_vars/vault.yml', change: 'modified', class: 'variables', reach: 'implicit', encrypted: true }] }],
        unknown: [{ what: 'group_vars/vault.yml', why: 'encrypted with ansible-vault: mangest can tell it changed, not what changed' }],
      }),
      'POST /api/projects/1/approvals/7/approve': { body: { approval: request(7, { status: 'approved' }), schedule: {} } },
    })
    await mount('/projects/1/approvals/7/approve', api)
    expect(text($('dialog'))).toContain('group_vars/vault.yml changed: Ansible reads it by its place. Encrypted: mangest can tell it changed, not what.')
    const approve = byText('dialog button', 'Approve') as HTMLButtonElement
    expect(approve.disabled).toBe(true)
    await click($('dialog input[type="checkbox"]'))
    await click(approve)
    expect(api.calls.find((c) => c.method === 'POST')?.body).toEqual({ review_token: 'r_tok', accept_unknown: true })
  })
})

// Owner ruling 1A and docs/api-execution.md, 8.4: the queue after the upgrade, and a candidate apart from what keeps running.
describe('the review queue', () => {
  const held = {
    kind: 'held_schedule' as const,
    schedule_id: 4,
    approval_id: null,
    task_id: 3,
    task_name: 'Restart the web tier',
    reason: 'legacy_approval',
    message: 'Held since the upgrade: approvals now cover the exact code and servers. Ask for a fresh review.',
    since: '2026-12-12T00:00:00Z',
    may_see_details: true,
    eligible_approvers: null,
    summary: '1 server in Production',
    servers: ['web-1'],
  }

  test('lists held schedules under Held, says no missed start is caught up, and lets an admin ask for a fresh review', async () => {
    let asked = false
    const api = stub({
      ...pending([]),
      'GET /api/projects/1/review-queue': () => ({ body: { items: asked ? [] : [held] } }),
      'POST /api/projects/1/schedules/4/request-review': () => {
        asked = true
        return { body: { id: 4 } }
      },
    })
    await mount('/projects/1/approvals/held', api)
    expect($$('[role="tab"]').map(text)).toEqual(['Waiting0', 'Decided0', 'Held1'])
    expect(text($('main'))).toContain('1 schedule from before the upgrade is held until someone approves it again. No missed start is caught up.')
    const row = text($('section[aria-label="Held schedules"] tbody tr'))
    expect(row).toContain('Restart the web tier')
    expect(row).toContain('Held since the upgrade')
    expect(row).toContain('web-1')
    await click($('button[aria-label="Ask for a fresh review of Restart the web tier"]'))
    expect(api.calls.some((c) => c.method === 'POST' && c.path === '/api/projects/1/schedules/4/request-review')).toBe(true)
    expect(text($('#toast'))).toContain('Asked for a fresh review')
  })

  test('shows only counts to someone who may not see the servers, and no button to an operator', async () => {
    await mount(
      '/projects/1/approvals/held',
      stub({ ...pending([]), 'GET /api/projects/1/review-queue': { body: { items: [{ ...held, may_see_details: false, servers: [] }] } } }),
      'operator',
    )
    const row = text($('section[aria-label="Held schedules"] tbody tr'))
    expect(row).toContain('1 server in Production')
    expect(row).not.toContain('web-1')
    expect($('button[aria-label="Ask for a fresh review of Restart the web tier"]')).toBeNull()
  })

  test('shows no Held tab when nothing is held', async () => {
    await mount('/projects/1/approvals', stub({ ...pending([]), 'GET /api/projects/1/review-queue': { body: { items: [] } } }))
    expect($$('[role="tab"]').map(text)).toEqual(['Waiting0', 'Decided0'])
  })

  test('marks a candidate as newer content while the approved revision keeps running', async () => {
    await mount('/projects/1/approvals', stub(pending([request(7, { kind: 'schedule', schedule_id: 3, schedule_name: 'Nightly', role: 'candidate' })])))
    expect(text($('tbody tr'))).toContain('Newer content')
    expect(text($('aside.rail'))).toContain('The approved revision keeps running until this newer content is approved.')
  })
})

describe('the approval panel', () => {
  test('says Waiting for you, keeps Approve and start labelled, and puts Refuse last and apart', async () => {
    await mount('/projects/1/approvals', stub(pending([request(7)])))
    expect(text($('aside.rail .ph .state.warning'))).toBe('Waiting for you')
    expect(labelled('aside.rail')).toEqual(['Approve and start'])
    expect(bar('aside.rail')).toEqual(['Approve and start', 'Open Restart the web tier', '|', "Refuse Sari Dewi's request for Restart the web tier"])
    expect(Object.keys(summaries('aside.rail'))).toEqual(['What would run', 'Who and when'])
    expect(opened('aside.rail')).toEqual(['What would run'])
  })
})
