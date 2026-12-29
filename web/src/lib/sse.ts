// EventSource with reconnect, backoff, and offline/sleep awareness.
// Closes the EventSource on error and drives retries ourselves (instead of
// letting the browser's native retry hammer DNS every few seconds while offline
// or waking from sleep), pauses while offline, and reopens sockets that still
// report OPEN after sleep once pings go stale.
export type SSEHandlers = Record<string, (data: unknown) => void>

export interface SSEOptions {
  onOpen?: () => void
  onDown?: () => void
  /** Reopen a stream if no event/ping arrives within this window (ms). */
  staleMs?: number
  /** Settle delay before reconnecting after `online` fires (ms). */
  onlineDelayMs?: number
  /** Initial reconnect backoff (ms). */
  initialWaitMs?: number
  /** Maximum reconnect backoff (ms). */
  maxWaitMs?: number
}

const isOffline = () => typeof navigator !== 'undefined' && navigator.onLine === false

export function openSSE(url: string, handlers: SSEHandlers, opts: SSEOptions = {}): () => void {
  const staleMs = opts.staleMs ?? 50_000
  const onlineDelayMs = opts.onlineDelayMs ?? 500
  const initialWaitMs = opts.initialWaitMs ?? 1000
  const maxWaitMs = opts.maxWaitMs ?? 30_000

  let es: EventSource | null = null
  let closed = false
  let wait = initialWaitMs
  let timer: ReturnType<typeof setTimeout> | null = null
  let lastSeen = 0

  const clearTimer = () => {
    if (timer !== null) {
      clearTimeout(timer)
      timer = null
    }
  }

  const drop = () => {
    if (!es) return
    const cur = es
    es = null
    cur.onopen = null
    cur.onerror = null
    cur.close()
  }

  const schedule = (ms: number) => {
    if (closed || isOffline()) return
    clearTimer()
    timer = setTimeout(() => {
      timer = null
      connect()
    }, ms)
  }

  const connect = () => {
    if (closed) return
    if (isOffline()) {
      drop()
      opts.onDown?.()
      return
    }
    clearTimer()
    drop()
    const cur = new EventSource(url, { withCredentials: true })
    es = cur
    lastSeen = Date.now()
    cur.onopen = () => {
      if (es !== cur) return
      lastSeen = Date.now()
      wait = initialWaitMs
      opts.onOpen?.()
    }
    cur.onerror = () => {
      if (es !== cur) return
      drop()
      opts.onDown?.()
      if (closed || isOffline()) return
      // Small jitter avoids multiple open tabs/streams thundering-herding DNS on wake.
      const delay = Math.round(wait * (0.85 + Math.random() * 0.3))
      wait = Math.min(wait * 2, maxWaitMs)
      schedule(delay)
    }
    let hasPing = false
    for (const [name, fn] of Object.entries(handlers)) {
      if (name === 'ping') hasPing = true
      cur.addEventListener(name, (e: MessageEvent) => {
        if (es !== cur) return
        lastSeen = Date.now()
        let d: unknown = e.data
        try { d = JSON.parse(e.data) } catch { /* plain text */ }
        fn(d)
      })
    }
    if (!hasPing) {
      cur.addEventListener('ping', () => {
        if (es !== cur) return
        lastSeen = Date.now()
      })
    }
  }

  const reopenIfNeeded = (force = false) => {
    if (closed) return
    if (isOffline()) {
      clearTimer()
      drop()
      opts.onDown?.()
      return
    }
    const stale = !es || es.readyState !== EventSource.OPEN || (staleMs > 0 && Date.now() - lastSeen > staleMs)
    if (force || stale) {
      wait = initialWaitMs
      connect()
    }
  }

  connect()

  // A laptop/phone that slept can leave a dead socket that still says OPEN:
  // check freshness on visibilitychange and periodically while visible.
  const onShow = () => {
    if (typeof document !== 'undefined' && document.hidden) return
    reopenIfNeeded()
  }
  const onOffline = () => {
    if (closed) return
    clearTimer()
    drop()
    opts.onDown?.()
  }
  const onOnline = () => {
    if (closed) return
    wait = initialWaitMs
    // Brief settle delay so Wi-Fi/Tailscale DNS finishes coming up before the first lookup.
    schedule(onlineDelayMs)
  }

  const watchdog = staleMs > 0
    ? setInterval(() => {
        if (closed || isOffline()) return
        if (typeof document !== 'undefined' && document.hidden) return
        if (es && Date.now() - lastSeen > staleMs) {
          reopenIfNeeded(true)
        }
      }, Math.max(1000, Math.min(15_000, Math.floor(staleMs / 2))))
    : null

  if (typeof document !== 'undefined') document.addEventListener('visibilitychange', onShow)
  if (typeof window !== 'undefined') {
    window.addEventListener('offline', onOffline)
    window.addEventListener('online', onOnline)
  }

  return () => {
    closed = true
    clearTimer()
    if (watchdog !== null) clearInterval(watchdog)
    drop()
    if (typeof document !== 'undefined') document.removeEventListener('visibilitychange', onShow)
    if (typeof window !== 'undefined') {
      window.removeEventListener('offline', onOffline)
      window.removeEventListener('online', onOnline)
    }
  }
}
