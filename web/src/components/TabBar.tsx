// Threads as tabs along the top, like Paseo or a browser: every thread you
// open gets one. Click to switch, drag to reorder, middle-click or ✕ to
// close. The list is kept per browser (localStorage).
import { useCallback, useEffect, useMemo, useRef, useState, useSyncExternalStore } from 'react'
import { useLocation, useNavigate } from 'react-router-dom'
import { api, V1 } from '../lib/api'
import { useApp } from '../lib/app-context'
import { providerIcon, threadTitle } from '../lib/format'
import { accessOf } from '../lib/share'
import type { ProviderId, Thread } from '../lib/types'
import { Icon } from './icons'
import { BgMark, backgroundTitle, hasBackground, isQuiet } from './Background'
import { copyText, download, errMsg, type MenuItem, MenuButton, useContextMenu, useToast } from './ui'
import { useThreadMenu } from './ThreadMenu'
import { keyCaps, useShortcuts } from '../lib/shortcuts'
import { projectsRef, refHost, refKey, useProjectsLink } from '../lib/projects'
import { idsOf, isTermTab, TERM_TAB, tabPath, useMachineItems, useTerminals } from '../lib/terminals'
import { baseOf, fileIcon, fileTab, isFileTab, parseFileTab } from '../lib/files'
import { RunDots } from './RunningList'
import { forgetTabInfo, isPanelTab, KIND_ICON, panelTab, tabInfoStore } from '../lib/panels'
import { goneTabIds } from '../lib/tabPrune'

const KEY = 'pai-tabs'
const load = (key = KEY): string[] => { try { const v = JSON.parse(localStorage.getItem(key) || '[]'); return Array.isArray(v) ? v.filter(x => typeof x === 'string') : [] } catch { return [] } }
/** The open tabs while the bar is on (null when off), for leaving a deleted conversation. */
let openTabs: string[] | null = null
/** Where to go when conversation `id` is deleted: the tab after its own (or
 * the one before, when it was last), else a new thread. */
export function pathAfterDelete(id: string): string {
  const tabs = openTabs
  if (!tabs) return '/'
  const i = tabs.indexOf(id)
  const rest = tabs.filter(x => x !== id)
  const to = rest[i < 0 ? rest.length - 1 : Math.min(i, rest.length - 1)]
  return to ? tabPath(to) : '/'
}
/** Whether conversations show as tabs here (the tab bar is on). */
export const tabBarOn = () => openTabs !== null
/** Closed tabs, most recent first, for "Reopen closed tab". */
const CLOSED = 'pai-tabs-closed'

/** Named, coloured tab groups (like Chrome's): a label in the bar with its
 * tabs right after it; click the label to fold them away. Per browser. */
export interface TabGroup { id: string; name: string; color: string; collapsed?: boolean; tabs: string[]; auto?: string }
const GROUPS = 'pai-tab-groups'
export const GROUP_COLORS = ['blue', 'red', 'yellow', 'green', 'pink', 'purple', 'cyan', 'orange', 'grey']
const loadGroups = (): TabGroup[] => {
  try {
    const v = JSON.parse(localStorage.getItem(GROUPS) || '[]')
    if (!Array.isArray(v)) return []
    // Drop legacy per-issue auto groups — Projects tabs now share the unified blue group in the tab bar.
    return v.filter(g => g && typeof g.id === 'string' && Array.isArray(g.tabs) && !g.auto?.startsWith('projects:'))
  } catch { return [] }
}
/** A tab's own colour (tab id → GROUP_COLORS name), grouped or not. Per browser. */
const COLORS = 'pai-tab-colors'
const loadColors = (): Record<string, string> => {
  try {
    const v = JSON.parse(localStorage.getItem(COLORS) || '{}')
    return v && typeof v === 'object' && !Array.isArray(v) ? Object.fromEntries(Object.entries(v).filter(([, c]) => GROUP_COLORS.includes(c as string))) as Record<string, string> : {}
  } catch { return {} }
}

/** Dismissed auto-surfaced Projects tabs (thread id → activity_at when closed).
 *  Sending a new message changes activity_at and brings the tab back. */
const DISMISSED_PROJ = 'pai-proj-dismissed'
const loadDismissedProj = (): Record<string, string> => {
  try {
    const v = JSON.parse(localStorage.getItem(DISMISSED_PROJ) || '{}')
    return v && typeof v === 'object' && !Array.isArray(v) ? v as Record<string, string> : {}
  } catch { return {} }
}
const OPEN_ISSUE_STATES = new Set(['triage', 'unstarted', 'started'])

