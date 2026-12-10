import { useEffect, useRef, useState } from 'react'
import { api, V1 } from '../../lib/api'
import { Field, errMsg, useToast, Confirm } from '../../components/ui'
import { Section } from './common'

/** GET /settings/app-api-key (server app_api_key.go). The key itself never comes back. */
interface KeyView {
  set: boolean
  last4?: string
  model: string
  setup_url: string
  usage: { month: string; requests: number; input_tokens: number; output_tokens: number; cost_usd: number; last_used?: string; last_error?: string }
}

const CONSOLE = 'https://platform.claude.com'

/** Settings → App defaults → "API key for apps": why, the steps to get one, and the box to paste it in. */
export function AppAPIKeySection() {
  const { toast } = useToast()
  const [view, setView] = useState<KeyView | null>(null)
  const [key, setKey] = useState('')
  const [busy, setBusy] = useState(false)
  const [err, setErr] = useState('')
  const [remove, setRemove] = useState(false)
  const ref = useRef<HTMLDivElement>(null)
  useEffect(() => { api.get<KeyView>(`${V1}/settings/app-api-key`).then(setView).catch(e => setErr(errMsg(e))) }, [])
  // apps link here (…/settings/app-defaults#api-key) when something needs a key
  useEffect(() => { if (view && window.location.hash === '#api-key') ref.current?.scrollIntoView({ block: 'start' }) }, [view])

  const save = async () => {
    setBusy(true); setErr('')
    try {
      const v = await api.put<KeyView>(`${V1}/settings/app-api-key`, { key })
      setView(v); setKey(''); toast('Key checked and saved')
    } catch (e) { setErr(errMsg(e)) } finally { setBusy(false) }
  }
  const drop = async () => {
    setRemove(false)
    try { setView(await api.del<KeyView>(`${V1}/settings/app-api-key`)); toast('Key removed') } catch (e) { toast(errMsg(e), 'err') }
  }
  const u = view?.usage
  const month = u ? new Date(u.month + '-01T12:00:00').toLocaleDateString(undefined, { month: 'long' }) : ''

  return (
    <div id="api-key" ref={ref}>
      <Section title="API key for apps"
        sub="Some apps ask Claude by themselves: Money sorts every new expense, PR Review writes walkthroughs, Voice tidies memos. Anthropic's terms keep your Claude subscription for your own use, so anything an app does on its own needs an Anthropic API key. Your chats, agents, panels and schedules stay on your subscription.">
        <div className="stack">
          {view && (view.set ? (
            <div className="row" style={{ gap: 8, flexWrap: 'wrap' }}>
              <span className="badge ok">Key saved · ends in {view.last4}</span>
              <span className="muted small">Apps use it for everything they ask, including buttons you press. Claude models run as <code>{view.model}</code> unless an app picks another.</span>
            </div>
          ) : (
            <div className="row" style={{ gap: 8, flexWrap: 'wrap' }}>
              <span className="badge accent">No key yet</span>
              <span className="muted small">Things apps do on their own are paused and say so. What you start yourself, like pressing an AI button, still runs on your Claude subscription.</span>
            </div>
          ))}
          {view?.set && u && (
            <p className="muted small" style={{ margin: 0 }}>
              {month}: {u.requests} request{u.requests === 1 ? '' : 's'} · about ${u.cost_usd.toFixed(u.cost_usd < 1 ? 3 : 2)} at list prices (your bill is on platform.claude.com)
              {u.last_error && <><br /><span style={{ color: 'var(--danger)' }}>Last problem: {u.last_error}</span></>}
            </p>
          )}

          <ol className="small" style={{ margin: 0, paddingLeft: 20, lineHeight: 1.6 }}>
            <li>Open <a href={CONSOLE} target="_blank" rel="noreferrer">platform.claude.com</a> and sign in or create an account. This is the Claude Console, separate from claude.ai; the same email is fine.</li>
            <li>Under <b>Billing</b>, add credit. $5–10 lasts a long time for app jobs.</li>
            <li>Under <b>Limits</b>, set a monthly spend limit, so a busy app can never cost more than you chose.</li>
            <li>Under <b>API keys</b>, press <b>Create key</b>, name it “Pocket AI” and copy it. It starts with <code>sk-ant-</code> and is shown only once.</li>
            <li>Paste it below and press <b>Check and save</b>. Pocket AI checks it with Anthropic before saving it.</li>
          </ol>

          <Field label={view?.set ? 'Replace the key' : 'Anthropic API key'} help="Stored encrypted on this server and only used for your apps. Nobody else on this server can use it.">
            <div className="row" style={{ gap: 8 }}>
              <input type="password" value={key} onChange={e => setKey(e.target.value)} placeholder="sk-ant-api03-…" autoComplete="off" spellCheck={false} style={{ flex: 1, minWidth: 0 }}
                onKeyDown={e => { if (e.key === 'Enter' && key.trim()) save() }} />
              <button className="btn primary" disabled={busy || !key.trim()} onClick={save}>{busy ? 'Checking…' : 'Check and save'}</button>
              {view?.set && <button className="btn" onClick={() => setRemove(true)}>Remove</button>}
            </div>
          </Field>
          {err && <p className="small" style={{ margin: 0, color: 'var(--danger)' }}>{err}</p>}
          <p className="muted small" style={{ margin: 0 }}>Model tip: Sonnet is a good default. Haiku is cheapest and fine for simple jobs like sorting expenses or reading tracking numbers. Opus costs the most. Pick models below.</p>
        </div>
      </Section>
      {remove && <Confirm title="Remove the API key?" confirmLabel="Remove"
        message="Things your apps do on their own stop until you add a key again. Buttons you press go back to your Claude subscription."
        onCancel={() => setRemove(false)} onConfirm={drop} />}
    </div>
  )
}
