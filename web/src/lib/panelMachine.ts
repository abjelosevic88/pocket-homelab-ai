// Moving a panel's participants to one machine: when the person picks where the
// panel runs, each participant goes to a login of its own agent on that machine;
// an agent that is not installed (or signed in) there is swapped for one that is,
// or left out when every agent there already takes part.

export interface MachineSeat { provider: string; model: string; effort: string; account_id: number; host_id: number; host_home: string; role: string }
export interface MachineLogin { provider: string; account_id: number; host_id: number; host_home: string; label: string; signed_in: boolean; email?: string; used: number }

export interface MachineMove<S extends MachineSeat> {
  seats: S[]
  chair: S | null
  /** agents not on the machine, and what took their place ('' = left out) */
  swapped: { from: string; to: string }[]
  /** nothing is signed in on that machine: nothing moved */
  none: boolean
}

const onLogin = <S extends MachineSeat>(s: S, l: MachineLogin): S => ({ ...s, account_id: l.account_id, host_id: l.host_id, host_home: l.host_home })
const sameLogin = (a: MachineSeat, l: MachineLogin) => a.provider === l.provider && (a.account_id || 0) === (l.account_id || 0) && (a.host_id || 0) === (l.host_id || 0) && (a.host_home || '') === (l.host_home || '')

/**
 * seatsOnMachine puts every participant (and the summary writer) on a login on
 * `machine` (0 = this server). `logins` are all the logins the sheet knows;
 * `defaultModel` names an agent's usual model, for a swapped-in agent.
 */
export function seatsOnMachine<S extends MachineSeat>(seats: S[], chair: S | null, machine: number, logins: MachineLogin[], defaultModel: (provider: string) => string): MachineMove<S> {
  const here = logins.filter(l => (l.host_id || 0) === machine && l.signed_in)
  if (!here.length) return { seats, chair, swapped: [], none: true }
  const current = (s: MachineSeat) => logins.find(l => sameLogin(s, l))
  // the same account if it is signed in there too, else the login with the most room left
  const best = (s: MachineSeat, taken: MachineLogin[] = []): MachineLogin | undefined => {
    const was = current(s)
    const room = (l: MachineLogin) => l.used < 0 ? 0.5 : l.used
    return here.filter(l => l.provider === s.provider).sort((a, b) =>
      Number(taken.includes(a)) - Number(taken.includes(b))
      || Number(!(was?.email && a.email === was.email)) - Number(!(was?.email && b.email === was.email))
      || Number(!(was && a.label === was.label)) - Number(!(was && b.label === was.label))
      || room(a) - room(b))[0]
  }
  const twin = (a: MachineSeat, b: MachineSeat) => a.provider === b.provider && a.model === b.model && (a.role || '') === (b.role || '') && a.account_id === b.account_id && a.host_id === b.host_id && a.host_home === b.host_home

  const out: S[] = []
  const missing: S[] = []
  for (const s of seats) {
    if ((s.host_id || 0) === machine && current(s)?.signed_in !== false) { out.push(s); continue }
    // two participants of one agent moving over: different logins there when it has them
    const taken = here.filter(l => out.some(o => sameLogin(o, l) && o.model === s.model))
    const l = best(s, taken)
    if (l) out.push(onLogin(s, l)); else missing.push(s)
  }
  const swapped: { from: string; to: string }[] = []
  for (const s of missing) {
    const fresh = here.find(l => !out.some(o => o.provider === l.provider))
    if (!fresh) { swapped.push({ from: s.provider, to: '' }); continue }
    out.push(onLogin({ ...s, provider: fresh.provider, model: defaultModel(fresh.provider), effort: '' }, fresh))
    swapped.push({ from: s.provider, to: fresh.provider })
  }
  // exact twins after the move add nothing: keep one
  const seatsOut = out.filter((s, i) => !out.some((o, j) => j < i && twin(o, s)))

  let chairOut = chair
  if (chair && !((chair.host_id || 0) === machine && current(chair)?.signed_in !== false)) {
    const l = best(chair)
    if (l) chairOut = onLogin(chair, l)
    else {
      // its agent is not there: the first participant's agent writes the summary
      const first = seatsOut[0]
      const fl = first && here.find(l => sameLogin(first, l))
      if (fl) chairOut = onLogin({ ...chair, provider: fl.provider, model: first.model, effort: first.effort }, fl)
    }
  }
  return { seats: seatsOut, chair: chairOut, swapped, none: false }
}
