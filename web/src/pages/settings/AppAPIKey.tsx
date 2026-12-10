import { useEffect, useRef, useState } from 'react'
import { api, V1 } from '../../lib/api'
import { Field, errMsg, useToast, Confirm, Segmented } from '../../components/ui'
import { Section } from './common'

/** GET /settings/app-api-key (server app_api_key.go). Keys themselves never come back. */
interface Usage { month: string; requests: number; input_tokens: number; output_tokens: number; cost_usd: number; last_used?: string; last_error?: string }
interface ProviderView { id: ProviderID; name: string; site: string; set: boolean; last4?: string; model: string; models: string[]; usage: Usage }
interface KeysView { providers: ProviderView[]; preferred: string; app_model: string; runs_on: string; setup_url: string }
type ProviderID = 'anthropic' | 'openai' | 'gemini'

const A = ({ href, children }: { href: string; children: React.ReactNode }) => <a href={href} target="_blank" rel="noreferrer">{children}</a>

/** The steps to get a key, per provider. */
const STEPS: Record<ProviderID, React.ReactNode[]> = {
  anthropic: [
    <>Open <A href="https://platform.claude.com">platform.claude.com</A> and sign in or create an account. This is the Claude Console, separate from your claude.ai subscription; the same email is fine.</>,
    <>Under <b>Billing</b>, add credit. $5–10 lasts a long time for app jobs.</>,
    <>Under <b>Limits</b>, set a monthly spend limit, so a busy app can never cost more than you chose.</>,
    <>Under <b>API keys</b>, press <b>Create key</b>, name it “Pocket AI” and copy it. It starts with <code>sk-ant-</code> and is shown only once.</>,
    <>Paste it below and press <b>Check and save</b>. Pocket AI checks it with Anthropic before saving it.</>,
  ],
  openai: [
    <>Open <A href="https://platform.openai.com">platform.openai.com</A> and sign in or create an account. This is OpenAI's API platform, separate from your ChatGPT subscription; the same email is fine.</>,
    <>Under <b>Settings → Billing</b>, add credit. $5–10 lasts a long time for app jobs.</>,
    <>Under <b>Settings → Limits</b>, set a monthly budget, so a busy app can never cost more than you chose.</>,
    <>Under <b>API keys</b>, press <b>Create new secret key</b>, name it “Pocket AI” and copy it. It starts with <code>sk-</code> and is shown only once.</>,
    <>Paste it below and press <b>Check and save</b>. Pocket AI checks it with OpenAI and reads which models it may use.</>,
  ],
  gemini: [
    <>Open <A href="https://aistudio.google.com">aistudio.google.com</A> and sign in with your Google account.</>,
    <>Press <b>Get API key</b>, then <b>Create API key</b> (AI Studio makes a Google Cloud project for it if you have none). Copy the key; it starts with <code>AIza</code>.</>,
    <>The free tier needs no card, but its limits are low and Google may use what your apps send to improve its products. For private data, press <b>Set up billing</b> for the key's project in AI Studio, and set a budget in Google Cloud → Billing.</>,
    <>Paste it below and press <b>Check and save</b>. Pocket AI checks it with Google and reads which models it may use.</>,
  ],
}

const PLACEHOLDER: Record<ProviderID, string> = { anthropic: 'sk-ant-api03-…', openai: 'sk-proj-…', gemini: 'AIza…' }
const TIP: Record<ProviderID, string> = {
  anthropic: 'Model tip: Sonnet is a good default. Haiku is cheapest and fine for simple jobs like sorting expenses or reading tracking numbers. Opus costs the most.',
  openai: 'Model tip: the plain GPT model is a good default; “mini” models are cheaper and fine for simple jobs.',
  gemini: 'Model tip: Flash is quick and cheap and a good default; Pro is for harder jobs.',
}
const ENGINE: Record<ProviderID, string> = { anthropic: 'Claude', openai: 'Codex/GPT', gemini: 'Gemini' }