/** The open tabs; opening a thread adds its tab. */
export function useTabs(enabled: boolean) {
  const [tabs, setTabs] = useState<string[]>(() => load())
  const [closed, setClosed] = useState<string[]>(() => load(CLOSED))
  const [dismissedProj, setDismissedProj] = useState<Record<string, string>>(loadDismissedProj)
  useEffect(() => { localStorage.setItem(DISMISSED_PROJ, JSON.stringify(dismissedProj)) }, [dismissedProj])
  const [archivedClosed, setArchivedClosed] = useState<Record<string, { title: string; provider: ProviderId }>>({})
  const [groups, setGroups] = useState<TabGroup[]>(loadGroups)
  useEffect(() => { localStorage.setItem(GROUPS, JSON.stringify(groups)) }, [groups])
  const { threads, running, user, settings, dropThread, upsertThread } = useApp()
  const loc = useLocation()
  const navigate = useNavigate()
  const term = useTerminals()
  // a conversation's id, or term:<tab> for a terminal tab
  const fileHost = /^\/f\/(\d+)$/.exec(loc.pathname)?.[1]
  const filePathParam = fileHost ? new URLSearchParams(loc.search).get('path') : null
  const active = /^\/t\/([^/]+)/.exec(loc.pathname)?.[1] || ((g => g ? TERM_TAB + g : '')(/^\/term\/([^/]+)/.exec(loc.pathname)?.[1]))
    || (fileHost && filePathParam ? fileTab(Number(fileHost), filePathParam) : '')
    || (p => p ? panelTab(p) : '')(/^\/panels\/([^/]+)/.exec(loc.pathname)?.[1]) // a panel is a tab too
  useEffect(() => { localStorage.setItem(KEY, JSON.stringify(tabs)) }, [tabs])
  useEffect(() => { openTabs = enabled ? tabs : null; return () => { openTabs = null } }, [enabled, tabs])
  useEffect(() => { localStorage.setItem(CLOSED, JSON.stringify(closed)) }, [closed])
  // conversations another agent started (pocket_agent_start) never get a tab:
  // they are reached from their parent's agents chip and the sidebar
  const byAgent = useCallback((id: string) => !!threads?.some(t => t.id === id && t.source === 'agent'), [threads])
  useEffect(() => {
    if (enabled && active && !byAgent(active)) {
      setTabs(t => t.includes(active) ? t : [...t, active])
      setClosed(c => c.includes(active) ? c.filter(x => x !== active) : c)
      setDismissedProj(d => active in d ? Object.fromEntries(Object.entries(d).filter(([k]) => k !== active)) : d)
      setArchivedClosed(prev => active in prev ? Object.fromEntries(Object.entries(prev).filter(([k]) => k !== active)) : prev)
    }
  }, [enabled, active, byAgent])
  useEffect(() => { setTabs(t => { const next = t.filter(id => !byAgent(id)); return next.length === t.length ? t : next }) }, [byAgent])

  const close = useCallback((ids: string[], remember = true) => {
    const next = tabs.filter(x => !ids.includes(x))
    setTabs(next)
    if (remember) {
      setDismissedProj(d => {
        const out = { ...d }
        for (const id of ids) {
          const t = threads?.find(x => x.id === id)
          if (t && projectsRef(t) || running.some(r => r.thread_id === id && r.projects_ref)) {
            out[id] = t?.activity_at || new Date().toISOString()
          }
        }
        return out
      })
    }
    const info = tabInfoStore.get()
    for (const id of ids) if (info[id]?.archived) forgetTabInfo(id)
    // closing a terminal tab ends its shells (it cannot be reopened)
    const termGroups = ids.filter(isTermTab).map(id => id.slice(TERM_TAB.length))
    if (remember && termGroups.length) term.closeGroups(termGroups)
    if (remember) setClosed(c => [...ids.filter(id => !isTermTab(id) && (tabs.includes(id) || !!threads?.some(t => t.id === id))).reverse(), ...c.filter(x => !ids.includes(x))].slice(0, 20))
    if (active && ids.includes(active)) { // closing the open tab: go to its neighbour
      const to = next[Math.min(tabs.indexOf(active), next.length - 1)]
      navigate(to ? tabPath(to) : '/')
    }
    const action = settings?.tab_close_action || 'keep'
    if (remember && (action === 'stop' || action === 'archive') && threads) {
      for (const id of ids) {
        if (!tabs.includes(id) || isTermTab(id) || isFileTab(id) || isPanelTab(id)) continue
        const t = threads.find(x => x.id === id)
        if (!t || t.archived || accessOf(t, user) !== 'owner') continue
        const busy = t.status === 'running' || t.status === 'waiting' || t.pending > 0 || t.queued > 0
          || !!t.external || !!t.reattached || !!t.reconnecting || !!t.remote_control || hasBackground(t)
          || running.some(r => r.thread_id === t.id || (!!t.provider_session_id && r.session_id === t.provider_session_id))
        if (busy) continue
        if (action === 'archive' && projectsRef(t)) continue // closing a Projects tab here shouldn't archive it in Pocket Projects
        if (action === 'archive' && !t.pinned) {
          void api.patch<Thread>(`${V1}/threads/${t.id}`, { archived: true, if_idle: true }).then(th => {
            if (th?.archived) {
              dropThread(t.id)
              setArchivedClosed(prev => ({ ...prev, [t.id]: { title: threadTitle(t), provider: t.provider } }))
            }
          }).catch(() => {})
        } else if (t.live) {
          void api.post(`${V1}/threads/${t.id}/stop-idle`).catch(() => {})
        }
      }
    }
  }, [tabs, active, navigate, term, settings?.tab_close_action, threads, user, running, dropThread])
  const move = useCallback((id: string, before: string) => setTabs(t => {
    if (id === before) return t
    const rest = t.filter(x => x !== id)
    const i = before ? rest.indexOf(before) : rest.length
    rest.splice(i < 0 ? rest.length : i, 0, id)
    return rest
  }), [])
  // threads that are gone (deleted or archived) cannot come back — except
  // tabs archived by closing them in this session, which unarchive on reopen
  const reopenable = threads ? closed.filter(id => threads.some(t => t.id === id) || !!archivedClosed[id]) : closed
  const reopen = useCallback((id = reopenable[0]) => {
    if (!id) return
    if (archivedClosed[id]) {
      setArchivedClosed(prev => { const next = { ...prev }; delete next[id]; return next })
      void api.patch<Thread>(`${V1}/threads/${id}`, { archived: false }).then(th => {
        if (th) upsertThread(th)
        navigate(`/t/${id}`)
      }).catch(() => {})
      return
    }
    navigate(`/t/${id}`)
  }, [reopenable, archivedClosed, upsertThread, navigate])
  /** Switch to the tab `by` places away (wraps around). */
  const step = useCallback((by: number) => {
    if (!tabs.length) return
    const i = tabs.indexOf(active)
    const to = tabs[i < 0 ? (by > 0 ? 0 : tabs.length - 1) : (i + by + tabs.length) % tabs.length]
    if (to !== active) navigate(tabPath(to))
  }, [tabs, active, navigate])
  // groups: members always sit together in `tabs`, the group where its first member is
  const groupOf = useCallback((id: string) => groups.find(g => g.tabs.includes(id)), [groups])
  useEffect(() => { // closed tabs leave their group; empty groups go
    setGroups(gs => {
      const next = gs.map(g => ({ ...g, tabs: g.tabs.filter(id => tabs.includes(id)) })).filter(g => g.tabs.length)
      return JSON.stringify(next) === JSON.stringify(gs) ? gs : next
    })
  }, [tabs])
  const place = useCallback((id: string, members: string[]) => setTabs(t => {
    // after the group's last member (or where `id` is, for a new group)
    const rest = t.filter(x => x !== id)
    const last = Math.max(-1, ...members.filter(m => m !== id).map(m => rest.indexOf(m)))
    if (last < 0) return t
    rest.splice(last + 1, 0, id)
    return rest
  }), [])
  const joinGroup = useCallback((id: string, gid: string) => {
    const g = groups.find(x => x.id === gid)
    if (!g || g.tabs.includes(id)) return
    setGroups(gs => gs.map(x => x.id === gid ? { ...x, collapsed: false, tabs: [...x.tabs, id] } : { ...x, tabs: x.tabs.filter(y => y !== id) }))
    place(id, g.tabs)
  }, [groups, place])
  const newGroup = useCallback((ids: string[], name = '', auto?: string) => {
    const id = 'g' + Date.now().toString(36)
    const used = new Set(groups.map(g => g.color))
    const color = GROUP_COLORS.find(c => !used.has(c)) || GROUP_COLORS[groups.length % GROUP_COLORS.length]
    setGroups(gs => [...gs.map(g => ({ ...g, tabs: g.tabs.filter(x => !ids.includes(x)) })), { id, name, color, tabs: ids, ...(auto ? { auto } : {}) }])
    ids.slice(1).forEach(x => place(x, ids))
    return id
  }, [groups, place])
  const leaveGroup = useCallback((id: string) => {
    const g = groups.find(x => x.tabs.includes(id))
    if (!g) return
    setGroups(gs => gs.map(x => x.id === g.id ? { ...x, tabs: x.tabs.filter(y => y !== id) } : x))
    // out to the right of the group, so it stays together
    const others = g.tabs.filter(x => x !== id)
    if (others.length) place(id, others)
  }, [groups, place])
  // a whole group, dragged: its tabs move together, next to `target` (after it
  // when the pointer is on its right half) but never into another group
  const moveGroup = useCallback((gid: string, target: string, after: boolean) => setTabs(t => {
    const g = groups.find(x => x.id === gid)
    if (!g) return t
    const members = t.filter(x => g.tabs.includes(x))
    if (!members.length || members.includes(target)) return t
    const rest = t.filter(x => !members.includes(x))
    let i = rest.indexOf(target)
    if (i < 0) return t
    const other = groups.find(x => x.id !== gid && x.tabs.includes(target))
    if (other) {
      const at = other.tabs.map(x => rest.indexOf(x)).filter(n => n >= 0)
      i = after ? Math.max(...at) + 1 : Math.min(...at)
    } else if (after) i++
    rest.splice(i, 0, ...members)
    return rest.join() === t.join() ? t : rest
  }), [groups])
  const [colors, setColors] = useState<Record<string, string>>(loadColors)
  useEffect(() => { localStorage.setItem(COLORS, JSON.stringify(colors)) }, [colors])
  useEffect(() => { // a colour stays while its tab is open or can be reopened
    setColors(cs => {
      const keep = Object.entries(cs).filter(([id]) => tabs.includes(id) || closed.includes(id))
      return keep.length === Object.keys(cs).length ? cs : Object.fromEntries(keep)
    })
  }, [tabs, closed])
  const colorTab = useCallback((id: string, c: string) => setColors(cs => {
    const next = { ...cs }
    if (c) next[id] = c; else delete next[id]
    return next
  }), [])
  const editGroup = useCallback((gid: string, p: Partial<Omit<TabGroup, 'id' | 'tabs'>>) => setGroups(gs => gs.map(g => g.id === gid ? { ...g, ...p } : g)), [])
  const ungroup = useCallback((gid: string) => setGroups(gs => gs.filter(g => g.id !== gid)), [])
  // Fetch Projects issue states/titles for all open tabs + recent unarchived Projects threads.
  const allProjRefs = useMemo(() => {
    const set = new Set<string>()
    for (const r of running) if (r.projects_ref) set.add(r.projects_ref)
    for (const t of threads || []) {
      if (t.archived) continue
      const ref = projectsRef(t)
      if (ref) set.add(ref)
      if (set.size >= 40) break
    }
    return [...set]
  }, [threads, running])
  const proj = useProjectsLink(allProjRefs)
  // Collect Projects tabs to surface in the blue group:
  // 1) any manually opened Projects tab
  // 2) any running / waiting / background / live (warm) Projects session
  // 3) the most recent unarchived thread for every open issue (triage / todo / in progress)
  const liveProj = useMemo(() => {
    const refs: Record<string, string> = {}
    const liveIds: string[] = []
    const byId = new Map((threads || []).map(t => [t.id, t] as [string, Thread]))
    const coveredRefs = new Set<string>()
    const addLive = (id: string, ref: string) => {
      refs[id] = ref
      coveredRefs.add(ref)
      if (!liveIds.includes(id)) liveIds.push(id)
    }
    for (const id of tabs) {
      const ref = projectsRef(byId.get(id))
      if (ref) { refs[id] = ref; coveredRefs.add(ref) }
    }
    for (const r of running) {
      if (!r.thread_id || byAgent(r.thread_id)) continue
      const ref = r.projects_ref || projectsRef(byId.get(r.thread_id))
      if (!ref) continue
      addLive(r.thread_id, ref)
    }
    for (const t of threads || []) {
      if (t.archived || byAgent(t.id)) continue
      const ref = projectsRef(t)
      if (!ref) continue
      const activeSession = t.live || t.status === 'running' || t.status === 'waiting' || t.pending > 0 || hasBackground(t)
      if (activeSession) addLive(t.id, ref)
    }
    if (proj?.on) {
      for (const t of threads || []) {
        if (t.archived || byAgent(t.id)) continue
        const ref = projectsRef(t)
        if (!ref || coveredRefs.has(ref)) continue
        const st = proj.issues?.[ref]?.state_type
        if (st && OPEN_ISSUE_STATES.has(st)) addLive(t.id, ref)
      }
    }
    return { refs, liveIds }
  }, [tabs, threads, running, byAgent, proj?.on, proj?.threads, proj?.issues])
  // Clear a dismissed entry once the thread gets new activity (e.g. you sent a message in Pocket Projects) or leaves the list.
  useEffect(() => {
    if (!threads || !proj?.on) return
    const byId = new Map(threads.map(t => [t.id, t] as [string, Thread]))
    setDismissedProj(d => {
      let changed = false
      const next: Record<string, string> = {}
      for (const [id, at] of Object.entries(d)) {
        const t = byId.get(id)
        if (!liveProj.liveIds.includes(id) || (t?.activity_at && t.activity_at !== at)) {
          changed = true
          continue
        }
        next[id] = at
      }
      return changed ? next : d
    })
  }, [liveProj.liveIds, threads, proj?.on])
  const liveProjIds = useMemo(() => liveProj.liveIds.filter(id => !tabs.includes(id) && !(id in dismissedProj)), [liveProj.liveIds, tabs, dismissedProj])
  const projRefs = useMemo(() => {
    const out: Record<string, string> = { ...liveProj.refs }
    for (const id of tabs) {
      if (!out[id]) {
        const ref = projectsRef((threads || []).find(t => t.id === id))
        if (ref) out[id] = ref
      }
    }
    return out
  }, [liveProj.refs, tabs, threads, proj?.threads])
  return { tabs, active, close, move, moveGroup, closed: reopenable, archivedClosed, reopen, step, groups, issues: proj?.on ? proj.issues : {}, projRefs, liveProjIds, groupOf, joinGroup, newGroup, leaveGroup, editGroup, ungroup, colors, colorTab }
}

