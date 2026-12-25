// "Running now": every prompt an agent is working on — in Pocket AI, Pocket
// Projects, Paseo, a terminal or any other app — with how long it has been
// going. The sidebar copy also lists threads whose turn is over but whose
// background work (shell commands, monitors, sub-agents) still runs.
import { useEffect, useMemo, useState } from 'react'
import { useNavigate } from 'react-router-dom'
import { api, V1 } from '../lib/api'
import { useApp } from '../lib/app-context'
import { baseName, threadTitle } from '../lib/format'
import { projectsRef, refHost, refKey, useProjectsLink } from '../lib/projects'
import type { RunningItem, Thread } from '../lib/types'
import { ProviderBadge } from './bits'
import { Icon } from './icons'
import { errMsg, useToast } from './ui'
import { PrivacyChip } from './ShareDialog'
import { BgMark, backgroundLabel, backgroundSince, backgroundTitle, backgroundWord, hasBackground, isQuiet } from './Background'

/** Four dots taking turns — the "working" mark used everywhere. */
export function RunDots({ waiting = false, size = 14 }: { waiting?: boolean; size?: number }) {
  return (
    <span className={`run-dots ${waiting ? 'waiting' : ''}`} style={{ width: size, height: size }} aria-hidden="true">
      <span /><span /><span /><span />
    </span>
  )
}

/** Re-renders every `ms` so elapsed times tick. */
export function useNow(ms = 1000) {
  const [now, setNow] = useState(Date.now())
  useEffect(() => { const t = setInterval(() => setNow(Date.now()), ms); return () => clearInterval(t) }, [ms])
  return now
}

/** 45s · 2m 40s · 1h 12m */
export function elapsed(fromIso: string | undefined, now: number) {
  if (!fromIso) return ''
  const s = Math.max(0, Math.floor((now - new Date(fromIso).getTime()) / 1000))
  if (s < 60) return `${s}s`
  const m = Math.floor(s / 60)
  if (m < 60) return `${m}m ${String(s % 60).padStart(2, '0')}s`
  return `${Math.floor(m / 60)}h ${String(m % 60).padStart(2, '0')}m`
}

export const ORIGIN: Record<string, string> = { 'pocket-ai': 'Pocket AI', paseo: 'Paseo', terminal: 'Terminal', app: 'Another app' }

export function useOpenRunning() {
  const navigate = useNavigate()
  const { upsertThread } = useApp()
  const { toast } = useToast()
  return async (r: RunningItem) => {
    if (r.thread_id) { navigate(`/t/${r.thread_id}`); return }
    try {
      const t = await api.post<Thread>(`${V1}/history/import`, { provider: r.provider, session_id: r.session_id })
      upsertThread(t)
      navigate(`/t/${t.id}`)
    } catch (e) { toast(errMsg(e), 'err') }
  }
}

export interface RunningEntry extends RunningItem {
  projRef: string
  /** its turn is open, but it has answered and only waits for its own commands */
  quiet?: boolean
}

export interface BackgroundEntry {
  thread: Thread
  projRef: string
}

/** Live running prompts + background-work threads, with Pocket Projects refs resolved. */
export function useRunningEntries(includeBackground = true) {
  const { running: raw, threads } = useApp()
  const proj = useProjectsLink()
  // a quiet turn (answered, waiting for its own commands) is listed with the
  // background work where that is shown, and calm among the prompts where not
  const running = useMemo<RunningEntry[]>(() => raw.map(r => {
    const t = r.thread_id ? threads?.find(x => x.id === r.thread_id) : undefined
    const projRef = r.projects_ref || projectsRef(t)
    return { ...(t?.title ? { ...r, title: t.title } : r), projRef, quiet: isQuiet(t) }
  }).filter(r => !(includeBackground && r.quiet)), [includeBackground, raw, threads, proj?.threads])
  const bg = useMemo<BackgroundEntry[]>(() => includeBackground ? (threads || [])
    .filter(t => !t.archived && hasBackground(t) && (isQuiet(t) || (t.status !== 'running' && t.status !== 'waiting' && !t.pending
      && !raw.some(r => r.thread_id === t.id || (!!t.provider_session_id && r.session_id === t.provider_session_id)))))
    .map(thread => ({ thread, projRef: projectsRef(thread) })) : [], [includeBackground, threads, raw, proj?.threads])
  return { running, bg }
}

export function ProjectsBadge({ refKeyStr, compact = false, title }: { refKeyStr: string; compact?: boolean; title?: string }) {
  const key = refKey(refKeyStr)
  const host = refHost(refKeyStr)
  return (
    <span className={`proj-chip ${compact ? 'xs' : ''}`} title={title || `Pocket Projects${key ? ` · ${key}` : ''}${host ? ` (${host})` : ''}`}>
      <Icon name="layers" size={compact ? 10 : 11} />
      <span>Projects{key ? ` · ${key}` : ''}</span>
    </span>
  )
}