/** Settings → App defaults → "API keys for apps": why, the steps to get a key from each provider, and where to paste it. */
export function AppAPIKeySection({ appModel }: { appModel?: string }) {
  const [view, setView] = useState<KeysView | null>(null)
  const [tab, setTab] = useState<ProviderID | null>(null)
  const [err, setErr] = useState('')
  const ref = useRef<HTMLDivElement>(null)
  // again when the default model for apps (below) changes: what it runs as is shown here
  useEffect(() => { api.get<KeysView>(`${V1}/settings/app-api-key`).then(setView).catch(e => setErr(errMsg(e))) }, [appModel])
  // apps link here (…/settings/app-defaults#api-key) when something needs a key
  useEffect(() => { if (view && window.location.hash === '#api-key') ref.current?.scrollIntoView({ block: 'start' }) }, [view])

  const saved = view?.providers.filter(p => p.set) ?? []
  const shown = tab ?? (saved[0]?.id || 'anthropic')
  const current = view?.providers.find(p => p.id === shown)

  return (
    <div id="api-key" ref={ref}>
      <Section title="API keys for apps"
        sub="Some apps ask an AI by themselves: Money sorts every new expense, PR Review writes walkthroughs, Voice tidies memos. Subscriptions (Claude, ChatGPT, Google) are for your own use, so anything an app does on its own needs an API key from Anthropic, OpenAI or Google. One is enough. Your chats, agents, panels and schedules stay on your subscriptions.">
        <div className="stack">
          {view && (saved.length ? (
            <div className="row" style={{ gap: 8, flexWrap: 'wrap' }}>
              <span className="badge ok">Default model for apps runs as {view.runs_on || saved.map(p => p.name).join(', ')}</span>
              <span className="muted small">That is your <a href="#app-model" onClick={e => { e.preventDefault(); document.getElementById('app-model')?.scrollIntoView({ block: 'start', behavior: 'smooth' }) }}>Default model for apps</a> below; change it there (Sonnet costs about half of Opus). Apps use your key{saved.length > 1 ? 's' : ''} for everything they ask, including buttons you press.</span>
            </div>
          ) : (
            <div className="row" style={{ gap: 8, flexWrap: 'wrap' }}>
              <span className="badge accent">No key yet</span>
              <span className="muted small">Things apps do on their own are paused and say so. What you start yourself, like pressing an AI button, still runs on your subscription.</span>
            </div>
          ))}
          {saved.length > 0 && (
            <p className="muted small" style={{ margin: 0 }}>
              Which key answers: an app's model decides. Claude models use the Anthropic key, Codex/GPT models the OpenAI key, Gemini models the Google key. When that one has no key, the preferred key answers with its stand-in model.
            </p>
          )}
          {view && saved.length > 1 && (
            <Field label="Preferred key" help="Answers models that have no key of their own (for example a Claude model when you only added OpenAI and Google).">
              <select value={view.preferred} onChange={async e => {
                try { setView(await api.patch<KeysView>(`${V1}/settings/app-api-key`, { preferred: e.target.value })) } catch (x) { setErr(errMsg(x)) }
              }}>
                {saved.map(p => <option key={p.id} value={p.id}>{p.name} · stand-in {p.model}</option>)}
              </select>
            </Field>
          )}
          {err && <p className="small" style={{ margin: 0, color: 'var(--danger)' }}>{err}</p>}

          {view && (
            <Segmented<ProviderID> label="Provider" value={shown} onChange={setTab}
              options={view.providers.map(p => ({ value: p.id, label: <>{p.name}{p.set && ' ✓'}</> }))} />
          )}
          {view && current && <ProviderPanel key={current.id} p={current} onView={setView} />}
        </div>
      </Section>
    </div>
  )
}