export function TabBar({ tabs, active, close, move, moveGroup, closed, archivedClosed, reopen, issues, projRefs, liveProjIds, groups, groupOf, joinGroup, newGroup, leaveGroup, editGroup, ungroup, colors, colorTab }: ReturnType<typeof useTabs>) {
  const [naming, setNaming] = useState('') // group whose label is being renamed
  const [projCollapsed, setProjCollapsed] = useState(() => localStorage.getItem('pai-proj-tabs-collapsed') === '1')
  useEffect(() => { localStorage.setItem('pai-proj-tabs-collapsed', projCollapsed ? '1' : '0') }, [projCollapsed])
  const [projHidden, setProjHidden] = useState(() => localStorage.getItem('pai-proj-tabs-hidden') === '1')
  useEffect(() => { localStorage.setItem('pai-proj-tabs-hidden', projHidden ? '1' : '0') }, [projHidden])
  const { threads, running, user, terms, hosts, upsertThread } = useApp()
  const { toast } = useToast()
  const term = useTerminals()
  const machines = useMachineItems(async h => { const g = await term.open(h); if (g) navigate(`/term/${g}`) })
  const termGroup = (id: string) => isTermTab(id) ? term.groups.find(g => g.id === id.slice(TERM_TAB.length)) : undefined
  const keys = useShortcuts()
  const navigate = useNavigate()
  const [drag, setDrag] = useState('')
  const [dragGroup, setDragGroup] = useState('') // a group label being dragged
  const ctx = useContextMenu()
  const tm = useThreadMenu()
  const byId = new Map((threads || []).map(t => [t.id, t] as [string, Thread]))
  // panels, their participants, and opened archived chats (not in the active list): what their tabs show
  const extra = useSyncExternalStore(tabInfoStore.subscribe, tabInfoStore.get)
  // tabs of threads that are gone (deleted or archived) drop out — except the
  // one currently on screen (e.g. an archived chat you opened from Archive)
  const gone = goneTabIds({
    tabs,
    active,
    extra,
    threadsLoaded: !!threads,
    hasThread: id => byId.has(id),
    isFileTab,
    isPanelTab,
    isTermTab,
    termsLoaded: term.list !== null,
    hasTermGroup: id => !!termGroup(id),
  })
  const shown = tabs.filter(id => !gone.includes(id))
  useEffect(() => { if (gone.length) close(gone, false) }, [gone.join()]) // eslint-disable-line react-hooks/exhaustive-deps
  const scroller = useRef<HTMLDivElement>(null)
  const projGroupRef = useRef<HTMLDivElement>(null)
  const projJustOpened = useRef(false)
  useEffect(() => {
    if (projCollapsed || projHidden || !projJustOpened.current) return
    projJustOpened.current = false
    let inner = 0
    const outer = requestAnimationFrame(() => {
      inner = requestAnimationFrame(() => {
        const box = scroller.current
        const grp = projGroupRef.current
        if (!box || !grp) return
        const l = grp.getBoundingClientRect().left - box.getBoundingClientRect().left + box.scrollLeft
        const r = l + grp.offsetWidth
        const target = grp.offsetWidth <= box.clientWidth
          ? Math.max(0, r - box.clientWidth + 16)
          : Math.max(0, l - 12)
        box.scrollTo({ left: target, behavior: 'smooth' })
      })
    })
    return () => { cancelAnimationFrame(outer); cancelAnimationFrame(inner) }
  }, [projCollapsed, projHidden])
  useEffect(() => { // the open tab scrolls into view when it changes (sideways only, never the page)
    const box = scroller.current
    const tab = box?.querySelector<HTMLElement>('.tab.on')
    if (!box || !tab) return
    const l = tab.getBoundingClientRect().left - box.getBoundingClientRect().left + box.scrollLeft, r = l + tab.offsetWidth
    if (l < box.scrollLeft) box.scrollTo({ left: l - 24, behavior: 'smooth' })
    else if (r > box.scrollLeft + box.clientWidth) box.scrollTo({ left: r - box.clientWidth + 24, behavior: 'smooth' })
  }, [active, shown.length])
  const projShown = [...shown.filter(id => !!projRefs[id]), ...liveProjIds]
  const regularShown = shown.filter(id => !projRefs[id])
  if (!regularShown.length && !projShown.length) return null
  const working = (t?: Thread) => !!t && (t.status === 'running' || t.status === 'waiting' || t.pending > 0 || running.some(r => r.thread_id === t.id || (!!t.provider_session_id && r.session_id === t.provider_session_id)))
  const i = shown.indexOf(active)
  const unarchiveTab = async (id: string) => {
    try {
      const th = await api.patch<Thread>(`${V1}/threads/${id}`, { archived: false })
      if (th) { forgetTabInfo(id); upsertThread(th); toast('Moved out of archive') }
    } catch (e) { toast(errMsg(e), 'err') }
  }
  const tabMenu = (id: string, t?: Thread): MenuItem[] => {
    const at = shown.indexOf(id)
    const arch = !t && !!extra[id]?.archived
    return [
      ...(t ? [...tm.items(t), 'sep' as const] : arch ? [
        { label: 'Move out of archive', icon: 'archive', onSelect: () => { void unarchiveTab(id) } },
        { label: 'Copy link', icon: 'link', onSelect: () => { void copyText(`${location.origin}/t/${id}`).then(ok => toast(ok ? 'Link copied' : 'Could not copy', ok ? 'ok' : 'err')) } },
        { label: 'Export as Markdown', icon: 'download', onSelect: () => download(`${V1}/threads/${id}/export.md`) },
        'sep' as const,
      ] : []),
      { label: 'Add to new group', icon: 'plus', onSelect: () => setNaming(newGroup([id])) },
      ...groups.filter(g => !g.tabs.includes(id)).map(g => ({ label: <span className="row"><span className={`tg-dot tg-${g.color}`} />Add to “{g.name || 'Unnamed group'}”</span>, onSelect: () => joinGroup(id, g.id) })),
      ...(groupOf(id) ? [{ label: 'Remove from group', onSelect: () => leaveGroup(id) }] : []),
      { heading: 'Tab colour' },
      { colors: GROUP_COLORS, value: colors[id] || '', onPick: (c: string) => colorTab(id, c) },
      'sep' as const,
      { label: 'Close tab', icon: 'x', onSelect: () => close([id]) },
      { label: 'Close other tabs', disabled: shown.length < 2, onSelect: () => close(shown.filter(x => x !== id)) },
      { label: 'Close tabs to the right', disabled: at === shown.length - 1, onSelect: () => close(shown.slice(at + 1)) },
    ]
  }

  const groupMenu = (g: TabGroup): MenuItem[] => [
    { label: 'Rename group', icon: 'edit', onSelect: () => setNaming(g.id) },
    { label: g.collapsed ? 'Expand group' : 'Collapse group', onSelect: () => editGroup(g.id, { collapsed: !g.collapsed }) },
    { heading: 'Colour' },
    ...GROUP_COLORS.map(c => ({ label: <span className="row"><span className={`tg-dot tg-${c}`} />{c[0].toUpperCase() + c.slice(1)}</span>, checked: g.color === c, onSelect: () => editGroup(g.id, { color: c }) })),
    'sep',
    { label: 'Ungroup', onSelect: () => ungroup(g.id) },
    { label: 'Close group', icon: 'x', danger: true, onSelect: () => close(g.tabs) },
  ]
  // the bar: a group's label where its first tab is, its tabs right after (regular non-Projects tabs)
  const seen = new Set<string>()
  const row: ({ group: TabGroup } | { id: string; group?: TabGroup })[] = []
  for (const id of regularShown) {
    if (seen.has(id)) continue
    const g = groupOf(id)
    if (!g) { row.push({ id }); continue }
    row.push({ group: g })
    for (const m of regularShown.filter(x => g.tabs.includes(x))) { seen.add(m); if (!g.collapsed || m === active) row.push({ id: m, group: g }) }
  }

  return (
    <div className="tabbar" role="tablist" aria-label="Open threads"
      // a drag always lands somewhere: the bar already moved things live, so
      // the browser must not animate the dragged picture back to its start
      onDragOver={e => { if (drag || dragGroup) { e.preventDefault(); e.dataTransfer.dropEffect = 'move' } }}
      onDrop={e => { if (drag || dragGroup) { e.preventDefault(); setDrag(''); setDragGroup('') } }}>
      <div className="tabbar-scroll" ref={scroller}>
        {row.map(r => {
          if (!('id' in r)) {
            const g = r.group
            const n = g.tabs.filter(x => shown.includes(x)).length
            return naming === g.id
              ? <input key={'g-' + g.id} autoFocus className={`tg-label tg-${g.color} editing`} defaultValue={g.name} placeholder="Name this group" aria-label="Group name" maxLength={40}
                  onFocus={e => e.currentTarget.select()}
                  onBlur={e => { editGroup(g.id, { name: e.currentTarget.value.trim() }); setNaming('') }}
                  onKeyDown={e => { if (e.key === 'Enter') e.currentTarget.blur(); if (e.key === 'Escape') { e.currentTarget.value = g.name; e.currentTarget.blur() } }} />
              : <button key={'g-' + g.id} type="button" draggable className={`tg-label tg-${g.color} ${g.collapsed ? 'collapsed' : ''} ${g.name ? '' : 'empty'} ${dragGroup === g.id ? 'dragging' : ''}`}
                  onDragStart={e => { setDragGroup(g.id); e.dataTransfer.effectAllowed = 'move' }}
                  onDragEnd={() => setDragGroup('')}
                  title={`${g.name || 'Unnamed group'}${(r => r && refHost(r) ? ` · ${refHost(r)}` : '')(g.auto?.startsWith('projects:') ? g.auto.slice(9) : '')}${g.auto?.startsWith('projects:') && issues[g.auto.slice(9)] ? ` · ${issues[g.auto.slice(9)].title}` : ''} · ${n} ${n === 1 ? 'tab' : 'tabs'} — click to ${g.collapsed ? 'expand' : 'collapse'}, double-click to rename`}
                  aria-expanded={!g.collapsed}
                  onClick={() => editGroup(g.id, { collapsed: !g.collapsed })}
                  onDoubleClick={() => setNaming(g.id)}
                  onContextMenu={e => ctx.open(e, () => groupMenu(g))}
                  onDragOver={e => {
                    if (drag) { e.preventDefault(); joinGroup(drag, g.id) }
                    else if (dragGroup && dragGroup !== g.id) { e.preventDefault(); const r = e.currentTarget.getBoundingClientRect(); moveGroup(dragGroup, shown.find(x => g.tabs.includes(x)) || '', e.clientX > r.left + r.width / 2) }
                  }}>
                  {g.name ? <span className="tg-name">{g.name}</span> : <span className="tg-dot" />}{g.collapsed && <span className="tg-count tnum">{n}</span>}
                </button>
          }
          const id = r.id
          const t = byId.get(id)
          const on = id === active
          const busy = working(t) && !isQuiet(t)
          const tg = termGroup(id)
          const tts = tg ? idsOf(tg.root).map(x => term.byId.get(x)).filter(x => !!x) : []
          const tLead = tg ? term.byId.get(tg.focus) || tts[0] : undefined
          const tBusy = tts.some(x => !x.ended && terms.busy_ids.includes(x.id))
          const file = isFileTab(id) ? parseFileTab(id) : null
          const pn = !t ? extra[id] : undefined // a panel, a participant, or an opened archived conversation
          const archived = !!pn?.archived
          const pnRun = pn && !archived ? running.find(x => x.thread_id === id) : undefined
          const pnStatus = pnRun ? pnRun.status : pn?.status
          return (
            <div key={id} role="tab" aria-selected={on} tabIndex={0} draggable
              className={`tab ${on ? 'on' : ''} ${archived ? 'archived' : ''} ${drag === id ? 'dragging' : ''} ${t?.unread && !on ? 'unread' : ''} ${r.group ? `grouped tg-${r.group.color}` : ''} ${t?.pinned ? 'fav' : ''} ${colors[id] ? `tc tc-${colors[id]}` : ''}`}
              title={archived ? `${pn.title} · Archived` : pn ? pn.title : file ? `${file.path} · ${file.host ? hosts.find(h => h.id === file.host)?.name || 'Server' : 'This server'}` : t ? threadTitle(t) : tLead ? `${tLead.title} · ${tLead.host_name}${tts.length > 1 ? ` · ${tts.length} panes` : ''}` : ''}
              onClick={() => navigate(tabPath(id))}
              onKeyDown={e => { if (e.key === 'Enter' || e.key === ' ') { e.preventDefault(); navigate(tabPath(id)) } }}
              onContextMenu={e => ctx.open(e, () => tabMenu(id, byId.get(id)))}
              onAuxClick={e => { if (e.button === 1) { e.preventDefault(); close([id]) } }}
              onMouseDown={e => { if (e.button === 1) e.preventDefault() }}
              onDragStart={e => { setDrag(id); e.dataTransfer.effectAllowed = 'move' }}
              onDragEnd={() => setDrag('')}
              onDragOver={e => {
                if (dragGroup) { e.preventDefault(); const b = e.currentTarget.getBoundingClientRect(); if (r.group?.id !== dragGroup) moveGroup(dragGroup, id, e.clientX > b.left + b.width / 2); return }
                if (!drag) return
                e.preventDefault()
                if (drag === id) return
                const into = r.group?.id || '', from = groupOf(drag)?.id || ''
                if (into !== from) { if (into) joinGroup(drag, into); else leaveGroup(drag) }
                move(drag, id)
              }}>
              {archived ? <span className="tab-ico archived" aria-label="Archived"><Icon name="archive" size={13} /></span>
              : pn ? <span className={`tab-ico ${pn.provider || 'term'}`}>{pnStatus === 'running' || pnStatus === 'waiting' ? <span className={`tab-busy ${pnStatus === 'waiting' ? 'waiting' : ''}`} role="img" aria-label={pnStatus === 'waiting' ? 'Waiting for you' : 'Running'} /> : <Icon name={pn.provider ? providerIcon(pn.provider) : KIND_ICON[pn.kind || ''] || 'panel'} size={13} />}</span>
              : file ? <span className="tab-ico term"><Icon name={fileIcon(file.path)} size={13} /></span> : isTermTab(id) ? <span className="tab-ico term">
                {tBusy ? <span className="tab-term-busy" role="img" aria-label="Running a command"><RunDots size={11} /></span> : <Icon name="terminal" size={13} />}
              </span> : <span className={`tab-ico ${t?.provider || ''}`}>
                {busy ? <span className={`tab-busy ${t?.status === 'waiting' || (t?.pending || 0) > 0 ? 'waiting' : ''}`} role="img" aria-label="Working" />
                  : t && hasBackground(t) ? <span className="tab-bg" role="img" aria-label={isQuiet(t) ? 'Waiting for its commands' : 'Still running in the background'} title={backgroundTitle(t)}><BgMark size={11} /></span>
                  : t?.unread && !on ? <span className="tab-done" role="img" aria-label="Done, new reply" title="Done — new reply" />
                  : <Icon name={providerIcon(t?.provider)} size={13} />}
              </span>}
              {t?.pinned && <Icon name="star" size={11} fill className="fav-star" title="Favorite" />}
              <span className="tab-title">{pn ? pn.title : file ? baseOf(file.path) : t ? threadTitle(t) : tLead ? tLead.title : '…'}</span>
              {archived && <span className="tab-arch-tag">Archived</span>}
              {tts.length > 1 && <span className="tab-panes" title={`${tts.length} panes`}><Icon name="split-right" size={10} />{tts.length}</span>}
              {t && <span className={`tab-privacy ${t.shares?.length ? 'shared' : ''}`} title={t.shares?.length ? (t.owner_name && t.owner_id !== user?.id ? `Shared by ${t.owner_name}` : 'Shared') : 'Private'}>
                <Icon name={t.shares?.length ? 'users' : 'lock'} size={10} /></span>}
              <button type="button" className="tab-x" aria-label="Close tab" title="Close tab (middle-click)" onClick={e => { e.stopPropagation(); close([id]) }}><Icon name="x" size={12} /></button>
            </div>
          )
        })}
        {projShown.length > 0 && !projHidden && (
          <div ref={projGroupRef} className={`tab-proj-group ${projCollapsed ? 'collapsed' : ''} ${projCollapsed && projShown.includes(active) ? 'has-active' : ''}`} role="group" aria-label="Pocket Projects tabs">
            <button type="button" className="tab-proj-head" aria-expanded={!projCollapsed}
              aria-label={projCollapsed ? `Expand ${projShown.length} Pocket Projects ${projShown.length === 1 ? 'tab' : 'tabs'}` : `Collapse ${projShown.length} Pocket Projects ${projShown.length === 1 ? 'tab' : 'tabs'}`}
              title={projCollapsed ? `Expand Pocket Projects (${projShown.length})` : `Collapse Pocket Projects (${projShown.length})`}
              onClick={() => { if (projCollapsed) projJustOpened.current = true; setProjCollapsed(c => !c) }}>
              <img src="/app-icons/projects.svg" alt="" className="tab-proj-ico" />
              {projCollapsed && <span className="tab-proj-n tnum">{projShown.length}</span>}
            </button>
            {!projCollapsed && projShown.map((id, idx) => {
              const t = byId.get(id)
              const runItem = running.find(r => r.thread_id === id || (!!t?.provider_session_id && r.session_id === t.provider_session_id))
              const ref = projRefs[id] || ''
              const ticketId = refKey(ref)
              const issue = issues[ref]
              const on = id === active
              const busy = (working(t) || !!runItem) && !isQuiet(t)
              const waiting = t?.status === 'waiting' || (t?.pending || 0) > 0 || runItem?.status === 'waiting'
              const provider = t?.provider || runItem?.provider
              const tip = [ticketId, issue?.title, issue?.team_name || refHost(ref)].filter(Boolean).join(' · ')
              return (
                <div key={id} role="tab" aria-selected={on} tabIndex={0}
                  className={`tab is-project ${on ? 'on' : ''} ${t?.unread && !on ? 'unread' : ''}`}
                  style={{ animationDelay: `${Math.min(idx, 10) * 28}ms` }}
                  title={tip || ticketId}
                  onClick={() => navigate(`/t/${id}`)}
                  onKeyDown={e => { if (e.key === 'Enter' || e.key === ' ') { e.preventDefault(); navigate(`/t/${id}`) } }}
                  onContextMenu={e => { if (t) ctx.open(e, () => tabMenu(id, t)) }}
                  onAuxClick={e => { if (e.button === 1) { e.preventDefault(); close([id]) } }}
                  onMouseDown={e => { if (e.button === 1) e.preventDefault() }}>
                  <span className={`tab-ico ${provider || ''}`}>
                    {busy ? <span className={`tab-busy ${waiting ? 'waiting' : ''}`} role="img" aria-label={waiting ? 'Waiting for you' : 'Working'} />
                      : t && hasBackground(t) ? <span className="tab-bg" role="img" aria-label={isQuiet(t) ? 'Waiting for its commands' : 'Still running in the background'} title={backgroundTitle(t)}><BgMark size={11} /></span>
                      : t?.unread && !on ? <span className="tab-done" role="img" aria-label="Done, new reply" title="Done — new reply" />
                      : <Icon name={providerIcon(provider)} size={13} />}
                  </span>
                  <span className="tab-title tab-ticket-id tnum">{ticketId}</span>
                  <button type="button" className="tab-x" aria-label="Close tab" title="Close tab (middle-click)" onClick={e => { e.stopPropagation(); close([id]) }}><Icon name="x" size={12} /></button>
                </div>
              )
            })}
          </div>
        )}
      </div>
      <button type="button" className="tab-new" onClick={() => navigate('/')} aria-label="New thread" title="New thread"><Icon name="plus" size={16} /></button>
      {(user?.role === 'admin' || user?.can_run) && <MenuButton label="New terminal" className="tab-new" width={240} items={machines}><Icon name="terminal" size={15} /></MenuButton>}
      <MenuButton label="Tab options" className={`tab-more ${projHidden && projShown.length > 0 ? 'has-proj-hidden' : ''}`} align="right" width={250} items={[
        ...(projShown.length > 0 ? [{
          label: projHidden ? `Show Projects tabs (${projShown.length})` : `Hide Projects tabs (${projShown.length})`,
          icon: projHidden ? 'eye' : 'eye-off',
          onSelect: () => { if (projHidden) { projJustOpened.current = true; setProjHidden(false); setProjCollapsed(false) } else setProjHidden(true) },
        }, 'sep' as const] : []),
        { label: 'Close this tab', icon: 'x', disabled: i < 0, onSelect: () => close([active]) },
        { label: 'Close other tabs', disabled: i < 0 || shown.length < 2, onSelect: () => close(shown.filter(x => x !== active)) },
        { label: 'Close tabs to the right', disabled: i < 0 || i === shown.length - 1, onSelect: () => close(shown.slice(i + 1)) },
        ...(i >= 0 ? [{ heading: 'This tab’s colour' }, { colors: GROUP_COLORS, value: colors[active] || '', onPick: (c: string) => colorTab(active, c) }] : []),
        'sep',
        { label: 'Reopen closed tab', icon: 'history', hint: keyCaps(keys.reopen_tab).join(''), disabled: !closed.length, onSelect: () => reopen() },
        ...(closed.length > 1 ? [{ heading: 'Recently closed' }, ...closed.slice(0, 8).map(id => {
          const t = byId.get(id)
          const ac = archivedClosed[id]
          return { label: <span className="ellipsis">{t ? threadTitle(t) : ac ? ac.title : '…'}</span>, icon: providerIcon(t?.provider ?? ac?.provider), onSelect: () => reopen(id) }
        }), 'sep' as const] : ['sep' as const]),
        { label: 'Close all tabs', danger: true, onSelect: () => close(shown) },
      ]}><Icon name="more" size={16} /></MenuButton>
      {ctx.menu}{tm.dialogs}
    </div>
  )
}
