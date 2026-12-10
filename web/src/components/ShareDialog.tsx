// Share a thread with other people on this Pocket AI to read along. Only the
// owner sends messages and answers the agent: it runs on the owner's sign-in.
import { useEffect, useState } from 'react'
import { api, V1 } from '../lib/api'
import type { SharePerson, Thread, ThreadShare } from '../lib/types'
import { Icon } from './icons'
import { Avatar, errMsg, Loading, Modal, Switch, useToast } from './ui'

export function ShareDialog({ thread, onClose, onSaved }: { thread: Thread; onClose: () => void; onSaved: (t: Thread) => void }) {
  const { toast } = useToast()
  const [people, setPeople] = useState<SharePerson[] | null>(null)
  const [on, setOn] = useState<Record<number, boolean>>({})
  const [busy, setBusy] = useState(false)
  useEffect(() => {
    api.get<{ shares: ThreadShare[]; people: SharePerson[] }>(`${V1}/threads/${thread.id}/shares`).then(r => {
      setPeople(r.people || [])
      setOn(Object.fromEntries((r.shares || []).map(s => [s.user_id, true])))
    }).catch(e => { toast(errMsg(e), 'err'); onClose() })
  }, [thread.id]) // eslint-disable-line react-hooks/exhaustive-deps

  const save = async () => {
    setBusy(true)
    try {
      const shares = Object.entries(on).filter(([, v]) => v).map(([id]) => ({ user_id: Number(id), role: 'view' }))
      const t = await api.put<Thread>(`${V1}/threads/${thread.id}/shares`, { shares })
      onSaved(t)
      toast(shares.length ? 'Sharing saved' : 'Private again')
      onClose()
    } catch (e) { toast(errMsg(e), 'err') } finally { setBusy(false) }
  }
  const count = Object.values(on).filter(Boolean).length

  return (
    <Modal title="Share this chat" onClose={onClose} size="sm" footer={<>
      <span className="muted small grow">{count ? `Shared with ${count === 1 ? '1 person' : `${count} people`}` : 'Private — only you'}</span>
      <button type="button" className="btn" onClick={onClose}>Cancel</button>
      <button type="button" className="btn primary" onClick={save} disabled={busy || people === null}>Save</button>
    </>}>
      <p className="muted small share-intro">
        People you share with <b>read along live</b>. Only you send messages and answer what the agent asks: it works
        on your sign-in, which is yours alone.
      </p>
      {people === null ? <Loading /> : people.length === 0 ? (
        <div className="muted small">Nobody else uses this Pocket AI yet. An admin adds people under Settings → Users.</div>
      ) : (
        <div className="share-people">
          {people.map(p => (
            <div key={p.id} className="share-person">
              <Avatar name={p.name} email={p.email} size={28} />
              <span className="grow share-person-name">
                <span className="ellipsis">{p.name}</span>
              </span>
              <Switch size="sm" label={`${p.name} can read this chat`} checked={!!on[p.id]} onChange={v => setOn(r => ({ ...r, [p.id]: v }))} />
            </div>
          ))}
        </div>
      )}
    </Modal>
  )
}

/** The header chip: Private, Shared with …, or Shared by … */
export function PrivacyBadge({ thread, access, onShare }: { thread: Thread; access: 'owner' | 'view'; onShare?: () => void }) {
  const n = thread.shares?.length || 0
  if (access !== 'owner') {
    return <span className="privacy-badge shared" title={`${thread.owner_name || 'Someone'} shared this chat with you`}>
      <Icon name="users" size={11} />Shared by {thread.owner_name || 'someone'} · read only
    </span>
  }
  const label = n ? <>Shared · {n === 1 ? thread.shares![0].name : `${n} people`}</> : <>Private</>
  const title = n ? `Shared with ${thread.shares!.map(s => s.name).join(', ')} to read — click to change`
    : 'Only you can see this chat — click to share it'
  return <button type="button" className={`privacy-badge ${n ? 'shared' : 'private'}`} title={title} onClick={onShare} disabled={!onShare}>
    <Icon name={n ? 'users' : 'lock'} size={11} />{label}
  </button>
}

/** A list row's chip: Private, or Shared (who with in the tooltip). */
export function PrivacyChip({ sharedWith, iconOnly = false }: { sharedWith?: string[]; iconOnly?: boolean }) {
  const shared = !!sharedWith?.length
  const title = shared ? `Shared with ${sharedWith!.join(', ')}` : 'Private — only you can see it'
  return <span className={`privacy-badge sm ${shared ? 'shared' : 'private'} ${iconOnly ? 'icon-only' : ''}`} title={title} aria-label={title}>
    <Icon name={shared ? 'users' : 'lock'} size={10} />{!iconOnly && (shared ? 'Shared' : 'Private')}
  </span>
}