export function RunningList({ compact = false, onOpened }: { compact?: boolean; onOpened?: () => void }) {
  const { running, bg } = useRunningEntries(compact)
  const now = useNow(1000)
  const open = useOpenRunning()
  const navigate = useNavigate()
  if (!running.length && !bg.length) return null
  const projCount = running.filter(r => r.projRef).length + bg.filter(b => b.projRef).length
  if (compact) {
    return (
      <div className="run-side">
        <div className="sb-h">
          <span>Running now</span>
          <span className="run-h-counts">
            {projCount > 0 && <span className="run-proj-count tnum" title={`${projCount} from Pocket Projects`}><Icon name="layers" size={10} />{projCount}</span>}
            <span className="run-count tnum">{running.length + bg.length}</span>
          </span>
        </div>
        {running.map(r => (
          <button key={r.provider + r.session_id + r.thread_id} type="button" className={`th-row run-row ${r.projRef ? 'is-projects' : ''}`} onClick={() => { open(r); onOpened?.() }} title={r.projRef ? `Pocket Projects ${refKey(r.projRef)} — ${r.prompt || r.title}` : r.prompt}>
            <RunDots waiting={r.status === 'waiting'} size={12} />
            <span className="th-main">
              <span className="th-title ellipsis">{r.title || r.prompt || 'Session'}</span>
              <span className="th-meta">
                {r.projRef && <ProjectsBadge refKeyStr={r.projRef} compact />}
                <PrivacyChip sharedWith={r.shared_with} iconOnly />
                <span className="ellipsis">{!r.projRef && `${ORIGIN[r.origin] || r.origin} · `}{baseName(r.cwd)}{!!r.subagents && ` · ${r.subagents} sub-agent${r.subagents === 1 ? '' : 's'}`}</span>
              </span>
            </span>
            <span className="run-time tnum">{elapsed(r.prompt_at, now)}</span>
          </button>
        ))}
        {bg.map(({ thread: t, projRef }) => (
          <button key={t.id} type="button" className={`th-row run-row is-background ${projRef ? 'is-projects' : ''}`} onClick={() => { navigate(`/t/${t.id}`); onOpened?.() }} title={backgroundTitle(t)}>
            <BgMark size={12} />
            <span className="th-main">
              <span className="th-title ellipsis">{threadTitle(t)}</span>
              <span className="th-meta">
                {projRef && <ProjectsBadge refKeyStr={projRef} compact />}
                <PrivacyChip sharedWith={t.shares?.map(s => s.name)} iconOnly />
                <span className="ellipsis"><span className="bg-word">{backgroundWord(t)}</span> · {backgroundLabel(t)}</span>
              </span>
            </span>
            <span className="run-time tnum">{elapsed(backgroundSince(t) || t.activity_at, now)}</span>
          </button>
        ))}
      </div>
    )
  }
  return (
    <section className="home-sec run-sec">
      <div className="home-sec-h"><h2><RunDots size={11} /> Running now</h2><span className="muted small">{running.length === 1 ? '1 prompt' : `${running.length} prompts`}</span></div>
      <div className="run-cards">
        {running.map((r, i) => (
          <button key={r.provider + r.session_id + r.thread_id} type="button" className={`run-card ${r.status} ${r.projRef ? 'is-projects' : ''}`} style={{ animationDelay: `${Math.min(i, 8) * 45}ms` }} onClick={() => open(r)}>
            <span className="run-card-top">
              {r.quiet ? <BgMark size={14} /> : <RunDots waiting={r.status === 'waiting'} />}
              <ProviderBadge provider={r.provider} size="xs" />
              {r.projRef ? <ProjectsBadge refKeyStr={r.projRef} /> : <span className={`origin-chip o-${r.origin}`}>{ORIGIN[r.origin] || r.origin}</span>}
              <PrivacyChip sharedWith={r.shared_with} />
              <span className="grow" />
              <span className="run-time tnum"><Icon name="clock" size={11} />{elapsed(r.prompt_at, now)}</span>
            </span>
            <span className="run-title">{r.title || 'Session'}</span>
            {r.prompt && r.prompt !== r.title && <span className="run-prompt">“{r.prompt}”</span>}
            <span className="run-foot muted xsmall"><Icon name="folder" size={11} />{baseName(r.cwd) || '~'}{r.status === 'waiting' && <b className="warn-text"> · needs you</b>}{r.quiet && <span className="bg-word"> · waiting for its commands</span>}{!!r.subagents && <span> · {r.subagents} sub-agent{r.subagents === 1 ? '' : 's'} working</span>}{!r.thread_id && <span> · tap to follow live</span>}</span>
          </button>
        ))}
      </div>
    </section>
  )
}
