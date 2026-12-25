// The bar under a working thread: who is working, for how long, sub-agents
// on the go, and a fork button that opens the fork in
// a new tab. Once the turn is over and only background work is left (or the
// turn is quiet: answered, waiting for its own commands), it switches to the
// calmer background look.
import { useNavigate } from 'react-router-dom'
import { api, V1 } from '../lib/api'
import { BgMark, backgroundLabel, backgroundSince, backgroundTitle, backgroundWord, isQuiet } from './Background'
import { useApp } from '../lib/app-context'
import { installedApp, openInParent, parentTabs } from '../lib/embed'
import type { Item, Thread } from '../lib/types'
import { Icon } from './icons'
import { RunDots, elapsed, useNow } from './RunningList'
import { SubagentsChip } from './Subagents'
import { AgentsChip, HeartbeatsChip } from './AgentChildren'
import { errMsg, useToast } from './ui'

// Fork the thread and open the copy in a new tab. window.open has to happen
// in the click, before the request, or Safari blocks it.
export function useForkNewTab(threadId: string) {
  const { upsertThread } = useApp()
  const { toast } = useToast()
  const navigate = useNavigate()
  // after = a turn footer's key: fork as the conversation was right after it.
  return async (after?: string) => {
    // in a panel with tabs (Pocket Projects), the fork opens in a tab there;
    // in the installed app, in the app's own tab bar
    const inApp = !parentTabs && installedApp()
    const w = parentTabs || inApp ? null : window.open('about:blank', '_blank')
    try {
      const n = await api.post<Thread>(`${V1}/threads/${threadId}/fork`, after ? { after } : undefined)
      upsertThread(n)
      if (parentTabs) { openInParent(n.id, n.title); toast('Forked — the copy opened in a new tab') }
      else if (inApp) { navigate(`/t/${n.id}`); toast('Forked — the copy opened in a new tab') }
      else if (w) w.location.href = `/t/${n.id}`
      else window.location.href = `/t/${n.id}`
    } catch (e) { w?.close(); toast(errMsg(e), 'err') }
  }
}

const WHERE: Record<string, string> = { paseo: 'in Paseo', terminal: 'in a terminal', app: 'in another app' }

// One row whose height never changes: what is working, the sub-agents (a chip
// whose list floats above the bar, so opening it or agents coming and going
// does not move the conversation), fork, run time.
export function RunBar({ t, items, reconnecting, owner = true, canFork = true }: { t: Thread; items: Item[]; reconnecting?: boolean; owner?: boolean; canFork?: boolean }) {
  const { running } = useApp()
  const fork = useForkNewTab(t.id)
  const now = useNow(1000)
  const tools = items.filter(it => it.kind === 'tool' && it.tool?.status === 'running' && it.tool.kind !== 'task')
  const waiting = t.status === 'waiting' || t.pending > 0
  // calm: the turn is over, or it is open but the agent only waits for its own commands
  const turnOver = (t.status !== 'running' && !waiting) || isQuiet(t)
  const since = turnOver ? backgroundSince(t) || t.activity_at : t.prompt_at || t.activity_at
  const origin = running.find(r => r.session_id === t.provider_session_id)?.origin || ''
  const what = waiting ? (owner ? 'Waiting for you' : `Waiting for ${t.owner_name || 'the owner'}`) : reconnecting || t.reconnecting ? 'Working · reconnecting…' : t.reattached ? 'Working · reconnected after the restart' : t.external ? `Working ${WHERE[origin] || 'elsewhere'}` : 'Working…'
  const tasks = t.background?.length || 0

  return (
    <div className={`run-bar ${turnOver ? 'bg' : ''}`}>
      <div className="run-bar-row">
        {turnOver ? <>
          <BgMark size={14} />
          <span className="run-bar-what ellipsis" title={backgroundTitle(t)}><span className="bg-word">{backgroundWord(t)}</span>{tasks < 2 && <> · {backgroundLabel(t)}</>}</span>
        </> : <>
          <RunDots waiting={waiting} size={14} />
          <span className="run-bar-what ellipsis" title={!waiting ? tools[0]?.tool?.title : undefined}>{what}</span>
        </>}
        <SubagentsChip t={t} />
        <AgentsChip t={t} />
        <HeartbeatsChip t={t} owner={false} />
        <span className="grow" />
        {canFork && t.provider_session_id && <button type="button" className="btn ghost icon-only xs" onClick={() => fork()} title="Fork into a new tab" aria-label="Fork into a new tab"><Icon name="fork" size={15} /></button>}
        <span className="run-time tnum" title={since ? `Since ${new Date(since).toLocaleTimeString()}` : ''}>{elapsed(since, now)}</span>
      </div>
    </div>
  )
}
