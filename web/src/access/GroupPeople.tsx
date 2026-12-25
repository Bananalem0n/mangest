// The people of one group, and for whoever keeps the group, adding and
// taking people out. A change applies in every project the group is in.

import { useEffect, useMemo, useState } from 'react'
import { asApiError } from '../api/client.ts'
import { peopleCalls } from '../api/people-calls.ts'
import type { Group, User } from '../api/types.ts'
import { useClient } from '../app/client-context.ts'
import { ActionIcon } from '../app/icons.tsx'
import { IconButton, Problem } from '../servers/parts.tsx'

export function GroupPeople({
  groupId,
  canChange,
  users,
  onChanged,
  onToast,
}: {
  groupId: number
  canChange: boolean
  users: User[] | null
  onChanged: () => void
  onToast: (m: string) => void
}) {
  const client = useClient()
  const calls = useMemo(() => peopleCalls(client), [client])
  const [group, setGroup] = useState<Group | null>(null)
  const [attempt, setAttempt] = useState(0)
  const [problem, setProblem] = useState('')
  const [adding, setAdding] = useState('')
  useEffect(() => {
    const ctl = new AbortController()
    calls.group(groupId, { signal: ctl.signal }).then(setGroup, (err: unknown) => {
      if (!ctl.signal.aborted) setProblem(asApiError(err).message)
    })
    return () => ctl.abort()
  }, [calls, groupId, attempt])

  if (!group) return problem ? <Problem message={problem} /> : <p className="muted small">Loading the group's people…</p>
  const members = group.members ?? []
  const outside = (users ?? []).filter((u) => !u.disabled && !members.some((m) => m.id === u.id))
  const change = async (fn: () => Promise<void>, done: string) => {
    setProblem('')
    try {
      await fn()
      setAttempt((n) => n + 1)
      onChanged()
      onToast(done)
    } catch (err) {
      setProblem(asApiError(err).message)
    }
  }
  return (
    <>
      <h3>People</h3>
      {members.length ? (
        <ul className="mini" aria-label={`People in ${group.name}`}>
          {members.map((m) => (
            <li key={m.id}>
              <span className="strong">{m.display_name}</span>
              {canChange ? (
                <IconButton
                  icon="stop"
                  label={`Take ${m.display_name} out of ${group.name}`}
                  onClick={() => void change(() => calls.removeMember(group.id, m.id), `${m.display_name} is out of ${group.name}, in every project the group is in.`)}
                />
              ) : null}
            </li>
          ))}
        </ul>
      ) : (
        <p className="muted small">Nobody yet.</p>
      )}
      {canChange && users !== null && outside.length > 0 && (
        <form
          className="addrow gperson"
          onSubmit={(e) => {
            e.preventDefault()
            const u = outside.find((x) => String(x.id) === adding) ?? outside[0]
            void change(() => calls.addMember(group.id, u.id), `${u.display_name} is in ${group.name}, in every project the group is in.`)
          }}
        >
          <label className="vh" htmlFor={`gp-add-${group.id}`}>
            Person to add to {group.name}
          </label>
          <select id={`gp-add-${group.id}`} className="f-sel" value={adding || String(outside[0].id)} onChange={(e) => setAdding(e.target.value)}>
            {outside.map((u) => (
              <option key={u.id} value={u.id}>
                {u.display_name}
              </option>
            ))}
          </select>
          <button className="btn small" type="submit">
            <ActionIcon name="person" />
            Add
          </button>
        </form>
      )}
      <Problem message={problem} />
    </>
  )
}
