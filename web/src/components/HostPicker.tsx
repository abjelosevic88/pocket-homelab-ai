// Where an agent runs: this server or another machine reached over ssh
// (Settings → Machines). Hidden until a server is added.
import { useApp } from '../lib/app-context'
import { shortProviderName } from '../lib/format'
import { isKvmHost, type Host } from '../lib/types'
import { Select } from './Select'
import { Icon } from './icons'

function hostDescription(h: Host): string {
  if (isKvmHost(h)) {
    if (!h.info.ok) return h.info.error || 'KVM bridge · Not checked yet'
    if (h.info.kvm?.capture_busy) return 'KVM bridge · Browser KVM open'
    if (h.info.kvm && !h.info.kvm.terminal_running) return 'KVM bridge · Daemon stopped'
    return 'KVM bridge · VDI Claude'
  }
  return h.info.ok
    ? [h.info.hostname || h.target, Object.keys(h.info.versions || {}).map(p => shortProviderName(p)).join(' + ')].filter(Boolean).join(' · ')
    : (h.info.error || 'Not checked yet')
}

export function HostPicker({ value, onChange, className = 'btn sm' }: { value: number; onChange: (id: number) => void; className?: string }) {
  const { hosts } = useApp()
  if (!hosts.length) return null
  const sel = hosts.find(h => h.id === value)
  const options = [
    { value: 0, label: 'This server', description: 'Where Pocket AI runs' },
    ...hosts.map(h => ({
      value: h.id,
      label: h.name,
      description: hostDescription(h),
    })),
  ]
  return <Select className={`${className} host-picker`} size="sm" label="Where it runs" value={sel ? value : 0} options={options} onChange={onChange} width={280}
    renderValue={o => <span className="ellipsis"><Icon name={isKvmHost(sel) ? 'monitor' : 'server'} size={13} className="inline-ico" />{o?.label ?? 'This server'}</span>} />
}

/** "🖥 name" for a machine, nothing for this server. */
export function HostTag({ id }: { id: number | undefined }) {
  const { hosts } = useApp()
  const name = useHostName(id)
  const h = id ? hosts.find(x => x.id === id) : undefined
  return name ? <span className="faint"><Icon name={isKvmHost(h) ? 'monitor' : 'server'} size={11} />{name}</span> : null
}

/** The name of a thread's machine, '' for this server. */
export function useHostName(id: number | undefined): string {
  const { hosts } = useApp()
  if (!id) return ''
  return hosts.find(h => h.id === id)?.name || 'Removed server'
}
