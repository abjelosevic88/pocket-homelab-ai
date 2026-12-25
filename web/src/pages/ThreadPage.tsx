// One conversation: live timeline, requests waiting above the composer, header controls.
import { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState, type KeyboardEvent as ReactKeyboardEvent, type TouchEvent, type WheelEvent } from 'react'
import { useLocation, useNavigate, useParams } from 'react-router-dom'
import { api, ApiError, V1 } from '../lib/api'
import { useApp } from '../lib/app-context'
import { fmtCost, isTouch, providerName, shortPath, shortProviderName, threadTitle } from '../lib/format'
import { openInParent, parentTabs } from '../lib/embed'
import { openSSE } from '../lib/sse'
import type { Item, Thread, ThreadDetail, Upload } from '../lib/types'
import { SubagentsChip } from '../components/Subagents'
import { AgentsChip, HeartbeatsChip, ParentChip } from '../components/AgentChildren'
import { ScheduleDialog, draftFromThread } from './SchedulesPage'
import { RunBar, useForkNewTab } from '../components/RunBar'
import { QueueStrip } from '../components/QueueStrip'
import { SelectionExplain, SideQuestions, useSideQuestions } from '../components/SideQuestions'
import { lookupTerms } from '../lib/lookup'
import { AgentPicker } from '../components/AgentPicker'
import { BranchButton } from '../components/BranchPicker'
import { useHostName } from '../components/HostPicker'
import { WorktreeChip } from '../components/Worktree'
import { CacheChip, ContextMeter, ProviderBadge } from '../components/bits'
import { Composer, type ComposerHandle } from '../components/Composer'
import { VoiceMode } from '../components/VoiceMode'
import { Icon } from '../components/icons'
import { AskButton } from '../components/AskButton'
import { BatchReview, ThreadEvidence } from '../components/AppEvidence'
import { RequestCard } from '../components/RequestCard'
import { Select } from '../components/Select'
import { ThreadRefChip } from '../components/ThreadRefChip'
import { projectsPaused, projectsRef, refKey, reloadProjectsLink, useProjectsLink, type ProjectsPR } from '../lib/projects'
import { AttachIssueDialog } from '../components/AttachIssueDialog'
import { Timeline } from '../components/Timeline'
import { PanelParentChip, PanelsChip, PhaseChip, reviewMaterial } from '../components/PanelChips'
import { forgetTabInfo, openPanelSheet, PANEL_COMMANDS, rememberTab } from '../lib/panels'
import { FileLinkContext } from '../components/Markdown'
import { NotebookPane, withReading, type Reading } from '../components/Notebook'
import { PrivacyBadge, ShareDialog } from '../components/ShareDialog'
import { accessOf } from '../lib/share'
import { actionFor, useShortcuts } from '../lib/shortcuts'
import { type PageActions, usePageActions } from '../lib/palette'
import { FolderPicker } from '../components/FolderPicker'
import { McpDialog } from '../components/McpDialog'
import { retitleThread } from '../components/ThreadMenu'
import { pathAfterDelete, tabBarOn } from '../components/TabBar'
import { Confirm, download, Empty, errMsg, Loading, type MenuItem, MenuButton, useContextMenu, useIsMobile, useToast } from '../components/ui'

// A reload after the stream came back: the server keeps a streaming reply's
// text a moment behind what was streamed here, so text further along on
// screen stays instead of shrinking and growing back.
function keepStreamed(prev: Item[] | null, next: Item[]): Item[] {
  if (!prev) return next
  const had = new Map(prev.map(it => [it.key, it]))
  return next.map(it => {
    const old = had.get(it.key)
    if ((it.kind === 'assistant' || it.kind === 'thinking') && old?.text && old.text.length > (it.text || '').length && old.text.startsWith(it.text || '')) return { ...it, text: old.text }
    return it
  })
}

function upsert(list: Item[], it: Item): Item[] {
  const i = list.findIndex(x => x.key === it.key)
  if (i < 0) return [...list, it]
  const next = list.slice()
  next[i] = it
  return next
}

// Where each conversation was left scrolled up to (the message at the top of
// the view, how far it sat from the top, the oldest message loaded then), so
// going back to its tab lands there instead of at the bottom. Scrolled to the
// bottom: nothing kept, it opens at the bottom and follows new messages.
type Spot = { key: string; off: number; first: number }
// Kept in localStorage too, so a reload (the app updating, a home-screen app or
// Pocket Hub coming back after a restart) still lands where each conversation
// was left; the 100 most recently scrolled conversations.
const SPOTS_KEY = 'pai-spots'
const spots = (() => {
  const map = new Map<string, Spot>()
  try {
    const saved = JSON.parse(localStorage.getItem(SPOTS_KEY) || '[]') as [string, Spot][]
    if (Array.isArray(saved)) for (const [k, v] of saved) if (v && typeof v.key === 'string') map.set(k, v)
  } catch { /* nothing kept, or not readable: start empty */ }
  let timer = 0
  const save = () => {
    clearTimeout(timer)
    timer = window.setTimeout(() => {
      try { localStorage.setItem(SPOTS_KEY, JSON.stringify([...map].slice(-100))) } catch { /* full or blocked */ }
    }, 400)
  }
  return {
    get: (id: string) => map.get(id),
    // newest last, so the oldest go first when there are too many
    set: (id: string, s: Spot) => { map.delete(id); map.set(id, s); save() },
    delete: (id: string) => { if (map.delete(id)) save() },
  }
})()
function itemEl(box: HTMLElement, key: string) { return box.querySelector<HTMLElement>(`#${CSS.escape('item-' + key)}`) }
function spotIn(box: HTMLElement): Omit<Spot, 'first'> | null {
  const top = box.getBoundingClientRect().top
  for (const n of box.querySelectorAll<HTMLElement>('[id^="item-"]')) {
    const r = n.getBoundingClientRect()
    if (r.bottom > top + 1) return { key: n.id.slice(5), off: r.top - top }
  }
  return null
}

/** Also shown inside a notebook's chat column (threadId + embedded): no
 * notebook pane of its own there. */
