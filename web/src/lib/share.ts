// What the person on screen may do with a thread: it is theirs, or someone
// shared it with them to read. Only the owner sends messages: the agent runs
// on the owner's sign-in, which may not be made available to anyone else.
import type { Thread, User } from './types'

export type Access = 'owner' | 'view'

export function accessOf(t: Thread, user: User | null): Access {
  return !user || !t.owner_id || t.owner_id === user.id ? 'owner' : 'view'
}

/** "Alice", "Alice and Bob", "Alice and 2 others". */
export function sharedNames(t: Thread): string {
  const n = (t.shares || []).map(s => s.name)
  if (n.length <= 2) return n.join(' and ')
  return `${n[0]} and ${n.length - 1} others`
}
