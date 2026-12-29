import { test } from 'node:test'
import assert from 'node:assert/strict'
import { openSSE } from '../src/lib/sse.ts'

class FakeEventSource {
  static CONNECTING = 0
  static OPEN = 1
  static CLOSED = 2
  static instances: FakeEventSource[] = []

  url: string
  readyState = FakeEventSource.CONNECTING
  closed = false
  onopen: (() => void) | null = null
  onerror: (() => void) | null = null
  listeners = new Map<string, Array<(e: { data: string }) => void>>()

  constructor(url: string) {
    this.url = url
    FakeEventSource.instances.push(this)
  }
  addEventListener(name: string, fn: (e: { data: string }) => void) {
    const list = this.listeners.get(name) || []
    list.push(fn)
    this.listeners.set(name, list)
  }
  emit(name: string, data: string) {
    for (const fn of this.listeners.get(name) || []) fn({ data })
  }
  open() {
    this.readyState = FakeEventSource.OPEN
    this.onopen?.()
  }
  fail(state = FakeEventSource.CONNECTING) {
    this.readyState = state
    this.onerror?.()
  }
  close() {
    this.closed = true
    this.readyState = FakeEventSource.CLOSED
  }
}

function setupEnv() {
  FakeEventSource.instances = []
  const docListeners = new Map<string, Set<() => void>>()
  const winListeners = new Map<string, Set<() => void>>()
  let onLine = true
  let hidden = false

  const origES = globalThis.EventSource
  const origDoc = globalThis.document
  const origWin = globalThis.window
  const origNav = Object.getOwnPropertyDescriptor(globalThis, 'navigator')

  ;(globalThis as unknown as { EventSource: unknown }).EventSource = FakeEventSource
  ;(globalThis as unknown as { document: unknown }).document = {
    get hidden() { return hidden },
    addEventListener(name: string, fn: () => void) {
      if (!docListeners.has(name)) docListeners.set(name, new Set())
      docListeners.get(name)!.add(fn)
    },
    removeEventListener(name: string, fn: () => void) {
      docListeners.get(name)?.delete(fn)
    },
  }
  ;(globalThis as unknown as { window: unknown }).window = {
    addEventListener(name: string, fn: () => void) {
      if (!winListeners.has(name)) winListeners.set(name, new Set())
      winListeners.get(name)!.add(fn)
    },
    removeEventListener(name: string, fn: () => void) {
      winListeners.get(name)?.delete(fn)
    },
  }
  Object.defineProperty(globalThis, 'navigator', {
    configurable: true,
    get() { return { onLine } },
  })

  return {
    setOnline(v: boolean) {
      onLine = v
      const ev = v ? 'online' : 'offline'
      for (const fn of winListeners.get(ev) || []) fn()
    },
    setHidden(v: boolean) {
      hidden = v
      for (const fn of docListeners.get('visibilitychange') || []) fn()
    },
    restore() {
      ;(globalThis as unknown as { EventSource: unknown }).EventSource = origES
      ;(globalThis as unknown as { document: unknown }).document = origDoc
      ;(globalThis as unknown as { window: unknown }).window = origWin
      if (origNav) Object.defineProperty(globalThis, 'navigator', origNav)
    },
  }
}

const sleep = (ms: number) => new Promise(r => setTimeout(r, ms))

test('closes EventSource on error and backs off instead of native 3s hammering', async () => {
  const env = setupEnv()
  try {
    let downs = 0
    const close = openSSE('/api/v1/events', {}, {
      onDown: () => { downs++ },
      initialWaitMs: 30,
      maxWaitMs: 200,
      staleMs: 0,
    })
    assert.equal(FakeEventSource.instances.length, 1)
    const first = FakeEventSource.instances[0]
    // Simulate a network error where browser keeps readyState === CONNECTING.
    first.fail(FakeEventSource.CONNECTING)
    assert.equal(first.closed, true)
    assert.equal(downs, 1)
    await sleep(60)
    assert.equal(FakeEventSource.instances.length, 2)
    close()
  } finally {
    env.restore()
  }
})

test('pauses reconnects while offline and resumes cleanly on online', async () => {
  const env = setupEnv()
  try {
    let downs = 0
    let opens = 0
    const close = openSSE('/api/v1/events', {}, {
      onOpen: () => { opens++ },
      onDown: () => { downs++ },
      initialWaitMs: 15,
      onlineDelayMs: 20,
      staleMs: 0,
    })
    const first = FakeEventSource.instances[0]
    first.open()
    assert.equal(opens, 1)

    env.setOnline(false)
    assert.equal(first.closed, true)
    assert.equal(downs, 1)

    // Even if visibility toggles while offline, no EventSource is created.
    env.setHidden(true)
    env.setHidden(false)
    await sleep(50)
    assert.equal(FakeEventSource.instances.length, 1)

    // Coming back online reconnects after the settle delay.
    env.setOnline(true)
    assert.equal(FakeEventSource.instances.length, 1)
    await sleep(40)
    assert.equal(FakeEventSource.instances.length, 2)
    close()
  } finally {
    env.restore()
  }
})

test('reopens a slept socket that still reports OPEN once pings go stale', async () => {
  const env = setupEnv()
  try {
    const close = openSSE('/api/v1/events', {}, {
      staleMs: 40,
      initialWaitMs: 20,
    })
    const first = FakeEventSource.instances[0]
    first.open()
    // Fresh ping keeps the socket open on visibilitychange.
    first.emit('ping', '123')
    env.setHidden(false)
    assert.equal(FakeEventSource.instances.length, 1)
    assert.equal(first.closed, false)

    // After staleMs with no pings, visibilitychange reopens even though readyState === OPEN.
    await sleep(55)
    assert.equal(first.readyState, FakeEventSource.OPEN)
    env.setHidden(false)
    assert.equal(first.closed, true)
    assert.equal(FakeEventSource.instances.length, 2)
    close()
  } finally {
    env.restore()
  }
})
