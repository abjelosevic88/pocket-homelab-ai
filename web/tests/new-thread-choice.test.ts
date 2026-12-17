import { test } from 'node:test'
import assert from 'node:assert/strict'
import { resolveNewThreadChoice, serializeNewThreadChoice } from '../src/lib/newThreadChoice.ts'
import type { Provider, Settings } from '../src/lib/types.ts'

const providers: Provider[] = [
  {
    id: 'claude',
    name: 'Claude Code',
    available: true,
    version: '2.1.346',
    error: '',
    models: [{ id: 'default', name: 'Default' }, { id: 'opus', name: 'Opus' }],
    efforts: ['low', 'medium', 'high'],
    modes: [{ id: 'default', name: 'Default' }, { id: 'auto', name: 'Auto' }, { id: 'bypassPermissions', name: 'Full access' }],
    speeds: [{ id: '', name: 'Standard', available: true }, { id: 'fast', name: 'Fast', available: true }],
    default_model: 'default',
    default_effort: 'high',
    default_mode: 'default',
  },
  {
    id: 'antigravity',
    name: 'Antigravity CLI',
    available: true,
    version: '1.6.0',
    error: '',
    models: [{ id: 'gemini-4-neon', name: 'Gemini 4 Neon' }, { id: 'gemini-4-pro', name: 'Gemini 4 Pro' }],
    efforts: ['low', 'medium', 'high', 'xhigh'],
    modes: [
      { id: 'default', name: 'Default', description: 'Asks before edits and commands.' },
      { id: 'accept-edits', name: 'Accept edits' },
      { id: 'auto', name: 'Auto' },
      { id: 'full-access', name: 'Full access' },
      { id: 'plan', name: 'Plan' },
    ],
    default_model: 'gemini-4-neon',
    default_effort: 'high',
    default_mode: 'default',
  },
]

const baseSettings = (overrides: Partial<Settings> = {}): Settings => ({
  title: 'Pocket AI',
  app_effort: '',
  app_model: '',
  app_account_id: -1,
  default_provider: 'claude',
  default_cwd: '/home/me',
  claude: { model: 'default', effort: 'high', mode: 'auto' },
  codex: { model: '', effort: 'high', mode: 'full-access' },
  agents: { antigravity: { model: 'gemini-4-neon', effort: 'high', mode: 'full-access' } },
  notify_kind: 'apprise',
  notify_url: '',
  notify_finished: true,
  notify_input: true,
  notify_failed: true,
  notify_only_away: true,
  enter_sends: true,
  enter_send_now: false,
  show_thinking: false,
  usage_widget: true,
  thread_tabs: true,
  usage_pinned: [],
  system_prompt: '',
  ...overrides,
})

test('ignores stale localStorage mode and uses Settings → Agents permissions default for Antigravity', () => {
  const saved = {
    provider: 'antigravity' as const,
    model: 'gemini-4-neon',
    effort: 'high',
    mode: 'default',
    cwd: '/home/me/proj',
    host_id: 0,
  }
  const choice = resolveNewThreadChoice(saved, providers, baseSettings())
  assert.equal(choice.provider, 'antigravity')
  assert.equal(choice.mode, 'full-access')
  assert.equal(choice.model, 'gemini-4-neon')
  assert.equal(choice.effort, 'high')
  assert.equal(choice.cwd, '/home/me/proj')
})

test('serializeNewThreadChoice omits mode so temporary permission overrides do not stick to new tabs', () => {
  const settings = baseSettings()
  const serialized = serializeNewThreadChoice({
    provider: 'antigravity',
    model: 'gemini-4-pro',
    effort: 'xhigh',
    mode: 'plan',
    speed: '',
    account_id: 0,
    cwd: '/home/me',
    host_id: 0,
    worktree: { mode: 'existing', id: 1, branch: 'feat' },
  }, providers, settings)
  assert.equal('mode' in serialized, false)
  assert.deepEqual(serialized.worktree, { mode: 'new' })

  const next = resolveNewThreadChoice(serialized, providers, settings)
  assert.equal(next.provider, 'antigravity')
  assert.equal(next.model, 'gemini-4-pro')
  assert.equal(next.effort, 'xhigh')
  assert.equal(next.mode, 'full-access')
})

test('adopts updated Settings → Agents defaults when settings change after localStorage was saved', () => {
  const before = baseSettings()
  const serialized = serializeNewThreadChoice({
    provider: 'antigravity',
    model: 'gemini-4-neon',
    effort: 'high',
    mode: 'full-access',
    speed: '',
    account_id: 0,
    cwd: '/home/me',
    host_id: 0,
    worktree: null,
  }, providers, before)

  const after = baseSettings({
    agents: { antigravity: { model: 'gemini-4-pro', effort: 'xhigh', mode: 'auto', account_id: 4 } },
  })
  const next = resolveNewThreadChoice(serialized, providers, after)
  assert.equal(next.provider, 'antigravity')
  assert.equal(next.model, 'gemini-4-pro')
  assert.equal(next.effort, 'xhigh')
  assert.equal(next.mode, 'auto')
  assert.equal(next.account_id, 4)
})

test('switches to new default_provider when Settings → Agents default agent changes', () => {
  const before = baseSettings({ default_provider: 'claude' })
  const serialized = serializeNewThreadChoice({
    provider: 'claude',
    model: 'opus',
    effort: 'medium',
    mode: 'auto',
    speed: 'fast',
    account_id: 0,
    cwd: '/home/me',
    host_id: 0,
    worktree: null,
  }, providers, before)

  const after = baseSettings({ default_provider: 'antigravity' })
  const next = resolveNewThreadChoice(serialized, providers, after)
  assert.equal(next.provider, 'antigravity')
  assert.equal(next.model, 'gemini-4-neon')
  assert.equal(next.effort, 'high')
  assert.equal(next.mode, 'full-access')
})
