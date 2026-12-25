// Provider / model / effort / mode pickers, fed by GET /providers.
import { type ReactNode, useEffect, useMemo, useState } from 'react'
import { api, V1 } from '../lib/api'
import { useApp } from '../lib/app-context'
import { planName } from '../lib/format'
import { providerName } from '../lib/format'
import { ACP_IDS, type Account, type HostLogin, type KVMStatus, type Provider, type ProviderId, isAcp, isKvmHost } from '../lib/types'
import { type AgentChoice, defaultsFor, settingsFor } from '../lib/newThreadChoice'
import { type Option, Select } from './Select'
import { Segmented } from './ui'
import { Icon } from './icons'

export type AgentValue = AgentChoice
export { defaultsFor, settingsFor }

const EFFORT_LABEL: Record<string, string> = { minimal: 'Minimal', low: 'Low', medium: 'Medium', high: 'High', xhigh: 'Extra high', max: 'Max', none: 'None' }
export const effortLabel = (e: string) => EFFORT_LABEL[e] || e

/** The agents to offer: Claude Code and Codex always, an ACP agent once it is set up
 *  (or when it is the one in use). */
export function offeredProviders(providers: Provider[], current?: string): ProviderId[] {
  const ids: ProviderId[] = ['claude', 'codex']
  for (const p of providers) if (isAcp(p.id) && (p.available || p.id === current)) ids.push(p.id)
  return ids
}

/** One line about a login for pickers: plan, email, and whether another
 * login is the same account (they share limits). */
export function accountNote(a: Account) {
  if (!a.signed_in) return a.error || 'Not signed in — Settings → Machines'
  return [a.plan && planName(a.plan), a.email, a.same_as && `same account as ${a.same_as}`].filter(Boolean).join(' · ')
}

/** The named login the server's own login (id 0) is signed in to the same account as. */
function serverTwin(list: Account[]) {
  const server = list.find(a => a.id === 0)
  return server?.same_as ? list.find(a => a.id !== 0 && a.provider === server.provider && a.label === server.same_as) : undefined
}

/** What a login is called: the server's own login takes the name of the login on the same
 * account ("Athena Max"), and stays "Server login" when there is none. */
export function accountName(a: Account, accounts: Account[]) {
  if (a.id !== 0) return a.label
  return serverTwin(accounts.filter(x => x.provider === a.provider))?.label || a.label
}

/** Logins to pick from; empty when the provider has only the server's own. The server's
 * login and a named login on the same account are one choice: the one in use (`current`)
 * stays, the server's own otherwise. */
export function accountOptions(accounts: Account[], pid: ProviderId, current?: number): Option<number>[] {
  const all = accounts.filter(a => a.provider === pid)
  const twin = serverTwin(all)
  const drop = twin ? (current === twin.id ? 0 : twin.id) : -1
  const list = all.filter(a => a.id !== drop)
  if (list.length < 2) return []
  return list.map(a => {
    const merged = !!twin && (a.id === 0 || a.id === twin.id)
    return {
      value: a.id, label: accountName(a, all), keywords: a.email,
      description: merged ? [a.plan && planName(a.plan), a.email, 'also the server login'].filter(Boolean).join(' · ') : accountNote(a),
      disabled: !a.signed_in,
    }
  })
}

export function modelOptions(p: Provider | undefined, allowDefault: boolean, defaultDesc?: string): Option<string>[] {
  const opts: Option<string>[] = (p?.models || []).map(m => ({ value: m.id, label: m.name || m.id, description: m.description, keywords: m.id }))
  if (allowDefault) opts.unshift({ value: '', label: 'My default', description: defaultDesc || 'Whatever is set in Settings → Agents' })
  return opts
}
export function effortOptions(p: Provider | undefined, model: string, allowDefault: boolean, defaultDesc?: string): Option<string>[] {
  const m = p?.models?.find(x => x.id === model)
  const list = (m?.efforts?.length ? m.efforts : p?.efforts) || []
  const opts: Option<string>[] = list.map(e => ({ value: e, label: effortLabel(e) }))
  if (allowDefault) opts.unshift({ value: '', label: 'My default', description: defaultDesc })
  return opts
}
export function modeOptions(p: Provider | undefined, allowDefault: boolean, defaultDesc?: string): Option<string>[] {
  const opts: Option<string>[] = (p?.modes || []).map(m => ({ value: m.id, label: m.name || m.id, description: m.description }))
  if (allowDefault) opts.unshift({ value: '', label: 'My default', description: defaultDesc })
  return opts
}

