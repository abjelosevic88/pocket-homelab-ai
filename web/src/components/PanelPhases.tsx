// The phases of a plan a panel keeps (a Refine panel's plan, or the plan any
// other panel's outcome ends with): read from the current version by
// a model, each started as its own conversation, reported on by the agent
// there, and ticked off by the person — so it is plain what is done and what
// to start next.
import { useEffect, useRef, useState } from 'react'
import { useNavigate } from 'react-router-dom'
import { openInParent, parentTabs } from '../lib/embed'
import { api, V1 } from '../lib/api'
import { useApp } from '../lib/app-context'
import { ago, fmtCost, providerName } from '../lib/format'
import { ACCESS, nextPhase, rememberTab, type Access, type Panel, type PanelPhase, type PhaseStatus } from '../lib/panels'
import type { ProviderId, Thread } from '../lib/types'
import { offeredProviders } from './AgentPicker'
import { FolderButton } from './FolderPicker'
import { Icon } from './icons'
import { Select } from './Select'
import { errMsg, Field, MenuButton, Modal, Segmented, Spinner, Switch, useToast, type MenuItem, noGrammarly } from './ui'

const STATUS: Record<PhaseStatus, { label: string; icon: string; cls: string }> = {
  todo: { label: 'Not started', icon: 'circle', cls: '' },
  started: { label: 'Started', icon: 'play', cls: 'started' },
  done: { label: 'Done', icon: 'check', cls: 'done' },
  skipped: { label: 'Skipped', icon: 'x', cls: 'skipped' },
}
const REPORT: Record<string, string> = { done: 'Reports it is done', partly: 'Reports it is partly done', blocked: 'Reports it is stuck' }
const LIVE = new Set(['starting', 'working', 'waiting_for_person'])
const THREAD_STATE: Record<string, string> = { starting: 'Starting', working: 'Working', waiting_for_person: 'Waiting for you', done: 'Finished', stopped: 'Stopped', failed: 'Failed' }

/** What a phase's conversation starts with. */
export const phasePrompt = (ph: PanelPhase) => ph.n ? `Implement phase ${ph.n} of this plan: ${ph.title}.` : `Implement "${ph.title}" from this plan.`

/** Start a conversation on the plan — on one of its phases, or with your own words. */
export function ImplementSheet({ p, phaseId, onClose }: { p: Panel; phaseId: number; onClose: () => void }) {
  const { toast } = useToast()
  const navigate = useNavigate()
  const { providers, settings, upsertThread } = useApp()
  const phases = (p.phases?.list || []).filter(x => !x.gone)
  const textFor = (id: number) => { const ph = phases.find(x => x.id === id); return ph ? phasePrompt(ph) : 'Read this plan and tell me briefly how you would go about it.' }
  const [phase, setPhase] = useState(phaseId)
  const [text, setText] = useState(() => textFor(phaseId))
  const [provider, setProvider] = useState<ProviderId | ''>('')
  const [cwd, setCwd] = useState(p.spec.cwd)
  const [busy, setBusy] = useState(false)
  const pick = (id: number) => { if (text.trim() === textFor(phase)) setText(textFor(id)); setPhase(id) }
  const start = async () => {
    setBusy(true)
    try {
      const t = await api.post<Thread>(`${V1}/panels/${p.id}/continue`, { text, provider: provider || undefined, cwd: cwd || undefined, host_id: p.spec.host_id || undefined, phase_id: phase || undefined })
      upsertThread(t); onClose()
      // inside another app's page (an issue in Pocket Projects): a tab of its own there, the plan stays open
      if (parentTabs) { openInParent(t.id, t.title); toast('Started in a new tab') } else navigate(`/t/${t.id}`)
    } catch (e) { toast(errMsg(e), 'err') } finally { setBusy(false) }
  }
  const provOpts = [{ value: '' as ProviderId | '', label: 'My default agent' }, ...offeredProviders(providers, settings?.default_provider).map(x => ({ value: x as ProviderId | '', label: providerName(x), disabled: !providers.find(q => q.id === x)?.available }))]
  const phaseOpts = [...phases.map(x => ({ value: x.id, label: `${x.n}. ${x.title}${x.status === 'done' ? ' · done' : x.status === 'skipped' ? ' · skipped' : x.status === 'started' ? ' · started' : ''}` })), { value: 0, label: 'No phase — just the plan' }]
  return (
    <Modal title="Implement" onClose={onClose} footer={<>
      <button type="button" className="btn" onClick={onClose}>Cancel</button>
      <button type="button" className="btn primary" disabled={busy || !text.trim()} onClick={start}>{busy && <Spinner />}Start the conversation</button>
    </>}>
      <div className="stack">
        <p className="muted small" style={{ margin: 0 }}>{phase
          ? 'A conversation starts on this phase with the plan linked. The agent is told the phase’s steps and where the others stand, and reports back here when it is done or stops.'
          : 'A conversation starts with what you write and a link to this plan. The agent gets the current version with it — and the newest one again whenever you link the plan there later.'}</p>
        {phases.length > 0 && <Select label="Phase" value={phase} options={phaseOpts} onChange={pick} searchable={false} />}
        <textarea {...noGrammarly} autoFocus rows={3} value={text} onChange={e => setText(e.target.value)} />
        <div className="row wrap">
          <Select label="Agent" value={provider} options={provOpts} onChange={setProvider} searchable={false} width={240} />
          <FolderButton value={cwd} host={p.spec.host_id || 0} onChange={setCwd} className="btn" />
        </div>
      </div>
    </Modal>
  )
}

