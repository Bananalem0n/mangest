import { useMemo, useState, type FormEvent } from 'react'
import { Link, useNavigate } from 'react-router'
import { authCalls } from '../api/calls.ts'
import { asApiError } from '../api/client.ts'
import { useClient } from '../app/client-context.ts'
import { useFrameData } from '../app/frame-data.ts'
import { homePath, projectPath } from '../app/paths.ts'
import { readPrefs } from '../app/prefs.ts'
import { Problem } from '../servers/parts.tsx'

export function NewProjectPage() {
  const client = useClient()
  const root = useMemo(() => authCalls(client), [client])
  const { me, projects, onReload } = useFrameData()
  const navigate = useNavigate()

  const [name, setName] = useState('')
  const [slug, setSlug] = useState('')
  const [description, setDescription] = useState('')
  const [busy, setBusy] = useState(false)
  const [problem, setProblem] = useState('')
  const [fieldErr, setFieldErr] = useState<Record<string, string>>({})

  if (!me.user.is_owner) {
    return (
      <>
        <div className="title-row">
          <h1>New project</h1>
        </div>
        <p className="notice">Only an owner of mangest can create a project.</p>
      </>
    )
  }

  const submit = async (e: FormEvent) => {
    e.preventDefault()
    setProblem('')
    setFieldErr({})
    if (!name.trim()) {
      setFieldErr({ name: 'Give the project a name.' })
      return
    }
    setBusy(true)
    try {
      const created = await root.createProject({
        name: name.trim(),
        ...(slug.trim() ? { slug: slug.trim() } : {}),
        description: description.trim(),
      })
      onReload?.()
      navigate(projectPath(created.id, 'servers'))
    } catch (err) {
      const ae = asApiError(err)
      const f = typeof ae.details.field === 'string' ? ae.details.field : ''
      if (f) setFieldErr({ [f]: ae.message })
      else setProblem(ae.message)
    } finally {
      setBusy(false)
    }
  }

  const back = homePath(projects, readPrefs().start)

  return (
    <>
      <div className="title-row">
        <div>
          <h1>New project</h1>
          <p className="sub">A space with its own servers, repositories, tasks, and access.</p>
        </div>
      </div>
      <Problem message={problem} />
      <section className="card narrow">
        <form className="form" id="new-project-form" onSubmit={(e) => void submit(e)} noValidate>
          <div className="field">
            <label htmlFor="np-name">Name</label>
            <input id="np-name" type="text" maxLength={80} value={name} onChange={(e) => setName(e.target.value)} placeholder="Production platform" />
            {fieldErr.name && <p className="field-err">{fieldErr.name}</p>}
          </div>
          <div className="field">
            <label htmlFor="np-slug">Short name (slug)</label>
            <input id="np-slug" type="text" maxLength={63} value={slug} onChange={(e) => setSlug(e.target.value)} placeholder="Derived from name" />
            {fieldErr.slug ? <p className="field-err">{fieldErr.slug}</p> : <p className="help">Optional. Lower-case letters, digits, and hyphens.</p>}
          </div>
          <div className="field">
            <label htmlFor="np-desc">Description</label>
            <textarea id="np-desc" rows={3} value={description} onChange={(e) => setDescription(e.target.value)} placeholder="What this team manages" />
          </div>
          <div className="form-actions">
            {back && (
              <Link className="btn" to={back}>
                Cancel
              </Link>
            )}
            <button className="btn primary" type="submit" disabled={busy}>
              {busy ? 'Creating…' : 'Create project'}
            </button>
          </div>
        </form>
      </section>
    </>
  )
}
