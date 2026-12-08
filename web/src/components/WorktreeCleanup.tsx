// The Worktrees page's "Automatic cleanup" card: two rules, each with its
// own switch (delete merged worktrees; archive idle ones), what the last
// check did in plain words, and why every other worktree was left.
import { useEffect, useRef, useState } from 'react'
import { api, V1 } from '../lib/api'
import { useApp } from '../lib/app-context'
import { ago } from '../lib/format'
import { Select } from './Select'
import { Confirm, errMsg, SettingRow, Spinner, Switch, useToast } from './ui'

interface CleanupItem {
  id: number; branch: string; status: 'ready' | 'archived' | 'skipped'; reason: string
  /** Stable key for `reason` (0.151.0+); absent in results saved before. */
  reason_code?: string
  last_active?: string
}
interface CleanupResult { archived: string[]; skipped: string[]; checked_at: string; items: CleanupItem[]; idle_days?: number }

const IDLE_DAYS = [3, 7, 14, 30, 60, 90]
const IDLE_PICK = 'pai.worktreeIdleDays' // the days to use when the switch goes back on
const plural = (n: number, one: string, many: string) => `${n} ${n === 1 ? one : many}`

/** merged (folder and branch deleted) or idle (archived); older results only have the text. */
const ruleOf = (i: CleanupItem) => i.reason_code === 'merged' || i.reason_code === 'idle' ? i.reason_code
  : /^(Merged|Cleaned up)/.test(i.reason) ? 'merged' : 'idle'

// Why a worktree was left, as a group heading; rows of the groups marked
// `detail` also show the server's own words (an error, which guard).
const LEFT: Record<string, { label: (days: number) => string; detail?: boolean }> = {
  not_merged: { label: () => 'Not merged yet' },
  recently_active: { label: d => d ? `Active in the last ${d} days` : 'Active recently' },
  agent_working: { label: () => 'Agent working' },
  terminal_open: { label: () => 'Terminal open' },
  in_use: { label: () => 'In use right now' },
  local_changes: { label: () => 'Uncommitted changes' },
  needs_review: { label: () => 'Needs a look by hand', detail: true },
  unavailable: { label: () => 'Folder or machine unavailable', detail: true },
  changed: { label: () => 'Changed during cleanup', detail: true },
  check_failed: { label: () => 'Couldn’t check', detail: true },
  other: { label: () => 'Other reasons', detail: true },
}
const ORDER = Object.keys(LEFT)

