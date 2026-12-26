// Messages waiting for the agent to finish, above the reply box: what will go
// out next, with "Send now" (hand it to the running turn, like typing in the terminal) and ✕.
import { useState } from 'react'
import { api, V1 } from '../lib/api'
import { isAcp, stopsToSend, type Item } from '../lib/types'
import { Icon } from './icons'
import { errMsg, useToast } from './ui'

export function QueueStrip({ threadId, queued, agent, provider, canManage = true, onClearAll, onEdit, currentUserId, ownerId }: { threadId: string; queued: Item[]; agent: string; provider?: string; canManage?: boolean; onClearAll?: () => void; onEdit?: (it: Item) => Promise<void>; currentUserId?: number; ownerId?: number }) {
  const { toast } = useToast()
  const [busy, setBusy] = useState('')
  if (!queued.length) return null
  // most ACP agents (Gemini CLI, OpenCode …) cannot read a message mid-turn:
  // Send now stops the turn and sends this right after. Antigravity can, and
  // gets what waits by itself once it has answered and only waits for its
  // commands (its turn stays open for those, sometimes for hours)
  const stops = stopsToSend(provider)
  const hands = isAcp(provider) && !stops
  const act = async (it: Item, now: boolean) => {
    setBusy(it.key)
    try {
      if (now) await api.post(`${V1}/threads/${threadId}/queue/${encodeURIComponent(it.key)}/now`)
      else await api.del(`${V1}/threads/${threadId}/queue/${encodeURIComponent(it.key)}`)
    } catch (e) { toast(errMsg(e), 'err') } finally { setBusy('') }
  }
  const edit = async (it: Item) => {
    setBusy(it.key)
    try { await onEdit?.(it) } catch (e) { toast(errMsg(e), 'err') } finally { setBusy('') }
  }
  return (
    <div className="queue-strip" aria-label="Queued messages">
      <div className="queue-h"><Icon name="clock" size={12} /><span className="grow">{queued.length === 1 ? '1 message waits' : `${queued.length} messages wait`} — {queued.length === 1 ? 'it goes' : 'they go'} out when {agent} is done{hands ? ' or only waiting for its commands' : ''}</span>
        {queued.length > 1 && onClearAll && <button type="button" className="link-btn small" onClick={onClearAll}>Clear all</button>}</div>
      {queued.map((it, i) => (
        <div key={it.key} className="queue-row">
          <span className="queue-n tnum">{i + 1}</span>
          <span className="queue-text">{it.images?.length ? `🖼 ${it.images.length} · ` : ''}{it.text || '(image)'}</span>
          {canManage && onEdit && (it.by_id || ownerId) === currentUserId && <button type="button" className="btn ghost icon-only xs" disabled={!!busy} onClick={() => { void edit(it) }} aria-label="Edit queued message" title="Edit in composer"><Icon name="edit" size={13} /></button>}
          {canManage && <button type="button" className="btn sm" disabled={!!busy} onClick={() => act(it, true)} title={stops ? `${agent} cannot read messages while it works: stop it now and send this right away` : 'Give this to the agent now; it reads it after the current step, without stopping'}>{stops ? 'Stop & send' : 'Send now'}</button>}
          {canManage && <button type="button" className="btn ghost icon-only xs" disabled={!!busy} onClick={() => act(it, false)} aria-label="Remove from the queue" title="Remove from the queue"><Icon name="x" size={13} /></button>}
        </div>
      ))}
    </div>
  )
}
