// Live view of every running AI (Pocket AI, Pocket Projects, Terminal, Paseo,
// plus background work), with Pocket Projects runs clearly marked and filterable.
import { useMemo, useState } from 'react'
import { useNavigate } from 'react-router-dom'
import { baseName, threadTitle } from '../lib/format'
import { refHost, refKey, useProjectsLink } from '../lib/projects'
import { BgMark, backgroundLabel, backgroundSince, backgroundTitle } from '../components/Background'
import { ProviderBadge } from '../components/bits'
import { Icon } from '../components/icons'
import { PageHead } from '../components/PageHead'
import { ORIGIN, ProjectsBadge, RunDots, elapsed, useNow, useOpenRunning, useRunningEntries, type BackgroundEntry, type RunningEntry } from '../components/RunningList'
import { PrivacyChip } from '../components/ShareDialog'
import { Empty } from '../components/ui'

type Filter = 'all' | 'projects' | 'other'

export default function RunningPage({ onMenu }: { onMenu?: () => void }) {
  const { running, bg } = useRunningEntries(true)
  const now = useNow(1000)
  const open = useOpenRunning()
  const navigate = useNavigate()
  const [filter, setFilter] = useState<Filter>('all')

  const projRefs = useMemo(() => [
    ...running.map(r => r.projRef),
    ...bg.map(b => b.projRef),
  ].filter(Boolean), [running, bg])
  const proj = useProjectsLink(projRefs)

  const projRunning = useMemo(() => running.filter(r => !!r.projRef), [running])
  const otherRunning = useMemo(() => running.filter(r => !r.projRef), [running])
  const projBg = useMemo(() => bg.filter(b => !!b.projRef), [bg])
  const otherBg = useMemo(() => bg.filter(b => !b.projRef), [bg])

  const total = running.length + bg.length
  const projTotal = projRunning.length + projBg.length
  const otherTotal = otherRunning.length + otherBg.length

  const issueInfo = (ref: string) => {
    const info = ref ? proj?.issues?.[ref] : undefined
    const url = info?.url || (ref && proj?.projects_url ? `${proj.projects_url}/issue/${ref}` : '')
    return { title: info?.title || '', url }
  }

  const renderRunCard = (r: RunningEntry, i: number) => {
    const issue = issueInfo(r.projRef)
    const key = refKey(r.projRef)
    const host = refHost(r.projRef)
    return (
      <div key={r.provider + r.session_id + r.thread_id} role="button" tabIndex={0}
        className={`run-card ${r.status} ${r.projRef ? 'is-projects' : ''}`}
        style={{ animationDelay: `${Math.min(i, 8) * 35}ms` }}
        onClick={() => open(r)}
        onKeyDown={e => { if (e.key === 'Enter' || e.key === ' ') { e.preventDefault(); open(r) } }}>
        <span className="run-card-top">
          <RunDots waiting={r.status === 'waiting'} />
          <ProviderBadge provider={r.provider} size="xs" />
          {r.projRef ? <ProjectsBadge refKeyStr={r.projRef} title={[`Pocket Projects`, key, host, issue.title].filter(Boolean).join(' · ')} /> : <span className={`origin-chip o-${r.origin}`}>{ORIGIN[r.origin] || r.origin}</span>}
          <PrivacyChip sharedWith={r.shared_with} />
          <span className="grow" />
          {issue.url && (
            <a className="run-card-ext" href={issue.url} target="_blank" rel="noreferrer"
              title={`Open ${key} in Pocket Projects`} aria-label={`Open ${key} in Pocket Projects`}
              onClick={e => e.stopPropagation()}>
              <Icon name="external" size={12} />
            </a>
          )}
          <span className="run-time tnum"><Icon name="clock" size={11} />{elapsed(r.prompt_at, now)}</span>
        </span>
        {issue.title && <span className="run-card-issue ellipsis">{issue.title}</span>}
        <span className="run-title">{r.title || 'Session'}</span>
        {r.prompt && r.prompt !== r.title && <span className="run-prompt">“{r.prompt}”</span>}
        <span className="run-foot muted xsmall">
          <Icon name="folder" size={11} />{baseName(r.cwd) || '~'}
          {r.status === 'waiting' && <b className="warn-text"> · needs you</b>}
          {!!r.subagents && <span> · {r.subagents} sub-agent{r.subagents === 1 ? '' : 's'} working</span>}
          {!r.thread_id && <span> · tap to follow live</span>}
        </span>
      </div>
    )
  }

  const renderBgCard = ({ thread: t, projRef }: BackgroundEntry, i: number) => {
    const issue = issueInfo(projRef)
    const key = refKey(projRef)
    return (
      <div key={t.id} role="button" tabIndex={0}
        className={`run-card is-background ${projRef ? 'is-projects' : ''}`}
        style={{ animationDelay: `${Math.min(i, 8) * 35}ms` }}
        title={backgroundTitle(t)}
        onClick={() => navigate(`/t/${t.id}`)}
        onKeyDown={e => { if (e.key === 'Enter' || e.key === ' ') { e.preventDefault(); navigate(`/t/${t.id}`) } }}>
        <span className="run-card-top">
          <BgMark size={13} />
          <ProviderBadge provider={t.provider} size="xs" />
          {projRef ? <ProjectsBadge refKeyStr={projRef} /> : <span className="origin-chip o-bg">Background</span>}
          <PrivacyChip sharedWith={t.shares?.map(s => s.name)} />
          <span className="grow" />
          {issue.url && (
            <a className="run-card-ext" href={issue.url} target="_blank" rel="noreferrer"
              title={`Open ${key} in Pocket Projects`} aria-label={`Open ${key} in Pocket Projects`}
              onClick={e => e.stopPropagation()}>
              <Icon name="external" size={12} />
            </a>
          )}
          <span className="run-time tnum"><Icon name="clock" size={11} />{elapsed(backgroundSince(t) || t.activity_at, now)}</span>
        </span>
        {issue.title && <span className="run-card-issue ellipsis">{issue.title}</span>}
        <span className="run-title">{threadTitle(t)}</span>
        <span className="run-foot muted xsmall">
          <span className="bg-word">In the background</span> · {backgroundLabel(t)}
        </span>
      </div>
    )
  }

  const showSplit = filter === 'all' && projTotal > 0 && otherTotal > 0

  return (
    <div className="page">
      <PageHead title="Running now" icon="activity" onMenu={onMenu}
        sub="Every AI currently working across Pocket AI, Pocket Projects, terminals and Paseo — updated live."
        actions={proj?.projects_url ? (
          <a className="btn sm" href={proj.projects_url} target="_blank" rel="noreferrer">
            <Icon name="layers" size={13} />Pocket Projects<Icon name="external" size={11} />
          </a>
        ) : undefined} />
      <div className="page-scroll">
        <div className="page-inner run-page">
          {total > 0 && (
            <div className="run-page-filters" role="tablist" aria-label="Filter running AIs">
              <button type="button" role="tab" aria-selected={filter === 'all'} className={`run-filter ${filter === 'all' ? 'on' : ''}`} onClick={() => setFilter('all')}>
                All <span className="run-filter-n tnum">{total}</span>
              </button>
              <button type="button" role="tab" aria-selected={filter === 'projects'} className={`run-filter proj ${filter === 'projects' ? 'on' : ''}`} onClick={() => setFilter('projects')}>
                <span className="run-filter-dot proj" />Pocket Projects <span className="run-filter-n tnum">{projTotal}</span>
              </button>
              <button type="button" role="tab" aria-selected={filter === 'other'} className={`run-filter ${filter === 'other' ? 'on' : ''}`} onClick={() => setFilter('other')}>
                <span className="run-filter-dot ai" />Pocket AI &amp; CLI <span className="run-filter-n tnum">{otherTotal}</span>
              </button>
            </div>
          )}

          {total === 0 ? (
            <Empty title="Nothing running right now" icon="activity">
              Active Pocket AI chats, Pocket Projects agents, background work and CLI sessions show up here live.
            </Empty>
          ) : showSplit ? (
            <>
              <section className="run-page-sec">
                <div className="run-page-sec-h proj">
                  <Icon name="layers" size={14} />
                  <h2>Pocket Projects</h2>
                  <span className="run-proj-count tnum">{projTotal}</span>
                </div>
                <div className="run-cards">
                  {projRunning.map(renderRunCard)}
                  {projBg.map(renderBgCard)}
                </div>
              </section>
              <section className="run-page-sec">
                <div className="run-page-sec-h">
                  <RunDots size={12} />
                  <h2>Pocket AI &amp; CLI</h2>
                  <span className="run-count tnum">{otherTotal}</span>
                </div>
                <div className="run-cards">
                  {otherRunning.map(renderRunCard)}
                  {otherBg.map(renderBgCard)}
                </div>
              </section>
            </>
          ) : filter === 'projects' ? (
            projTotal === 0 ? (
              <Empty title="No Pocket Projects AIs running" icon="layers">
                Agents working on Pocket Projects issues will appear here with their issue key and a link back to Projects.
              </Empty>
            ) : (
              <div className="run-cards">
                {projRunning.map(renderRunCard)}
                {projBg.map(renderBgCard)}
              </div>
            )
          ) : filter === 'other' ? (
            otherTotal === 0 ? (
              <Empty title="No other AIs running" icon="activity">
                Only Pocket Projects agents are working right now.
              </Empty>
            ) : (
              <div className="run-cards">
                {otherRunning.map(renderRunCard)}
                {otherBg.map(renderBgCard)}
              </div>
            )
          ) : (
            <div className="run-cards">
              {running.map(renderRunCard)}
              {bg.map(renderBgCard)}
            </div>
          )}
        </div>
      </div>
    </div>
  )
}
