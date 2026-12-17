// The app shell: thread sidebar (a drawer on phones) + the page; palette and shortcuts.
import { FOCUS_MODE, SHOW_ARCHIVE, SHOW_FAVORITES } from '../lib/sidebar'
import { lazy, Suspense, useCallback, useEffect, useMemo, useState, useRef } from 'react'
import { Navigate, Route, Routes, useLocation, useNavigate } from 'react-router-dom'
import { useApp } from '../lib/app-context'
import { api, V1 } from '../lib/api'
import type { Thread } from '../lib/types'
import { CommandPalette, type PaletteCommand } from '../components/CommandPalette'
import { ErrorBoundary } from '../components/ErrorBoundary'
import { RecipeRunnerProvider, useRunRecipe } from '../components/RecipeRunner'
import { TerminalsProvider, useTerminals } from '../lib/terminals'
import { ShortcutsSheet } from '../components/ShortcutsSheet'
import { Sidebar } from '../components/Sidebar'
import { TabBar, useTabs } from '../components/TabBar'
import { useBusyFavicon } from '../lib/favicon'
import { embedded, tellParent } from '../lib/embed'
import { Loading, modalOpen, useIsMobile, useMediaQuery } from '../components/ui'
import HomePage from './HomePage'
import ThreadPage from './ThreadPage'
import RecipesPage from './RecipesPage'
import SchedulesPage from './SchedulesPage'
import HistoryPage from './HistoryPage'
import SharedPage from './SharedPage'
import TodayPage from './TodayPage'
import RunningPage from './RunningPage'
import UsagePage from './UsagePage'
import SnippetsPage from './SnippetsPage'
import SkillsPage from './SkillsPage'
import SkillPage from './SkillPage'
import AwayPage, { AwayBanner } from './AwayPage'
import WorktreesPage from './WorktreesPage'
import FilesPage from './FilesPage'
import FileView from './FileView'
import { NotebookPage, NotebooksPage } from './NotebooksPage'
import PanelsPage, { PanelPage } from './PanelsPage'
import { PanelSetup } from '../components/PanelSetup'
import { OPEN_PANEL, openPanelSheet, type PanelDraft } from '../lib/panels'
// xterm is big: only loaded once you have a terminal
const TerminalArea = lazy(() => import('./TerminalArea'))
import { BriefingPage, MemoryPage, ActionsPage, WorkflowsPage } from './AssistantPages'
import { actionFor, comboOf, isMac, keyCaps, useShortcuts } from '../lib/shortcuts'

function typing(e: KeyboardEvent) {
  const t = e.target as HTMLElement | null
  return !!t && (t.tagName === 'INPUT' || t.tagName === 'TEXTAREA' || t.isContentEditable)
}