export default function ThreadPage({ onMenu, threadId, embedded, reading }: { onMenu?: () => void; threadId?: string; embedded?: boolean; reading?: Reading | null }) {
  const params = useParams()
  const id = threadId ?? params.id ?? ''

  const navigate = useNavigate()
  const loc = useLocation()
  const { user, settings, providers, threads, worktrees, upsertThread, dropThread, setViewing } = useApp()
  const { toast } = useToast()
  const [thread, setThread] = useState<Thread | null>(null)
  const [threadPRs, setThreadPRs] = useState<string[]>([])
  const [rcBusy, setRcBusy] = useState(false)
  const [items, setItems] = useState<Item[] | null>(null)
  // a long conversation opens with its last turns; older ones load on request
  const [earlier, setEarlier] = useState(0)
  const [loadingEarlier, setLoadingEarlier] = useState(false)
  const loadedRef = useRef<Item[] | null>(null)
  loadedRef.current = items
  const prependRef = useRef<number | null>(null) // distance from the bottom to keep while older items go in above
  const [missing, setMissing] = useState(false)
  const [streamDown, setStreamDown] = useState(false) // live updates dropped (Pocket AI restarting, network)
  const [editingTitle, setEditingTitle] = useState(false)
  const [titleDraft, setTitleDraft] = useState('')
  const [confirmDelete, setConfirmDelete] = useState(false)
  const [rewinding, setRewinding] = useState(false)
  const [rewindTarget, setRewindTarget] = useState<{ item: Item; keepText: boolean } | null>(null)
  const [sharing, setSharing] = useState(false)
  const [attaching, setAttaching] = useState(false)
  const [refRev, setRefRev] = useState(0) // the header's issue chip loads again after an attach or detach
  const [moving, setMoving] = useState(false)
  const [mcpOpen, setMcpOpen] = useState(false)
  const [scheduling, setScheduling] = useState(false)
  const location = useLocation()
  const [voiceOpen, setVoiceOpen] = useState(() => !!(location.state as { startVoice?: boolean } | null)?.startVoice)
  useEffect(() => {
    if ((location.state as { startVoice?: boolean } | null)?.startVoice) {
      setVoiceOpen(true)
      navigate(location.pathname + location.search, { replace: true, state: null })
    }
  }, [id, location.pathname, location.search, location.state, navigate])
  const [atBottom, setAtBottom] = useState(true)
  const [newBelow, setNewBelow] = useState(false)
  const scroller = useRef<HTMLDivElement>(null)
  const composer = useRef<ComposerHandle>(null)
  // a notebook chat: the source open next to it is what the next message is about (silently)
  const [paneReading, setPaneReading] = useState<Reading | null>(null)
  const readingNow = embedded ? reading ?? null : paneReading
  const aboutOn = !!readingNow // nothing open: the question is about all sources
  const side = useSideQuestions(id)
  // a notebook chat: its sources beside it (open by default on wide screens)
  const mobile = useIsMobile()
  const [nbPane, setNbPane] = useState(() => localStorage.getItem('pai-nb-pane') !== '0' && !window.matchMedia('(max-width: 760px)').matches)
  const showNbPane = (on: boolean) => { setNbPane(on); if (!mobile) localStorage.setItem('pai-nb-pane', on ? '1' : '0') }
  const atBottomRef = useRef(true)
  const canRun = !!user && (user.role === 'admin' || user.can_run || thread?.source === 'ask')
  const forkNewTab = useForkNewTab(id)
  const ctx = useContextMenu()
  // this thread's menu, offered in the palette (set below once the menu is built)
  const palette = useRef<PageActions | null>(null)
  palette.current = null
  usePageActions(useCallback(() => palette.current, []))
  const { running: runningNow } = useApp()
  const otherRunning = runningNow.filter(r => r.thread_id !== id).length

  // the list's copy is fresher while the detail loads
  const listCopy = threads?.find(t => t.id === id) || null
  const t = (thread?.id === id ? thread : null) || listCopy
  const threadRef = useRef<Thread | null>(null) // for what runs later (timers): the conversation shown now
  threadRef.current = t || null
  // skip remembering as an archived tab when the thread was open as active
  // (archiving closes the tab instead of turning it into an archived tab)
  const archivingRef = useRef(false)
  const openedActiveRef = useRef('')
  if (t && t.id === id && !t.archived) openedActiveRef.current = id
  // a panel's participant or an already-archived chat you opened is not in the active list: its tab gets its name & state from here
  useEffect(() => {
    if (!t || t.id !== id) return
    if (t.source === 'panel' && !t.archived) {
      const st = t.status === 'waiting' || t.pending > 0 ? 'waiting' : t.status === 'running' ? 'running' : ''
      rememberTab(t.id, { title: t.title, provider: t.provider, status: st })
    } else if (t.archived) {
      if (!archivingRef.current && openedActiveRef.current !== id) rememberTab(t.id, { title: threadTitle(t), provider: t.provider, archived: true })
    } else if (listCopy) forgetTabInfo(t.id)
  }, [id, t?.id, t?.source, t?.title, t?.preview, t?.provider, t?.status, t?.pending, t?.archived, listCopy]) // eslint-disable-line react-hooks/exhaustive-deps
  const hostName = useHostName(t?.host_id)
  // a Projects conversation whose workspace isn't the one open in Projects
  const projectsLink = useProjectsLink(useMemo(() => [projectsRef(t || undefined)].filter(Boolean), [t?.id, t?.source, t?.source_ref]))
  // Paths the agent writes open in the file viewer on the machine it runs on (owner only).
  const isOwner = !!t && accessOf(t, user) === 'owner'
  const showFileCards = isOwner && (t.provider === 'codex' || t.provider === 'antigravity') && t.source !== 'ask' && t.source !== 'panel'
  const filePlace = useMemo(() => t && isOwner ? { host: t.host_id || 0, cwd: t.cwd || '', showFileCards } : null, [t?.host_id, t?.cwd, isOwner, showFileCards])
  const paused = projectsPaused(t || undefined)

  const load = useCallback(async () => {
    try {
      // a link to one message (#item-…) may point before the last turns: all of it then
      const all = window.location.hash.startsWith('#item-')
      const d = await api.get<ThreadDetail>(`${V1}/threads/${id}${all ? '' : '?tail=1'}`)
      let got = d.items || [], more = d.earlier || 0
      // back to where it was left: the older pages that were open then come along
      const spot = !all && !loadedRef.current ? spots.get(id) : undefined
      for (let n = 0; spot && more > 0 && n < 50; n++) {
        const first = got.find(i => i.id > 0)?.id
        if (!first || first <= spot.first) break
        const p = await api.get<{ items: Item[]; earlier: number }>(`${V1}/threads/${id}/items?before=${first}`)
        if (!p.items.length) break
        got = [...p.items, ...got]; more = p.earlier
      }
      setThread(d.thread)
      setThreadPRs(d.pull_requests || [])
      // reloaded (live updates came back): keep the older pages already shown
      const first = got.find(i => i.id > 0)?.id
      const kept = first ? (loadedRef.current || []).filter(i => i.id > 0 && i.id < first) : []
      if (!kept.length) setEarlier(more)
      setItems(prev => [...kept, ...keepStreamed(prev, got)])
      setMissing(false)
      upsertThread(d.thread)
    } catch (e) {
      if (e instanceof ApiError && e.status === 404) { forgetTabInfo(id); setMissing(true) }
      else toast(errMsg(e), 'err')
    }
  }, [id, upsertThread, toast])

  useEffect(() => {
    archivingRef.current = false
    if (openedActiveRef.current !== id) openedActiveRef.current = ''
    setThread(null); setThreadPRs([]); setItems(null); setEarlier(0); setMissing(false); setEditingTitle(false); atBottomRef.current = true; setAtBottom(true); setNewBelow(false)
    loadedRef.current = null // the last conversation's messages aren't this one's
    load()
    setViewing(id)
    return () => setViewing(null)
  }, [id, load, setViewing])

  // The header's pull requests while the conversation is open: asked again
  // when a command prints a pull request's address and when a turn ends, so a
  // pull request opened just now shows without loading the page again. The
  // issue is read again too (the agent may have linked the pull request to it).
  const prTimer = useRef(0)
  const refreshPRs = useCallback(() => {
    window.clearTimeout(prTimer.current)
    prTimer.current = window.setTimeout(async () => {
      const ref = projectsRef(threadRef.current || undefined)
      if (ref) reloadProjectsLink(ref)
      try {
        const d = await api.get<{ pull_requests?: string[] }>(`${V1}/threads/${id}/pull-requests`)
        if (threadRef.current?.id === id) setThreadPRs(d.pull_requests || [])
      } catch { /* the chips stay as they were */ }
    }, 1500)
  }, [id])
  useEffect(() => () => window.clearTimeout(prTimer.current), [id])
  const wasRunning = useRef(false)
  useEffect(() => {
    const running = thread?.status === 'running'
    if (wasRunning.current && !running && thread) refreshPRs()
    wasRunning.current = running
  }, [thread?.id, thread?.status, refreshPRs]) // eslint-disable-line react-hooks/exhaustive-deps

  // live updates for this thread
  const [hbRev, setHbRev] = useState(0) // heartbeats changed (SSE)
  useEffect(() => {
    if (!id) return
    let first = true
    const close = openSSE(`${V1}/threads/${id}/events`, {
      item: d => {
        const it = d as Item
        if (it?.key) setItems(list => list ? upsert(list, it) : list)
        // a finished command that printed a pull request's address: one may have just been opened or linked
        if (it?.tool && it.tool.status !== 'running' && /\/pulls?\/\d+/.test(it.tool.output || '')) refreshPRs()
      },
      delta: d => {
        const { key, field, text } = d as { key: string; field: 'text' | 'output'; text: string }
        setItems(list => {
          if (!list) return list
          const i = list.findIndex(x => x.key === key)
          if (i < 0) return [...list, { id: 0, key, kind: field === 'output' ? 'tool' : 'assistant', created_at: '', updated_at: '', text: field === 'text' ? text : '' }]
          const it = list[i]
          const next = list.slice()
          if (field === 'output' && it.tool) next[i] = { ...it, tool: { ...it.tool, output: (it.tool.output || '') + text } }
          else next[i] = { ...it, text: (it.text || '') + text }
          return next
        })
      },
      history_reset: d => { setItems(d as Item[]); setEarlier(0); atBottomRef.current = true; setAtBottom(true); setNewBelow(false) },
      item_removed: d => { const { key } = d as { key: string }; setItems(list => list ? list.filter(x => x.key !== key) : list) },
      thread: d => {
        const th = d as Thread
        if (th?.id !== id) return
        if (th.archived && openedActiveRef.current === id && !embedded && tabBarOn()) {
          forgetTabInfo(id)
          dropThread(id)
          if (!archivingRef.current && (window.location.pathname === `/t/${id}` || window.location.pathname.startsWith(`/t/${id}/`))) navigate(pathAfterDelete(id))
          return
        }
        setThread(th)
        upsertThread(th)
      },
      revoked: () => { setMissing(true); dropThread(id) }, // no longer shared with you
      heartbeats: () => setHbRev(n => n + 1),
      ping: () => {},
    }, { onOpen: () => { setStreamDown(false); if (!first) load(); first = false }, onDown: () => setStreamDown(true) })
    return close
  }, [id, embedded, load, navigate, upsertThread, dropThread, refreshPRs])

  // mark read while looking at it (unread state belongs to the owner)
  useEffect(() => {
    if (!isOwner || !t?.unread || document.hidden) return
    api.post(`${V1}/threads/${id}/read`).catch(() => {})
  }, [isOwner, t?.unread, id])
  useEffect(() => {
    const h = () => { if (isOwner && !document.hidden && t?.unread) api.post(`${V1}/threads/${id}/read`).catch(() => {}) }
    document.addEventListener('visibilitychange', h)
    return () => document.removeEventListener('visibilitychange', h)
  }, [isOwner, t?.unread, id])

  // stick to the bottom unless the person scrolled up: any move up lets go at
  // once (a near-the-bottom margin pulled them back with every streamed word),
  // and only coming back down to the very bottom follows new messages again
  const lastTop = useRef(0)
  const touching = useRef(false)
  const setStick = (near: boolean) => {
    atBottomRef.current = near
    setAtBottom(near)
    if (near) setNewBelow(false)
  }
  const onScroll = () => {
    const el = scroller.current
    if (!el) return
    const dist = el.scrollHeight - el.scrollTop - el.clientHeight
    if (el.scrollTop < lastTop.current - 1 && dist > 2) setStick(false)
    else if (dist < 24 && !touching.current) setStick(true)
    lastTop.current = el.scrollTop
    if (!keepRaf.current) keepRaf.current = requestAnimationFrame(keepSpot)
  }
  // remember the spot (once a frame at most) for coming back to this conversation
  const keepRaf = useRef(0)
  const keepSpot = () => {
    keepRaf.current = 0
    const el = scroller.current, list = loadedRef.current
    if (!el || !list?.length) return // still loading (or just switched): nothing to say yet
    if (atBottomRef.current) { spots.delete(id); return }
    const s = spotIn(el)
    if (s) spots.set(id, { ...s, first: list.find(i => i.id > 0)?.id ?? 0 })
  }
  useEffect(() => () => cancelAnimationFrame(keepRaf.current), [])
  // wheel, touch and keys arrive before the scroll does: let go before the next word lands
  const letGo = () => { if (atBottomRef.current) setStick(false) }
  const touchY = useRef(0)
  const onWheel = (e: WheelEvent) => { if (e.deltaY < 0) letGo() }
  const onTouchStart = (e: TouchEvent) => { touching.current = true; touchY.current = e.touches[0]?.clientY ?? 0 }
  const onTouchMove = (e: TouchEvent) => { if ((e.touches[0]?.clientY ?? 0) > touchY.current + 4) letGo() } // finger down: the page goes up
  const onTouchEnd = () => { touching.current = false; onScroll() }
  const onKeyDown = (e: ReactKeyboardEvent) => { if (['ArrowUp', 'PageUp', 'Home'].includes(e.key)) letGo() }
  const toBottom = (smooth = false) => { const el = scroller.current; if (el) { el.scrollTo({ top: el.scrollHeight, behavior: smooth ? 'smooth' : 'auto' }); if (!smooth) lastTop.current = el.scrollTop } }
  const firstPaint = useRef(true)
  useEffect(() => { firstPaint.current = true }, [id])
  useLayoutEffect(() => {
    if (!items) return
    if (prependRef.current !== null) {
      const el = scroller.current
      if (el) { el.scrollTop = el.scrollHeight - prependRef.current; lastTop.current = el.scrollTop }
      prependRef.current = null
      return
    }
    const hash = loc.hash.startsWith('#item-') ? loc.hash.slice(1) : ''
    if (firstPaint.current) {
      firstPaint.current = false
      const target = hash ? document.getElementById(hash) : null
      if (target) { target.scrollIntoView({ block: 'center' }); target.classList.add('flash'); return }
      // left scrolled up earlier: back to that message
      const spot = hash ? undefined : spots.get(id)
      const el = scroller.current
      const at = spot && el ? itemEl(el, spot.key) : null
      if (spot && el && at) {
        el.scrollTop += at.getBoundingClientRect().top - el.getBoundingClientRect().top - spot.off
        lastTop.current = el.scrollTop
        if (el.scrollHeight - el.scrollTop - el.clientHeight > 2) { setStick(false); return }
      }
      toBottom()
      return
    }
    // moved since the last scroll event (a scrollbar drag, a flick still in flight): theirs, not ours
    const el = scroller.current
    if (atBottomRef.current && el && el.scrollTop < lastTop.current - 1 && el.scrollHeight - el.scrollTop - el.clientHeight > 2) setStick(false)
    if (atBottomRef.current) toBottom()
    else setNewBelow(true)
  }, [items]) // eslint-disable-line react-hooks/exhaustive-deps

  const loadEarlier = async () => {
    const first = items?.find(i => i.id > 0)?.id
    if (!first || loadingEarlier) return
    setLoadingEarlier(true)
    try {
      const d = await api.get<{ items: Item[]; earlier: number }>(`${V1}/threads/${id}/items?before=${first}`)
      const el = scroller.current
      prependRef.current = el ? el.scrollHeight - el.scrollTop : null
      setItems(list => {
        const have = new Set((list || []).map(i => i.key))
        return [...d.items.filter(i => !have.has(i.key)), ...(list || [])]
      })
      setEarlier(d.earlier)
    } catch (e) { toast(errMsg(e), 'err') }
    finally { setLoadingEarlier(false) }
  }

  const allPending = useMemo(() => (items || []).filter(i => i.kind === 'request' && i.request?.status === 'pending'), [items])
  // a Pocket app change in a shared chat is answered by the person whose apps it touches
  const pending = useMemo(() => allPending.filter(i => !i.request?.for_id || i.request.for_id === user?.id), [allPending, user])
  const othersPending = allPending.filter(i => !pending.includes(i))
  // queued messages wait above the reply box, not in the conversation
  const visible = useMemo(() => (items || []).filter(i => !(i.kind === 'request' && i.request?.status === 'pending') && !(i.kind === 'user' && i.queued)), [items])
  const queuedItems = useMemo(() => (items || []).filter(i => i.kind === 'user' && i.queued), [items])
  // a message that never went out (Pocket AI restarted while it waited)
  const resend = useCallback(async (it: Item) => {
    try {
      await api.post(`${V1}/threads/${id}/messages`, { text: it.text || '', upload_ids: [...(it.images || []), ...(it.files || [])].map(im => im.id) })
      await api.del(`${V1}/threads/${id}/queue/${encodeURIComponent(it.key)}`)
    } catch (e) { toast(errMsg(e), 'err') }
  }, [id, toast])
  const dropUnsent = useCallback((it: Item) => { api.del(`${V1}/threads/${id}/queue/${encodeURIComponent(it.key)}`).catch(e => toast(errMsg(e), 'err')) }, [id, toast])

  const patch = async (p: Partial<Pick<Thread, 'title' | 'pinned' | 'archived' | 'provider' | 'model' | 'effort' | 'mode' | 'speed' | 'no_memory'>>) => {
    if (!t) return
    setThread({ ...t, ...p })
    try { const th = await api.patch<Thread>(`${V1}/threads/${id}`, p); setThread(th); upsertThread(th); return th } catch (e) { toast(errMsg(e), 'err'); load() }
  }
  const interrupt = useCallback(async () => {
    try { await api.post(`${V1}/threads/${id}/interrupt`); toast('Stopping…') } catch (e) { toast(errMsg(e), 'err') }
  }, [id, toast])
  const keys = useShortcuts()
  useEffect(() => {
    if (!isOwner || !canRun) return
    const h = (e: KeyboardEvent) => { if (actionFor(e, keys) === 'stop') { e.preventDefault(); interrupt() } }
    window.addEventListener('keydown', h)
    return () => window.removeEventListener('keydown', h)
  }, [isOwner, canRun, interrupt, keys])

  // what the server has: a send that errors may still have arrived (the
  // connection dropped, Pocket AI restarted, it failed after saving)
  const itemsRef = useRef(items)
  itemsRef.current = items
  const userCount = (text: string) => (itemsRef.current || []).filter(i => i.kind === 'user' && (i.text || '').trim() === text).length
  const send = async (text: string, uploadIds: string[], sendNow = false) => {
    const before = userCount(text)
    try {
      const r = await api.post<{ queued: boolean; thread: Thread }>(`${V1}/threads/${id}/messages`, { text, upload_ids: uploadIds, send_now: sendNow })
      if (r?.thread) { setThread(r.thread); upsertThread(r.thread) }
      atBottomRef.current = true
      setTimeout(() => toBottom(true), 50)
      return true
    } catch (e) {
      if (!(e instanceof ApiError) || e.status >= 500) {
        await new Promise(r => setTimeout(r, 2000))
        if (userCount(text) > before) return true
      }
      toast(errMsg(e), 'err'); return false
    }
  }
  // a fresh session with the chat history attached; Claude Code or Codex is picked in the copy's model menu
  const fork = async () => {
    try {
      const th = await api.post<Thread>(`${V1}/threads/${id}/fork`); upsertThread(th)
      if (parentTabs) { openInParent(th.id, th.title); toast('Forked — the copy opened in a new tab') } else { navigate(`/t/${th.id}`); toast('Forked — pick Claude Code or Codex in the model menu before you send') }
    } catch (e) { toast(errMsg(e), 'err') }
  }
  // slash commands Pocket AI answers itself instead of the agent
  const localCommand = (name: string, args = '') => {
    if (name in PANEL_COMMANDS && t && t.source !== 'ask' && t.source !== 'panel' && owner && canRun) {
      // a panel of models: its start sheet, with this conversation's folder
      const kind = PANEL_COMMANDS[name]
      const lastTurn = [...(items || [])].reverse().find(i => i.kind === 'turn')
      openPanelSheet({ kind: kind || undefined, fromThreadId: t.id, hostId: t.host_id, question: args,
        // what they judge is the last answer here (the plan, the idea); the box can be changed before the start
        material: !lastTurn ? undefined : kind === 'review' ? reviewMaterial(items || [], lastTurn.key)
          : kind === 'council' || kind === 'debate' || kind === 'refine' ? reviewMaterial(items || [], lastTurn.key, 'The latest answer in the conversation') : undefined })
      return true
    }
    if (name !== 'mcp') return false
    if (t?.source === 'ask') { toast('Pocket Ask chats keep the connectors they were set up with', 'err'); return true }
    if (t?.external) { toast('This conversation runs somewhere else — manage its MCP servers there', 'err'); return true }
    setMcpOpen(true)
    return true
  }
  // a new CLI process on the same session: MCP servers and connectors connect again (another account)
  const restartSession = async () => {
    try {
      const { when } = await api.post<{ when: string }>(`${V1}/threads/${id}/restart`)
      toast(when === 'after-turn' ? 'Restarts after this turn — connections refresh with your next message' : 'Session restarted — your next message reconnects MCP servers and connectors', 'ok')
    } catch (e) { toast(errMsg(e), 'err') }
  }
  // keepText: the message rewound to comes back to edit; false (rewind to a reply): an empty box
  const rewind = async (item: Item, keepText = true) => {
    if (rewinding) return
    setRewinding(true)
    try {
      const result = await api.post<{ thread: Thread; items: Item[]; draft: { text: string; uploads: Upload[] } }>(`${V1}/threads/${id}/rewind`, { key: item.key })
      if (result.thread.id !== id) throw new Error('Update the server to rewind within this conversation')
      setThread(result.thread)
      setItems(result.items)
      setEarlier(0)
      upsertThread(result.thread)
      if (keepText) composer.current?.restoreDraft(result.draft.text, result.draft.uploads)
      atBottomRef.current = true
      setAtBottom(true)
      setNewBelow(false)
      toast(keepText ? 'Rewound this chat — edit the message and send it' : 'Rewound this chat to that reply')
    } catch (e) { toast(errMsg(e), 'err') }
    finally { setRewinding(false) }
  }
  const remove = async () => {
    setConfirmDelete(false)
    try { await api.del(`${V1}/threads/${id}`); forgetTabInfo(id); dropThread(id); navigate(pathAfterDelete(id)); toast('Thread deleted') } catch (e) { toast(errMsg(e), 'err') }
  }
  const clearQueue = async () => {
    try { await api.del(`${V1}/threads/${id}/queue`); load() } catch (e) { toast(errMsg(e), 'err') }
  }

  if (missing) return (
    <div className="thread-page">
      <header className="thread-head">{onMenu && <button type="button" className="btn ghost icon-only" aria-label="Threads" onClick={onMenu}><Icon name="menu" size={19} /></button>}<span className="grow" /><AskButton /></header>
      <Empty title="This thread is gone" icon="message">It was deleted, or it belongs to someone else and isn’t shared with you. <button type="button" className="link-btn" onClick={() => navigate('/')}>Start a new one</button></Empty>
    </div>
  )
  if (!t) return <div className="thread-page"><Loading /></div>

  const p = providers.find(x => x.id === t.provider)
  // nobody has written yet (a fresh fork): it can still move to the other CLI
  const unstarted = t.source !== 'ask' && !t.external && !t.provider_session_id && !t.usage?.turns && !!items && !items.some(i => i.kind === 'user')
  const access = accessOf(t, user)
  const owner = access === 'owner'
  // side questions and Look up: the chat's owner, as /btw
  const sideOK = owner && t.source !== 'ask'
  const canSend = canRun && access !== 'view'
  const canVoice = canSend && !(t.external && !t.live && !t.reattached)
  const sharedOwner = t.shares?.length ? { id: t.owner_id, name: t.owner_name || 'Owner' } : undefined
  const running = t.status === 'running'
  const rewindDisabled = rewinding || running || t.status === 'waiting' || !!t.external || t.queued > 0 || t.pending > 0 || !!t.subagents?.length || !!t.background?.length
  const lastItem = visible[visible.length - 1]
  // the text the agent is writing right now gets a blinking cursor
  const streamingKey = running && (lastItem?.kind === 'assistant' || lastItem?.kind === 'thinking') ? lastItem.key : undefined
  const remoteControl = async (on: boolean) => {
    setRcBusy(true)
    try {
      if (on) toast('Connecting to claude.ai…')
      const th = await api.post<Thread>(`${V1}/threads/${id}/remote-control`, { on })
      setThread(th); upsertThread(th)
      toast(on ? 'Remote Control is on — open it in the Claude app' : 'Remote Control is off', 'ok')
    } catch (e) { toast(errMsg(e), 'err') } finally { setRcBusy(false) }
  }
  const issueRef = projectsRef(t)
  const issueChanged = () => { setRefRev(n => n + 1); reloadProjectsLink() }
  const detach = async () => {
    try {
      await api.del(`${V1}/threads/${id}/attach`)
      issueChanged()
      toast(`Detached from ${refKey(issueRef)}`)
    } catch (e) { toast(errMsg(e), 'err') }
  }
  const menu: MenuItem[] = !owner ? [
    ...(canVoice ? [{ label: 'Voice conversation', icon: 'waveform' as const, onSelect: () => setVoiceOpen(true) }] : []),
    { label: 'Export as Markdown', icon: 'download', onSelect: () => download(`${V1}/threads/${id}/export.md`) },
  ] : [
    ...(canVoice ? [{ label: 'Voice conversation', icon: 'waveform' as const, onSelect: () => setVoiceOpen(true) }] : []),
    { label: t.shares?.length ? 'Sharing…' : 'Share…', icon: 'users', onSelect: () => setSharing(true) }, 'sep',
    { label: 'Run something later…', icon: 'clock', disabled: t.source === 'ask' || !canRun, hint: 'A one-time or repeating schedule', onSelect: () => setScheduling(true) },
    { label: 'Save as workflow', icon: 'zap', onSelect: () => navigate('/workflows', { state: { name: t.title, prompt: t.last_prompt || '' } }) },
    { label: t.no_memory ? 'Enable saved memory' : 'Don’t use memory in this conversation', icon: 'bookmark', onSelect: () => patch({ no_memory: !t.no_memory }) },
    ...(document.querySelector('pocket-ask-launcher') ? [{ label: 'Ask about an item…', icon: 'sparkles' as const, onSelect: () => window.dispatchEvent(new Event('pocket-ask-pick')) }] : []),
    { label: t.pinned ? 'Remove from favorites' : 'Add to favorites', icon: 'star', onSelect: async () => { const th = await patch({ pinned: !t.pinned }); if (th) toast(th.pinned ? 'Added to favorites' : 'Removed from favorites') } },
    ...(t.notebook ? [{ label: 'New chat in this notebook', icon: 'book' as const, onSelect: () => navigate(`/notebooks/${t.notebook}`) }] : []),
    { label: 'Rename', icon: 'edit', onSelect: () => { setTitleDraft(t.title || threadTitle(t)); setEditingTitle(true) } },
    { label: 'Regenerate title', icon: 'sparkles', onSelect: async () => { const th = await retitleThread(id, toast); if (th) { setThread(th); upsertThread(th) } } },
    { label: 'Move to another folder…', icon: 'folder', disabled: t.source === 'ask' || !canRun || running, onSelect: () => setMoving(true) },
    ...(projectsLink?.configured && t.source !== 'ask' ? issueRef ? [
      { label: 'Move to another issue…', icon: 'link' as const, disabled: !projectsLink.on, onSelect: () => setAttaching(true) },
      { label: `Detach from ${refKey(issueRef)}`, icon: 'x' as const, disabled: !projectsLink.on, onSelect: detach },
    ] : [
      { label: 'Attach to issue…', icon: 'link' as const, disabled: !projectsLink.on, hint: projectsLink.on ? undefined : 'Turn on Pocket AI → Pocket Projects in Pocket Core', onSelect: () => setAttaching(true) },
    ] : []),
    ...(t.provider === 'claude' && t.source !== 'ask' && canRun ? [{ label: t.remote_control ? 'Turn off Remote Control' : 'Turn on Remote Control', icon: 'smartphone' as const, onSelect: () => remoteControl(!t.remote_control) }] : []),
    { label: 'MCP servers…', icon: 'server', disabled: t.source === 'ask' || !canRun || !!t.external, hint: '/mcp', onSelect: () => setMcpOpen(true) },
    { label: 'Restart session', icon: 'repeat', disabled: t.source === 'ask' || !canRun || !!t.external, hint: 'Reconnects MCP & connectors', onSelect: restartSession },
    { label: 'Fork into a new thread', icon: 'fork', disabled: t.source === 'ask' || !t.provider_session_id || !canRun, hint: 'Claude Code or Codex', onSelect: fork },
    { label: 'Export as Markdown', icon: 'download', onSelect: () => download(`${V1}/threads/${id}/export.md`) },
    'sep',
    { label: t.archived ? 'Move out of archive' : 'Archive', icon: 'archive', onSelect: async () => {
      const want = !t.archived
      if (want) archivingRef.current = true
      const th = await patch({ archived: want })
      if (th?.archived) {
        forgetTabInfo(id)
        dropThread(id)
        if (!embedded && tabBarOn() && (window.location.pathname === `/t/${id}` || window.location.pathname.startsWith(`/t/${id}/`))) navigate(pathAfterDelete(id))
        toast('Archived')
      }
      else { archivingRef.current = false; if (th) toast('Moved out of archive') }
    } },
    settings?.delete_no_confirm
      ? { label: 'Delete', icon: 'trash', danger: true, onSelect: remove }
      : { label: 'Delete…', icon: 'trash', danger: true, onSelect: () => setConfirmDelete(true) },
  ]
  palette.current = { title: threadTitle(t), items: menu }

  const page = (
    <div className="thread-page">
      <header className="thread-head">
        {onMenu && <button type="button" className="btn ghost icon-only menu-btn" aria-label="Threads" onClick={onMenu}><Icon name="menu" size={19} />{otherRunning > 0 && <span className="menu-run-dot" />}</button>}
        <div className="grow thread-head-main" onContextMenu={e => { if (!editingTitle) ctx.open(e, menu) }}>
          {editingTitle ? (
            <form onSubmit={e => { e.preventDefault(); setEditingTitle(false); if (titleDraft.trim() !== t.title) patch({ title: titleDraft.trim() }) }}>
              <input className="title-input" autoFocus value={titleDraft} onChange={e => setTitleDraft(e.target.value)} onBlur={() => { setEditingTitle(false); if (titleDraft.trim() && titleDraft.trim() !== t.title) patch({ title: titleDraft.trim() }) }}
                onKeyDown={e => { if (e.key === 'Escape') setEditingTitle(false) }} aria-label="Thread title" />
            </form>
          ) : (
            <h1 className="thread-title ellipsis" onClick={() => { if (!owner) return; setTitleDraft(t.title || threadTitle(t)); setEditingTitle(true) }} title={owner ? 'Click to rename' : undefined}>
              {owner ? <button type="button" className={`fav-toggle ${t.pinned ? 'on' : ''}`} aria-pressed={!!t.pinned}
                aria-label={t.pinned ? 'Remove from favorites' : 'Add to favorites'} title={t.pinned ? 'Favorite — click to remove' : 'Add to favorites'}
                onClick={async e => { e.stopPropagation(); const th = await patch({ pinned: !t.pinned }); if (th) toast(th.pinned ? 'Added to favorites' : 'Removed from favorites') }}>
                <Icon name="star" size={15} fill={!!t.pinned} /></button>
              : t.pinned && <Icon name="star" size={13} fill className="fav-star" />}{threadTitle(t)}
            </h1>
          )}
          <div className="thread-sub">
            {t.archived && <span className="archived-chip" title="Archived conversation"><Icon name="archive" size={11} />Archived</span>}
            <PrivacyBadge thread={t} access={access} onShare={owner ? () => setSharing(true) : undefined} />
            <ProviderBadge provider={t.provider} size="xs" />
            <ThreadRefChip threadId={t.id} source={t.source} owner={owner} attached={!!issueRef} rev={refRev} />
            {(() => {
              const prNum = (u: string) => { const m = /\/pulls?\/(\d+)(?:[/?#]|$)/.exec(u); return m ? Number(m[1]) : 0 }
              const prMap = new Map<string, ProjectsPR>()
              const issue = issueRef ? projectsLink?.issues?.[issueRef] : undefined
              for (const pr of issue?.prs || []) if (pr.url) prMap.set(pr.url, { ...pr, number: pr.number || prNum(pr.url) })
              const wtPR = t.worktree_id ? worktrees.find(w => w.id === t.worktree_id)?.pr_url : ''
              if (wtPR && !prMap.has(wtPR)) prMap.set(wtPR, { number: prNum(wtPR), url: wtPR })
              for (const u of threadPRs) if (u && !prMap.has(u)) prMap.set(u, { number: prNum(u), url: u })
              const prs = [...prMap.values()]
              const prLabel = (pr: ProjectsPR) => pr.number ? `PR #${pr.number}` : 'Pull request'
              if (prs.length > 1) {
                // several pull requests: one chip that lists them, so the header stays one row on a phone
                const states = prs.map(p => p.state || '')
                const groupState = (['open', 'draft', 'merged', 'closed'] as const).find(s => states.includes(s)) || ''
                return (
                  <MenuButton className={`proj-pr-chip proj-pr-group ${groupState}`} label={`${prs.length} pull requests`} width={260}
                    items={() => [{ heading: `${prs.length} pull requests` } as MenuItem, ...prs.map(pr => ({
                      label: <span className="proj-pr-item"><span className="tnum">{prLabel(pr)}</span>{pr.title && <span className="ellipsis muted">{pr.title}</span>}</span>,
                      icon: 'merge', hint: pr.state || undefined,
                      onSelect: () => { window.open(pr.url, '_blank', 'noopener') },
                    }))]}>
                    <Icon name="merge" size={11} />
                    <span className="tnum">{prs.length} PRs</span>
                    <Icon name="chevron-down" size={10} />
                  </MenuButton>
                )
              }
              return prs.map(pr => (
                <a key={pr.url} className={`proj-pr-chip ${pr.state || ''}`} href={pr.url} target="_blank" rel="noreferrer"
                  title={[prLabel(pr), pr.title, pr.state].filter(Boolean).join(' · ')}>
                  <Icon name="merge" size={11} />
                  <span className="tnum">{pr.number ? `PR #${pr.number}` : 'PR'}</span>
                  <Icon name="external" size={10} />
                </a>
              ))
            })()}
            <ParentChip t={t} />
            {owner && <PanelParentChip t={t} />}
            {owner && <PhaseChip t={t} />}
            {t.source === 'quick-chat' && <span className="quick-chat-chip" title="Started from Quick Chat in Pocket Launcher"><Icon name="sparkles" size={12} />Quick Chat</span>}
            {owner && !!t.worktree_id && <WorktreeChip id={t.worktree_id} threadId={t.id} onAsk={canRun ? text => { void send(text, []) } : undefined} />}
            {owner && t.remote_control && <RemoteChip rc={t.remote_control} />}
            {hostName && <span className="host-chip" title={`Runs on ${hostName} over ssh`}><Icon name="server" size={12} />{hostName}</span>}
            {t.source === 'ask' ? <span className="ask-chip" title="Works on your Pocket apps; each change waits for your approval"><Icon name="sparkles" size={12} />Ask my apps
              {askSource(t.source_ref) && <a className="ask-source" href={t.source_ref} target="_blank" rel="noopener noreferrer" title="Open the item this chat started from">Source ↗</a>}</span>
              : owner && t.notebook ? <button type="button" className="host-chip nb-chip" title="Open in the notebook: sources and this chat side by side" onClick={() => navigate(`/notebooks/${t.notebook}?chat=${t.id}`)}><Icon name="book" size={12} />Notebook</button>
              : <span className="ellipsis mono" title={t.cwd}>{shortPath(t.cwd)}</span>}
            {owner && canRun && t.source !== 'ask' && t.cwd && !t.worktree_id && !t.notebook && <BranchButton cwd={t.cwd} host={t.host_id} className="btn ghost" refreshKey={`${id}:${t.status}`}
              lockedReason={running || t.status === 'waiting' || t.external || t.subagents?.length || t.background?.length ? 'The agent is working in this folder — switch once it is done.' : undefined} />}
            {t.usage?.cost_usd > 0 && <span className="tnum" title="Cost so far">{fmtCost(t.usage.cost_usd)}</span>}
            <ContextMeter used={t.usage?.context_tokens || 0} window={t.usage?.context_window || 0} />
          </div>
        </div>
        <div className="thread-head-actions">
          {canVoice && <button type="button" className="btn ghost icon-only" aria-label="Voice conversation" title="Voice conversation" onClick={() => setVoiceOpen(true)}><Icon name="waveform" size={17} /></button>}
          {owner && !!t.notebook && !embedded && <button type="button" className={`btn ghost sm nb-toggle ${nbPane ? 'on' : ''}`} aria-pressed={nbPane} title={nbPane ? 'Hide the sources' : 'Show the notebook’s sources next to the chat'} onClick={() => showNbPane(!nbPane)}><Icon name="book" size={15} /><span className="nb-toggle-label">Sources</span></button>}
          {!embedded && <AskButton />}
          <MenuButton items={menu} label="Thread menu" align="right"><Icon name="more" size={17} /></MenuButton>
        </div>
      </header>

      {t.archived && (
        <div className="archived-banner" role="status">
          <Icon name="archive" size={14} />
          <span className="archived-banner-text">
            <strong>Archived</strong> — {owner && canRun ? 'sending a message moves it back to your active threads.' : 'read-only archived conversation.'}
          </span>
          {owner && (
            <button type="button" className="btn sm" onClick={async () => { const th = await patch({ archived: false }); if (th && !th.archived) toast('Moved out of archive') }}>
              Move out of archive
            </button>
          )}
        </div>
      )}

      <div className="thread-scroll" ref={scroller} onScroll={onScroll} onWheel={onWheel} onTouchStart={onTouchStart} onTouchMove={onTouchMove} onTouchEnd={onTouchEnd} onTouchCancel={onTouchEnd} onKeyDown={onKeyDown}>
        <div className="thread-inner">
          {items === null ? <Loading /> : (
            <>
              {items.length === 0 && <div className="muted center small" style={{ padding: 30 }}>Nothing here yet.</div>}
              {earlier > 0 && <div className="center" style={{ padding: '6px 0 12px' }}><button type="button" className="btn ghost sm" onClick={loadEarlier} disabled={loadingEarlier}>{loadingEarlier ? 'Loading…' : 'Load earlier messages'}</button></div>}
              {paused && <div className="notice warn"><Icon name="alert" size={14} /><span>{paused} You can still read and chat here; its Pocket Projects tools are off.</span></div>}
              {t.source === 'rewind' && <div className="notice info"><Icon name="undo" size={14} /><span>Continued from an earlier message. <button type="button" className="link-btn" onClick={() => navigate(`/t/${t.source_ref}`)}>Open original conversation</button>. Files and app changes already made are unchanged.</span></div>}
              {t.source === 'import' && items.length > 0 && <div className="notice info"><Icon name="history" size={14} /><span>Imported from the server’s {providerName(t.provider)} history — sending a message continues that session.</span></div>}
              <FileLinkContext.Provider value={filePlace}>
              <Timeline key={id} threadId={id} claudeLog={t.provider === 'claude'} items={visible} onResend={canSend ? resend : undefined} onDropUnsent={canSend ? dropUnsent : undefined} showThinking={!!settings?.show_thinking} streamingKey={streamingKey}
                onFork={owner && t.source !== 'ask' && t.provider_session_id && canRun ? forkNewTab : undefined}
                onLookup={sideOK ? text => side.showTerms(lookupTerms(text)) : undefined}
                panelFrom={owner && canRun && t.source !== 'ask' && t.source !== 'panel' ? { threadId: t.id, name: threadTitle(t), material: key => reviewMaterial(items || [], key, 'The answer in the conversation') } : undefined}
                onEdit={owner && canRun ? item => setRewindTarget({ item, keepText: true }) : undefined}
                onRewind={owner && canRun ? (item, keepText = true) => setRewindTarget({ item, keepText }) : undefined} rewindDisabled={rewindDisabled}
                owner={sharedOwner} onMoveFolder={owner && canRun ? () => setMoving(true) : undefined} />
              </FileLinkContext.Provider>
              {owner && <ThreadEvidence id={id} revision={visible.filter(i => i.kind === 'turn').length} />}
              {t.status === 'error' && t.error && !(lastItem?.kind === 'notice' && lastItem.text === t.error) && !(lastItem?.kind === 'turn' && lastItem.turn?.error === t.error) && <div className="notice error"><Icon name="alert" size={14} /><span>{t.error}</span></div>}
            </>
          )}
        </div>
      </div>

      {sideOK && <SelectionExplain scope={scroller} onExplain={(q, label) => { void side.ask(q, label) }} />}
      <div className="thread-bottom">
        {newBelow && !atBottom && <button type="button" className="new-below" onClick={() => { toBottom(true); setNewBelow(false) }}><Icon name="arrow-down" size={13} />New messages</button>}
        <div className="thread-bottom-inner">
          {(running || t.status === 'waiting' || !!t.subagents?.length || !!t.background?.length) && items ? <RunBar t={t} items={items} reconnecting={streamDown} owner={owner} canFork={owner && canRun && t.source !== 'ask'} />
            : <div className="sub-dock">{t.provider === 'claude' && t.provider_session_id && <SubagentsChip t={t} />}<AgentsChip t={t} />{owner && <PanelsChip t={t} />}<HeartbeatsChip t={t} rev={hbRev} owner={owner} /></div>}
          <SideQuestions list={side.list} onDismiss={side.dismiss} onRetry={q => { void side.ask(q.question, q.label) }}
            terms={side.terms} onAsk={(q, label) => { void side.ask(q, label) }} onCloseTerms={side.closeTerms} />
          <QueueStrip threadId={id} queued={queuedItems} agent={shortProviderName(t.provider)} provider={t.provider} canManage={canSend} onClearAll={canSend ? clearQueue : undefined} onEdit={canSend ? async it => {
            const draft = await api.post<{ text: string; uploads: Upload[] }>(`${V1}/threads/${id}/queue/${encodeURIComponent(it.key)}/edit`)
            composer.current?.restoreDraft(draft.text, draft.uploads)
            setItems(list => list?.filter(x => x.key !== it.key) ?? null)
            void load()
          } : undefined} currentUserId={user?.id} ownerId={t.owner_id} />
          {pending.length > 0 && !canSend && access === 'view' && <div className="muted xsmall center">The agent is waiting for an answer from {t.owner_name || 'the owner'}.</div>}
          {othersPending.length > 0 && <div className="muted xsmall center">Waiting for {othersPending[0].request?.for || 'someone'} to approve a change to their apps.</div>}
          {pending.length > 0 && canSend && (
            <div className="req-dock">
              {pending.length > 1 && pending.every(p => p.request?.id.startsWith('ask-')) ? <BatchReview threadId={id} requests={pending.map(p => p.request!)} onDone={load} /> : <>
                <RequestCard key={pending[0].key} threadId={id} req={pending[0].request!} onDone={() => setItems(list => list && list.map(x => x.key === pending[0].key && x.request ? { ...x, request: { ...x.request, status: 'answered' } } : x))} />
                {pending.length > 1 && <div className="muted xsmall center">{pending.length - 1} more waiting after this one</div>}
              </>}

            </div>
          )}
          {access === 'view' ? (
            <div className="callout info"><Icon name="eye" size={15} /><span>{t.owner_name || 'Someone'} shared this chat with you to read. Only they send messages in it.</span></div>
          ) : canRun ? (
            <><Composer key={id} ref={composer} draftKey={id} autoFocus onSend={(text, up, now) => send(aboutOn ? withReading(readingNow, text) : text, up, now)} onCommand={localCommand} onSide={owner && t.source !== 'ask' ? q => { void side.ask(q) } : undefined} skills={t.source === 'ask' ? undefined : { provider: t.provider, cwd: t.cwd, account_id: t.account_id, host_id: t.host_id, host_home: t.host_home }} running={running} onStop={t.external && !t.live && !t.reattached ? undefined : interrupt} disabled={!!t.external && !t.live && !t.reattached}
              placeholder={t.external && !t.live && !t.reattached ? 'It is running in another app right now — you can reply here once it has finished' : running ? 'Add a message — it is sent when the agent is done…' : pending.length ? 'Or type an answer…' : t.archived ? `Reply to ${providerName(t.provider)} (moves out of archive)…` : `Reply to ${providerName(t.provider)}…`}
              footer={<>
                {t.source === 'ask' && owner && <span className="thread-pickers"><AgentPicker compact ask showProvider={false} value={{ provider: t.provider || 'claude', model: t.model, effort: t.effort, mode: t.mode, account_id: t.account_id || 0 }}
                  onChange={ch => patch(ch as Partial<Thread>)} /></span>}
                {owner && p && t.source !== 'ask' && <span className="thread-pickers"><AgentPicker compact switchProvider={unstarted} host={t.host_id || 0} value={{ provider: t.provider, model: t.model, effort: t.effort, mode: t.mode, speed: t.speed || '', account_id: t.account_id || 0, host_home: t.host_home || '' }}
                  onChange={ch => patch(ch as Partial<Thread>)} remote={canRun ? { on: !!t.remote_control, busy: rcBusy, state: t.remote_control?.state, onToggle: () => remoteControl(!t.remote_control) } : undefined} /></span>}
                {owner && <CacheChip t={t} onTap={text => { if (isTouch()) toast(text) }} />}
              </>} /></>
          ) : (
            <div className="callout info"><Icon name="lock" size={15} /><span>An admin has to allow you to run agents before you can reply.</span></div>
          )}
        </div>
      </div>

      {voiceOpen && canVoice && <VoiceMode thread={t} items={items || []} pending={pending} onSend={(text, sendNow) => send(aboutOn ? withReading(readingNow, text) : text, [], sendNow)} onInterrupt={interrupt} onRequestDone={key => setItems(list => list && list.map(x => x.key === key && x.request ? { ...x, request: { ...x.request, status: 'answered' } } : x))} onClose={() => setVoiceOpen(false)} />}
      {scheduling && <ScheduleDialog draft={draftFromThread(t)} onClose={() => setScheduling(false)} onSaved={() => setScheduling(false)} />}
      {mcpOpen && <McpDialog threadId={id} onClose={() => setMcpOpen(false)} onRestart={restartSession} />}
      {moving && <FolderPicker value={t.cwd} host={t.host_id || 0} onClose={() => setMoving(false)} onPick={async cwd => {
        try { const th = await api.post<Thread>(`${V1}/threads/${id}/folder`, { cwd }); setThread(th); upsertThread(th); toast(`Moved to ${shortPath(th.cwd)}`) } catch (e) { toast(errMsg(e), 'err') }
      }} />}
      {attaching && <AttachIssueDialog threadId={t.id} current={issueRef || undefined} onClose={() => setAttaching(false)} onAttached={issueChanged} />}
      {sharing && <ShareDialog thread={t} onClose={() => setSharing(false)} onSaved={th => { setThread(th); upsertThread(th) }} />}
      {ctx.menu}
      {rewindTarget && <Confirm title="Rewind this chat?" message={(rewindTarget.keepText ? 'Removes this message and everything after it from this chat, and restores it in the composer.' : 'Removes all messages after this reply from this chat.') + ' This cannot be undone. Files and app changes already made remain in place.'} confirmLabel="Rewind" onCancel={() => setRewindTarget(null)} onConfirm={() => { const target = rewindTarget; setRewindTarget(null); void rewind(target.item, target.keepText) }} />}
      {confirmDelete && <Confirm title="Delete this thread?" message="The conversation disappears from Pocket AI. The CLI’s own session file on the server stays." onCancel={() => setConfirmDelete(false)} onConfirm={remove} />}
    </div>
  )
  if (!owner || !t.notebook || embedded) return page
  return (
    <div className={`nb-split ${nbPane ? 'open' : ''}`}>
      {page}
      {nbPane && <NotebookPane id={t.notebook} threadId={t.id} onClose={() => showNbPane(false)} onReading={setPaneReading} />}
    </div>
  )
}

/** The page an Ask chat was started from, when that is another app: a chat
 * started on Pocket AI's own home screen has no item to go back to. */
function askSource(ref?: string) {
  try { return !!ref && new URL(ref).origin !== location.origin } catch { return false }
}

const rcLabel = { starting: 'Connecting…', ready: 'Remote Control', connected: 'Remote Control', reconnecting: 'Reconnecting…', error: 'Remote Control failed' } as const

// Claude Remote Control is on: the link opens this session in claude.ai/code
// (the Claude app takes it over on a phone).
function RemoteChip({ rc }: { rc: NonNullable<Thread['remote_control']> }) {
  const title = rc.state === 'error' ? rc.error || 'Remote Control failed' : 'Open this conversation in claude.ai/code or the Claude app'
  const body = <><Icon name="smartphone" size={12} />{rcLabel[rc.state] ?? 'Remote Control'}{rc.state === 'connected' && <span className="rc-dot" />}</>
  return rc.url && rc.state !== 'error'
    ? <a className={`host-chip rc-chip rc-${rc.state}`} href={rc.url} target="_blank" rel="noopener noreferrer" title={title}>{body}</a>
    : <span className={`host-chip rc-chip rc-${rc.state}`} title={title}>{body}</span>
}
