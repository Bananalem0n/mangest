// A person's own named run presets (docs/api-workspace.md, "Run presets"):
// save the form as it stands, replace or delete the preset it was filled
// from. A preset only fills the form; nothing here starts a run.

import { useRef, useState } from 'react'
import { asApiError } from '../api/client.ts'
import type { ProjectCalls } from '../api/project-calls.ts'
import type { Preset, PresetBody, TaskField } from '../api/types.ts'
import { sentValues } from './words.ts'

const byName = (a: Preset, b: Preset) => a.name.toLowerCase().localeCompare(b.name.toLowerCase()) || a.id - b.id

type Props = {
  calls: ProjectCalls
  taskId: number
  /** null when the presets could not be loaded: the form works without them. */
  list: Preset[] | null
  /** The preset the form was last filled from, or null. */
  current: Preset | null
  fields: TaskField[]
  /** The form as it stands: the picked servers in the list, its values and options. */
  form: Omit<PresetBody, 'name'>
  onList: (list: Preset[]) => void
  /** onTie ties the form to a preset without filling it again, or unties it. */
  onTie: (p: Preset | null) => void
}

export function Presets({ calls, taskId, list, current, fields, form, onList, onTie }: Props) {
  const [name, setName] = useState(current?.name ?? '')
  const [tied, setTied] = useState(current?.id)
  const [busy, setBusy] = useState(false)
  // The ref, not the state, stops a second click that lands before React draws the disabled button.
  const inFlight = useRef(false)
  const [confirming, setConfirming] = useState(false)
  const [problem, setProblem] = useState('')
  const [note, setNote] = useState('')
  if (tied !== current?.id) {
    setTied(current?.id)
    setName(current?.name ?? '')
    setConfirming(false)
  }
  if (!list) return <p className="muted small">Your presets could not be loaded, so none can fill this form now. Everything else works.</p>

  const run = async (act: () => Promise<void>, failed: 'nothing was saved' | 'the preset was not deleted') => {
    if (inFlight.current) return
    inFlight.current = true
    setBusy(true)
    setProblem('')
    setNote('')
    try {
      await act()
    } catch (err) {
      const ae = asApiError(err)
      if (ae.code === 'preset_name_taken') setProblem('You already have a preset of this task by that name. Type another name, then save again.')
      else if (ae.code === 'validation_error') setProblem(ae.message)
      else if (ae.code === 'preset_not_found' && current) {
        setProblem(`This preset was already removed${failed === 'nothing was saved' ? ', so nothing was saved' : ''}. The list of your presets is read again.`)
        const gone = current.id
        onTie(null)
        await calls.presets(taskId).then(onList, () => onList(list.filter((p) => p.id !== gone)))
      } else setProblem(`${ae.message} ${failed.charAt(0).toUpperCase()}${failed.slice(1)}.`)
    } finally {
      inFlight.current = false
      setBusy(false)
      setConfirming(false)
    }
  }
  const credential = new Set(fields.filter((f) => f.kind === 'credential').map((f) => f.variable))
  const body = (): PresetBody => ({
    name: name.trim(),
    server_ids: form.server_ids,
    values: Object.fromEntries(Object.entries(sentValues(form.values)).filter(([k]) => fields.some((f) => f.variable === k) && !credential.has(k))),
    dry_run: form.dry_run,
    show_diff: form.show_diff,
  })
  const save = () =>
    run(async () => {
      const p = await calls.createPreset(taskId, body())
      onList([...list, p].sort(byName))
      onTie(p)
      setNote(`Saved as your preset “${p.name}”.`)
    }, 'nothing was saved')
  const update = (p: Preset) =>
    run(async () => {
      const next = await calls.updatePreset(taskId, p.id, body())
      onList(list.map((x) => (x.id === next.id ? next : x)).sort(byName))
      onTie(next)
      setNote(`Your preset “${next.name}” now holds the form as it is.`)
    }, 'nothing was saved')
  const remove = (p: Preset) =>
    run(async () => {
      await calls.deletePreset(taskId, p.id)
      onList(list.filter((x) => x.id !== p.id))
      onTie(null)
      setNote(`Deleted your preset “${p.name}”. The form still shows what it held.`)
    }, 'the preset was not deleted')

  return (
    <div className="presets">
      <div className="fillbar">
        <label htmlFor="preset-name" className="strong">
          Preset name
        </label>
        <input
          id="preset-name"
          type="text"
          maxLength={60}
          value={name}
          onChange={(e) => setName(e.target.value)}
          onKeyDown={(e) => {
            // Enter here saves the preset; it must never submit the run form and start a run.
            if (e.key !== 'Enter') return
            e.preventDefault()
            if (!busy && name.trim()) void save()
          }}
        />
        <button className="btn small" type="button" disabled={busy || !name.trim()} onClick={() => void save()}>
          Save as preset
        </button>
        {current && (
          <>
            <button className="btn small" type="button" disabled={busy || !name.trim()} onClick={() => void update(current)}>
              Update preset
            </button>
            <button className="btn small danger" type="button" disabled={busy} onClick={() => setConfirming(true)}>
              Delete preset
            </button>
          </>
        )}
      </div>
      {confirming && current && (
        <div className="notice calm fillbar" role="group" aria-label="Confirm delete">
          <span>Delete your preset “{current.name}”? The form keeps what it shows.</span>
          <button className="btn small danger" type="button" disabled={busy} onClick={() => void remove(current)}>
            Delete
          </button>
          <button className="btn small" type="button" disabled={busy} onClick={() => setConfirming(false)}>
            Keep it
          </button>
        </div>
      )}
      {problem && (
        <p className="notice bad problem" id="preset-problem" role="alert">
          {problem}
        </p>
      )}
      {note && (
        <p className="muted small" id="preset-note" role="status">
          {note}
        </p>
      )}
    </div>
  )
}
