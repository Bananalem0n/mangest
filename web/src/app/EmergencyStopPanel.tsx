import { useEffect, useRef, useState } from 'react'
import type { EmergencyStop, Project } from '../api/types.ts'
import { projectCalls } from '../api/project-calls.ts'
import { useClient } from './client-context.ts'

export function EmergencyStopPanel({ project, onProject }: { project: Project; onProject: (stop?: EmergencyStop | null) => void }) {
  const client = useClient()
  const calls = projectCalls(client, project.id)
  const dialog = useRef<HTMLDialogElement>(null)
  const [release, setRelease] = useState(false)
  const [reason, setReason] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const submitting = useRef(false)
  const [snapshotRevision, setSnapshotRevision] = useState<number | null>(null)
  const [dialogOpen, setDialogOpen] = useState(false)
  const stop = project.emergency_stop

  useEffect(() => {
    if (dialog.current?.open) {
      dialog.current.close()
      setDialogOpen(false)
      setReason('')
      setError('')
    }
  }, [project.id, project.emergency_stop?.revision])

  useEffect(() => {
    if (dialogOpen) dialog.current?.showModal()
  }, [dialogOpen])

  const openDialog = (isRelease: boolean) => {
    setRelease(isRelease)
    setError('')
    setReason('')
    setSnapshotRevision(isRelease ? stop?.revision ?? null : null)
    setDialogOpen(true)
  }

  const submit = async () => {
    if (submitting.current) return
    const text = reason.trim()
    if (release && (!text || snapshotRevision === null)) return
    submitting.current = true
    setBusy(true)
    setError('')
    try {
      const result = release ? await calls.releaseEmergencyStop(text, snapshotRevision!) : await calls.engageEmergencyStop(text || undefined)
      setDialogOpen(false)
      dialog.current?.close()
      setReason('')
      onProject(result.emergency_stop)
    } catch (err) {
      setError(err instanceof Error ? err.message : 'The emergency stop could not be changed. Reload and try again.')
      onProject()
    } finally {
      submitting.current = false
      setBusy(false)
    }
  }

  return (
    <section className={stop ? 'notice bad emergency-stop' : 'emergency-stop'} aria-label="Emergency stop">
      {stop ? (
        <>
          <strong>Emergency stop is on.</strong> New starts are blocked; running work is not undone or guaranteed to stop.
          <div>Engaged by {stop.engaged_by_name || 'an account'} at {new Date(stop.engaged_at).toLocaleString()}{stop.reason ? `: ${stop.reason}` : '.'}</div>
          {project.role === 'admin' && <button className="btn danger small" type="button" onClick={() => openDialog(true)}>Release emergency stop</button>}
        </>
      ) : (
        project.role !== 'viewer' && <button className="btn quiet" type="button" onClick={() => openDialog(false)}>Emergency stop</button>
      )}
      {dialogOpen && <dialog ref={dialog} onClose={() => setDialogOpen(false)} className="sheet" aria-labelledby="emergency-stop-title">
        <form method="dialog" onSubmit={(e) => { e.preventDefault(); void submit() }}>
          <div className="sheet-head"><h3 id="emergency-stop-title">{release ? 'Release emergency stop' : 'Engage emergency stop'}</h3></div>
          <div className="sheet-body">
            {!release && <p>This blocks new starts in this project. Running work is not undone and may continue.</p>}
            {release && <p>Only release when it is safe to allow new starts again.</p>}
            <label>Reason{release ? ' (required)' : ' (optional)'}<textarea value={reason} maxLength={500} required={release} onChange={(e) => setReason(e.target.value)} /></label>
            {error && <p className="field-err" role="alert">{error}</p>}
          </div>
          <div className="sheet-foot"><button className="btn" type="button" onClick={() => { setDialogOpen(false); dialog.current?.close() }}>Close</button><button className="btn danger-primary" type="submit" disabled={busy || (release && !reason.trim())}>{busy ? 'Saving…' : release ? 'Release stop' : 'Engage stop'}</button></div>
        </form>
      </dialog>}
    </section>
  )
}
