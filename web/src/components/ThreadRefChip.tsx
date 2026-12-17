// Where a thread came from when another Pocket app prepared it ("ATH-940 · Athena"), or the issue the person attached it to, linking back.
// A Projects conversation is pinned to its issue (Projects changes elsewhere always ask the person); the person unpins it here.
import { useEffect, useState } from 'react'
import { api, V1 } from '../lib/api'
import { projectsIssueURL, projectsWorkspaceName, refKey, useProjectsLink } from '../lib/projects'
import { Icon } from './icons'
import { errMsg, useToast } from './ui'

interface ThreadContext { source: string; ref: string; ref_url: string; ref_label: string; unpinned?: boolean }

const appName = (source: string) => 'Pocket ' + source.charAt(0).toUpperCase() + source.slice(1)

export function ThreadRefChip({ threadId, source, owner = true, attached = false, rev = 0 }: { threadId: string; source?: string; owner?: boolean; attached?: boolean; rev?: number }) {
  const [c, setC] = useState<ThreadContext | null>(null)
  const { toast } = useToast()
  const projectsLink = useProjectsLink()
  // forks and rewinds keep the context of the conversation they came from
  const prepared = !!source?.startsWith('link:') || source === 'fork' || source === 'rewind'
  const linked = prepared || attached
  useEffect(() => {
    setC(null)
    if (!linked) return
    let live = true
    api.get<ThreadContext>(`${V1}/threads/${threadId}/context`).then(v => { if (live) setC(v) }).catch(() => {})
    return () => { live = false }
  }, [threadId, linked, rev])
  if (!c || !c.ref) return null
  if (c.source === 'projects') {
    const ref = c.ref.toUpperCase()
    const key = refKey(ref)
    const ws = projectsWorkspaceName(projectsLink, ref)
    const team = projectsLink?.issues?.[ref]?.team_name
    const url = projectsIssueURL(projectsLink, ref) || c.ref_url
    const issueTitle = projectsLink?.issues?.[ref]?.title || c.ref_label || key
    const label = `${key} · ${ws}`
    const title = [issueTitle, team, ws, prepared ? 'Open in Pocket Projects' : 'Attached in Pocket Projects'].filter(Boolean).join(' — ')
    const chip = url
      ? <a className="proj-ref-chip" href={url} target="_blank" rel="noreferrer" title={title}><img src="/app-icons/projects.svg" alt="" className="proj-ref-ico" /><span className="tnum">{label}</span><Icon name="external" size={10} /></a>
      : <span className="proj-ref-chip" title={title}><img src="/app-icons/projects.svg" alt="" className="proj-ref-ico" /><span className="tnum">{label}</span></span>
    const pinned = !c.unpinned
    const toggle = () => api.post<ThreadContext>(`${V1}/threads/${threadId}/pin`, { pinned: !pinned })
      .then(v => { setC(v); toast(v.unpinned ? `Unpinned: changes to other issues follow your approval rules too` : `Pinned to ${key}`) })
      .catch(e => toast(errMsg(e), 'err'))
    return <>
      {chip}
      <button type="button" className={`privacy-badge ${pinned ? '' : 'muted'}`} disabled={!owner} onClick={toggle}
        title={pinned ? `Pinned: Pocket Projects changes to ${key}, new sub-issues of it and its team's memory follow your approval rules; changes to other issues always ask you first. Click to let those follow your rules too.` : `Not pinned: changes to any issue follow your approval rules. Click to pin it to ${key} again, so changes to other issues always ask you first.`}>
        <Icon name="pushpin" size={11} />{pinned ? 'Pinned' : 'Unpinned'}
      </button>
    </>
  }
  const label = `${c.ref} · ${appName(c.source)}`
  const title = `${c.ref_label || c.ref} — ${prepared ? 'prepared in' : 'attached in'} ${appName(c.source)}`
  return c.ref_url
    ? <a className="privacy-badge" href={c.ref_url} target="_blank" rel="noreferrer" title={title}><Icon name="link" size={11} />{label}</a>
    : <span className="privacy-badge" title={title}><Icon name="link" size={11} />{label}</span>
}