/** The Phases tab. */
export function PanelPhasesPane({ p, onChange }: { p: Panel; onChange: (p: Panel) => void }) {
  const { toast } = useToast()
  const navigate = useNavigate()
  const ph = p.phases
  const versions = p.versions || []
  // the version the plan is at: a Refine panel's newest one; any other panel's outcome (a checksum of it)
  const cur = versions.length ? versions[versions.length - 1] : ph?.plan_n ? { n: ph.plan_n } : undefined
  const numbered = versions.length > 0
  const list = ph?.list || []
  const inPlan = list.filter(x => !x.gone)
  const done = inPlan.filter(x => x.status === 'done' || x.status === 'skipped').length
  const next = nextPhase(list)
  const reading = ph?.state === 'reading'
  const stale = !!cur && !!ph && ph.state !== 'reading' && ph.version_n !== cur.n
  const [impl, setImpl] = useState<number | null>(null)
  const [busy, setBusy] = useState('')
  const [runSheet, setRunSheet] = useState(false)
  const [fileSheet, setFileSheet] = useState(false)
  const run = p.spec.run
  const num = new Map(inPlan.map(x => [x.id, x.n]))
  const asked = useRef(0)

  const read = async (force = false) => {
    try { onChange(await api.post<Panel>(`${V1}/panels/${p.id}/phases/read${force ? '?force=1' : ''}`)) } catch (e) { toast(errMsg(e), 'err') }
  }
  // read them when the tab opens and they were never read, or were read from an older version
  useEffect(() => {
    if (!cur || !ph || reading || p.status === 'running') return
    if ((ph.state === '' || ph.version_n !== cur.n) && asked.current !== cur.n) { asked.current = cur.n; void read() }
  }, [cur?.n, ph?.state, ph?.version_n, p.status]) // eslint-disable-line react-hooks/exhaustive-deps
  // while a phase's conversation works, its state is looked at again now and then
  // and while the phases are read (the news that it finished can be missed)
  const live = reading || list.some(x => x.threads.some(t => LIVE.has(t.state)))
  useEffect(() => {
    if (!live) return
    const t = setInterval(() => { if (!document.hidden) api.get<Panel>(`${V1}/panels/${p.id}`).then(onChange).catch(() => {}) }, 5000)
    return () => clearInterval(t)
  }, [live, p.id]) // eslint-disable-line react-hooks/exhaustive-deps

  const act = async (what: string, fn: () => Promise<void>) => { setBusy(what); try { await fn() } catch (e) { toast(errMsg(e), 'err') } finally { setBusy('') } }
  const patch = (x: PanelPhase, body: object) => act(`p${x.id}`, async () => { onChange(await api.patch<Panel>(`${V1}/panels/${p.id}/phases/${x.id}`, body)) })
  const report = (x: PanelPhase, take: boolean) => act(`r${x.id}`, async () => {
    onChange(await api.post<Panel>(`${V1}/panels/${p.id}/phases/${x.id}/report`, { take }))
    if (take) toast(x.report.state === 'done' ? `“${x.title}” is done` : 'Taken: what is left is on its list')
  })
  const askReport = (x: PanelPhase) => act(`a${x.id}`, async () => { await api.post(`${V1}/panels/${p.id}/phases/${x.id}/ask-report`); toast('Asked its conversation where it stands') })
  const openThread = (tid: string, title: string) => { if (parentTabs) { openInParent(tid, title); return } rememberTab(tid, { title }); navigate(`/t/${tid}`) }
  const setRun = (body: object) => act('run', async () => { onChange(await api.put<Panel>(`${V1}/panels/${p.id}/phases/run`, body)) })
  const resume = () => run && setRun({ ...run, on: true })

  if (!cur) return <div className="muted small ph-empty">There is no plan yet.</div>
  if (!ph || (ph.state === '' && !list.length) || (reading && !list.length)) return (
    <div className="ph-empty"><Spinner size={14} /><span>{numbered ? `Reading the phases of version ${cur.n}…` : 'Reading the phases of the plan…'}</span></div>
  )
  if (ph.state === 'failed' && !list.length) return (
    <div className="ph-empty stack tight"><div className="callout danger"><Icon name="alert" size={15} /><span>{ph.error || 'The phases could not be read.'}</span></div>
      <div><button type="button" className="btn sm" onClick={() => void read(true)}><Icon name="refresh" size={13} />Try again</button></div></div>
  )

  return (
    <section className="ph">
      <div className="ph-top">
        <div className="ph-progress">
          <div className="ph-count"><b className="tnum">{done} of {inPlan.length}</b> <span className="muted">phases done</span></div>
          <div className="ph-bar" role="progressbar" aria-valuemin={0} aria-valuemax={inPlan.length} aria-valuenow={done}>
            {inPlan.map(x => <span key={x.id} className={STATUS[x.status].cls} title={`${x.n}. ${x.title}: ${STATUS[x.status].label}`} />)}
          </div>
          <span className="grow" />
          {numbered ? <span className="faint xsmall" title={`Read from version ${ph.version_n} of the plan`}>{reading ? <><Spinner size={9} /> reading v{cur.n}…</> : `from v${ph.version_n}`}</span>
            : reading && <span className="faint xsmall"><Spinner size={9} /> reading…</span>}
          <MenuButton label="More" align="right" width={290} items={[
            { label: 'Run the plan by itself…', icon: 'play', hint: 'Each phase starts when the one before is done', disabled: reading || !!run?.on || done === inPlan.length, onSelect: () => setRunSheet(true) },
            { label: 'File as Pocket Projects issues…', icon: 'list-checks', hint: p.spec.link?.source === 'projects' ? `As sub-issues of ${p.spec.link.ref}` : 'One issue per phase, with what blocks what', disabled: reading || !inPlan.length, onSelect: () => setFileSheet(true) },
            'sep',
            { label: 'Read the phases again', icon: 'refresh', hint: `${numbered ? `from version ${cur.n}` : 'from the outcome'}; what was done is kept`, disabled: reading, onSelect: () => void read(true) }]}><Icon name="more" size={16} /></MenuButton>
        </div>
        {stale && <div className="callout warn small"><Icon name="alert" size={14} /><span>{numbered ? `These are from version ${ph.version_n}; the plan is at version ${cur.n} now.` : 'The outcome was written again since these were read.'}</span>
          <button type="button" className="btn sm" onClick={() => void read(true)}>Read again</button></div>}
        {ph.state === 'failed' && <div className="callout danger small"><Icon name="alert" size={14} /><span>{ph.error}</span></div>}
        {run?.on && (run.paused
          ? <div className="callout warn small ph-run"><Icon name="alert" size={14} /><span className="grow"><b>The run is paused.</b> {run.paused}</span>
            <button type="button" className="btn sm" disabled={busy === 'run'} onClick={resume}>{busy === 'run' ? <Spinner size={10} /> : <Icon name="play" size={12} />}Resume</button>
            <button type="button" className="btn ghost sm" disabled={busy === 'run'} onClick={() => setRun({ on: false })}>Stop</button></div>
          : <div className="callout small ph-run"><Spinner size={11} /><span className="grow"><b>Runs by itself</b> · {run.parallel ? `side by side, up to ${run.max || 2} at once` : 'one phase after another'}{run.check ? ' · each checked before the next' : ''}</span>
            <button type="button" className="btn ghost sm" disabled={busy === 'run'} onClick={() => setRun({ on: false })} title="Start no more phases; the ones at work go on">Stop</button></div>)}
        {!run?.on && run?.finished_at && <div className="muted small ph-run"><Icon name="check-circle" size={14} />The plan ran by itself and finished {ago(run.finished_at)}.</div>}
        {next ? <div className="ph-next">
          <span className="ph-next-l">Next</span>
          <span className="ph-next-t ellipsis"><b>{next.n}. {next.title}</b>{next.status === 'started' && <span className="muted"> · started</span>}</span>
          {(() => {
            const at = [...next.threads].reverse().find(t => LIVE.has(t.state))
            if (next.report.state) return <button type="button" className="btn primary sm" onClick={() => document.getElementById(`ph-${next.id}`)?.scrollIntoView({ behavior: 'smooth', block: 'start' })}><Icon name="check" size={12} />Review its report</button>
            return at
              ? <><span className="ph-working"><Spinner size={9} />{THREAD_STATE[at.state]}</span><button type="button" className="btn primary sm" onClick={() => openThread(at.id, at.title)}><Icon name="external" size={12} />Open</button></>
              : <button type="button" className="btn primary sm" onClick={() => setImpl(next.id)}><Icon name="play" size={12} />{next.threads.length ? 'Start another' : 'Start'}</button>
          })()}
        </div> : inPlan.length > 0 && <div className="ph-next all"><Icon name="check-circle" size={15} /><span>Every phase is done.</span></div>}
        {!inPlan.length && <div className="muted small">{numbered ? 'This version has no phases to track.' : 'This outcome has no plan of work to track.'}</div>}
      </div>

      <ol className="ph-list">
        {list.map(x => <PhaseCard key={x.id} x={x} waits={(x.blocked_by || []).map(id => num.get(id) || 0).filter(Boolean)} busy={busy} onPatch={b => void patch(x, b)} onReport={take => void report(x, take)} onAsk={() => void askReport(x)}
          onStart={() => setImpl(x.id)} onOpen={openThread} />)}
      </ol>
      {impl !== null && <ImplementSheet p={p} phaseId={impl} onClose={() => setImpl(null)} />}
      {runSheet && <RunSheet p={p} onClose={() => setRunSheet(false)} onStart={body => { setRunSheet(false); void setRun(body) }} />}
      {fileSheet && <FileSheet p={p} onClose={() => setFileSheet(false)} onOpen={openThread} />}
    </section>
  )
}

