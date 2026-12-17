// New-thread agent choice on HomePage: remembers the person's last choice per
// browser while always respecting Settings → Agents defaults for Permissions
// and picking up newly changed Settings → Agents defaults.
import { isAcp, type AgentDefaults, type Provider, type ProviderId, type Settings, type WorktreeSpec } from './types.ts'

export interface AgentChoice {
  provider: ProviderId | ''
  model: string
  effort: string
  mode: string
  speed?: string
  account_id?: number
  host_home?: string
}

export type NewThreadChoice = AgentChoice & {
  cwd: string
  host_id?: number
  worktree?: WorktreeSpec | null
}

export interface SavedDefaults {
  provider?: string
  model?: string
  effort?: string
  speed?: string
  account_id?: number
}

export type SavedNewThreadChoice = Partial<Omit<NewThreadChoice, 'mode'>> & {
  /** Legacy browsers may still have a saved mode; it is ignored in favor of Settings → Agents. */
  mode?: string
  defaults?: SavedDefaults
}

/** The person's saved defaults for one provider. */
export function settingsFor(s: Settings, id: ProviderId): AgentDefaults | undefined {
  return isAcp(id) ? s.agents?.[id] : s[id]
}

/** The person's defaults for a provider, falling back to the provider's own. */
export function defaultsFor(p: Provider | undefined, s: Settings | null): Omit<AgentChoice, 'provider'> {
  const mine = p && s ? settingsFor(s, p.id) : undefined
  return {
    model: mine?.model || p?.default_model || '',
    effort: mine?.effort || p?.default_effort || '',
    mode: mine?.mode || p?.default_mode || '',
    speed: mine?.speed || '',
    account_id: mine?.account_id || 0,
  }
}

/** Pick the initial choice for a new thread tab from saved localStorage + current Settings → Agents. */
export function resolveNewThreadChoice(saved: SavedNewThreadChoice, providers: Provider[], settings: Settings): NewThreadChoice {
  const providerChanged = !!saved.defaults?.provider && saved.defaults.provider !== settings.default_provider
  const pickSavedProvider = !providerChanged && !!saved.provider && !!providers.find(p => p.id === saved.provider)?.available
  const pid = (pickSavedProvider
    ? saved.provider
    : (providers.find(p => p.id === settings.default_provider)?.available
      ? settings.default_provider
      : providers.find(p => p.available)?.id || settings.default_provider)) as ProviderId
  const p = providers.find(x => x.id === pid)
  const d = defaultsFor(p, settings)
  const same = !providerChanged && saved.provider === pid
  const base = saved.defaults
  return {
    provider: pid,
    model: same && saved.model && p?.models?.some(m => m.id === saved.model) && (!base || base.model === d.model) ? saved.model : d.model,
    effort: same && saved.effort && (!base || base.effort === d.effort) ? saved.effort : d.effort,
    // Permissions always start from Settings → Agents (matching NotebooksPage),
    // never from a stale localStorage value.
    mode: d.mode,
    speed: same && saved.speed !== undefined && (saved.speed === '' || p?.speeds?.some(s => s.id === saved.speed && s.available)) && (!base || base.speed === d.speed) ? saved.speed : d.speed,
    account_id: same && saved.account_id !== undefined && (!base || base.account_id === d.account_id) ? saved.account_id : d.account_id,
    cwd: saved.cwd || settings.default_cwd || '',
    host_id: saved.host_id || 0,
    worktree: saved.worktree?.mode === 'new' ? { mode: 'new' } : null,
  }
}

/** What HomePage persists to localStorage: last choice without mode, plus the Settings snapshot it came from. */
export function serializeNewThreadChoice(choice: NewThreadChoice, providers: Provider[], settings: Settings): SavedNewThreadChoice {
  const { mode: _mode, ...rest } = choice
  const p = providers.find(x => x.id === choice.provider)
  const d = defaultsFor(p, settings)
  return {
    ...rest,
    worktree: choice.worktree ? { mode: 'new' } : null,
    defaults: {
      provider: settings.default_provider,
      model: d.model,
      effort: d.effort,
      speed: d.speed,
      account_id: d.account_id,
    },
  }
}
