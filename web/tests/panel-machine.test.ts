import { test } from 'node:test'
import assert from 'node:assert/strict'
import { seatsOnMachine, type MachineLogin, type MachineSeat } from '../src/lib/panelMachine.ts'

const L = (provider: string, host_id: number, extra: Partial<MachineLogin> = {}): MachineLogin => ({ provider, account_id: host_id ? 0 : 1, host_id, host_home: host_id ? `~/.${provider}` : '', label: 'Default login', signed_in: true, used: 0.1, ...extra })
const S = (l: MachineLogin, model: string): MachineSeat => ({ provider: l.provider, model, effort: 'high', account_id: l.account_id, host_id: l.host_id, host_home: l.host_home, role: '' })
const model = (p: string) => `${p}-default`

// this server: Antigravity, Claude, Codex; athena-box (7): Claude + Codex only
const srv = { agy: L('antigravity', 0, { account_id: 3 }), claude: L('claude', 0), codex: L('codex', 0, { account_id: 2 }) }
const box = { claude: L('claude', 7, { email: 'me@x' }), claude2: L('claude', 7, { host_home: '~/.claude-2', label: 'Second', email: 'other@x' }), codex: L('codex', 7) }
const logins = [...Object.values(srv), ...Object.values(box)]

test('participants move to their own agent on the machine, keeping the model', () => {
  const r = seatsOnMachine([S(srv.claude, 'opus'), S(srv.codex, 'gpt')], null, 7, logins, model)
  assert.deepEqual(r.seats.map(s => [s.provider, s.model, s.host_id]), [['claude', 'opus', 7], ['codex', 'gpt', 7]])
  assert.deepEqual(r.swapped, [])
})

test('an agent not installed there is swapped for one that is, or left out', () => {
  const r = seatsOnMachine([S(srv.agy, 'gemini'), S(srv.claude, 'opus')], null, 7, logins, model)
  assert.deepEqual(r.seats.map(s => [s.provider, s.model, s.host_id]), [['claude', 'opus', 7], ['codex', 'codex-default', 7]])
  assert.deepEqual(r.swapped, [{ from: 'antigravity', to: 'codex' }])
  const r2 = seatsOnMachine([S(srv.agy, 'g'), S(srv.claude, 'opus'), S(srv.codex, 'gpt')], null, 7, logins, model)
  assert.equal(r2.seats.length, 2)
  assert.deepEqual(r2.swapped, [{ from: 'antigravity', to: '' }])
})

test('the same account is kept when it is signed in there too', () => {
  const me = L('claude', 0, { account_id: 9, email: 'other@x' })
  const r = seatsOnMachine([S(me, 'opus')], null, 7, [...logins, me], model)
  assert.equal(r.seats[0].host_home, '~/.claude-2')
})

test('two seats of one agent and model spread over its logins there', () => {
  const r = seatsOnMachine([S(srv.claude, 'opus'), { ...S(srv.claude, 'opus'), account_id: 5 }], null, 7, logins, model)
  assert.equal(r.seats.length, 2)
  assert.notEqual(r.seats[0].host_home, r.seats[1].host_home)
})

test('the summary writer moves too; to the first participant’s agent when its own is missing', () => {
  const r = seatsOnMachine([S(srv.codex, 'gpt')], S(srv.agy, 'gemini'), 7, logins, model)
  assert.deepEqual([r.chair?.provider, r.chair?.model, r.chair?.host_id], ['codex', 'gpt', 7])
})

test('nobody signed in there: nothing moves', () => {
  const seats = [S(srv.claude, 'opus')]
  const r = seatsOnMachine(seats, null, 8, logins, model)
  assert.equal(r.none, true)
  assert.equal(r.seats, seats)
})

test('back to this server', () => {
  const r = seatsOnMachine([S(box.claude, 'opus'), S(box.codex, 'gpt')], null, 0, logins, model)
  assert.deepEqual(r.seats.map(s => [s.provider, s.host_id, s.account_id]), [['claude', 0, 1], ['codex', 0, 2]])
})