/** Speeds the model can run at; empty when there is no choice to make. */
export function speedOptions(p: Provider | undefined, model: string, allowDefault: boolean, defaultDesc?: string): Option<string>[] {
  const speeds = p?.speeds || []
  const m = p?.models?.find(x => x.id === model)
  if (speeds.length < 2 || (m && !m.fast)) return []
  const opts: Option<string>[] = speeds.map(s => ({ value: s.id, label: s.name, description: s.available ? s.description : s.note, disabled: !s.available }))
  if (allowDefault) opts.unshift({ value: '__default', label: 'My default', description: defaultDesc })
  return opts
}

/** "Default (recommended)" → "Default": the bracket goes on narrow screens. */
function shortLabel(label: string) {
  const i = label.indexOf(' (')
  return i > 0 ? <>{label.slice(0, i)}<span className="lbl-long">{label.slice(i)}</span></> : label
}

export function modeName(p: Provider | undefined, id: string) { return p?.modes?.find(m => m.id === id)?.name || id }
export function modelName(p: Provider | undefined, id: string) { return p?.models?.find(m => m.id === id)?.name || id }

/** Agent choice: a toggle for two, a menu when ACP agents are set up too.
 *  `only` limits it (logins exist for Claude Code and Codex alone). */
export function ProviderToggle({ value, onChange, allowDefault = false, only }: { value: ProviderId | ''; onChange: (p: ProviderId | '') => void; allowDefault?: boolean; only?: ProviderId[] }) {
  const { providers } = useApp()
  const ids = only || offeredProviders(providers, value)
  const pick = (v: ProviderId | '') => {
    const p = providers.find(x => x.id === v)
    if (v && p && !p.available) return
    onChange(v)
  }
  if (ids.length > 2) {
    const opts: Option<ProviderId | ''>[] = ids.map(id => {
      const p = providers.find(x => x.id === id)
      const ok = !!p?.available
      return { value: id, label: providerName(id), description: ok ? [p?.version && `${p.name} ${p.version}`, p?.account].filter(Boolean).join(' · ') : (p?.error || 'Not installed on the server'), disabled: !ok }
    })
    if (allowDefault) opts.unshift({ value: '', label: 'My default', description: 'The agent set in Settings → Agents' })
    return <Select label="Agent" value={value} options={opts} onChange={pick} width="trigger"
      renderValue={o => <span className="prov-opt">{value ? <Icon name={value} size={14} className={`prov-glyph ${value}`} /> : null}{o?.label ?? 'Agent'}</span>} />
  }
  const options = ids.map(id => {
    const p = providers.find(x => x.id === id)
    const ok = !!p?.available
    return { value: id as ProviderId | '', label: <span className={`prov-opt ${ok ? '' : 'off'}`}><span className={`prov-dot prov-${id}`} />{providerName(id)}</span>, title: ok ? (p?.version ? `${p.name} ${p.version}` : undefined) : (p?.error || 'Not installed on the server') }
  })
  if (allowDefault) options.unshift({ value: '', label: <span>My default</span>, title: 'The provider set in Settings → Agents' })
  return <Segmented label="Agent" value={value} options={options} onChange={pick} />
}

/** Model, effort and mode for a chosen provider — a form block or a compact chip row. */
/** Ask my apps chats run on these Claude models, with fixed permissions. */
const ASK_MODELS: Option<string>[] = [
  { value: 'haiku', label: 'Haiku', description: 'Fastest' },
  { value: 'sonnet', label: 'Sonnet', description: 'Balanced' },
  { value: 'opus', label: 'Opus', description: 'Most capable' },
]

/** KVM bridge machines run VDI Claude directly: only VDI-supported aliases apply. */
const KVM_MODELS: Option<string>[] = [
  { value: '', label: 'VDI Default', description: 'Uses the default model configured in VDI Claude' },
  { value: 'opus', label: 'Opus', description: 'Most capable on VDI' },
  { value: 'sonnet', label: 'Sonnet', description: 'Balanced on VDI' },
  { value: 'haiku', label: 'Haiku', description: 'Fastest on VDI' },
]

