import { forgetTabInfo, panelTabEvent, rememberTab, tabInfoStore } from './panels'
import React, { createContext, useCallback, useContext, useEffect, useMemo, useRef, useState } from 'react'
import { api, V1 } from './api'
import { threadTitle } from './format'
import { openSSE } from './sse'
import type { Account, AuthStatus, AwaySummary, Host, Worktree, Limits, Provider, Recipe, Settings, SettingsResponse, Thread, User, Workspace, RunningItem } from './types'

export type ThemeMode = 'system' | 'light' | 'dark'

interface AppState {
  status: AuthStatus | null
  /** The server runs a newer version than this page. */
  updateReady: boolean
  user: User | null
  sr: SettingsResponse | null
  settings: Settings | null
  providers: Provider[]
  /** Logins agents can run on (the server's own first, per provider). */
  accounts: Account[]
  reloadAccounts: () => Promise<void>
  /** Other machines agents can run on over ssh (Settings → Machines). */
  hosts: Host[]
  reloadHosts: () => Promise<void>
  /** The person's git worktrees (without their live git state). */
  worktrees: Worktree[]
  reloadWorktrees: () => Promise<void>
  /** GET /providers answered (or failed) at least once. */
  providersReady: boolean
  threads: Thread[] | null
  workspaces: Workspace[]
  recipes: Recipe[]
  limits: Limits
  running: RunningItem[]
  /** your terminals: open (not ended), and the ones running a command */
  terms: TermSummary
  /** The thread open on screen (no push/browser notification for it). */
  viewing: string | null
  setViewing: (id: string | null) => void
  live: boolean
  themeMode: ThemeMode
  theme: 'light' | 'dark'
  setThemeMode: (m: ThemeMode) => void
  refresh: () => Promise<void>
  reloadThreads: () => Promise<void>
  reloadWorkspaces: () => Promise<void>
  reloadRecipes: () => Promise<void>
  reloadProviders: () => Promise<void>
  upsertThread: (t: Thread) => void
  dropThread: (id: string) => void
  saveSettings: (patch: Partial<Settings> & { notify_token?: string }) => Promise<SettingsResponse>
  /** Away from keyboard: on/off and what was saved for you (null = not loaded). */
  away: AwaySummary | null
  setAway: (on: boolean) => Promise<AwaySummary>
  reloadAway: () => void
  setUser: (u: User | null) => void
}

const Ctx = createContext<AppState>(null!)
export function useApp() { return useContext(Ctx) }

const THEME_KEY = 'pai-theme'
export interface TermSummary { open: number; busy: number; busy_ids: string[] }
const noTerms: TermSummary = { open: 0, busy: 0, busy_ids: [] }

export const DEFAULT_SETTINGS: Settings = {
  title: 'Pocket AI', app_model: '', app_effort: '', app_account_id: -1, default_provider: 'claude', default_cwd: '',
  claude: { model: '', effort: '', mode: '' }, codex: { model: '', effort: '', mode: '' },
  notify_kind: 'apprise', notify_url: '', notify_finished: true, notify_input: true, notify_failed: true, notify_only_away: true,
  enter_sends: true, enter_send_now: false, show_thinking: false, delete_no_confirm: false, sidebar_archive_button: false, usage_widget: true, usage_pinned: [], thread_tabs: true, tab_close_action: 'keep', sidebar: [], system_prompt: '',
}

/** GET /settings may answer the bare object or `{settings, …}`; fill defaults either way. */
export function normalizeSettings(raw: unknown): SettingsResponse {
  const r = (raw || {}) as Record<string, unknown>
  const wrapped = r.settings && typeof r.settings === 'object'
  const s = (wrapped ? r.settings : r) as Partial<Settings>
  const settings: Settings = {
    ...DEFAULT_SETTINGS, ...s,
    claude: { ...DEFAULT_SETTINGS.claude, ...(s.claude || {}) },
    codex: { ...DEFAULT_SETTINGS.codex, ...(s.codex || {}) },
    agents: { ...(s.agents || {}) },
  }
  return wrapped ? { ...(r as unknown as SettingsResponse), settings } : { settings, notify_has_token: !!(r as { notify_has_token?: boolean }).notify_has_token }
}

