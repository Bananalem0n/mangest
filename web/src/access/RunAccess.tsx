// "Who can run it": operators and the groups ticked,
// or only the groups ticked. Project admins always can. It is the project's
// say, not the task's definition, so a file task has it too and it makes no
// version.

import { useEffect, useState } from 'react'
import { asApiError } from '../api/client.ts'
import type { ProjectCalls } from '../api/project-calls.ts'
import type { ProjectAccess, Task } from '../api/types.ts'
import { Problem } from '../servers/parts.tsx'

export function RunAccess({ calls, task: t, onSaved }: { calls: ProjectCalls; task: Task; onSaved: (t: Task) => void }) {
  const [access, setAccess] = useState<ProjectAccess | null>(null)
  const [mode, setMode] = useState(t.run_access)
  const [ticked, setTicked] = useState<ReadonlySet<number>>(new Set(t.groups.map((g) => g.id)))
  const [problem, setProblem] = useState('')
  const [busy, setBusy] = useState(false)
  useEffect(() => {
    const ctl = new AbortController()
    calls.access({ signal: ctl.signal }).then(setAccess, (err: unknown) => {
      if (!ctl.signal.aborted) setProblem(asApiError(err).message)
    })
    return () => ctl.abort()
  }, [calls])

  const save = async () => {
    setBusy(true)
    setProblem('')
    try {
      onSaved(await calls.setTaskAccess(t.id, mode, [...ticked].sort((a, b) => a - b)))
    } catch (err) {
      setProblem(asApiError(err).message)
    } finally {
      setBusy(false)
    }
  }
  const changed = mode !== t.run_access || [...ticked].sort().join() !== t.groups.map((g) => g.id).sort().join()

  return (
    <section className="card form narrow" aria-labelledby="ra-h">
      <h2 id="ra-h">Who can run it</h2>
      <p className="help">Project admins always can.</p>
      <div className="radio-list" role="radiogroup" aria-label="Who can run it">
        <label className="radio-row">
          <input type="radio" name="run-access" value="operators" checked={mode === 'operators'} onChange={() => setMode('operators')} />
          <span className="strong">Operators of this project, and the groups ticked below</span>
        </label>
        <label className="radio-row">
          <input type="radio" name="run-access" value="groups" checked={mode === 'groups'} onChange={() => setMode('groups')} />
          <span className="strong">Only the groups ticked below</span>
        </label>
      </div>
      {access === null ? (
        <p className="muted small">Loading the project's groups…</p>
      ) : access.groups.length ? (
        <>
          <div className="tick-list" role="group" aria-label="Groups that can run it">
            {access.groups.map((g) => (
              <label key={g.id} className="check">
                <input
                  type="checkbox"
                  data-group={g.id}
                  checked={ticked.has(g.id)}
                  onChange={(e) =>
                    setTicked((s) => {
                      const n = new Set(s)
                      if (e.target.checked) n.add(g.id)
                      else n.delete(g.id)
                      return n
                    })
                  }
                />{' '}
                {g.name}{' '}
                <span className="faint">
                  {g.member_count === 1 ? '1 person' : `${g.member_count} people`}, {g.role}s here{g.project_id ? ", this project's own" : ''}
                </span>
              </label>
            ))}
          </div>
          <p className="help">A ticked group can run it even if it only reads the rest of the project.</p>
        </>
      ) : (
        <p className="help">No groups in this project yet. Add one under Access.</p>
      )}
      <Problem message={problem} />
      <div className="form-actions">
        <button className="btn primary" type="button" onClick={() => void save()} disabled={busy || !changed}>
          {busy ? 'Saving…' : 'Save'}
        </button>
      </div>
    </section>
  )
}
