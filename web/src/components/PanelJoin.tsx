// Add participants to a panel that ran (or runs): they answer the steps they
// missed, the others' answers are kept, and the summary is written again with
// everyone in it. The summary writer can be changed at the same time.
import { useEffect, useState } from 'react'
import { api, V1 } from '../lib/api'
import { useApp } from '../lib/app-context'
import { shortProviderName } from '../lib/format'
import { WORKTREE_KINDS, loginQuota, sameLogin, type Panel, type PanelOptions, type SeatSpec } from '../lib/panels'
import { Icon } from './icons'
import { SeatRow } from './PanelSetup'
import { errMsg, Loading, Modal, Spinner, Switch, useToast, noGrammarly } from './ui'

const specOf = (s: SeatSpec): SeatSpec => ({ provider: s.provider, model: s.model, effort: s.effort, account_id: s.account_id, host_id: s.host_id, host_home: s.host_home, role: '' })

export function PanelJoin({ p, onClose, onDone }: { p: Panel; onClose: () => void; onDone: (p: Panel) => void }) {
  const { toast } = useToast()
  const { providers } = useApp()
  const [opts, setOpts] = useState<PanelOptions | null>(null)
  const [err, setErr] = useState('')
  const [seats, setSeats] = useState<SeatSpec[]>([])
  const [swap, setSwap] = useState(false)
  const [chair, setChair] = useState<SeatSpec | null>(null)
  const [note, setNote] = useState('')
  const [busy, setBusy] = useState(false)

  const members = p.seats.filter(s => !s.chair)
  const current = p.seats.filter(s => s.chair).find(s => s.state !== 'failed' && s.state !== 'replaced')
  const debate = p.kind === 'debate'
  const building = WORKTREE_KINDS.has(p.kind) // each in its own worktree
  const versioned = p.kind === 'refine'
  const hasChair = p.spec.stages.some(s => s.who === 'chair')
  const next = members.length // letters go on from the last one
  const room = Math.max(0, (opts?.max_seats || 8) - next)
  const roles = opts?.kinds.find(k => k.id === p.kind)?.roles || []
  const sides = opts?.kinds.find(k => k.id === p.kind)?.sides || []
  const chairStep = [...p.spec.stages].reverse().find(s => s.who === 'chair')?.name.replace(/ · .*$/, '') || 'The summary'

  // a first newcomer: an agent (or model) not in the panel yet
  const fresh = (o: PanelOptions, taken: SeatSpec[]): SeatSpec | null => {
    const pool = o.logins.filter(l => l.signed_in && (!building || l.host_id === p.spec.host_id))
    const l = pool.find(x => !taken.some(s => s.provider === x.provider)) || pool[0]
    if (!l) return null
    const prov = providers.find(x => x.id === l.provider)
    const used = taken.filter(s => s.provider === l.provider).map(s => s.model)
    const model = (prov?.models || []).map(m => m.id).find(m => !used.includes(m)) || prov?.default_model || ''
    return { provider: l.provider, model, effort: '', account_id: l.account_id, host_id: l.host_id, host_home: l.host_home, role: '' }
  }
  useEffect(() => {
    api.get<PanelOptions>(`${V1}/panels/options`).then(o => {
      setOpts(o)
      const taken: SeatSpec[] = members.map(specOf)
      const first: SeatSpec[] = []
      for (let i = 0; i < (debate ? 2 : 1); i++) {
        const s = fresh(o, [...taken, ...first])
        if (s) first.push(s)
      }
      setSeats(first)
      setChair(current ? specOf(current) : o.suggested.chair ? { ...o.suggested.chair, role: '' } : null)
    }).catch(e => setErr(errMsg(e)))
  }, []) // eslint-disable-line react-hooks/exhaustive-deps

  const add = () => {
    if (!opts) return
    const more: SeatSpec[] = []
    for (let i = 0; i < (debate ? 2 : 1); i++) {
      const s = fresh(opts, [...members.map(specOf), ...seats, ...more])
      if (s) more.push(s)
    }
    if (!more.length) { toast('No login to add: sign in under Settings → Machines', 'err'); return }
    setSeats(l => [...l, ...more])
  }
  const loginOf = (s: SeatSpec) => opts?.logins.find(l => sameLogin(l, s))
  const full = seats.filter(s => {
    const modelName = providers.find(x => x.id === s.provider)?.models?.find(m => m.id === s.model)?.name
    return loginQuota(loginOf(s), s.model, modelName).used >= 0.999
  })
  const problem = !opts ? '' : !seats.length && !swap ? 'Add a participant'
    : seats.length > room ? `A panel has at most ${opts.max_seats} participants`
    : debate && seats.length % 2 === 1 ? 'Add two at a time to a debate: one for each side'
    : full.length ? `${full.map(s => shortProviderName(s.provider)).join(', ')}: the plan limit is used up`
    : ''

  const go = async () => {
    setBusy(true)
    try {
      const np = await api.post<Panel>(`${V1}/panels/${p.id}/join`, { seats, chair: swap ? chair : undefined, note: note.trim() || undefined })
      toast(seats.length ? `${seats.length === 1 ? 'It joins' : 'They join'} the panel` : 'The summary is written again')
      onDone(np)
    } catch (e) { toast(errMsg(e), 'err') } finally { setBusy(false) }
  }

  const who = building ? 'Another judge' : versioned ? 'Another editor' : debate ? 'Another judge' : 'Another summary writer'
  const what = versioned
    ? 'They judge the current version, and the editor rewrites it with their verdicts in another round.'
    : hasChair
      ? `They answer the steps they missed (each sees what the others wrote, as usual); nobody else is asked again. Then “${chairStep}” is written again with everyone in it. The earlier one stays as a step of its own.`
      : 'They answer the steps they missed; nobody else is asked again.'

  return (
    <Modal title="Add to this panel" size="lg" onClose={onClose} footer={<>
      {problem && <span className="muted small grow">{problem}</span>}
      <button type="button" className="btn" onClick={onClose}>Cancel</button>
      <button type="button" className="btn primary" disabled={!opts || busy || !!problem} onClick={go}>{busy && <Spinner />}{seats.length ? (hasChair && !versioned ? 'Add and write it again' : 'Add them') : 'Write it again'}</button>
    </>}>
      {err ? <div className="callout danger"><Icon name="alert" size={15} /><span>{err}</span></div> : !opts ? <Loading /> : (
        <div className="stack">
          <p className="muted small" style={{ margin: 0 }}>{what}</p>
          {p.status === 'running' && !versioned && <div className="callout"><Icon name="info" size={15} /><span>The panel is still at work: it goes on with them in it.</span></div>}
          <div className="stack tight">
            <span className="label">Who joins</span>
            <div className="pn-seats">
              {seats.map((s, i) => <SeatRow key={i} seat={s} label={String.fromCharCode(65 + next + i)} opts={opts} providers={providers} roles={sides.length || building ? [] : roles}
                fixedRole={sides.length ? sides[(next + i) % sides.length] : undefined} only={building ? p.spec.host_id : undefined}
                onChange={ns => setSeats(l => l.map((x, j) => j === i ? ns : x))} onRemove={() => setSeats(l => debate ? l.filter((_, j) => j - (j % 2) !== i - (i % 2)) : l.filter((_, j) => j !== i))} />)}
            </div>
            {seats.length + (debate ? 2 : 1) <= room && <button type="button" className="btn sm" style={{ justifySelf: 'start' }} onClick={add}><Icon name="plus" size={13} />{debate ? 'Add a pair' : 'Add a participant'}</button>}
            {room === 0 && <div className="muted xsmall">This panel is full ({opts.max_seats} participants).</div>}
          </div>
          {hasChair && <div className="stack tight">
            <label className="inline-switch"><Switch checked={swap} onChange={setSwap} label={who} />{who}</label>
            {swap && chair && <SeatRow seat={chair} label="" opts={opts} providers={providers} roles={[]} only={building ? p.spec.host_id : undefined} onChange={setChair} />}
            {!swap && current && <span className="help muted xsmall">{versioned ? 'The editor' : building || debate ? 'The judge' : 'The summary writer'} stays {shortProviderName(current.provider)}{current.model ? ` · ${current.model}` : ''}.</span>}
          </div>}
          {hasChair && <textarea {...noGrammarly} rows={2} value={note} onChange={e => setNote(e.target.value)}
            placeholder={versioned ? 'Anything for this round? (optional)' : 'Anything the summary should weigh this time? (optional)'} />}
        </div>
      )}
    </Modal>
  )
}