function ProviderPanel({ p, onView }: { p: ProviderView; onView: (v: KeysView) => void }) {
  const { toast } = useToast()
  const [key, setKey] = useState('')
  const [busy, setBusy] = useState(false)
  const [err, setErr] = useState('')
  const [remove, setRemove] = useState(false)
  const save = async () => {
    setBusy(true); setErr('')
    try { onView(await api.put<KeysView>(`${V1}/settings/app-api-key`, { provider: p.id, key })); setKey(''); toast(`${p.name} key checked and saved`) }
    catch (e) { setErr(errMsg(e)) } finally { setBusy(false) }
  }
  const drop = async () => {
    setRemove(false)
    try { onView(await api.del<KeysView>(`${V1}/settings/app-api-key?provider=${p.id}`)); toast(`${p.name} key removed`) } catch (e) { toast(errMsg(e), 'err') }
  }
  const pickModel = async (m: string) => {
    try { onView(await api.patch<KeysView>(`${V1}/settings/app-api-key`, { models: { [p.id]: m } })) } catch (e) { toast(errMsg(e), 'err') }
  }
  const u = p.usage
  const month = new Date(u.month + '-01T12:00:00').toLocaleDateString(undefined, { month: 'long' })

  return (
    <div className="stack">
      {p.set && (
        <div className="row" style={{ gap: 8, flexWrap: 'wrap' }}>
          <span className="badge ok">Key saved · ends in {p.last4}</span>
          <span className="muted small">
            {month}: {u.requests} request{u.requests === 1 ? '' : 's'} · {(u.input_tokens + u.output_tokens).toLocaleString()} tokens
            {p.id === 'anthropic' && u.cost_usd > 0 && <> · about ${u.cost_usd.toFixed(u.cost_usd < 1 ? 3 : 2)} at list prices</>}
            {' '}(your bill is at <A href={p.site}>{p.site.replace('https://', '')}</A>)
          </span>
        </div>
      )}
      {p.set && u.last_error && <p className="small" style={{ margin: 0, color: 'var(--danger)' }}>Last problem: {u.last_error}</p>}

      <ol className="small" style={{ margin: 0, paddingLeft: 20, lineHeight: 1.6 }}>
        {STEPS[p.id].map((s, i) => <li key={i}>{s}</li>)}
      </ol>

      <Field label={p.set ? `Replace the ${p.name} key` : `${p.name} API key`} help="Stored encrypted on this server and only used for your apps. Nobody else on this server can use it.">
        <div className="row" style={{ gap: 8 }}>
          <input type="password" value={key} onChange={e => setKey(e.target.value)} placeholder={PLACEHOLDER[p.id]} autoComplete="off" spellCheck={false} style={{ flex: 1, minWidth: 0 }}
            onKeyDown={e => { if (e.key === 'Enter' && key.trim()) save() }} />
          <button className="btn primary" disabled={busy || !key.trim()} onClick={save}>{busy ? 'Checking…' : 'Check and save'}</button>
          {p.set && <button className="btn" onClick={() => setRemove(true)}>Remove</button>}
        </div>
      </Field>
      {err && <p className="small" style={{ margin: 0, color: 'var(--danger)' }}>{err}</p>}

      {p.set && p.models.length > 0 && (
        <Field label="Stand-in model on this key" help={`Only used when an app asks for a model from a provider you have no key for (say, a ${p.id === 'openai' ? 'Claude' : 'Codex/GPT'} model). ${ENGINE[p.id]} models, like your default for apps when it is one, run as themselves.`}>
          <select value={p.model} onChange={e => pickModel(e.target.value)}>
            {p.models.map(m => <option key={m} value={m}>{m}</option>)}
          </select>
        </Field>
      )}
      <p className="muted small" style={{ margin: 0 }}>{TIP[p.id]}</p>

      {remove && <Confirm title={`Remove the ${p.name} key?`} confirmLabel="Remove"
        message="Apps stop using it. If it was your only key, things apps do on their own stop until you add one again, and buttons you press go back to your subscription."
        onCancel={() => setRemove(false)} onConfirm={drop} />}
    </div>
  )
}
