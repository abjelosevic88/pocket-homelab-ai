// Panels in a conversation: the chip for the panels started from it, and the
// link from a participant's conversation back to its panel.
import { useCallback, useEffect, useState } from 'react'
import { useNavigate } from 'react-router-dom'
import { api, V1 } from '../lib/api'
import { KIND_ICON, openPanelSheet, PANEL_EVENT, SEND_TO, startPanelNow, type Panel } from '../lib/panels'
import type { Item, Thread } from '../lib/types'
import { Icon } from './icons'
import { errMsg, MenuButton, Spinner, useToast, type MenuItem } from './ui'

interface ThreadPhase { panel_id: string; panel_title: string; phase_id: number; n: number; of: number; title: string; status: string; report?: string }

/** "Phase 2 of 4 · Title" in the header of a conversation that works on a phase of a plan: opens the plan's Phases tab. */
export function PhaseChip({ t }: { t: Thread }) {
  const navigate = useNavigate()
  const [ph, setPh] = useState<ThreadPhase | null>(null)
  const load = useCallback(() => { api.get<ThreadPhase | null>(`${V1}/threads/${t.id}/phase`).then(setPh).catch(() => {}) }, [t.id])
  useEffect(() => { setPh(null); if (t.source !== 'panel' && t.source !== 'ask') load() }, [load, t.source])
  useEffect(() => {
    if (!ph) return
    const on = (e: Event) => { if ((e as CustomEvent).detail?.id === ph.panel_id) load() }
    window.addEventListener(PANEL_EVENT, on)
    return () => window.removeEventListener(PANEL_EVENT, on)
  }, [ph?.panel_id, load]) // eslint-disable-line react-hooks/exhaustive-deps
  if (!ph) return null
  const where = ph.n ? `Phase ${ph.n} of ${ph.of}` : 'Phase'
  return (
    <button type="button" className={`agent-parent-chip phase-chip ${ph.status}`} onClick={() => navigate(`/panels/${ph.panel_id}?tab=phases`)}
      title={`Works on ${where.toLowerCase()} of “${ph.panel_title}”: ${ph.title}${ph.status === 'done' ? ' (done)' : ''} — open the plan’s phases`}>
      <Icon name={ph.status === 'done' ? 'check-circle' : 'list-checks'} size={12} /><span className="ellipsis">{where} · {ph.title}</span>
    </button>
  )
}

/** "Part of a panel" in the header of a participant's conversation. */
export function PanelParentChip({ t }: { t: Thread }) {
  const navigate = useNavigate()
  if ((t.source !== 'panel' && t.source !== 'panel-chat') || !t.source_ref) return null
  return (
    <button type="button" className="agent-parent-chip" onClick={() => navigate(`/panels/${t.source_ref}`)} title="This conversation is one participant of a panel — open the panel">
      <Icon name="panel" size={12} /><span className="ellipsis">Part of a panel</span>
    </button>
  )
}

/** The chip above the composer: the panels started from this conversation. */
export function PanelsChip({ t }: { t: Thread }) {
  const navigate = useNavigate()
  const [list, setList] = useState<Panel[]>([])
  const load = useCallback(() => { api.get<Panel[]>(`${V1}/threads/${t.id}/panels`).then(l => setList(l || [])).catch(() => {}) }, [t.id])
  useEffect(() => { setList([]); load() }, [load])
  useEffect(() => {
    const on = (e: Event) => { if ((e as CustomEvent).detail?.from_thread_id === t.id) load() }
    window.addEventListener(PANEL_EVENT, on)
    return () => window.removeEventListener(PANEL_EVENT, on)
  }, [t.id, load])
  if (!list.length) return null
  const running = list.filter(p => p.status === 'running')
  const lead = running[0] || list[0]
  const step = lead.status === 'running' ? lead.spec.stages[lead.stage]?.name : ''
  return (
    <button type="button" className="sub-chip" onClick={() => navigate(`/panels/${lead.id}`)} title={list.length > 1 ? `${list.length} panels were started from this conversation — this opens the latest` : 'Open the panel started from this conversation'}>
      {running.length > 0 ? <Spinner size={11} /> : <Icon name="panel" size={13} />}
      {lead.spec.kind_name}{step ? <span className="muted"> · {step}</span> : lead.status === 'done' ? <span className="muted"> · done</span> : lead.status !== 'running' ? <span className="muted"> · did not finish</span> : null}
      {list.length > 1 && <span className="muted"> · {list.length}</span>}
    </button>
  )
}

/** What a second opinion on a reply is handed: what was asked, and the answer. */
export function reviewMaterial(items: Item[], turnKey: string, label = 'The answer under review'): string {
  const end = items.findIndex(i => i.key === turnKey)
  if (end < 0) return ''
  let start = end
  while (start > 0 && items[start - 1].kind !== 'user') start--
  const asked = start > 0 ? (items[start - 1].text || '').trim() : ''
  const said = items.slice(start, end).filter(i => i.kind === 'assistant' && i.text).map(i => i.text!.trim()).join('\n\n')
  return (asked && !asked.startsWith('<') ? `What was asked:\n\n${asked}\n\n---\n\n` : '') + `${label}:\n\n${said}`
}

/** "Send to a panel": picking a kind starts the panel at once on the default models, with a
 *  question that fits, and opens it; nothing is written into the conversation. The last item
 *  opens the start sheet instead, to choose models or change the question first. */
export function SendToPanel({ material, name, threadId, size = 'sm' }: { material: () => Promise<string> | string; name: string; threadId?: string; size?: 'xs' | 'sm' }) {
  const navigate = useNavigate()
  const { toast } = useToast()
  const [busy, setBusy] = useState(false)
  const go = async (kind: string) => {
    if (busy) return
    setBusy(true)
    let text = ''
    try {
      text = await material()
      const p = await startPanelNow(kind, text, name, threadId)
      navigate(`/panels/${p.id}`)
    } catch (e) {
      // it could not start as it is (too few models by default, a limit used up): the sheet says why and lets them pick
      toast(errMsg(e), 'err')
      if (text) openPanelSheet({ kind, fromThreadId: threadId, material: text })
    } finally { setBusy(false) }
  }
  const choose = async () => { try { openPanelSheet({ kind: 'council', fromThreadId: threadId, material: await material() }) } catch (e) { toast(errMsg(e), 'err') } }
  const items: MenuItem[] = [{ heading: 'Send to a panel of models' },
    ...SEND_TO.map(k => ({ label: k.label, icon: KIND_ICON[k.kind], hint: k.hint, onSelect: () => { void go(k.kind) } })),
    'sep', { label: 'Choose models first…', icon: 'settings', onSelect: () => { void choose() } }]
  return <MenuButton label={`Send ${name} to a panel of models`} className={`btn ghost icon-only ${size}`} align="right" width={290} items={items}>{busy ? <Spinner size={size === 'xs' ? 11 : 13} /> : <Icon name="panel" size={size === 'xs' ? 14 : 15} />}</MenuButton>
}