function ShellInner() {
  const { setThemeMode, theme, settings, threads, running, user, upsertThread } = useApp()
  const navigate = useNavigate()
  // Installed app: a Pocket AI link opened from elsewhere (Projects' "Open in
  // Pocket AI") focuses this window (manifest launch_handler) and lands here,
  // so it opens as a tab instead of in a second window.
  useEffect(() => {
    const lq = (window as unknown as { launchQueue?: { setConsumer: (f: (p: { targetURL?: string }) => void) => void } }).launchQueue
    if (!lq || embedded) return
    lq.setConsumer(p => {
      if (!p.targetURL) return
      const u = new URL(p.targetURL)
      const path = u.pathname + u.search + u.hash
      if (u.origin === location.origin && path !== location.pathname + location.search + location.hash) navigate(path)
      window.focus()
    })
  }, [navigate])
  const loc = useLocation()
  const mobile = useIsMobile()
  const narrow = useMediaQuery('(max-width: 980px)')
  // a page that wants the whole width (a notebook) folds the sidebar into the drawer
  const [focus, setFocus] = useState(false)
  useEffect(() => {
    const on = (e: Event) => setFocus(!!(e as CustomEvent<boolean>).detail)
    window.addEventListener(FOCUS_MODE, on)
    return () => window.removeEventListener(FOCUS_MODE, on)
  }, [])
  // the sidebar put away on a wide screen (⌘B, Pocket Hub's app-sidebar key, its own button): ☰ brings it back
  const [hidden, setHidden] = useState(() => localStorage.getItem('pai-sidebar') === 'hidden')
  const folded = mobile || narrow || focus // no room for it: it is a drawer anyway
  const drawer = !embedded && (folded || hidden)
  const [drawerOpen, setDrawerOpen] = useState(false)
  const setSidebarHidden = useCallback((v: boolean) => { setHidden(v); setDrawerOpen(false); localStorage.setItem('pai-sidebar', v ? 'hidden' : 'shown') }, [])
  /** Show or hide the sidebar: on a wide screen it goes away and comes back; as a drawer it opens and closes. */
  const toggleSidebar = () => { if (folded) setDrawerOpen(o => !o); else setSidebarHidden(!hidden) }
  const toggleRef = useRef(toggleSidebar)
  toggleRef.current = toggleSidebar
  // Inside Pocket Hub: a link from another app (Projects' "Open in Pocket AI")
  // opens here in place, without a reload; the hub's sidebar shortcut opens and
  // closes the drawer (the wide layout keeps its sidebar: nothing to hide there).
  const drawerRef = useRef(drawer)
  drawerRef.current = drawer
  useEffect(() => {
    const hub = (window as unknown as { pocketHub?: { handle?: (h: { navigate: (url: string) => boolean; toggleSidebar: () => boolean }) => void } }).pocketHub
    if (!hub?.handle) return
    hub.handle({
      navigate: url => {
        const u = new URL(url, location.href)
        if (u.origin !== location.origin) return false
        const path = u.pathname + u.search + u.hash
        if (path !== location.pathname + location.search + location.hash) navigate(path)
        return true
      },
      toggleSidebar: () => {
        toggleRef.current()
        return true
      },
    })
  }, [navigate])
  const [palette, setPalette] = useState<'' | 'all' | 'recent' | 'recipes'>('')
  const [shortcuts, setShortcuts] = useState(false)
  const runRecipe = useRunRecipe()
  const tabsOn = settings?.thread_tabs !== false && !mobile && !embedded
  const tabs = useTabs(tabsOn)
  const mine = (threads || []).filter(t => !t.owner_id || t.owner_id === user?.id)
  useBusyFavicon(
    running.some(r => r.status === 'running') || mine.some(t => t.status === 'running'),
    running.some(r => r.status === 'waiting') || mine.some(t => t.status === 'waiting' || t.pending > 0))
  useEffect(() => setDrawerOpen(false), [drawer, loc.pathname])
  // embedded: the framing app hears the open thread's state as it changes
  const openId = loc.pathname.match(/^\/t\/([^/]+)/)?.[1]
  const open = openId ? (threads || []).find(t => t.id === openId) : undefined
  // terminal tabs live outside the routes: mounted once, kept while you are
  // in a conversation, shown at /term/<tab>
  const termShown = loc.pathname === '/term' || loc.pathname.startsWith('/term/')
  const termGid = loc.pathname.match(/^\/term\/([^/]+)/)?.[1] || ''
  const { groups: termGroups } = useTerminals()
  const [termMounted, setTermMounted] = useState(false)
  useEffect(() => { if (termShown || termGroups.length) setTermMounted(true) }, [termShown, termGroups.length])
  // background sub-agents or commands still at work after the turn: still working, for the app too
  const openState = !open ? '' : open.status === 'waiting' || open.pending > 0 ? 'waiting' : open.subagents?.length || open.background?.length ? 'running' : open.status
  useEffect(() => tellParent(loc.pathname, openState), [loc.pathname, openState])
  // the framing page (Pocket Projects' panel tab menu) renames the conversation shown here
  useEffect(() => {
    if (!embedded || !openId) return
    const h = (e: MessageEvent) => {
      if (e.source !== window.parent || e.data?.type !== 'pocket-ai-command' || typeof e.data.rename !== 'string') return
      const title = e.data.rename.trim().slice(0, 200)
      if (title) api.patch<Thread>(`${V1}/threads/${openId}`, { title }).then(upsertThread).catch(() => {})
    }
    window.addEventListener('message', h)
    return () => window.removeEventListener('message', h)
  }, [openId, upsertThread])
  useEffect(() => { if ((loc.state as { shortcuts?: boolean } | null)?.shortcuts) setShortcuts(true) }, [loc.state])

  const keys = useShortcuts()
  useEffect(() => {
    const h = (e: KeyboardEvent) => {
      const mod = e.metaKey || e.ctrlKey
      // ⌘P opens the palette too (as in editors), unless it is bound to something
      const action = actionFor(e, keys) || (comboOf(e) === 'mod+p' && !Object.values(keys).includes('mod+p') ? 'palette' : undefined)
      // ⌘W closes the tab, never the app window — even with no tab open or tabs off
      // (Ctrl+W off a Mac is the shell's delete-word inside a terminal: left to it)
      if (action === 'close_tab') {
        if (!isMac && (e.target as Element | null)?.closest?.('.xterm')) return
        e.preventDefault()
        if (tabsOn && tabs.active) tabs.close([tabs.active])
        return
      }
      // Ctrl+B is tmux's (and the shell's back-a-character) inside a terminal off a Mac: left to it
      if (action === 'sidebar') {
        if (embedded || (!isMac && (e.target as Element | null)?.closest?.('.xterm'))) return
        e.preventDefault()
        toggleRef.current()
        return
      }
      // Ctrl+J is the shell's newline inside a terminal off a Mac: left to it
      if (action === 'recipes' && !isMac && (e.target as Element | null)?.closest?.('.xterm')) return
      const tabAction = action === 'new_tab' || action === 'reopen_tab' || action === 'prev_tab' || action === 'next_tab'
      if (action && action !== 'stop' && action !== 'side_question' && !(tabAction && !tabsOn)) {
        e.preventDefault()
        if (action === 'palette') setPalette(p => p === 'all' ? '' : 'all')
        else if (action === 'recent') setPalette(p => p === 'recent' ? '' : 'recent') // while open, the palette moves down instead
        else if (action === 'recipes') setPalette(p => p === 'recipes' ? '' : 'recipes')
        else if (action === 'new_thread' || action === 'new_tab') navigate('/')
        else if (action === 'reopen_tab') tabs.reopen()
        else if (action === 'prev_tab') tabs.step(-1)
        else if (action === 'next_tab') tabs.step(1)
        return
      }
      if (mod || e.altKey || typing(e) || modalOpen()) return
      if (e.key === 'c') { e.preventDefault(); navigate('/') }
      else if (e.key === '?') { e.preventDefault(); setShortcuts(true) }
    }
    window.addEventListener('keydown', h)
    return () => window.removeEventListener('keydown', h)
  }, [navigate, keys, tabs, tabsOn])

  const commands = useMemo<PaletteCommand[]>(() => [
    { id: 'new', label: 'New thread', icon: 'plus', hint: 'C', run: () => navigate('/') },
    ...['briefing', 'memory', 'actions', 'workflows'].map(path => ({ id: path, label: path[0].toUpperCase() + path.slice(1), icon: 'sparkles', run: () => navigate('/' + path) })),
    { id: 'run-recipe', label: 'Run a recipe…', icon: 'play', hint: keyCaps(keys.recipes).join(''), keywords: 'recipes prompts saved start', run: () => setPalette('recipes') },
    { id: 'recipes', label: 'Recipes', icon: 'zap', keywords: 'prompts saved', run: () => navigate('/recipes') },
    { id: 'schedules', label: 'Schedules', icon: 'clock', keywords: 'cron timer automatic', run: () => navigate('/schedules') },
    { id: 'panels', label: 'Panels', icon: 'panel', keywords: 'council brainstorm debate several models compare second opinion multi', run: () => navigate('/panels') },
    { id: 'panel-new', label: 'New panel…', icon: 'panel', keywords: 'council brainstorm debate ask all models second opinion', run: () => openPanelSheet() },
    { id: 'history', label: 'On this server — CLI sessions', icon: 'history', keywords: 'import resume history claude codex', run: () => navigate('/history') },
    { id: 'skills', label: 'Skills', icon: 'sparkles', keywords: 'skill slash commands plugins add edit', run: () => navigate('/skills') },
    { id: 'today', label: 'Today', icon: 'today', keywords: 'runs account day', run: () => navigate('/today') },
    { id: 'running', label: 'Running now', icon: 'activity', keywords: 'running active live agents projects working', run: () => navigate('/running') },
    { id: 'worktrees', label: 'Worktrees', icon: 'fork', keywords: 'git branches', run: () => navigate('/worktrees') },
    { id: 'shared', label: 'Shared', icon: 'users', keywords: 'shared with me people', run: () => navigate('/shared') },
    { id: 'favorites', label: 'Favorites', icon: 'star', keywords: 'favorite starred pinned saved threads', run: () => { window.dispatchEvent(new Event(SHOW_FAVORITES)); if (drawer) setDrawerOpen(true) } },
    { id: 'archive', label: 'Archive', icon: 'archive', keywords: 'archived threads', run: () => { window.dispatchEvent(new Event(SHOW_ARCHIVE)); if (drawer) setDrawerOpen(true) } },
    { id: 'sidebar', label: 'Customize sidebar', icon: 'sidebar', keywords: 'menu reorder hide remove items', run: () => navigate('/settings/general#sidebar') },
    { id: 'notebooks', label: 'Notebooks', icon: 'book', keywords: 'sources documents notes links pdf ask research notebooklm', run: () => navigate('/notebooks') },
    { id: 'snippets', label: 'Snippets', icon: 'bookmark', keywords: 'saved text prompts', run: () => navigate('/snippets') },
    { id: 'files', label: 'Files', icon: 'folder', keywords: 'upload download browse open file folder server machine', run: () => navigate('/files') },
    { id: 'terminal', label: 'Terminal', icon: 'terminal', keywords: 'shell ssh console bash zsh server machine', run: () => navigate('/term') },
    { id: 'usage', label: 'Usage & limits', icon: 'chart', keywords: 'cost tokens rate limit', run: () => navigate('/usage') },
    { id: 'settings', label: 'Settings', icon: 'settings', run: () => navigate('/settings') },
    { id: 'agents', label: 'Agent defaults', icon: 'bot', keywords: 'model effort settings', run: () => navigate('/settings/agents') },
    { id: 'machines', label: 'Machines and logins', icon: 'server', keywords: 'servers hosts accounts logins sign in claude codex ssh', run: () => navigate('/settings/machines') },
    { id: 'theme', label: theme === 'dark' ? 'Light theme' : 'Dark theme', icon: theme === 'dark' ? 'sun' : 'moon', run: () => setThemeMode(theme === 'dark' ? 'light' : 'dark') },
    { id: 'recent', label: 'Recent conversations', icon: 'history', hint: keyCaps(keys.recent).join(''), keywords: 'switch threads chats', run: () => setPalette('recent') },
    { id: 'keys', label: 'Keyboard shortcuts', icon: 'keyboard', hint: '?', run: () => setShortcuts(true) },
    { id: 'keys-edit', label: 'Change keyboard shortcuts', icon: 'keyboard', keywords: 'keys hotkeys bindings', run: () => navigate('/settings/general#shortcuts') },
  ], [navigate, theme, setThemeMode, keys.recent, keys.recipes, drawer])

  // the start sheet of a panel, from anywhere (a "/" command, the Panels page, a reply's footer)
  const [panelDraft, setPanelDraft] = useState<PanelDraft | null>(null)
  useEffect(() => {
    const on = (e: Event) => setPanelDraft((e as CustomEvent<PanelDraft>).detail || {})
    window.addEventListener(OPEN_PANEL, on)
    return () => window.removeEventListener(OPEN_PANEL, on)
  }, [])

  const openMenu = useCallback(() => setDrawerOpen(true), [])
  const showSidebar = useCallback(() => setSidebarHidden(false), [setSidebarHidden])
  // ☰: a put-away sidebar comes back where it was; a drawer slides in
  const onMenu = !drawer ? undefined : !folded ? showSidebar : openMenu

  return (
    <div className={`app ${drawer ? 'drawer-mode' : ''} ${embedded ? 'embedded' : ''}`}>
      {!embedded && <div className={`sidebar-wrap ${drawerOpen ? 'open' : ''}`}>
        <Sidebar onNavigate={() => setDrawerOpen(false)} onPalette={() => { setDrawerOpen(false); setPalette('all') }} onHide={folded ? undefined : () => setSidebarHidden(true)} hideKeys={keyCaps(keys.sidebar).join('')} />
      </div>}
      {drawer && drawerOpen && <div className="drawer-backdrop" onClick={() => setDrawerOpen(false)} />}
      <main className="main">
        {tabsOn && <TabBar {...tabs} />}
        {!embedded && <AwayBanner />}
        <ErrorBoundary where="page" key={loc.pathname.split('/')[1] || 'home'}>
          <Routes>
            <Route path="/" element={<HomePage onMenu={onMenu} />} />
            <Route path="/t/:id" element={<ThreadPage onMenu={onMenu} />} />
            <Route path="/recipes" element={<RecipesPage onMenu={onMenu} />} />
            <Route path="/schedules" element={<SchedulesPage onMenu={onMenu} />} />
            <Route path="/panels" element={<PanelsPage onMenu={onMenu} />} />
            <Route path="/panels/:id" element={<PanelPage onMenu={onMenu} />} />
            <Route path="/history" element={<HistoryPage onMenu={onMenu} />} />
            <Route path="/shared" element={<SharedPage onMenu={onMenu} />} />
            <Route path="/today" element={<TodayPage onMenu={onMenu} />} />
            <Route path="/running" element={<RunningPage onMenu={onMenu} />} />
            <Route path="/briefing" element={<BriefingPage onMenu={onMenu} />} />
            <Route path="/memory" element={<MemoryPage onMenu={onMenu} />} />
            <Route path="/actions" element={<ActionsPage onMenu={onMenu} />} />
            <Route path="/workflows" element={<WorkflowsPage onMenu={onMenu} />} />
            <Route path="/usage" element={<UsagePage onMenu={onMenu} />} />
            <Route path="/skills" element={<SkillsPage onMenu={onMenu} />} />
            <Route path="/skills/:name" element={<SkillPage onMenu={onMenu} />} />
            <Route path="/snippets" element={<SnippetsPage onMenu={onMenu} />} />
            <Route path="/away" element={<AwayPage onMenu={onMenu} />} />
            <Route path="/worktrees" element={<WorktreesPage onMenu={onMenu} />} />
            <Route path="/terminal" element={<Navigate to={`/term${loc.search}`} replace />} />
            <Route path="/term/*" element={null} />
            <Route path="/notebooks" element={<NotebooksPage onMenu={onMenu} />} />
            <Route path="/notebooks/:id" element={<NotebookPage onMenu={onMenu} />} />
            <Route path="/files" element={<FilesPage onMenu={onMenu} />} />
            <Route path="/f/:host" element={<FileView onMenu={onMenu} />} />
            <Route path="*" element={<HomePage onMenu={onMenu} />} />
          </Routes>
        </ErrorBoundary>
        {termMounted && <ErrorBoundary where="terminal">
          <Suspense fallback={termShown ? <Loading /> : null}><TerminalArea onMenu={onMenu} shown={termShown} gid={termGid} tabsOn={tabsOn} /></Suspense>
        </ErrorBoundary>}
      </main>
      {palette && <CommandPalette key={palette} mode={palette} onClose={() => setPalette('')} commands={commands} openThread={id => navigate(`/t/${id}`)} runRecipe={runRecipe} />}
      {shortcuts && <ShortcutsSheet onClose={() => setShortcuts(false)} />}
      {panelDraft && <PanelSetup draft={panelDraft} onClose={() => setPanelDraft(null)} />}
    </div>
  )
}

export default function Shell() {
  return <RecipeRunnerProvider><TerminalsProvider><ShellInner /></TerminalsProvider></RecipeRunnerProvider>
}
