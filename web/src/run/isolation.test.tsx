import { describe, expect, test } from 'bun:test'
import type { RunEvidence, RunExecution } from '../api/types.ts'
import { $, domForThisFile, mountNode, text } from '../test/harness.tsx'
import { Evidence } from './Evidence.tsx'

domForThisFile()

const manifest = { v: 1, mangest_version: 'test', trigger: { kind: 'person' as const, by: null, schedule: null }, runs_as: { user_id: 1, name: 'mangest' }, approval: null, revision: { bound: true, source: 'last_commit' as const, repository_id: 1, commit: 'abc', playbook: 'site.yml', task: null, revision_role: null, inventory: null }, inputs: { values: [], dry_run: false, show_diff: false, tags: [], skip_tags: [], timeout_seconds: 60, confirmed_protected: false }, servers: [] }
const limits = { not_recorded: [], reproducible: 'partial' as const, reproduction: 'partial', isolation: 'Isolation limits.', note: '' }

function evidence(execution: RunEvidence['execution']): RunEvidence {
  return { run_id: 1, recorded: true, manifest, execution, handed_at: null, limits }
}

function calls(body: RunEvidence) {
  return { runEvidence: async () => body } as never
}

const execution = (isolation: RunExecution['isolation'], v = 2): RunExecution => ({ v, at: '', versions: { ansible_core: '1', python: '3', jinja: '3' }, config: 'none', inventory: 'mangest', environment_passed: [], settings_by_mangest: [], isolation })

describe('Evidence isolation', () => {
  test.each([
    ['legacy V1', execution({ sandbox: 'none', os_user: 'mangest', network: 'host', note: 'legacy', detail: 'SECRET RAW DETAIL' }, 1), 'No sandbox'],
    ['V2 none', execution({ sandbox: 'none', mode: 'off', os_user: 'mangest', network: 'host', note: '', detail: 'SECRET RAW DETAIL' }), 'No sandbox'],
    ['V2 systemd', execution({ sandbox: 'systemd', mode: 'required', os_user: 'mangest-run', uid: 991, network: 'restricted', unit: 'mangest-run.service', invocation_id: 'id', template_sha256: 'sha', note: '', detail: 'SECRET RAW DETAIL' }), 'Isolation limits.'],
  ])('%s states only evidenced claims', async (_, exe, expected) => {
    await mountNode(<Evidence calls={calls(evidence(exe))} runId={1} projectId={1} ended />)
    expect(text($('#evidence-isolation'))).toContain(expected)
    expect(text($('#evidence'))).not.toContain('SECRET RAW DETAIL')
  })

  test('missing evidence makes no isolation claim', async () => {
    await mountNode(<Evidence calls={calls({ ...evidence(null), manifest: null })} runId={1} projectId={1} ended />)
    expect(text($('#evidence-isolation'))).toBe('Isolation unknown. This run has no execution isolation evidence.')
    expect(text($('#evidence-isolation'))).not.toContain('Isolation limits.')
  })
})
