import { useCallback, useMemo, useState, type FormEvent } from 'react'
import { authCalls } from '../api/calls.ts'
import { asApiError } from '../api/client.ts'
import { useClient } from '../app/client-context.ts'
import { useFrameData } from '../app/frame-data.ts'
import { readPrefs, startPages, writePrefs, type StartPage } from '../app/prefs.ts'
import { Problem, Toast } from '../servers/parts.tsx'

export function AccountPage() {
  const client = useClient()
  const auth = useMemo(() => authCalls(client), [client])
  const { me, auth: authStatus, onReload } = useFrameData()
  const [problem, setProblem] = useState('')
  const [toast, setToast] = useState('')
  const clearToast = useCallback(() => setToast(''), [])

  // Turn on sign-in (loopback single-user mode)
  const [setupEmail, setSetupEmail] = useState(me.user.email)
  const [setupName, setSetupName] = useState(me.user.display_name)
  const [setupPw, setSetupPw] = useState('')
  const [setupConfirm, setSetupConfirm] = useState('')
  const [busy, setBusy] = useState(false)

  // Change own password
  const [currentPw, setCurrentPw] = useState('')
  const [newPw, setNewPw] = useState('')
  const [newConfirm, setNewConfirm] = useState('')

  const turnOn = async (e: FormEvent) => {
    e.preventDefault()
    setProblem('')
    if (setupPw.length < 10) {
      setProblem('Password must be at least 10 characters long.')
      return
    }
    if (setupPw !== setupConfirm) {
      setProblem('The two passwords do not match.')
      return
    }
    setBusy(true)
    try {
      await auth.setup({ email: setupEmail.trim(), display_name: setupName.trim(), password: setupPw })
      setSetupPw('')
      setSetupConfirm('')
      setToast('Sign-in is now turned on.')
      onReload?.()
    } catch (err) {
      setProblem(asApiError(err).message)
    } finally {
      setBusy(false)
    }
  }

  const changePassword = async (e: FormEvent) => {
    e.preventDefault()
    setProblem('')
    if (!currentPw) {
      setProblem('Enter your current password.')
      return
    }
    if (newPw.length < 10) {
      setProblem('New password must be at least 10 characters long.')
      return
    }
    if (newPw !== newConfirm) {
      setProblem('The two new passwords do not match.')
      return
    }
    setBusy(true)
    try {
      await auth.changePassword({ current_password: currentPw, new_password: newPw })
      setCurrentPw('')
      setNewPw('')
      setNewConfirm('')
      setToast('Password changed. Other sessions were signed out.')
    } catch (err) {
      setProblem(asApiError(err).message)
    } finally {
      setBusy(false)
    }
  }

  const signOut = async () => {
    setProblem('')
    setBusy(true)
    try {
      await auth.logout()
      onReload?.()
    } catch (err) {
      setProblem(asApiError(err).message)
      setBusy(false)
    }
  }

  const authEnabled = authStatus?.auth_enabled ?? false

  return (
    <>
      <div className="title-row">
        <div>
          <h1>Account</h1>
          <p className="sub">Your account and sign-in settings.</p>
        </div>
      </div>
      <Problem message={problem} />
      <section className="card narrow" aria-labelledby="acc-who">
        <div className="card-head">
          <h2 id="acc-who">{me.user.display_name}</h2>
          {me.user.is_owner && <span className="pill">Owner</span>}
        </div>
        <dl className="facts">
          <dt>Email</dt>
          <dd>{me.user.email}</dd>
          <dt>Sign-in</dt>
          <dd>{authEnabled ? 'Required' : 'Off (local single-user mode)'}</dd>
        </dl>
      </section>

      <Preferences />

      {!authEnabled ? (
        <section className="card narrow" aria-labelledby="acc-enable">
          <div className="card-head">
            <h2 id="acc-enable">Turn on sign-in</h2>
          </div>
          <p className="muted">
            mangest currently lets requests from this computer act as {me.user.display_name} without a password. Set a password to require sign-in.
          </p>
          <form className="form" id="enable-auth-form" onSubmit={(e) => void turnOn(e)} noValidate>
            <div className="field">
              <label htmlFor="ea-email">Owner email</label>
              <input id="ea-email" type="email" value={setupEmail} onChange={(e) => setSetupEmail(e.target.value)} />
            </div>
            <div className="field">
              <label htmlFor="ea-name">Display name</label>
              <input id="ea-name" type="text" maxLength={80} value={setupName} onChange={(e) => setSetupName(e.target.value)} />
            </div>
            <div className="field">
              <label htmlFor="ea-pw">Password</label>
              <input id="ea-pw" type="password" value={setupPw} onChange={(e) => setSetupPw(e.target.value)} />
              <p className="help">At least 10 characters.</p>
            </div>
            <div className="field">
              <label htmlFor="ea-pw2">Confirm password</label>
              <input id="ea-pw2" type="password" value={setupConfirm} onChange={(e) => setSetupConfirm(e.target.value)} />
            </div>
            <div className="form-actions">
              <button className="btn primary" type="submit" disabled={busy}>
                {busy ? 'Saving…' : 'Set owner password'}
              </button>
            </div>
          </form>
        </section>
      ) : (
        <>
          <section className="card narrow" aria-labelledby="acc-pw">
            <div className="card-head">
              <h2 id="acc-pw">Change password</h2>
            </div>
            <form className="form" id="change-pw-form" onSubmit={(e) => void changePassword(e)} noValidate>
              <div className="field">
                <label htmlFor="cp-cur">Current password</label>
                <input id="cp-cur" type="password" autoComplete="current-password" value={currentPw} onChange={(e) => setCurrentPw(e.target.value)} />
              </div>
              <div className="field">
                <label htmlFor="cp-new">New password</label>
                <input id="cp-new" type="password" autoComplete="new-password" value={newPw} onChange={(e) => setNewPw(e.target.value)} />
                <p className="help">At least 10 characters. Other sessions will be signed out.</p>
              </div>
              <div className="field">
                <label htmlFor="cp-new2">Confirm new password</label>
                <input id="cp-new2" type="password" autoComplete="new-password" value={newConfirm} onChange={(e) => setNewConfirm(e.target.value)} />
              </div>
              <div className="form-actions">
                <button className="btn primary" type="submit" disabled={busy}>
                  {busy ? 'Saving…' : 'Change password'}
                </button>
              </div>
            </form>
          </section>

          <section className="card narrow" aria-labelledby="acc-out">
            <div className="card-head">
              <h2 id="acc-out">Session</h2>
            </div>
            <p className="muted">Sign out on this browser.</p>
            <div className="form-actions">
              <button className="btn" type="button" onClick={() => void signOut()} disabled={busy}>
                Sign out
              </button>
            </div>
          </section>
        </>
      )}
      {toast && <Toast message={toast} onDone={clearToast} />}
    </>
  )
}

/** Preferences are this person's, in this browser: never a project setting, a target or an access right. */
function Preferences() {
  const [start, setStart] = useState<StartPage>(() => readPrefs().start)
  const [status, setStatus] = useState('')
  const pick = (key: StartPage) => {
    setStart(key)
    const title = startPages.find((p) => p.key === key)?.title ?? key
    setStatus(writePrefs({ ...readPrefs(), start: key }) ? `Saved. Projects now open on ${title}.` : 'This browser did not keep the choice.')
  }
  return (
    <section className="card narrow" aria-labelledby="acc-prefs">
      <div className="card-head">
        <h2 id="acc-prefs">Preferences</h2>
      </div>
      <p className="muted prefs-note">These choices are kept in this browser and affect only you.</p>
      <fieldset className="plain prefs">
        <legend>Start page</legend>
        <div className="radio-list">
          {startPages.map((p) => (
            <label className="radio-row" key={p.key}>
              <input type="radio" name="start-page" value={p.key} checked={start === p.key} onChange={() => pick(p.key)} />
              <span>{p.title}</span>
            </label>
          ))}
        </div>
      </fieldset>
      <p className="muted prefs-status" role="status">
        {status}
      </p>
    </section>
  )
}
