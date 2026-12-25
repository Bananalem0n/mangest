// "This is a standard" on a task's Edit page (docs/api-slice-8.md, "Mark"):
// stored beside the task, not in its version, and only for a task with pins.

import { useState } from 'react'
import { Link } from 'react-router'
import { asApiError } from '../api/client.ts'
import type { ProjectCalls } from '../api/project-calls.ts'
import type { Task } from '../api/types.ts'
import { Problem } from '../servers/parts.tsx'
import { standardsPath } from './words.ts'

export function StandardSwitch({ calls, task: t, onSaved }: { calls: ProjectCalls; task: Task; onSaved: (t: Task) => void }) {
  const [busy, setBusy] = useState(false)
  const [problem, setProblem] = useState('')
  const on = t.standard === true
  const noPins = !on && (t.pins ?? []).length === 0

  const change = async (next: boolean) => {
    setBusy(true)
    setProblem('')
    try {
      onSaved(await calls.setStandard(t.id, next))
    } catch (err) {
      setProblem(asApiError(err).message)
    } finally {
      setBusy(false)
    }
  }

  return (
    <section className="card form narrow" aria-labelledby="std-h">
      <div className="card-head">
        <h2 id="std-h">Standard</h2>
      </div>
      <label className="check">
        <input type="checkbox" id="std-mark" checked={on} disabled={busy || noPins} onChange={(e) => void change(e.target.checked)} /> This is a standard
      </label>
      <p className="help">
        Its pinned servers should always meet it. They show on the Standards page, checked by the runs mangest keeps. Switching this does not make a new version.
      </p>
      {noPins && <p className="help std-why">Pin the task to a server group first: the pins say which servers it applies to.</p>}
      {on && (
        <p className="help">
          <Link className="ulink" to={standardsPath(t.project_id, `/${t.id}`)}>
            See it on the Standards page
          </Link>
        </p>
      )}
      <Problem message={problem} />
    </section>
  )
}