export function sortThreads(list: Thread[]): Thread[] {
  return [...list].sort((a, b) => (Number(b.pinned) - Number(a.pinned)) || (b.activity_at || '').localeCompare(a.activity_at || ''))
}

export function AppProvider({ children }: { children: React.ReactNode }) {
  const [status, setStatus] = useState<AuthStatus | null>(null)
  // the server was updated since this page loaded: reload while hidden, else offer it
  const bootVersion = useRef('')
  const [updateReady, setUpdateReady] = useState(false)
  useEffect(() => {
    const v = status?.version
    if (!v) return
    if (!bootVersion.current) bootVersion.current = v
    else if (v !== bootVersion.current) setUpdateReady(true)
  }, [status?.version])
  useEffect(() => {
    if (!updateReady) return
    const h = () => { if (document.hidden) location.reload() }
    h()
    document.addEventListener('visibilitychange', h)
    return () => document.removeEventListener('visibilitychange', h)
  }, [updateReady])
  const [user, setUser] = useState<User | null>(null)
  const [sr, setSr] = useState<SettingsResponse | null>(null)
  const [providers, setProviders] = useState<Provider[]>([])
  const [providersReady, setProvidersReady] = useState(false)
  const [accounts, setAccounts] = useState<Account[]>([])
  const [hosts, setHosts] = useState<Host[]>([])
  const [worktrees, setWorktrees] = useState<Worktree[]>([])
  const [threads, setThreads] = useState<Thread[] | null>(null)
  const [workspaces, setWorkspaces] = useState<Workspace[]>([])
  const [recipes, setRecipes] = useState<Recipe[]>([])
  const [limits, setLimits] = useState<Limits>({})
  const [running, setRunning] = useState<RunningItem[]>([])
  const [terms, setTerms] = useState<TermSummary>(noTerms)
  const [away, setAwaySum] = useState<AwaySummary | null>(null)
  const awayTimer = useRef<ReturnType<typeof setTimeout> | null>(null)
  const reloadAway = useCallback(() => {
    if (awayTimer.current) clearTimeout(awayTimer.current)
    awayTimer.current = setTimeout(() => { api.get<AwaySummary>(`${V1}/away`).then(a => a && setAwaySum(a)).catch(() => {}) }, 250)
  }, [])
  const setAway = useCallback(async (on: boolean) => {
    const a = await api.put<AwaySummary>(`${V1}/away`, { on })
    setAwaySum(a)
    return a
  }, [])
  const reloadTerms = useCallback(() => {
    api.get<{ id: string; ended: boolean; busy: boolean }[]>(`${V1}/terminals`).then(l => {
      const busy = (l || []).filter(t => t.busy).map(t => t.id).sort()
      setTerms({ open: (l || []).filter(t => !t.ended).length, busy: busy.length, busy_ids: busy })
    }).catch(() => {})
  }, [])
  const runTimer = useRef<ReturnType<typeof setTimeout> | null>(null)
  const reloadRunning = useCallback(() => {
    if (runTimer.current) clearTimeout(runTimer.current)
    runTimer.current = setTimeout(() => { api.get<RunningItem[]>(`${V1}/running`).then(r => setRunning(r || [])).catch(() => {}) }, 250)
  }, [])
  const [viewing, setViewingRaw] = useState<string | null>(null)
  const viewingRef = useRef<string | null>(null)
  const setViewing = useCallback((id: string | null) => { viewingRef.current = id; setViewingRaw(id) }, [])
  const [live, setLive] = useState(false)
  const [themeMode, setThemeModeRaw] = useState<ThemeMode>(() => (localStorage.getItem(THEME_KEY) as ThemeMode) || 'system')
  const [systemDark, setSystemDark] = useState(() => window.matchMedia('(prefers-color-scheme: dark)').matches)

  useEffect(() => {
    const mq = window.matchMedia('(prefers-color-scheme: dark)')
    const h = () => setSystemDark(mq.matches)
    mq.addEventListener('change', h)
    return () => mq.removeEventListener('change', h)
  }, [])
  const theme: 'light' | 'dark' = themeMode === 'system' ? (systemDark ? 'dark' : 'light') : themeMode
  useEffect(() => {
    document.documentElement.dataset.theme = theme
    document.querySelectorAll('meta[name="theme-color"]').forEach(m => m.setAttribute('content', theme === 'dark' ? '#111113' : '#ffffff'))
  }, [theme])
  const setThemeMode = useCallback((m: ThemeMode) => { localStorage.setItem(THEME_KEY, m); setThemeModeRaw(m) }, [])

  const settings = sr?.settings ?? null

  const reloadThreads = useCallback(async () => { setThreads(sortThreads((await api.get<Thread[]>(`${V1}/threads`)) || [])) }, [])
  const reloadWorkspaces = useCallback(async () => { setWorkspaces((await api.get<Workspace[]>(`${V1}/workspaces`).catch(() => [])) || []) }, [])
  const reloadRecipes = useCallback(async () => { setRecipes((await api.get<Recipe[]>(`${V1}/recipes`).catch(() => [])) || []) }, [])
  const reloadAccounts = useCallback(async () => { setAccounts((await api.get<Account[]>(`${V1}/accounts`).catch(() => [])) || []) }, [])
  const reloadWorktrees = useCallback(async () => { setWorktrees((await api.get<Worktree[]>(`${V1}/worktrees`).catch(() => [])) || []) }, [])
  const reloadHosts = useCallback(async () => { setHosts((await api.get<Host[]>(`${V1}/hosts`).catch(() => [])) || []) }, [])
  const reloadProviders = useCallback(async () => { setProviders((await api.get<Provider[]>(`${V1}/providers`).catch(() => [])) || []); setProvidersReady(true) }, [])

  const refresh = useCallback(async () => {
    const st = await api.get<AuthStatus>(`${V1}/auth/status`)
    const norm: AuthStatus = { ...st, needs_setup: !!(st.needs_setup ?? st.setup_needed) }
    let u = st.user
    if (!u && st.authenticated !== false && !norm.needs_setup) u = await api.get<User>(`${V1}/auth/me`).catch(() => null)
    norm.user = u
    norm.authenticated = !!u
    setStatus(norm)
    setUser(u)
    if (u) {
      const [s] = await Promise.all([
        api.get<unknown>(`${V1}/settings`).then(normalizeSettings),
        reloadThreads().catch(() => setThreads([])),
        reloadWorkspaces(),
        reloadRecipes(),
        reloadProviders(),
        reloadAccounts(),
        reloadHosts(),
        reloadWorktrees(),
      ])
      setSr(s)
    }
  }, [reloadThreads, reloadWorkspaces, reloadRecipes, reloadProviders, reloadAccounts, reloadHosts, reloadWorktrees])

  useEffect(() => {
    refresh().catch(() => setStatus({ needs_setup: false, auth_mode: 'local', authenticated: false, user: null, version: '', title: 'Pocket AI' }))
  }, [refresh])
  useEffect(() => {
    const h = () => { setUser(null); setStatus(s => s ? { ...s, authenticated: false, user: null } : s) }
    window.addEventListener('pai:unauthorized', h)
    return () => window.removeEventListener('pai:unauthorized', h)
  }, [])
  useEffect(() => { if (settings?.title) document.title = settings.title }, [settings?.title])

  const upsertThread = useCallback((t: Thread) => {
    if (t.archived) {
      if (tabInfoStore.get()[t.id]?.archived) rememberTab(t.id, { title: threadTitle(t), provider: t.provider, archived: true })
      else forgetTabInfo(t.id)
    } else if (t.source !== 'panel') {
      forgetTabInfo(t.id)
    }
    setThreads(list => {
      if (!list) return list
      if (t.archived) return list.filter(x => x.id !== t.id)
      const i = list.findIndex(x => x.id === t.id)
      if (i < 0 && t.source === 'panel') return list // a panel's participant: opened from its panel, in no list
      const next = i >= 0 ? list.map(x => x.id === t.id ? t : x) : [t, ...list]
      return sortThreads(next)
    })
  }, [])
  const dropThread = useCallback((id: string) => setThreads(list => list ? list.filter(x => x.id !== id) : list), [])

  // Global live updates: the list, unread/waiting badges and browser notifications.
  const prevStatus = useRef<Map<string, string>>(new Map())
  useEffect(() => { for (const t of threads || []) if (!prevStatus.current.has(t.id)) prevStatus.current.set(t.id, t.status) }, [threads])
  const settingsRef = useRef(settings)
  settingsRef.current = settings
  const userRef = useRef(user)
  userRef.current = user
  // Plan limits for the usage panel: now and every 10 minutes (running turns
  // keep them current in between through the "limits" event).
  useEffect(() => {
    if (!user) return
    const load = () => api.get<Limits>(`${V1}/limits`).then(l => setLimits(l || {})).catch(() => {})
    load()
    const t = setInterval(load, 10 * 60e3)
    return () => clearInterval(t)
  }, [user])
  useEffect(() => {
    if (!user) return
    const close = openSSE(`${V1}/events`, {
      thread: d => {
        const t = d as Thread
        if (!t?.id) return
        const before = prevStatus.current.get(t.id)
        prevStatus.current.set(t.id, t.status)
        upsertThread(t)
        if (before !== t.status) { reloadRunning(); reloadAway() }
        const theirs = !!t.owner_id && t.owner_id !== userRef.current?.id // shared with me: no pings
        if (before && before !== t.status && !theirs) notifyBrowser(t, before, viewingRef.current, settingsRef.current)
      },
      thread_removed: d => { const rid = (d as { id?: string })?.id; if (rid) forgetTabInfo(rid); reloadThreads().catch(() => {}) },
      limits: d => setLimits((d || {}) as Limits),
      accounts: () => { reloadAccounts().catch(() => {}) },
      hosts: () => { reloadHosts().catch(() => {}) },
      worktrees: () => { reloadWorktrees().catch(() => {}) },
      running: () => reloadRunning(),
      terminals: d => setTerms({ ...noTerms, ...(d as TermSummary) }),
      away: () => reloadAway(),
      // a panel moved on: the Panels pages and the conversation it came from listen
      panel: d => { panelTabEvent(d as { id?: string; status?: string; title?: string }); window.dispatchEvent(new CustomEvent('pai:panel', { detail: d })) },
      ping: () => {},
    }, { onOpen: () => { setLive(true); reloadThreads().catch(() => {}); reloadRunning(); reloadTerms(); reloadAway() }, onDown: () => setLive(false) })
    return () => { close(); setLive(false) }
  }, [user, upsertThread, reloadThreads, reloadRunning, reloadTerms, reloadAccounts, reloadHosts, reloadWorktrees, reloadAway])

  // App badge (installed PWA) = threads that need you.
  useEffect(() => {
    const n = (threads || []).filter(t => (!t.owner_id || t.owner_id === user?.id) && (t.status === 'waiting' || t.unread)).length
    const nav = navigator as Navigator & { setAppBadge?: (n?: number) => Promise<void>; clearAppBadge?: () => Promise<void> }
    if (n) nav.setAppBadge?.(n).catch(() => {}); else nav.clearAppBadge?.().catch(() => {})
  }, [threads, user])
  // Inside Pocket Hub: what is working right now, and the conversations that
  // need you, failed, are working or unread, for its sidebar and Activity panel
  // (picking one there opens it here, without a reload).
  useEffect(() => {
    type HubItem = { id: string; title: string; detail: string; state: string; url: string; at: string }
    const hub = (window as unknown as { pocketHub?: { setStatus: (text: string | null) => void; setItems?: (items: HubItem[], onOpen: (id: string) => void) => void } }).pocketHub
    if (!hub) return
    const mine = (threads || []).filter(t => !t.owner_id || t.owner_id === user?.id)
    const n = mine.filter(t => t.status === 'running' && !t.quiet).length
    hub.setStatus(n ? `${n} working` : null)
    const state = (t: Thread) => t.status === 'waiting' ? 'needs-you' : t.status === 'error' ? 'failed' : t.status === 'running' ? 'working' : t.unread ? 'unread' : ''
    const rank: Record<string, number> = { 'needs-you': 0, failed: 1, working: 2, unread: 3 }
    const items = mine.map(t => ({ t, s: state(t) })).filter(x => x.s)
      .sort((a, b) => rank[a.s] - rank[b.s] || (b.t.activity_at || '').localeCompare(a.t.activity_at || ''))
      .slice(0, 30)
      .map(({ t, s }) => ({
        id: t.id, title: t.title || 'Untitled', state: s,
        detail: s === 'failed' ? (t.error || 'Stopped with an error') : s === 'needs-you' ? (t.preview || 'Needs your answer') : (t.preview || ''),
        url: `${location.origin}/t/${t.id}`, at: t.activity_at || '',
      }))
    hub.setItems?.(items, id => {
      const to = `/t/${id}`
      if (location.pathname !== to) { history.pushState(null, '', to); dispatchEvent(new PopStateEvent('popstate')) }
    })
  }, [threads, user])

  const saveSettings = useCallback(async (patch: Partial<Settings> & { notify_token?: string }) => {
    setSr(s => s ? { ...s, settings: { ...s.settings, ...patch } } : s)
    try {
      const r = normalizeSettings(await api.put<unknown>(`${V1}/settings`, patch))
      setSr(prev => ({ ...prev, ...r }))
      return r
    } catch (e) {
      setSr(normalizeSettings(await api.get<unknown>(`${V1}/settings`)))
      throw e
    }
  }, [])

  const value = useMemo<AppState>(() => ({
    updateReady, status, user, sr, settings, providers, providersReady, accounts, reloadAccounts, hosts, reloadHosts, worktrees, reloadWorktrees, threads, workspaces, recipes, limits, running, terms, away, setAway, reloadAway, viewing, setViewing, live, themeMode, theme, setThemeMode, refresh,
    reloadThreads, reloadWorkspaces, reloadRecipes, reloadProviders, upsertThread, dropThread, saveSettings, setUser,
  }), [status, user, sr, settings, providers, providersReady, accounts, reloadAccounts, hosts, reloadHosts, worktrees, reloadWorktrees, threads, workspaces, recipes, limits, running, terms, away, setAway, reloadAway, viewing, setViewing, live, themeMode, theme, setThemeMode, refresh, reloadThreads, reloadWorkspaces, reloadRecipes, reloadProviders, upsertThread, dropThread, saveSettings])

  return <Ctx.Provider value={value}>{children}</Ctx.Provider>
}

/** A browser notification when a thread you are not looking at finishes or needs you. */
function notifyBrowser(t: Thread, before: string, viewing: string | null, s: Settings | null) {
  if (typeof Notification === 'undefined' || Notification.permission !== 'granted') return
  if (viewing === t.id && !document.hidden) return
  let body = ''
  if (t.status === 'waiting') { if (s && !s.notify_input) return; body = 'Needs your answer' }
  else if (t.status === 'error') { if (s && !s.notify_failed) return; body = t.error || 'Stopped with an error' }
  else if (t.status === 'idle' && before === 'running') { if (s && !s.notify_finished) return; body = t.preview || 'Finished' }
  else return
  try {
    const n = new Notification(t.title || 'Pocket AI', { body: body.slice(0, 180), tag: `pai-${t.id}`, icon: '/icon-192.png' })
    n.onclick = () => { window.focus(); window.location.assign(`/t/${t.id}`); n.close() }
  } catch { /* iOS without a home-screen install has no Notification constructor */ }
}
