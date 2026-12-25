import { useState } from 'react'
import { asApiError } from '../api/client.ts'
import { projectCalls } from '../api/project-calls.ts'
import type { ExecutionPolicyState } from '../api/types.ts'
import { useClient } from '../app/client-context.ts'

type Action = 'save' | 'disable'

export function ExecutionPolicy({ projectId }: { projectId: number }) {
  const calls = projectCalls(useClient(), projectId)
  const [state, setState] = useState<ExecutionPolicyState | null>(null)
  const [text, setText] = useState('')
  const [pending, setPending] = useState<Action | null>(null)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')

  async function apply(request: () => Promise<ExecutionPolicyState>) {
    setBusy(true)
    setError('')
    setPending(null)
    try {
      const next = await request()
      setState(next)
      setText(next.policy ? JSON.stringify(next.policy, null, 2) : '')
    } catch (err) {
      setError(asApiError(err).message)
    } finally {
      setBusy(false)
    }
  }

  return (
    <section className="card narrow" aria-labelledby="iam-heading">
      <div className="card-head">
        <h2 id="iam-heading">Execution policy</h2>
        <button className="btn" id="iam-load" disabled={busy || !!pending} onClick={() => void apply(() => calls.executionPolicy())}>
          {state ? 'Reload' : 'View policy'}
        </button>
      </div>
      {error && <p role="alert">{error}</p>}
      {state && (
        <div className="form">
          <div role="status">{state.policy ? 'Active' : 'Disabled'} · Revision {state.revision}</div>
          <div className="field">
            <label htmlFor="iam-json">Policy JSON</label>
            <textarea id="iam-json" rows={10} spellCheck={false} disabled={busy || !!pending} value={text} onChange={(e) => setText(e.target.value)} />
          </div>
          <details>
            <summary>Example: restrict task execution</summary>
            <code style={{ overflowWrap: 'anywhere' }}>{JSON.stringify({ Version: '1', Statement: [{ Effect: 'Allow', Principal: ['group:2'], Action: ['tasks:Execute'], Resource: [`projects/${projectId}/tasks/3`] }] })}</code>
          </details>
          {pending && <p role="alert">{pending === 'disable' ? 'Remove policy restrictions and restore role-based access?' : 'Apply to all project runs, including schedules? Unmatched runs will be denied.'}</p>}
          <div className="form-actions">
            {pending ? (
              <>
                <button className="btn" onClick={() => setPending(null)}>Cancel</button>
                <button className="btn primary" id="iam-confirm" disabled={busy} onClick={() => void apply(() => pending === 'save' ? calls.saveExecutionPolicy(state.revision, text) : calls.disableExecutionPolicy(state.revision))}>Confirm</button>
              </>
            ) : (
              <>
                {state.policy && <button className="btn" id="iam-disable" disabled={busy} onClick={() => setPending('disable')}>Disable policy</button>}
                <button className="btn primary" id="iam-save" disabled={busy || !text.trim()} onClick={() => setPending('save')}>Save policy</button>
              </>
            )}
          </div>
        </div>
      )}
    </section>
  )
}
