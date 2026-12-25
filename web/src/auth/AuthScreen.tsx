import { useMemo, useState, type FormEvent } from 'react'
import { authCalls } from '../api/calls.ts'
import { asApiError } from '../api/client.ts'
import type { AuthStatus } from '../api/types.ts'
import { useClient } from '../app/client-context.ts'
import { BrandMark } from '../app/icons.tsx'
import { Problem } from '../servers/parts.tsx'

export function AuthScreen({ status, onDone }: { status: AuthStatus; onDone: () => void }) {
  const client = useClient()
  const auth = useMemo(() => authCalls(client), [client])
  const [email, setEmail] = useState(status.needs_setup ? 'admin@localhost' : '')
  const [displayName, setDisplayName] = useState('admin')
  const [password, setPassword] = useState('')
  const [confirm, setConfirm] = useState('')
  const [setupToken, setSetupToken] = useState('')
  const [busy, setBusy] = useState(false)
  const [problem, setProblem] = useState('')

  const submitSetup = async (e: FormEvent) => {
    e.preventDefault()
    setProblem('')
    if (password.length < 10) {
      setProblem('Password must be at least 10 characters long.')
      return
    }
    if (password !== confirm) {
      setProblem('The two passwords do not match.')
      return
    }
    if (status.setup_token_required && !setupToken.trim()) {
      setProblem('Enter the one-time setup token mangest printed when it started.')
      return
    }
    setBusy(true)
    try {
      await auth.setup({
        email: email.trim(),
        display_name: displayName.trim(),
        password,
        ...(status.setup_token_required ? { setup_token: setupToken.trim() } : {}),
      })
      onDone()
    } catch (err) {
      setProblem(asApiError(err).message)
    } finally {
      setBusy(false)
    }
  }

  const submitLogin = async (e: FormEvent) => {
    e.preventDefault()
    setProblem('')
    if (!email.trim() || !password) {
      setProblem('Enter your email and password.')
      return
    }
    setBusy(true)
    try {
      await auth.login({ email: email.trim(), password })
      onDone()
    } catch (err) {
      setProblem(asApiError(err).message)
    } finally {
      setBusy(false)
    }
  }

  return (
    <div className="auth-wrap">
      <main className="card auth-card" id="main">
        <div className="auth-brand">
          <BrandMark />
          <span>mangest</span>
        </div>
        {status.needs_setup ? (
          <>
            <h1>Set up mangest sign-in</h1>
            <p className="sub">Claim the owner account with a password before anyone else opens this server.</p>
            <Problem message={problem} />
            <form className="form" id="setup-form" onSubmit={(e) => void submitSetup(e)} noValidate>
              {status.setup_token_required && (
                <div className="field">
                  <label htmlFor="su-token">One-time setup token</label>
                  <input
                    id="su-token"
                    type="text"
                    autoComplete="off"
                    value={setupToken}
                    onChange={(e) => setSetupToken(e.target.value)}
                    placeholder="Printed in mangest's start log"
                  />
                </div>
              )}
              <div className="field">
                <label htmlFor="su-email">Owner email</label>
                <input id="su-email" type="email" autoComplete="email" value={email} onChange={(e) => setEmail(e.target.value)} />
              </div>
              <div className="field">
                <label htmlFor="su-name">Display name</label>
                <input id="su-name" type="text" autoComplete="name" maxLength={80} value={displayName} onChange={(e) => setDisplayName(e.target.value)} />
              </div>
              <div className="field">
                <label htmlFor="su-pw">Password</label>
                <input id="su-pw" type="password" autoComplete="new-password" value={password} onChange={(e) => setPassword(e.target.value)} />
                <p className="help">At least 10 characters.</p>
              </div>
              <div className="field">
                <label htmlFor="su-pw2">Confirm password</label>
                <input id="su-pw2" type="password" autoComplete="new-password" value={confirm} onChange={(e) => setConfirm(e.target.value)} />
              </div>
              <div className="form-actions">
                <button className="btn primary" type="submit" disabled={busy}>
                  {busy ? 'Setting up…' : 'Create owner password'}
                </button>
              </div>
            </form>
          </>
        ) : (
          <>
            <h1>Sign in to mangest</h1>
            <p className="sub">Use the account an owner set up for you.</p>
            <Problem message={problem} />
            <form className="form" id="login-form" onSubmit={(e) => void submitLogin(e)} noValidate>
              <div className="field">
                <label htmlFor="li-email">Email</label>
                <input id="li-email" type="email" autoComplete="email" value={email} onChange={(e) => setEmail(e.target.value)} />
              </div>
              <div className="field">
                <label htmlFor="li-pw">Password</label>
                <input id="li-pw" type="password" autoComplete="current-password" value={password} onChange={(e) => setPassword(e.target.value)} />
              </div>
              <div className="form-actions">
                <button className="btn primary" type="submit" disabled={busy}>
                  {busy ? 'Signing in…' : 'Sign in'}
                </button>
              </div>
            </form>
          </>
        )}
      </main>
    </div>
  )
}
