import { useState } from 'react'
import { Navigate, useLocation, useNavigate } from 'react-router-dom'
import { api, V1 } from '../lib/api'
import { useApp } from '../lib/app-context'
import { Field } from '../components/ui'
import { Icon } from '../components/icons'

export default function Login({ mode }: { mode: 'login' | 'setup' }) {
  const { status, user, refresh } = useApp()
  const navigate = useNavigate()
  const loc = useLocation()
  const [form, setForm] = useState({ email: '', password: '', name: '' })
  const [err, setErr] = useState(() => new URLSearchParams(window.location.search).get('error') || '')
  const [busy, setBusy] = useState(false)

  // ?next=/app-signin…: a Pocket app's sign-in continues on the server's own page after this
  const serverNext = new URLSearchParams(window.location.search).get('next') || ''
  const appNext = serverNext.startsWith('/app-signin?') ? serverNext : ''
  const from = (loc.state as { from?: string } | null)?.from || '/'
  if (status && user && appNext) { window.location.replace(appNext); return null }
  if (status && user) return <Navigate to={from} replace />
  if (status && mode === 'setup' && !status.needs_setup) return <Navigate to="/login" replace />
  if (status && mode === 'login' && status.needs_setup) return <Navigate to={{ pathname: '/setup', search: window.location.search }} replace />

  const submit = async (e: React.FormEvent) => {
    e.preventDefault()
    setBusy(true); setErr('')
    try {
      await api.post(`${V1}/auth/${mode}`, form)
      await refresh()
      if (appNext) window.location.replace(appNext); else navigate(from, { replace: true })
    } catch (e) { setErr((e as Error).message) } finally { setBusy(false) }
  }
  const sso = !!status?.oidc
  const set = (k: keyof typeof form) => (e: React.ChangeEvent<HTMLInputElement>) => setForm(f => ({ ...f, [k]: e.target.value }))
  const title = status?.title || 'Pocket AI'

  return (
    <div className="login-wrap">
      <div className="login-card">
        <div className="login-brand">
          <img src="/favicon.svg" alt="" width={44} height={44} />
          <h1>{title}</h1>
          <p className="login-tagline">{mode === 'setup' ? (sso ? 'Welcome! Sign in to get started.' : 'Welcome! Create the first account to get started.') : 'Claude Code and Codex on your server — from your phone, your laptop, anywhere.'}</p>
        </div>
        {sso && <>
          <a className="btn primary lg block" href={`${V1}/auth/oidc/start?next=${encodeURIComponent(appNext || from)}`}>
            <Icon name="key" size={16} />Sign in with {status?.oidc_name || 'Pocket Core'}
          </a>
          <div className="login-or"><span>{mode === 'setup' ? 'or create an account' : 'or with a password'}</span></div>
        </>}
        <form onSubmit={submit} className="stack">
          {mode === 'setup' && <Field label="Your name"><input value={form.name} onChange={set('name')} autoFocus autoComplete="name" /></Field>}
          <Field label="Email"><input type="email" value={form.email} onChange={set('email')} required autoFocus={mode === 'login' && !sso} autoComplete="username" /></Field>
          <Field label="Password" help={mode === 'setup' ? 'At least 8 characters' : undefined}>
            <input type="password" value={form.password} onChange={set('password')} required minLength={mode === 'setup' ? 8 : 1} autoComplete={mode === 'setup' ? 'new-password' : 'current-password'} />
          </Field>
          {err && <div className="callout danger"><Icon name="alert" size={15} /><span>{err}</span></div>}
          <button type="submit" className={`btn lg block ${sso ? '' : 'primary'}`} disabled={busy}>{busy ? 'Please wait…' : mode === 'setup' ? 'Create account' : 'Sign in'}</button>
        </form>
        {mode === 'setup' && <p className="login-note">You become the admin. Add others later under Settings → Users; only people you allow may run agents.</p>}
      </div>
      {status?.version && <p className="login-version">Pocket AI v{status.version.replace(/^v/, '')}</p>}
    </div>
  )
}