function PhaseCard({ x, waits, busy, onPatch, onReport, onAsk, onStart, onOpen }: {
  x: PanelPhase; waits: number[]; busy: string
  onPatch: (b: object) => void; onReport: (take: boolean) => void; onAsk: () => void; onStart: () => void; onOpen: (tid: string, title: string) => void
}) {
  const [open, setOpen] = useState(x.status !== 'done' && x.status !== 'skipped')
  const [adding, setAdding] = useState<string | null>(null)
  const st = STATUS[x.status]
  const stepsDone = x.steps.filter(s => s.done).length
  const working = x.threads.some(t => LIVE.has(t.state))
  const lastFinished = x.threads.length > 0 && !working && !x.report.state && x.status !== 'done' && x.status !== 'skipped'
  const status: MenuItem[] = (['todo', 'started', 'done', 'skipped'] as PhaseStatus[]).map(s => ({ label: STATUS[s].label, icon: STATUS[s].icon, checked: x.status === s, onSelect: () => onPatch({ status: s }) }))
  return (
    <li id={`ph-${x.id}`} className={`ph-card ${st.cls} ${x.gone ? 'gone' : ''}`}>
      <header className="ph-head">
        <MenuButton label={`Status: ${st.label}`} items={status} className={`ph-dot ${st.cls}`}>
          {busy === `p${x.id}` ? <Spinner size={11} /> : x.status === 'done' ? <Icon name="check" size={13} /> : x.status === 'skipped' ? <Icon name="x" size={12} /> : <span className="tnum">{x.n || '–'}</span>}
        </MenuButton>
        <button type="button" className="ph-title" aria-expanded={open} onClick={() => setOpen(o => !o)}>
          <b>{x.title}</b>
          <span className="ph-meta">
            {x.gone ? <span className="badge">No longer in the plan</span> : <span className={`ph-st ${st.cls}`}>{st.label}</span>}
            {x.steps.length > 0 && <span className="muted tnum">{stepsDone}/{x.steps.length} steps</span>}
            {working && <span className="ph-working"><Spinner size={9} />Working</span>}
            {x.report.state && <span className="badge accent-soft">New report</span>}
            {x.check?.state === 'working' && <span className="ph-working"><Spinner size={9} />Being checked</span>}
            {x.check?.state === 'pass' && <span className="badge ok" title={x.check.note || ''}><Icon name="shield-check" size={11} />Checked</span>}
            {x.check?.state === 'fail' && <span className="badge danger" title={x.check.note || ''}><Icon name="alert" size={11} />Check failed</span>}
            {waits.length > 0 && x.status !== 'done' && <span className="muted xsmall">After {waits.length === 1 ? 'phase' : 'phases'} {waits.join(', ')}</span>}
            {x.issue?.ref && (x.issue.url
              ? <a className="ph-issue" href={x.issue.url} target="_blank" rel="noreferrer" onClick={e => e.stopPropagation()} title="Open the issue in Pocket Projects">{x.issue.ref}</a>
              : <span className="ph-issue">{x.issue.ref}</span>)}
          </span>
        </button>
        {x.status !== 'done' && x.status !== 'skipped' && !x.gone && <button type="button" className="btn sm" onClick={onStart} title="Start a conversation on this phase"><Icon name="play" size={12} />{x.threads.length ? 'Another' : 'Start'}</button>}
        <Icon name={open ? 'chevron-up' : 'chevron-down'} size={15} className="muted ph-chev" />
      </header>
      {open && <div className="ph-body">
        {(x.goal || x.done_when) && <div className="ph-goal">
          {x.goal && <p>{x.goal}</p>}
          {x.done_when && <p className="muted"><b>Done when:</b> {x.done_when}</p>}
        </div>}
        {x.check?.state === 'fail' && x.check.note && <div className="callout danger small"><Icon name="alert" size={14} /><span>The check says: {x.check.note}</span>
          <button type="button" className="link-btn xsmall" onClick={() => onOpen(x.check!.thread_id, 'Check · ' + x.title)}>Open the check</button></div>}
        {x.report.state && <div className={`ph-report ${x.report.state}`}>
          <div className="ph-report-h"><Icon name={x.report.state === 'done' ? 'check-circle' : x.report.state === 'blocked' ? 'alert' : 'clock'} size={14} /><b>{REPORT[x.report.state]}</b>
            {x.report.at && <span className="faint xsmall">{ago(x.report.at)}</span>}
            {x.report.thread_id && <button type="button" className="link-btn xsmall" onClick={() => onOpen(x.report.thread_id!, x.title)}>Open the conversation</button>}</div>
          {x.report.summary && <p>{x.report.summary}</p>}
          {!!x.report.left?.length && <><div className="label muted xsmall">Still to do</div><ul>{x.report.left.map((l, i) => <li key={i}>{l}</li>)}</ul></>}
          <div className="row wrap">
            <button type="button" className="btn primary sm" disabled={busy === `r${x.id}`} onClick={() => onReport(true)}>{busy === `r${x.id}` ? <Spinner size={11} /> : <Icon name="check" size={13} />}
              {x.report.state === 'done' ? 'Mark done' : x.report.left?.length ? 'Add what is left to the steps' : 'Take it'}</button>
            <button type="button" className="btn ghost sm" disabled={busy === `r${x.id}`} onClick={() => onReport(false)}>{x.report.state === 'done' ? 'Not yet' : 'Dismiss'}</button>
          </div>
        </div>}
        {x.steps.length > 0 && <ul className="ph-steps">
          {x.steps.map((s, i) => (
            <li key={i} className={s.done ? 'done' : ''}>
              <label><input type="checkbox" checked={s.done} onChange={e => onPatch({ step: i, done: e.target.checked })} /><span>{s.text}</span></label>
              {s.added && <button type="button" className="btn ghost icon-only xs ph-step-x" title="Remove this step" aria-label="Remove this step" onClick={() => onPatch({ remove_step: i })}><Icon name="x" size={12} /></button>}
            </li>
          ))}
        </ul>}
        {adding === null
          ? <button type="button" className="link-btn xsmall ph-add" onClick={() => setAdding('')}><Icon name="plus" size={12} />Add a step</button>
          : <form className="ph-add-f" onSubmit={e => { e.preventDefault(); if (adding.trim()) onPatch({ add_step: adding.trim() }); setAdding(null) }}>
            <input {...noGrammarly} autoFocus value={adding} maxLength={300} onChange={e => setAdding(e.target.value)} onKeyDown={e => { if (e.key === 'Escape') setAdding(null) }} placeholder="Something still to do in this phase" aria-label="New step" />
            <button type="submit" className="btn sm" disabled={!adding.trim()}>Add</button>
          </form>}
        {x.threads.length > 0 && <div className="ph-threads">
          {x.threads.map(t => (
            <button key={t.id} type="button" className="ph-thread" onClick={() => onOpen(t.id, t.title)} title="Open this conversation">
              {LIVE.has(t.state) ? <Spinner size={10} /> : <Icon name={t.state === 'failed' ? 'alert' : 'message'} size={12} />}
              <span className="ellipsis">{t.title}</span>
              <span className="faint xsmall ph-thread-st">{THREAD_STATE[t.state] || t.state}{t.cost_usd > 0 ? ` · ${fmtCost(t.cost_usd)}` : ''}</span>
            </button>
          ))}
          {lastFinished && <button type="button" className="link-btn xsmall" disabled={busy === `a${x.id}`} onClick={onAsk} title="Its agent has not reported on this phase: ask it to">{busy === `a${x.id}` ? <Spinner size={10} /> : <Icon name="message" size={12} />}Ask it for a report</button>}
        </div>}
      </div>}
    </li>
  )
}

