// What you can do with a thread from a list (sidebar, tabs, Shared): the
// right-click menu, plus the rename / share / delete dialogs it opens.
import { useState } from 'react'
import { useLocation, useNavigate } from 'react-router-dom'
import { api, V1 } from '../lib/api'
import { useApp } from '../lib/app-context'
import { threadTitle } from '../lib/format'
import { accessOf } from '../lib/share'
import type { Thread } from '../lib/types'
import { forgetTabInfo } from '../lib/panels'
import { ShareDialog } from './ShareDialog'
import { pathAfterDelete, tabBarOn } from './TabBar'
import { Confirm, copyText, download, errMsg, type MenuItem, Modal, type ToastFn, useToast } from './ui'

type Patch = Partial<Pick<Thread, 'title' | 'pinned' | 'archived'>>

/** "Regenerate title": the server names the thread from the whole conversation (a model call, a few seconds). */
export async function retitleThread(id: string, toast: ToastFn): Promise<Thread | undefined> {
  toast('Reading the conversation for a better title…')
  try {
    const th = await api.post<Thread>(`${V1}/threads/${id}/retitle`)
    toast(`Renamed to “${th.title}”`, 'ok')
    return th
  } catch (e) { toast(errMsg(e), 'err') }
}

export function useThreadMenu() {
  const { user, settings, upsertThread, dropThread } = useApp()
  const { toast } = useToast()
  const navigate = useNavigate()
  const loc = useLocation()
  const [renaming, setRenaming] = useState<Thread | null>(null)
  const [sharing, setSharing] = useState<Thread | null>(null)
  const [deleting, setDeleting] = useState<Thread | null>(null)
  const isOpen = (t: Thread) => loc.pathname === `/t/${t.id}` || loc.pathname.startsWith(`/t/${t.id}/`)
  const isOpenNow = (id: string) => window.location.pathname === `/t/${id}` || window.location.pathname.startsWith(`/t/${id}/`)

  const patch = async (t: Thread, p: Patch) => {
    try {
      const th = await api.patch<Thread>(`${V1}/threads/${t.id}`, p)
      // archiving closes the conversation's tab (with tabs on, the one on
      // screen too: on to its neighbour, as after Delete)
      if (th.archived && (!isOpen(t) || tabBarOn())) {
        forgetTabInfo(t.id)
        dropThread(t.id)
        if (isOpenNow(t.id)) navigate(pathAfterDelete(t.id))
      } else upsertThread(th)
      return th
    } catch (e) { toast(errMsg(e), 'err') }
  }
  const archive = async (t: Thread) => {
    const th = await patch(t, { archived: !t.archived })
    if (th) toast(th.archived ? 'Archived' : 'Moved out of archive')
  }
  const remove = async (t: Thread) => {
    setDeleting(null)
    try {
      await api.del(`${V1}/threads/${t.id}`)
      forgetTabInfo(t.id)
      dropThread(t.id)
      if (isOpenNow(t.id)) navigate(pathAfterDelete(t.id))
      toast('Thread deleted')
    } catch (e) { toast(errMsg(e), 'err') }
  }

  const items = (t: Thread): MenuItem[] => {
    const owner = accessOf(t, user) === 'owner'
    const link = () => copyText(`${location.origin}/t/${t.id}`).then(ok => toast(ok ? 'Link copied' : 'Could not copy', ok ? 'ok' : 'err'))
    const exp = { label: 'Export as Markdown', icon: 'download', onSelect: () => download(`${V1}/threads/${t.id}/export.md`) }
    if (!owner) return [{ label: 'Copy link', icon: 'link', onSelect: link }, exp]
    return [
      { label: 'Rename…', icon: 'edit', onSelect: () => setRenaming(t) },
      { label: 'Regenerate title', icon: 'sparkles', onSelect: async () => { const th = await retitleThread(t.id, toast); if (th) upsertThread(th) } },
      { label: t.pinned ? 'Remove from favorites' : 'Add to favorites', icon: 'star', onSelect: async () => { const th = await patch(t, { pinned: !t.pinned }); if (th) toast(th.pinned ? 'Added to favorites' : 'Removed from favorites') } },
      { label: t.shares?.length ? 'Sharing…' : 'Share…', icon: 'users', onSelect: () => setSharing(t) },
      'sep',
      { label: 'Copy link', icon: 'link', onSelect: link },
      exp,
      ...(t.cwd && t.source !== 'ask' && (user?.role === 'admin' || user?.can_run) ? [{ label: 'Open a terminal here', icon: 'terminal', onSelect: () => navigate(`/term?host=${t.host_id || 0}&cwd=${encodeURIComponent(t.cwd)}`) }] : []),
      'sep',
      { label: t.archived ? 'Move out of archive' : 'Archive', icon: 'archive', onSelect: () => { void archive(t) } },
      settings?.delete_no_confirm
        ? { label: 'Delete', icon: 'trash', danger: true, onSelect: () => remove(t) }
        : { label: 'Delete…', icon: 'trash', danger: true, onSelect: () => setDeleting(t) },
    ]
  }

  const dialogs = <>
    {renaming && <RenameDialog thread={renaming} onClose={() => setRenaming(null)} onSave={title => { const t = renaming; setRenaming(null); if (title !== t.title) void patch(t, { title }) }} />}
    {sharing && <ShareDialog thread={sharing} onClose={() => setSharing(null)} onSaved={th => { upsertThread(th); setSharing(th) }} />}
    {deleting && <Confirm title="Delete this thread?" message={<>“{threadTitle(deleting)}” disappears from Pocket AI. The CLI’s own session file on the server stays.</>}
      onConfirm={() => remove(deleting)} onCancel={() => setDeleting(null)} />}
  </>
  return { items, dialogs, archive, rename: (t: Thread) => setRenaming(t) }
}

export function RenameDialog({ thread, onClose, onSave }: { thread: Thread; onClose: () => void; onSave: (title: string) => void }) {
  const [title, setTitle] = useState(thread.title || threadTitle(thread))
  return (
    <Modal title="Rename thread" size="sm" onClose={onClose} footer={<>
      <span className="grow" />
      <button type="button" className="btn" onClick={onClose}>Cancel</button>
      <button type="submit" form="rename-thread" className="btn primary" disabled={!title.trim()}>Rename</button>
    </>}>
      <form id="rename-thread" onSubmit={e => { e.preventDefault(); if (title.trim()) onSave(title.trim()) }}>
        <input autoFocus value={title} onChange={e => setTitle(e.target.value)} onFocus={e => e.currentTarget.select()} aria-label="Thread title" maxLength={200} style={{ width: '100%' }} />
      </form>
    </Modal>
  )
}