const KVM_EFFORTS: Option<string>[] = [
  { value: 'low', label: 'Low' },
  { value: 'medium', label: 'Medium' },
  { value: 'high', label: 'High' },
  { value: 'max', label: 'Max' },
]

const KVM_MODES: Option<string>[] = [
  { value: 'auto', label: 'Auto', description: 'Run normally on the VDI' },
  { value: 'plan', label: 'Plan', description: 'Read and plan only before making changes' },
]

export function normalizeKvmModel(m?: string): string {
  const v = (m || '').toLowerCase()
  return v === 'opus' || v === 'sonnet' || v === 'haiku' ? v : ''
}

const kvmStatusCache = new Map<number, { at: number; p: Promise<KVMStatus | null> }>()
function useKvmStatus(host: number, enabled: boolean) {
  const [st, setSt] = useState<KVMStatus | null>(null)
  const [tick, setTick] = useState(0)
  useEffect(() => {
    if (!enabled || !host) { setSt(null); return }
    let c = kvmStatusCache.get(host)
    if (!c || tick > 0 || Date.now() - c.at > 30e3) {
      c = { at: Date.now(), p: api.get<KVMStatus>(`${V1}/hosts/${host}/kvm/status`).catch(() => null) }
      kvmStatusCache.set(host, c)
    }
    let live = true
    c.p.then(r => { if (live) setSt(r) })
    return () => { live = false }
  }, [host, enabled, tick])
  return { status: st, refresh: () => setTick(n => n + 1) }
}

// A machine's logins (one per login folder there), shared by every picker
// and asked again after a minute.
const hostLoginCache = new Map<number, { at: number; list: Promise<HostLogin[]> }>()
let hostLoginsSeen: unknown = null
/** A machine's logins. `changed` is the accounts list: it is new whenever a
 *  login is added or signed in anywhere (SSE `accounts`), so it is asked again. */
function useHostLogins(host: number, changed: unknown) {
  const [list, setList] = useState<HostLogin[]>([])
  useEffect(() => {
    if (!host) { setList([]); return }
    let c = hostLoginCache.get(host)
    const stale = hostLoginsSeen !== null && changed !== hostLoginsSeen
    hostLoginsSeen = changed
    if (!c || stale || Date.now() - c.at > 60e3) {
      if (stale) hostLoginCache.clear()
      c = { at: Date.now(), list: api.get<HostLogin[]>(`${V1}/hosts/logins?host=${host}`).catch(() => [] as HostLogin[]) }
      hostLoginCache.set(host, c)
    }
    let live = true
    c.list.then(l => { if (live) setList(l) })
    return () => { live = false }
  }, [host, changed])
  return list
}

/** An ACP agent's models on a machine (GET /hosts/{id}/models/{provider}), cached for a few
 *  minutes per machine, agent and login. This server's provider list is its own probe: an agent
 *  installed only on the machine (Antigravity) has no models in it. */