/** Run the plan by itself: how, with which agent, where. */
function RunSheet({ p, onClose, onStart }: { p: Panel; onClose: () => void; onStart: (body: object) => void }) {
  const { providers, settings } = useApp()
  const was = p.spec.run
  const [parallel, setParallel] = useState(was?.parallel ?? false)
  const [check, setCheck] = useState(was?.check ?? true)
  const [provider, setProvider] = useState<ProviderId | ''>((was?.provider || '') as ProviderId | '')
  const [access, setAccess] = useState<Access>(was?.access ?? 'auto')
  const [cwd, setCwd] = useState(was?.cwd || p.spec.cwd)
  const [max, setMax] = useState(was?.max || 2)
  const provOpts = [{ value: '' as ProviderId | '', label: 'My default agent' }, ...offeredProviders(providers, settings?.default_provider).map(x => ({ value: x as ProviderId | '', label: providerName(x), disabled: !providers.find(q => q.id === x)?.available }))]
  const problem = parallel && !cwd ? 'Side by side needs the project folder: each phase gets its own git worktree of it' : ''
  return (
    <Modal title="Run the plan by itself" onClose={onClose} footer={<>
      <button type="button" className="btn" onClick={onClose}>Cancel</button>
      <button type="button" className="btn primary" disabled={!!problem} onClick={() => onStart({ on: true, parallel, check, provider: provider || undefined, access, cwd: cwd || undefined, host_id: p.spec.host_id || undefined, max })}><Icon name="play" size={13} />Start the run</button>
    </>}>
      <div className="stack">
        <p className="muted small" style={{ margin: 0 }}>Each phase gets its own conversation. When its agent reports it done, the next phase starts by itself. A phase reported partly done or stuck, a failed check, or a conversation that stops without saying where it stands pauses the run until you look.</p>
        <Field label="Order" group help={parallel ? 'Phases that do not wait for each other run at the same time, each in its own git worktree; each merges its branch back when it is done.' : 'One phase at a time, in the plan’s order.'}>
          <Segmented value={parallel ? 'side' : 'one'} onChange={v => setParallel(v === 'side')} label="Order" options={[{ value: 'one', label: 'One after another' }, { value: 'side', label: 'Side by side' }]} />
          {parallel && <Segmented size="sm" value={max} onChange={setMax} label="At the same time" options={[2, 3, 4].map(n => ({ value: n, label: `${n} at once` }))} />}
        </Field>
        <label className="inline-switch"><Switch checked={check} onChange={setCheck} label="Check each phase" /><span><b>Check each phase</b> <span className="muted">— another conversation verifies a phase reported done (reads the changes, runs the tests) before the next one starts.</span></span></label>
        <Field label="What the agents may do without asking" group help={ACCESS.find(a => a.value === access)?.help}>
          <Segmented value={access} onChange={setAccess} label="What they may do without asking" options={ACCESS.map(a => ({ value: a.value, label: a.label }))} />
        </Field>
        <div className="row wrap">
          <Select label="Agent" value={provider} options={provOpts} onChange={setProvider} searchable={false} width={240} />
          <FolderButton value={cwd} host={p.spec.host_id || 0} onChange={setCwd} className="btn" />
        </div>
        {problem && <div className="muted small">{problem}</div>}
      </div>
    </Modal>
  )
}

