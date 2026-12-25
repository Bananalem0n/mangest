// Pinned server groups for a task (docs/api-slice-6.md): pre-selected when an
// operator opens the Run page, saved outside task versions so file tasks can
// pin servers too.

import { useEffect, useState } from 'react'
import { asApiError } from '../api/client.ts'
import type { ProjectCalls } from '../api/project-calls.ts'
import type { Environment, Server, Task } from '../api/types.ts'
import { ActionIcon } from '../app/icons.tsx'
import { Problem } from '../servers/parts.tsx'

type PinRow = { environment_id: number; group_name: string }

const normalize = (pins: PinRow[]) => pins.map((p) => `${p.environment_id}:${p.group_name.trim()}`).join('\n')

export function PinnedServers({ calls, task: t, onSaved }: { calls: ProjectCalls; task: Task; onSaved: (t: Task) => void }) {
  const [envs, setEnvs] = useState<Environment[] | null>(null)
  const [servers, setServers] = useState<Server[] | null>(null)
  const [rows, setRows] = useState<PinRow[]>(() => (t.pins ?? []).map((p) => ({ environment_id: p.environment_id, group_name: p.group_name })))
  const [problem, setProblem] = useState('')
  const [busy, setBusy] = useState(false)

  useEffect(() => {
    const ctl = new AbortController()
    const o = { signal: ctl.signal }
    Promise.all([calls.environments(o), calls.servers(o)]).then(
      ([es, ss]) => {
        setEnvs(es)
        setServers(ss.filter((s) => s.in_inventory))
      },
      (err: unknown) => {
        if (!ctl.signal.aborted) setProblem(asApiError(err).message)
      },
    )
    return () => ctl.abort()
  }, [calls])

  const defaultEnvId = envs?.[0]?.id ?? t.pins?.[0]?.environment_id ?? 0
  const savedKey = normalize((t.pins ?? []).map((p) => ({ environment_id: p.environment_id, group_name: p.group_name })))
  const changed = normalize(rows) !== savedKey

  const addRow = () => {
    if (!defaultEnvId) return
    const envServers = (servers ?? []).filter((s) => s.environment.id === defaultEnvId)
    const firstGroup = envServers.flatMap((s) => s.groups).sort()[0] ?? ''
    setRows((r) => [...r, { environment_id: defaultEnvId, group_name: firstGroup }])
  }

  const updateRow = (idx: number, patch: Partial<PinRow>) =>
    setRows((r) => r.map((row, i) => (i === idx ? { ...row, ...patch } : row)))

  const removeRow = (idx: number) => setRows((r) => r.filter((_, i) => i !== idx))

  const matchingServers = (servers ?? []).filter((s) =>
    rows.some((r) => r.group_name.trim() !== '' && s.environment.id === r.environment_id && s.groups.includes(r.group_name.trim())),
  )

  const save = async () => {
    for (const r of rows) {
      if (!r.environment_id) {
        setProblem('Choose an environment for each pinned group.')
        return
      }
      if (!r.group_name.trim()) {
        setProblem('Give each pinned group a name, or remove the empty row.')
        return
      }
    }
    setBusy(true)
    setProblem('')
    try {
      const updated = await calls.setTaskPins(
        t.id,
        rows.map((r) => ({ environment_id: r.environment_id, group_name: r.group_name.trim() })),
      )
      setRows((updated.pins ?? []).map((p) => ({ environment_id: p.environment_id, group_name: p.group_name })))
      onSaved(updated)
    } catch (err) {
      setProblem(asApiError(err).message)
    } finally {
      setBusy(false)
    }
  }

  return (
    <section className="card form narrow" aria-labelledby="pins-h">
      <div className="card-head">
        <h2 id="pins-h">Pinned servers</h2>
        <button className="btn small" type="button" disabled={!envs?.length} onClick={addRow}>
          <ActionIcon name="plus" />
          Pin a group
        </button>
      </div>
      <p className="help">
        Choose environment and inventory group pairs to pre-select when someone opens Run. Operators can still add or untick servers before starting.
      </p>
      {envs === null || servers === null ? (
        <p className="muted small">Loading environments and groups…</p>
      ) : rows.length === 0 ? (
        <p className="help">No pinned groups. Operators choose servers each time unless a recent run fills them in.</p>
      ) : (
        <div className="fields-edit" role="group" aria-label="Pinned server groups">
          {rows.map((row, i) => {
            const groupsInEnv = [...new Set(servers.filter((s) => s.environment.id === row.environment_id).flatMap((s) => s.groups))].sort()
            const listId = `pin-groups-${t.id}-${i}`
            return (
              <fieldset key={i} className="field-row">
                <legend className="vh">Pinned group {i + 1}</legend>
                <select
                  aria-label={`Pinned group ${i + 1}: environment`}
                  value={row.environment_id}
                  onChange={(e) => updateRow(i, { environment_id: Number(e.target.value) })}
                >
                  {envs.map((env) => (
                    <option key={env.id} value={env.id}>
                      {env.name}
                    </option>
                  ))}
                </select>
                <input
                  type="text"
                  className="mono"
                  list={groupsInEnv.length ? listId : undefined}
                  aria-label={`Pinned group ${i + 1}: group name`}
                  placeholder="group_name"
                  value={row.group_name}
                  onChange={(e) => updateRow(i, { group_name: e.target.value })}
                />
                {groupsInEnv.length > 0 && (
                  <datalist id={listId}>
                    {groupsInEnv.map((g) => (
                      <option key={g} value={g} />
                    ))}
                  </datalist>
                )}
                <button className="btn quiet small" type="button" aria-label={`Remove pinned group ${i + 1}`} onClick={() => removeRow(i)}>
                  <ActionIcon name="trash" />
                  Remove
                </button>
              </fieldset>
            )
          })}
        </div>
      )}
      {rows.length > 0 && servers !== null && (
        <p className="help">
          {matchingServers.length
            ? `Currently matches ${matchingServers.length} ${matchingServers.length === 1 ? 'server' : 'servers'}: ${matchingServers.map((s) => `${s.name} (${s.environment.name})`).join(', ')}.`
            : 'No active servers match these pinned groups right now.'}
        </p>
      )}
      <Problem message={problem} />
      <div className="form-actions">
        <button className="btn" type="button" disabled={!changed || busy} onClick={() => void save()}>
          {busy ? 'Saving…' : 'Save pinned servers'}
        </button>
      </div>
    </section>
  )
}
