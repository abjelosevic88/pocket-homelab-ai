import { useEffect, useRef, useState } from 'react'
import { api, V1 } from '../../lib/api'
import { Field, errMsg, useToast, Confirm, Segmented } from '../../components/ui'
import { Section, ago } from './common'

/** GET /settings/app-api-key (server app_api_key.go). Keys themselves never come back. */
interface Usage { month: string; requests: number; input_tokens: number; output_tokens: number; cost_usd: number; last_used?: string; last_error?: string }
interface ProviderView {
  id: ProviderID; name: string; site: string; set: boolean; last4?: string; model: string; models: string[]; usage: Usage
  usage_url: string; priced: boolean; credit?: { usd: number; at: string }; left_usd?: number
}
/** GET /settings/app-api-key/usage */
interface UsageRow { key: string; requests: number; failed: number; automatic: number; input_tokens: number; output_tokens: number; cost_usd: number }
interface UsageReport {
  provider: ProviderID; days: number; priced: boolean; usage_url: string; total: UsageRow
  by_day: UsageRow[]; by_app: (UsageRow & { name: string })[]; by_model: UsageRow[]
  recent: { at: string; model: string; app: string; name: string; background: boolean; input_tokens: number; output_tokens: number; cached_tokens: number; cost_usd: number; duration_ms: number; error?: string }[]
}
const usd = (v: number) => v === 0 ? '$0.00' : Math.abs(v) < 0.001 ? '<$0.001' : '$' + v.toFixed(Math.abs(v) < 0.1 ? 3 : 2)
const tokens = (n: number) => n >= 1e6 ? (n / 1e6).toFixed(1) + 'M' : n >= 1e4 ? Math.round(n / 1e3) + 'k' : n.toLocaleString()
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
        sub="Your other apps ask an AI too: Money sorts every new expense, PR Review writes walkthroughs, Notes has an AI button. They get their answers on an API key from Anthropic, OpenAI or Google. Subscriptions (Claude, ChatGPT, Google) are for your own conversations with the agents, and their terms do not allow other apps to run on them. One key is enough. Your chats, agents, panels and schedules stay on your subscriptions.">
        <div className="stack">
          {view && (saved.length ? (
            <div className="row" style={{ gap: 8, flexWrap: 'wrap' }}>
              <span className="badge ok">Default model for apps runs as {view.runs_on || saved.map(p => p.name).join(', ')}</span>
              <span className="muted small">That is your <a href="#app-model" onClick={e => { e.preventDefault(); document.getElementById('app-model')?.scrollIntoView({ block: 'start', behavior: 'smooth' }) }}>Default model for apps</a> below; change it there (Sonnet costs about half of Opus). Apps use your key{saved.length > 1 ? 's' : ''} for everything they ask, whether you pressed a button or the app works by itself.</span>
            </div>
          ) : (
            <div className="row" style={{ gap: 8, flexWrap: 'wrap' }}>
              <span className="badge accent">No key yet</span>
              <span className="muted small">AI in your other apps is paused and says so, both the buttons you press and what an app does by itself. Chats, agents, panels and schedules here are not affected.</span>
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
            {month}: {u.requests} request{u.requests === 1 ? '' : 's'} · {tokens(u.input_tokens + u.output_tokens)} tokens
            {p.priced && <> · about {usd(u.cost_usd)} at list prices</>}
          </span>
        </div>
      )}
      {p.set && <CreditAndUsage p={p} onView={onView} />}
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

/** What is left of the credit the person entered, and the usage view. */
function CreditAndUsage({ p, onView }: { p: ProviderView; onView: (v: KeysView) => void }) {
  const { toast } = useToast()
  const [amount, setAmount] = useState('')
  const [editing, setEditing] = useState(false)
  const [open, setOpen] = useState(false)
  const saveCredit = async (v: number) => {
    try { onView(await api.put<KeysView>(`${V1}/settings/app-api-key/credit`, { provider: p.id, usd: v })); setEditing(false); setAmount(''); toast(v > 0 ? 'Credit saved' : 'Credit cleared') }
    catch (e) { toast(errMsg(e), 'err') }
  }
  const billing = p.id === 'anthropic' ? 'Billing' : p.id === 'openai' ? 'Settings → Billing' : 'Billing'
  return (
    <div className="stack">
      {p.priced && (p.credit && !editing ? (
        <div className="row" style={{ gap: 8, flexWrap: 'wrap', alignItems: 'baseline' }}>
          <span className={`badge ${(p.left_usd ?? 0) < Math.max(1, p.credit.usd * 0.1) ? 'accent' : 'ok'}`}>About {usd(Math.max(0, p.left_usd ?? 0))} left</span>
          <span className="muted small">
            of the {usd(p.credit.usd)} you entered {ago(p.credit.at)}; Pocket AI counts its requests down at list prices. The exact balance is on <A href={p.site}>{p.site.replace('https://', '')}</A> → {billing}.
          </span>
          <button className="btn sm" onClick={() => { setAmount(String(Math.max(0, p.left_usd ?? 0).toFixed(2))); setEditing(true) }}>Update</button>
        </div>
      ) : (
        <Field label="Credit on the account (optional)" help={`Providers don't let an API key read the balance. Type what is on the account now (${p.site.replace('https://', '')} → ${billing}) and Pocket AI counts its own requests down from it, so you see roughly what is left.`}>
          <div className="row" style={{ gap: 8 }}>
            <span className="muted">$</span>
            <input type="number" min="0" step="0.01" inputMode="decimal" value={amount} onChange={e => setAmount(e.target.value)} placeholder="10.00" style={{ width: 120 }} />
            <button className="btn" disabled={!(parseFloat(amount) > 0)} onClick={() => saveCredit(parseFloat(amount))}>Save</button>
            {p.credit && <button className="btn ghost" onClick={() => saveCredit(0)}>Clear</button>}
            {editing && <button className="btn ghost" onClick={() => setEditing(false)}>Cancel</button>}
          </div>
        </Field>
      ))}
      {!p.priced && (
        <p className="muted small" style={{ margin: 0 }}>
          Pocket AI counts requests and tokens for this key; {p.name}'s prices change too often to keep here, so the cost and what is left are on <A href={p.usage_url}>{p.name}'s usage page</A>.
        </p>
      )}
      <div><button className="btn sm" onClick={() => setOpen(o => !o)}>{open ? 'Hide usage' : 'Show usage'}</button></div>
      {open && <UsageView p={p} />}
    </div>
  )
}

const RANGES = [{ value: 7, label: '7 days' }, { value: 30, label: '30 days' }, { value: 90, label: '90 days' }, { value: 365, label: 'Year' }]

function UsageView({ p }: { p: ProviderView }) {
  const [days, setDays] = useState(30)
  const [rep, setRep] = useState<UsageReport | null>(null)
  const [err, setErr] = useState('')
  useEffect(() => {
    let live = true
    api.get<UsageReport>(`${V1}/settings/app-api-key/usage?provider=${p.id}&days=${days}`).then(r => { if (live) setRep(r) }).catch(e => setErr(errMsg(e)))
    return () => { live = false }
  }, [p.id, days])
  const t = rep?.total
  return (
    <div className="stack" style={{ gap: 12 }}>
      <Segmented<number> size="sm" label="Range" value={days} onChange={setDays} options={RANGES} />
      {err && <p className="small" style={{ margin: 0, color: 'var(--danger)' }}>{err}</p>}
      {rep && t && (
        <>
          <p className="small" style={{ margin: 0 }}>
            <b>{t.requests}</b> request{t.requests === 1 ? '' : 's'} ({t.automatic} by apps on their own{t.failed ? `, ${t.failed} failed` : ''}) · {tokens(t.input_tokens)} in · {tokens(t.output_tokens)} out
            {rep.priced && <> · <b>about {usd(t.cost_usd)}</b> at list prices</>}
            {' · '}<A href={rep.usage_url}>{p.name}'s own usage page</A>
          </p>
          {t.requests > 0 ? <>
            <DayBars rep={rep} />
            <table className="table">
              <thead><tr><th>App</th><th style={{ textAlign: 'right' }}>Asked</th><th style={{ textAlign: 'right' }}>Tokens</th>{rep.priced && <th style={{ textAlign: 'right' }}>Cost</th>}</tr></thead>
              <tbody>
                {rep.by_app.map(a => (
                  <tr key={a.key}>
                    <td>{a.name}{a.automatic > 0 && <div className="muted small">{a.automatic} on its own</div>}</td>
                    <td style={{ textAlign: 'right' }}>{a.requests}</td>
                    <td style={{ textAlign: 'right' }}>{tokens(a.input_tokens + a.output_tokens)}</td>
                    {rep.priced && <td style={{ textAlign: 'right' }}>{usd(a.cost_usd)}</td>}
                  </tr>
                ))}
              </tbody>
            </table>
            {rep.by_model.length > 1 && (
              <p className="muted small" style={{ margin: 0 }}>Models: {rep.by_model.map(m => `${m.key} ${m.requests}×${rep.priced ? ' ' + usd(m.cost_usd) : ''}`).join(' · ')}</p>
            )}
            <div>
              <div className="label" style={{ marginBottom: 6 }}>Latest requests</div>
              <div className="stack" style={{ gap: 4 }}>
                {rep.recent.map((c, i) => (
                  <div key={i} className="row small" style={{ gap: 8, flexWrap: 'wrap' }}>
                    <span className="muted" style={{ minWidth: 72 }} title={new Date(c.at).toLocaleString()}>{ago(c.at)}</span>
                    <span>{c.name}</span>
                    {c.background && <span className="badge">on its own</span>}
                    <span className="muted">{c.model}</span>
                    {c.error ? <span style={{ color: 'var(--danger)' }}>{c.error}</span>
                      : <span className="muted">{tokens(c.input_tokens + c.cached_tokens)} in · {tokens(c.output_tokens)} out{rep.priced ? ` · ${usd(c.cost_usd)}` : ''} · {(c.duration_ms / 1000).toFixed(1)} s</span>}
                  </div>
                ))}
              </div>
            </div>
          </> : <p className="muted small" style={{ margin: 0 }}>No requests on this key in this range yet.</p>}
        </>
      )}
    </div>
  )
}

/** One bar per day (per week for 90 days and more): cost when Pocket AI knows prices, else requests. */
function DayBars({ rep }: { rep: UsageReport }) {
  const [hover, setHover] = useState<number | null>(null)
  const byDay = new Map(rep.by_day.map(r => [r.key, r]))
  const week = rep.days >= 90
  const buckets: { label: string; requests: number; cost: number }[] = []
  const today = new Date(); today.setUTCHours(0, 0, 0, 0)
  for (let i = rep.days - 1; i >= 0; i--) {
    const d = new Date(today.getTime() - i * 86400000)
    const key = d.toISOString().slice(0, 10)
    const r = byDay.get(key)
    const label = d.toLocaleDateString(undefined, { month: 'short', day: 'numeric' })
    if (week && buckets.length && (rep.days - 1 - i) % 7 !== 0) {
      const b = buckets[buckets.length - 1]
      b.requests += r?.requests ?? 0; b.cost += r?.cost_usd ?? 0
    } else buckets.push({ label: week ? `week of ${label}` : label, requests: r?.requests ?? 0, cost: r?.cost_usd ?? 0 })
  }
  const val = (b: { requests: number; cost: number }) => rep.priced ? b.cost : b.requests
  const top = Math.max(...buckets.map(val)) || 1
  const shown = hover !== null ? buckets[hover] : null
  return (
    <div>
      <div className="muted small" style={{ minHeight: 18 }}>
        {shown ? <>{shown.label}: {shown.requests} request{shown.requests === 1 ? '' : 's'}{rep.priced ? ` · ${usd(shown.cost)}` : ''}</>
          : <>{rep.priced ? 'Cost' : 'Requests'} per {week ? 'week' : 'day'} · highest {rep.priced ? usd(top) : top}</>}
      </div>
      <div role="img" aria-label={`${rep.priced ? 'Cost' : 'Requests'} per ${week ? 'week' : 'day'}`} onMouseLeave={() => setHover(null)}
        style={{ display: 'flex', alignItems: 'flex-end', gap: 2, height: 72, borderBottom: '1px solid var(--border)' }}>
        {buckets.map((b, i) => (
          <div key={i} onMouseEnter={() => setHover(i)} onClick={() => setHover(i)} title={`${b.label}: ${b.requests} request${b.requests === 1 ? '' : 's'}${rep.priced ? ' · ' + usd(b.cost) : ''}`}
            style={{ flex: 1, height: '100%', display: 'flex', alignItems: 'flex-end', cursor: 'default' }}>
            <div style={{ width: '100%', height: val(b) > 0 ? `${Math.max(3, (val(b) / top) * 100)}%` : 0, background: 'var(--accent)', opacity: hover === null || hover === i ? 1 : 0.45, borderRadius: '4px 4px 0 0' }} />
          </div>
        ))}
      </div>
      <div className="row muted small" style={{ justifyContent: 'space-between' }}><span>{buckets[0]?.label.replace('week of ', '')}</span><span>today</span></div>
    </div>
  )
}
