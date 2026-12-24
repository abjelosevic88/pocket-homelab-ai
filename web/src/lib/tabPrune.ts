import type { TabInfo } from './panels'

/** Tab ids that should drop out of the tab bar (deleted or archived threads,
 * ended terminals, deleted panels). The active tab stays on screen so an
 * archived chat you explicitly opened from Archive still renders while open,
 * then disappears as soon as you switch away or close it. */
export function goneTabIds(params: {
  tabs: string[]
  active: string
  extra: Record<string, TabInfo>
  threadsLoaded: boolean
  hasThread: (id: string) => boolean
  isFileTab: (id: string) => boolean
  isPanelTab: (id: string) => boolean
  isTermTab: (id: string) => boolean
  termsLoaded: boolean
  hasTermGroup: (id: string) => boolean
}): string[] {
  const { tabs, active, extra, threadsLoaded, hasThread, isFileTab, isPanelTab, isTermTab, termsLoaded, hasTermGroup } = params
  return tabs.filter(id => {
    if (id === active || isFileTab(id)) return false
    const info = extra[id]
    if (info) return !!info.gone || (!!info.archived && !hasThread(id))
    if (isPanelTab(id)) return false
    if (isTermTab(id)) return termsLoaded && !hasTermGroup(id)
    return threadsLoaded && !hasThread(id)
  })
}
