// Run against a disposable local test server, as with the mobile suite.
import { chromium } from 'playwright'
import assert from 'node:assert/strict'
const base = process.env.AI_TEST_BASE || 'http://127.0.0.1:8196'
const shots = process.env.SHOTS_DIR || '/tmp'
const browser = await chromium.launch({ headless: true, executablePath: process.env.PLAYWRIGHT_CHROMIUM_EXECUTABLE_PATH })
try {
 for (const width of [390, 1280]) {
  const context = await browser.newContext({ viewport: { width, height: 900 } })
  let cleaned = false, auto = false, idleDays = 0, previewed = false, latest = null
  const now = new Date().toISOString()
  const left = [
   { id: 2, branch: 'unfinished-work', status: 'skipped', reason: 'Uncommitted or untracked files', reason_code: 'local_changes' },
   { id: 3, branch: 'feature-a', status: 'skipped', reason: 'Current commits are not confirmed merged', reason_code: 'not_merged' },
   { id: 4, branch: 'feature-b', status: 'skipped', reason: 'Current commits are not confirmed merged', reason_code: 'not_merged' },
   { id: 5, branch: 'agent-busy', status: 'skipped', reason: 'An agent is working or has queued messages', reason_code: 'agent_working' },
   { id: 6, branch: 'locked-one', status: 'skipped', reason: 'Worktree is locked', reason_code: 'needs_review' },
  ]
  await context.route(`${base}/api/v1/**`, async route => {
   const req = route.request(), p = new URL(req.url()).pathname
   const json = data => route.fulfill({ json: data })
   if (p === '/api/v1/worktrees/cleanup') {
    if (req.method() === 'GET') return json(latest)
    const input = req.postDataJSON()
    assert.equal(input.idle_days ?? 0, 0, 'Run now checks merged worktrees only')
    if (input.preview) {
     previewed = true
     return json({ archived: [], skipped: left.map(i => i.branch), checked_at: now, items: [
      { id: 1, branch: 'merged-work', status: 'ready', reason: 'Merged and safe to clean up', reason_code: 'merged' }, ...left,
     ] })
    }
    assert.deepEqual(input.ids, [1], 'only reviewed worktrees are sent')
    assert.equal(input.delete_branches, true)
    cleaned = true
    return json(latest = { archived: ['merged-work'], skipped: [], checked_at: now, items: [{ id: 1, branch: 'merged-work', status: 'archived', reason: 'Cleaned up; conversation and recovery reference kept', reason_code: 'merged' }] })
   }
   if (p === '/api/v1/worktrees') return json([1, 2, 3, 4, 5, 6].map(id => ({ id, owner_id: 1, host_id: 0, repo: '/projects/app', path: `/projects/topic-${id}`, branch: id === 1 ? 'merged-work' : `topic-${id}`, base: 'main', status: cleaned && id === 1 ? 'archived' : 'active', setup: '', title: `Task ${id}`, created_at: now, threads: [] })))
   if (p === '/api/v1/worktrees/others' || p === '/api/v1/worktree-groups') return json([])
   if (p === '/api/v1/settings') {
    if (req.method() === 'PUT') {
     const body = req.postDataJSON()
     if ('worktree_auto_cleanup' in body) auto = !!body.worktree_auto_cleanup
     if ('worktree_idle_days' in body) idleDays = body.worktree_idle_days
    }
    const result = await route.fetch()
    return json({ ...await result.json(), worktree_auto_cleanup: auto, worktree_idle_days: idleDays })
   }
   return route.continue()
  })
  const page = await context.newPage(), errors = []
  page.on('pageerror', e => errors.push(e.message))
  await page.goto(`${base}/worktrees`)
  await page.getByRole('heading', { name: 'Automatic cleanup' }).waitFor()
  await page.getByText('Not checked yet', { exact: true }).waitFor()

  // Run now works with the switch off: check, confirm with the names, delete, say what happened.
  assert.equal(await page.getByRole('switch', { name: 'Delete merged worktrees' }).getAttribute('aria-checked'), 'false')
  await page.getByRole('button', { name: 'Run now', exact: true }).click()
  await page.getByRole('dialog').getByText('merged-work', { exact: true }).waitFor()
  assert.equal(previewed, true)
  assert.equal(cleaned, false)
  await page.getByRole('button', { name: 'Delete', exact: true }).click()
  await page.getByText('Checked just now: deleted 1', { exact: true }).waitFor()
  assert.equal(cleaned, true)

  // Why the others were left, by reason, biggest group first.
  const why = page.getByText('Why the others were left (5)', { exact: true })
  await why.waitFor()
  await page.getByText('Not merged yet (2) · Agent working (1) · Uncommitted changes (1) · Needs a look by hand (1)', { exact: true }).waitFor()
  await why.click()
  await page.getByText('Needs a look by hand (1)', { exact: true }).click()
  await page.getByText('Worktree is locked', { exact: true }).waitFor()
  if (width === 1280) await page.locator('.wt-cleanup').screenshot({ path: `${shots}/pocket-cleanup-card-open.png` })

  // Each rule has its own switch; idle days are only picked while it is on.
  await page.getByRole('switch', { name: 'Delete merged worktrees' }).click()
  await page.getByText('Merged worktrees will be deleted automatically. Checking now, then every hour.', { exact: true }).waitFor()
  assert.equal(auto, true)
  const after = page.getByRole('button', { name: 'Archive idle worktrees after' })
  assert.equal(await after.isDisabled(), true, 'days are disabled while idle archiving is off')
  await page.getByRole('switch', { name: 'Archive idle worktrees' }).click()
  await page.getByText('Worktrees idle for 14 days will be archived. Checking now, then every hour.', { exact: true }).waitFor()
  assert.equal(idleDays, 14)
  await after.click()
  await page.getByRole('option', { name: '30 days' }).click()
  await page.getByText('Worktrees idle for 30 days will be archived. Checking now, then every hour.', { exact: true }).waitFor()
  assert.equal(idleDays, 30)
  await page.getByRole('switch', { name: 'Archive idle worktrees' }).click()
  await page.getByText('Idle worktrees are no longer archived', { exact: true }).waitFor()
  assert.equal(idleDays, 0, 'off is stored as 0, as before')
  assert.equal(auto, true, 'idle cleanup leaves merged cleanup as it was')

  // the usual view: both rules on, the reasons folded
  await page.getByRole('switch', { name: 'Archive idle worktrees' }).click()
  await page.getByText('Worktrees idle for 30 days will be archived. Checking now, then every hour.', { exact: true }).waitFor()
  assert.equal(idleDays, 30, 'switching back on keeps the days picked before')
  await why.click()
  await page.waitForTimeout(4500) // let the toasts go

  assert.equal(await page.evaluate(() => document.documentElement.scrollWidth > innerWidth), false)
  assert.deepEqual(errors, [])
  await page.locator('.wt-cleanup').screenshot({ path: `${shots}/pocket-cleanup-card-${width}.png` })
  await page.screenshot({ path: `${shots}/pocket-cleanup-${width}.png`, fullPage: true })
  await context.close()
  console.log(`Worktree cleanup UI passed at ${width}px`)
 }
} finally { await browser.close() }