/** File the phases as Pocket Projects issues: a conversation does it with the Projects tools. */
function FileSheet({ p, onClose, onOpen }: { p: Panel; onClose: () => void; onOpen: (tid: string, title: string) => void }) {
  const { toast } = useToast()
  const { providers, settings, upsertThread } = useApp()
  const sub = p.spec.link?.source === 'projects' ? p.spec.link.ref : ''
  const [team, setTeam] = useState('')
  const [provider, setProvider] = useState<ProviderId | ''>('')
  const [busy, setBusy] = useState(false)
  const provOpts = [{ value: '' as ProviderId | '', label: 'My default agent' }, ...offeredProviders(providers, settings?.default_provider).map(x => ({ value: x as ProviderId | '', label: providerName(x), disabled: !providers.find(q => q.id === x)?.available }))]
  const start = async () => {
    setBusy(true)
    try {
      const t = await api.post<Thread>(`${V1}/panels/${p.id}/phases/file`, { team: team.trim() || undefined, provider: provider || undefined })
      upsertThread(t); onClose(); onOpen(t.id, t.title)
    } catch (e) { toast(errMsg(e), 'err') } finally { setBusy(false) }
  }
  return (
    <Modal title="File as Pocket Projects issues" onClose={onClose} footer={<>
      <button type="button" className="btn" onClick={onClose}>Cancel</button>
      <button type="button" className="btn primary" disabled={busy} onClick={start}>{busy && <Spinner />}File them</button>
    </>}>
      <div className="stack">
        <p className="muted small" style={{ margin: 0 }}>A conversation files one issue per phase that is still to do — goal, steps as a checklist, done when, a link to this plan — marks which issue blocks which, and links each issue back here. You approve the changes as usual.{sub ? ` They become sub-issues of ${sub}.` : ''}</p>
        {!sub && <Field label="Team (optional)" help="Its key, like WEB. Left empty, the agent uses your only team or asks you."><input {...noGrammarly} value={team} maxLength={20} onChange={e => setTeam(e.target.value.toUpperCase())} placeholder="WEB" /></Field>}
        <Select label="Agent" value={provider} options={provOpts} onChange={setProvider} searchable={false} width={240} />
      </div>
    </Modal>
  )
}