const hostModelCache = new Map<string, { at: number; p: Promise<Provider | null> }>()
function useHostAcpModels(host: number, ids: ProviderId[], home: (id: ProviderId) => string) {
  const [got, setGot] = useState<Partial<Record<ProviderId, Provider>>>({})
  const keys = host ? ids.map(id => `${host}|${id}|${home(id)}`) : []
  const sig = keys.join(',')
  useEffect(() => {
    if (!sig) { setGot({}); return }
    let live = true
    for (const key of sig.split(',')) {
      const [, id, h] = key.split('|') as [string, ProviderId, string]
      let c = hostModelCache.get(key)
      if (!c || Date.now() - c.at > 5 * 60e3) {
        const q = h ? `?home=${encodeURIComponent(h)}` : ''
        c = { at: Date.now(), p: api.get<Provider>(`${V1}/hosts/${host}/models/${id}${q}`).catch(() => null) }
        hostModelCache.set(key, c)
      }
      c.p.then(p => {
        if (!p?.available) hostModelCache.delete(key) // not signed in, away: ask again next time
        if (live) setGot(g => ({ ...g, [id]: p?.available ? p : undefined }))
      })
    }
    return () => { live = false }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [host, sig])
  return got
}

/** The logins of one CLI on a machine, the default first. */
export function machineLoginOptions(list: HostLogin[], pid: ProviderId, current: string): Option<string>[] {
  const all = list.filter(h => h.provider === pid && !h.missing)
  const opts: Option<string>[] = all.map(h => ({
    value: h.dir || '', label: h.label || 'Default login', keywords: h.email,
    description: [h.home.replace(/^\/(home|Users)\/[^/]+/, '~'), h.signed_in ? [h.plan && planName(h.plan), h.email].filter(Boolean).join(' · ') : 'not signed in'].filter(Boolean).join(' · '),
  }))
  if (current && !opts.some(o => o.value === current)) opts.push({ value: current, label: current.replace(/^.*\/\./, ''), description: 'not found there any more' })
  return opts
}

/** Claude Remote Control switch in the composer chips: on = the conversation is open in claude.ai/code and the Claude app. */
export interface RemoteSwitch { on: boolean; busy?: boolean; state?: string; onToggle: () => void }

/** Every CLI's models in one list, grouped by CLI: value "provider:model". */
function allModelOptions(providers: Provider[], host: number, current: ProviderId, hostHas: (id: ProviderId) => boolean): Option<string>[] {
  // On a machine: the CLIs, and the ACP agents installed there (Antigravity); the others run on this server only
  const ids = host ? [...new Set([...offeredProviders(providers, current).filter(id => !isAcp(id)), ...ACP_IDS.filter(hostHas)])] : offeredProviders(providers, current)
  return ids.flatMap(id => {
    const q = providers.find(x => x.id === id)
    if (!q) return []
    // availability is this server's; a machine is checked when the chat switches
    const off = !host && !q.available ? q.error || 'Not available on the server' : ''
    const list = modelOptions(q, false)
    // on a machine, an agent this server has not asked for its models runs on its own default
    if (!list.length && host) return [{ value: `${id}:`, label: 'Its default model', group: q.name, description: `As ${q.name} is set up there`, disabled: false }]
    if (!list.length) return off ? [{ value: `${id}:`, label: q.name, group: q.name, description: off, disabled: true }] : []
    return list.map(o => ({ ...o, value: `${id}:${o.value}`, group: q.name, description: off || o.description, disabled: !!off }))
  })
}

export function AgentPicker({ value, onChange, allowDefault = false, compact = false, showProvider = true, noAccount = false, host = 0, ask = false, remote, switchProvider = false }: {
  value: AgentValue; onChange: (patch: Partial<AgentValue>) => void; allowDefault?: boolean; compact?: boolean; showProvider?: boolean
  /** no account to pick */
  noAccount?: boolean
  /** runs on this machine (Settings → Machines): pick one of its logins instead of an account here */
  host?: number
  /** an Ask my apps chat: account, model and effort only */
  ask?: boolean
  /** Claude Remote Control toggle (compact only, Claude only) */
  remote?: RemoteSwitch
  /** the chat has not started: the model menu also lists the other CLI's models */
  switchProvider?: boolean
}) {
  const { providers: serverProviders, settings, accounts, hosts } = useApp()
  const hostObj = host ? hosts.find(h => h.id === host) : undefined
  const isKvm = isKvmHost(hostObj)
  const hostHas = (id: ProviderId) => !!hostObj?.info.versions?.[id]
  const pid = (isKvm ? 'claude' : (value.provider || settings?.default_provider || 'claude')) as ProviderId
  // on a machine, an ACP agent's models and modes are the ones it has there
  const onHost = allowDefault || noAccount || ask || isKvm ? 0 : host
  const hostAcp = useHostAcpModels(onHost, ACP_IDS.filter(hostHas), id => id === pid ? value.host_home || '' : '')
  const kvmLive = useKvmStatus(host, isKvm && compact && !ask)
  const providers = useMemo(() => serverProviders.map(x => {
    const m = hostAcp[x.id]
    return m ? { ...x, models: m.models, default_model: m.default_model, efforts: m.efforts || [], default_effort: m.default_effort || '', modes: m.modes.length ? m.modes : x.modes, default_mode: m.default_mode || x.default_mode } : x
  }), [serverProviders, hostAcp])
  const p = providers.find(x => x.id === pid)
  const def = allowDefault ? defaultsFor(p, settings) : undefined
  const defNote = (label: string) => label ? `${label} · from Settings → Agents` : 'Whatever is set in Settings → Agents'
  const update = (patch: Partial<AgentValue>) => {
    // Picking an explicit model/effort/mode/speed while Agent is "My default"
    // pins the default provider so the override stays valid if the default agent changes later.
    const hasOverride = Object.values(patch).some(v => v !== '' && v !== undefined && v !== 0)
    if (allowDefault && !value.provider && hasOverride) {
      onChange({ provider: pid, ...patch })
      return
    }
    onChange(patch)
  }
  const accts = allowDefault || noAccount || host ? [] : accountOptions(accounts, pid, value.account_id || 0)
  const rawHostLogins = useHostLogins(allowDefault || noAccount || isKvm ? 0 : host, accounts)
  const machineLogins = isKvm ? [] : machineLoginOptions(rawHostLogins, pid, value.host_home || '')
  const both = switchProvider && !ask && !allowDefault && !isKvm
  const effectiveModel = value.model || def?.model || ''
  const models = isKvm ? KVM_MODELS : ask ? (pid === 'claude' ? ASK_MODELS : modelOptions(p, false)) : both ? allModelOptions(providers, host, pid, hostHas) : modelOptions(p, allowDefault, def ? defNote(modelName(p, def.model)) : undefined)
  const pickModel = (v: string) => {
    if (!both) return update({ model: v })
    const at = v.indexOf(':')
    const np = v.slice(0, at) as ProviderId, model = v.slice(at + 1)
    if (np === pid) return onChange({ model })
    // another CLI: its own defaults, then the model picked
    onChange({ provider: np, ...defaultsFor(providers.find(x => x.id === np), settings), ...(model ? { model } : {}) })
  }
  const efforts = isKvm ? KVM_EFFORTS : effortOptions(p, allowDefault ? effectiveModel : value.model, allowDefault, def ? defNote(effortLabel(def.effort)) : undefined)
  // a machine's ACP agent left on its own default: show which model that is there
  const shownModel = isKvm ? normalizeKvmModel(value.model) : (value.model || (hostAcp[pid] ? hostAcp[pid]!.default_model : ''))
  const shownEffort = value.effort || (isKvm ? 'high' : (isAcp(pid) ? p?.default_effort || '' : ''))
  const shownMode = isKvm ? (value.mode === 'plan' ? 'plan' : 'auto') : value.mode
  const modes = ask ? [] : isKvm ? KVM_MODES : modeOptions(p, allowDefault, def ? defNote(modeName(p, def.mode)) : undefined)
  const defSpeedName = def ? (p?.speeds?.find(s => s.id === (def.speed || ''))?.name || 'Standard') : ''
  const speeds = ask || isKvm ? [] : speedOptions(p, allowDefault ? effectiveModel : value.model, allowDefault, def ? defNote(defSpeedName) : undefined)
  const size = compact ? 'sm' : ''
  // in a form each dropdown gets its name above it; chips carry an icon instead
  const named = (caption: string, picker: ReactNode) => compact ? picker : <div className="stack tight"><span className="muted xsmall">{caption}</span>{picker}</div>
  const cls = compact ? 'inline ghost' : ''
  const kvmState = kvmLive.status
    ? { ok: kvmLive.status.ready, bad: !kvmLive.status.ok, label: kvmLive.status.ready ? 'VDI ready' : (kvmLive.status.status || 'VDI busy'), title: kvmLive.status.error || (kvmLive.status.ready ? 'KVM capture free and USB keyboard ready — click to refresh' : `${kvmLive.status.status} — click to refresh`) }
    : hostObj?.info.kvm
      ? { ok: hostObj.info.ok && hostObj.info.kvm.terminal_running && !hostObj.info.kvm.capture_busy && hostObj.info.kvm.hid_ready, bad: !hostObj.info.ok, label: !hostObj.info.ok ? 'VDI offline' : hostObj.info.kvm.capture_busy ? 'Browser KVM open' : !hostObj.info.kvm.terminal_running ? 'Daemon off' : 'VDI ready', title: 'Click to refresh live KVM status' }
      : null
  const pickers = (
    <>
      {accts.length > 0 && named('Account', <Select size={size} className={cls} label="Account" value={value.account_id || 0} options={accts} onChange={v => onChange({ account_id: v })} width={compact ? 280 : 'trigger'}
        renderValue={o => <span className="ellipsis">{compact && <Icon name="user" size={12} className="inline-ico" />}{o?.label ?? 'Account'}</span>} />)}
      {machineLogins.length > 1 && named('Login', <Select size={size} className={cls} label="Login on that machine" value={value.host_home || ''} options={machineLogins} onChange={v => onChange({ host_home: v })} width={compact ? 320 : 'trigger'}
        renderValue={o => <span className="ellipsis">{compact && <Icon name="server" size={12} className="inline-ico" />}{o?.label ?? 'Login'}</span>} />)}
      {models.length > 0 && named('Model', <Select size={size} className={cls} label={isKvm ? 'VDI Claude model' : both ? 'Agent and model' : 'Model'} value={both ? `${pid}:${shownModel}` : shownModel} options={models} onChange={pickModel} width={compact ? 280 : 'trigger'}
        tabs={both} groupIcon={both ? g => { const id = providers.find(x => x.name === g)?.id; return id && <Icon name={id} size={13} className={`prov-glyph ${id}`} /> } : undefined}
        renderValue={compact ? o => <span className="ellipsis"><Icon name={isKvm ? 'monitor' : pid} size={14} className={`inline-ico ${isKvm ? '' : `prov-glyph ${pid}`}`} />{shortLabel(String(o?.label ?? (isKvm ? 'VDI Default' : 'Model')))}</span> : undefined} />)}
      {efforts.length > 0 && named('Effort', <Select size={size} className={cls} label="Effort" value={allowDefault ? value.effort : shownEffort} options={efforts} onChange={v => update({ effort: v })} width={compact ? 180 : 'trigger'}
        renderValue={o => <span className="ellipsis">{compact ? <Icon name="brain" size={12} className="inline-ico" /> : null}{o?.label ?? 'Effort'}</span>} />)}
      {modes.length > 0 && named('Permissions', <Select size={size} className={cls} label="Permissions" value={shownMode} options={modes} onChange={v => update({ mode: v })} width={compact ? 300 : 'trigger'}
        renderValue={compact ? o => <span className="ellipsis"><Icon name="shield" size={12} className="inline-ico" />{o?.label ?? 'Mode'}</span> : undefined} />)}
      {speeds.length > 0 && (compact ? (() => {
        const fast = (p?.speeds || []).find(x => x.id)
        const on = !!value.speed
        return fast && <button type="button" className={`speed-toggle ${on ? 'on' : ''}`} aria-pressed={on} disabled={!fast.available && !on}
          title={fast.available ? (on ? `${fast.name} speed is on — tap for standard` : `${fast.name}: ${fast.description || 'faster replies'}`) : (fast.note || `${fast.name} is not available`)}
          onClick={() => onChange({ speed: on ? '' : fast.id })}><Icon name="zap" size={15} /></button>
      })() : named('Speed', <Select size={size} className={cls} label="Speed" value={allowDefault && !value.speed ? '__default' : (value.speed || '')} options={speeds}
        onChange={v => update({ speed: v === '__default' ? '' : v })} width="trigger" />))}
      {compact && remote && pid === 'claude' && !ask && !isKvm && <button type="button" className={`speed-toggle rc-toggle ${remote.on ? 'on' : ''} ${remote.state === 'error' ? 'err' : ''}`} aria-pressed={remote.on} disabled={remote.busy}
        aria-label="Remote Control" title={remote.state === 'error' ? 'Remote Control failed — tap to turn it off' : remote.on ? 'Remote Control is on: open this conversation in claude.ai/code or the Claude app — tap to turn off' : 'Remote Control: continue this conversation from claude.ai/code or the Claude app'}
        onClick={remote.onToggle}><Icon name="smartphone" size={15} /></button>}
      {compact && isKvm && kvmState && (
        <button type="button" className={`kvm-pill ${kvmState.ok ? 'ok' : kvmState.bad ? 'err' : 'warn'}`} title={kvmState.title} onClick={kvmLive.refresh}>
          <span className="kvm-pill-dot" />
          <span>{kvmState.label}</span>
        </button>
      )}
    </>
  )
  if (compact) return <div className="agent-chips">{pickers}</div>
  return (
    <div className="stack tight">
      {showProvider && <ProviderToggle value={value.provider} allowDefault={allowDefault} onChange={v => {
        const np = providers.find(x => x.id === v)
        onChange(allowDefault ? { provider: v, model: '', effort: '', mode: '', speed: '' } : { provider: v, ...defaultsFor(np, settings) })
      }} />}
      <div className="three-col">{pickers}</div>
      {p && !p.available && <p className="danger-text small" style={{ margin: 0 }}>{p.name} is not available on the server: {p.error || 'not installed'}</p>}
    </div>
  )
}