export function WorktreeCleanup({ activeCount, refresh, onOpen, onChanged }: { activeCount: number; refresh: string; onOpen: (id: number) => void; onChanged: () => void }) {
  const { settings, saveSettings } = useApp()
  const { toast } = useToast()
  const [result, setResult] = useState<CleanupResult | null>(null)
  const [busy, setBusy] = useState('')
  const [confirm, setConfirm] = useState(false)
  const [pick, setPick] = useState(() => Number(localStorage.getItem(IDLE_PICK)) || 14)
  const live = useRef(true)
  useEffect(() => { live.current = true; return () => { live.current = false } }, [])

  const mergedOn = !!settings?.worktree_auto_cleanup
  const idleDays = settings?.worktree_idle_days || 0
  const idleOn = idleDays > 0
  const days = idleOn ? idleDays : pick

  // The latest saved result; a newer one on screen (a check just made here) stays.
  const load = () => api.get<CleanupResult | null>(`${V1}/worktrees/cleanup`)
    .then(d => { if (live.current && d) setResult(prev => prev && Date.parse(prev.checked_at) >= Date.parse(d.checked_at) ? prev : d); return d })
  useEffect(() => { load().catch(() => {}) }, [refresh]) // eslint-disable-line react-hooks/exhaustive-deps
  // Turning a rule on starts a pass on the server: show its result when it lands.
  const watchPass = (since: string | undefined) => {
    let tries = 0
    const tick = () => {
      if (!live.current || ++tries > 12) return
      load().then(d => { if (d && d.checked_at !== since) onChanged(); else setTimeout(tick, 5000) }).catch(() => setTimeout(tick, 5000))
    }
    setTimeout(tick, 3000)
  }

  const save = async (patch: Parameters<typeof saveSettings>[0], said: string, starts: boolean) => {
    setBusy('settings')
    try {
      await saveSettings(patch)
      toast(said)
      if (starts) watchPass(result?.checked_at)
    } catch (e) { toast(errMsg(e), 'err') } finally { setBusy('') }
  }
  const setMerged = (on: boolean) => save({ worktree_auto_cleanup: on },
    on ? 'Merged worktrees will be deleted automatically. Checking now, then every hour.' : 'Merged worktrees are no longer deleted automatically', on)
  const setIdle = (on: boolean, d = days) => {
    if (on) { localStorage.setItem(IDLE_PICK, String(d)); setPick(d) }
    return save({ worktree_idle_days: on ? d : 0 },
      on ? `Worktrees idle for ${d} days will be archived. Checking now, then every hour.` : 'Idle worktrees are no longer archived', on)
  }

  const ready = result?.items.filter(i => i.status === 'ready') || []
  const done = result?.items.filter(i => i.status === 'archived') || []
  const left = result?.items.filter(i => i.status === 'skipped') || []

  // Run now: check which merged worktrees can go, then delete them after a look at the list.
  const runNow = async () => {
    setBusy('check')
    try {
      const r = await api.post<CleanupResult>(`${V1}/worktrees/cleanup`, { delete_branches: true, preview: true })
      setResult(r)
      if (r.items.some(i => i.status === 'ready')) setConfirm(true)
    } catch (e) { toast(errMsg(e), 'err') } finally { setBusy('') }
  }
  const deleteReady = async () => {
    setConfirm(false)
    setBusy('delete')
    const checked = result
    try {
      const r = await api.post<CleanupResult>(`${V1}/worktrees/cleanup`, { delete_branches: true, preview: false, ids: ready.map(i => i.id) })
      // the reply covers the deleted ones; the check before still says why the others were left
      const ids = new Set(r.items.map(i => i.id))
      setResult({ ...r, items: [...r.items, ...(checked?.items.filter(i => i.status === 'skipped' && !ids.has(i.id)) || [])] })
      onChanged()
    } catch (e) { toast(errMsg(e), 'err') } finally { setBusy('') }
  }

  const status = () => {
    if (busy === 'check') return 'Checking which merged worktrees can be deleted…'
    if (busy === 'delete') return `Deleting ${plural(ready.length, 'merged worktree', 'merged worktrees')}…`
    if (!result) return 'Not checked yet'
    const deleted = done.filter(i => ruleOf(i) === 'merged').length, archived = done.length - deleted
    const toDelete = ready.filter(i => ruleOf(i) === 'merged').length, toArchive = ready.length - toDelete
    const parts = [
      deleted && `deleted ${deleted}`, archived && `archived ${archived}`,
      toDelete && `${plural(toDelete, 'merged worktree', 'merged worktrees')} ready to delete`,
      toArchive && `${plural(toArchive, 'idle worktree', 'idle worktrees')} ready to archive`,
    ].filter(Boolean)
    return `Checked ${ago(result.checked_at)}: ${parts.length ? parts.join(', ') : 'nothing to clean up'}`
  }

  const groups = (() => {
    const m = new Map<string, CleanupItem[]>()
    for (const i of left) {
      const code = i.reason_code && LEFT[i.reason_code] ? i.reason_code : 'other'
      if (!m.has(code)) m.set(code, [])
      m.get(code)!.push(i)
    }
    return [...m.entries()].sort((a, b) => b[1].length - a[1].length || ORDER.indexOf(a[0]) - ORDER.indexOf(b[0]))
  })()
  const leftDays = result?.idle_days || idleDays
  const row = (i: CleanupItem, side: React.ReactNode) => (
    <li key={i.id} className="wt-cleanup-result" title={i.reason}>
      <button type="button" className="link-btn ellipsis mono" onClick={() => onOpen(i.id)}>{i.branch}</button>
      {side}
    </li>
  )
  const detail = (code: string, i: CleanupItem) =>
    LEFT[code]?.detail ? i.reason : i.last_active && code === 'recently_active' ? `last active ${ago(i.last_active)}` : ''

  return (
    <section className="wt-cleanup" aria-labelledby="wt-cleanup-h">
      <h2 id="wt-cleanup-h" className="wt-cleanup-h">Automatic cleanup</h2>
      <SettingRow title="Delete merged worktrees" help="When a worktree’s branch is merged, delete its folder and branch.">
        <button type="button" className="btn sm" disabled={!!busy || !activeCount} onClick={runNow}
          title={activeCount ? 'Check now which merged worktrees can be deleted' : 'No worktrees to check'}>
          {busy === 'check' || busy === 'delete' ? <Spinner /> : null}Run now
        </button>
        <Switch label="Delete merged worktrees" checked={mergedOn} disabled={!settings || !!busy} onChange={setMerged} />
      </SettingRow>
      <SettingRow title="Archive idle worktrees" help="No prompts, commits or file changes for that long. The branch and uncommitted work are kept, so you can restore it from Archived.">
        <span className={`wt-idle-after ${idleOn ? '' : 'muted'}`}>after</span>
        <Select label="Archive idle worktrees after" size="sm" searchable={false} value={days} disabled={!settings || !!busy || !idleOn}
          onChange={d => setIdle(true, d)} options={[...new Set([...IDLE_DAYS, days])].sort((a, b) => a - b).map(d => ({ value: d, label: `${d} days` }))} />
        <Switch label="Archive idle worktrees" checked={idleOn} disabled={!settings || !!busy} onChange={on => setIdle(on)} />
      </SettingRow>
      <p className="wt-cleanup-note muted xsmall">Never touches a worktree with an agent working or a terminal open. Ignored files (.env, node_modules) go with the folder. Conversations are kept. Checks every hour, even with this page closed.</p>

      <div className="wt-cleanup-status" aria-live="polite">
        <span className="small">{status()}</span>
        {ready.length > 0 && !busy && <button type="button" className="btn sm" onClick={() => setConfirm(true)}>Delete {ready.length}</button>}
      </div>
      {(done.length > 0 || ready.length > 0) && <ul className="wt-cleanup-results">
        {done.map(i => row(i, <span className="badge ok">{ruleOf(i) === 'merged' ? 'Deleted' : 'Archived'}</span>))}
        {ready.map(i => row(i, <span className="badge accent">{ruleOf(i) === 'merged' ? 'Ready to delete' : 'Ready to archive'}</span>))}
      </ul>}
      {left.length > 0 && <details className="wt-left">
        <summary>
          <span className="small">Why the others were left ({left.length})</span>
          <span className="wt-left-sum muted xsmall">{groups.map(([code, items]) => `${LEFT[code].label(leftDays)} (${items.length})`).join(' · ')}</span>
        </summary>
        {groups.map(([code, items]) => <details key={code} className="wt-left-group">
          <summary className="small">{LEFT[code].label(leftDays)} <span className="muted">({items.length})</span></summary>
          <ul className="wt-cleanup-results">{items.map(i => row(i, <span className="muted xsmall wt-left-why">{detail(code, i)}</span>))}</ul>
        </details>)}
      </details>}

      {confirm && ready.length > 0 && <Confirm title={`Delete ${plural(ready.length, 'merged worktree', 'merged worktrees')}?`} confirmLabel="Delete"
        message={<>
          <ul className="wt-confirm-list">{ready.map(i => <li key={i.id} className="mono">{i.branch}</li>)}</ul>
          <p>Their folders and local branches are deleted. Conversations are kept, and you can restore each one from Archived. Each is checked again first; one with new work or an agent at work is left alone.</p>
        </>}
        onCancel={() => setConfirm(false)} onConfirm={() => { void deleteReady() }} />}
    </section>
  )
}
