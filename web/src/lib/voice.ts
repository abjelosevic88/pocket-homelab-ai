// Voice conversation helpers: markdown-to-speech cleaning, incremental sentence
// splitting for SSE streaming, Pocket Hub on-device Neural Engine TTS, server
// PocketTTS playback, browser speechSynthesis fallback, and saved preferences.

export type WebTTSEngine = 'auto' | 'hub-local' | 'server-tts' | 'browser'

export interface TTSStatus {
  available: boolean
  engine: string
  voices: string[]
  default_voice: string
}

export interface HubTTSStatus {
  supported: boolean
  ready: boolean
  downloading: boolean
  progress: number
  label: string
  error: string
  sizeLabel: string
  voices: string[]
  defaultVoice: string
}

export interface HubTTSEvent {
  type: 'level' | 'finished' | 'status' | 'error'
  level?: number
  message?: string
  supported?: boolean
  ready?: boolean
  downloading?: boolean
  progress?: number
  label?: string
  error?: string
  sizeLabel?: string
  voices?: string[]
  defaultVoice?: string
}

export interface PocketHubTTSBridge {
  status: () => Promise<Partial<HubTTSStatus>>
  download: () => void
  cancelDownload: () => void
  prewarm: (voice?: string) => void
  beginTurn: (opts: { voice?: string; rate?: number }) => void
  enqueue: (text: string) => void
  finishTurn: () => void
  stop: () => void
  test: (opts: { voice?: string; rate?: number }) => void
  onEvent: (cb: (ev: HubTTSEvent) => void) => () => void
}

declare global {
  interface Window {
    pocketHub?: {
      tts?: PocketHubTTSBridge
    }
  }
}

export function getHubTTSBridge(): PocketHubTTSBridge | null {
  if (typeof window === 'undefined') return null
  return window.pocketHub?.tts ?? null
}

export const EMPTY_HUB_TTS: HubTTSStatus = {
  supported: false,
  ready: false,
  downloading: false,
  progress: 0,
  label: '',
  error: '',
  sizeLabel: '≈ 90 MB',
  voices: ['alba'],
  defaultVoice: 'alba',
}

export function normalizeHubTTSStatus(raw?: Partial<HubTTSStatus> | null): HubTTSStatus {
  if (!raw || !raw.supported) return { ...EMPTY_HUB_TTS }
  return {
    supported: true,
    ready: !!raw.ready,
    downloading: !!raw.downloading,
    progress: typeof raw.progress === 'number' ? raw.progress : 0,
    label: typeof raw.label === 'string' ? raw.label : '',
    error: typeof raw.error === 'string' ? raw.error : '',
    sizeLabel: typeof raw.sizeLabel === 'string' && raw.sizeLabel ? raw.sizeLabel : '≈ 90 MB',
    voices: Array.isArray(raw.voices) && raw.voices.length ? raw.voices : ['alba'],
    defaultVoice: typeof raw.defaultVoice === 'string' && raw.defaultVoice ? raw.defaultVoice : 'alba',
  }
}

export async function fetchHubTTSStatus(): Promise<HubTTSStatus> {
  const bridge = getHubTTSBridge()
  if (!bridge) return { ...EMPTY_HUB_TTS }
  try {
    return normalizeHubTTSStatus(await bridge.status())
  } catch {
    return { ...EMPTY_HUB_TTS }
  }
}

export const DEFAULT_POCKET_VOICES = ['alba', 'marius', 'javert', 'jean', 'fantine', 'cosette', 'eponine', 'azelma']

export interface VoicePrefs {
  ttsEngine: WebTTSEngine
  pocketVoice: string
  voiceURI: string
  /** Speech playback speed multiplier: 0.75..1.5 (1.0 = normal). */
  rate: number
  /** Ask the agent for 1-2 short spoken sentences with no markdown. */
  shortReplies: boolean
  /** Auto-send on pause and reopen the mic after each reply. */
  handsFree: boolean
}

const STORAGE_KEY = 'pai-voice-prefs-v1'
const PREFS_EVENT = 'pai-voice-prefs'

export const DEFAULT_VOICE_PREFS: VoicePrefs = {
  ttsEngine: 'auto',
  pocketVoice: 'alba',
  voiceURI: '',
  rate: 1.0,
  shortReplies: true,
  handsFree: true,
}

export function clampVoiceRate(rate: number): number {
  if (!Number.isFinite(rate)) return 1.0
  return Math.round(Math.min(1.5, Math.max(0.75, rate)) * 20) / 20
}

export function formatVoiceRate(rate: number): string {
  const r = clampVoiceRate(rate)
  return `${Number.isInteger(r) ? r.toFixed(1) : r.toString()}×`
}

export function loadVoicePrefs(): VoicePrefs {
  try {
    const raw = localStorage.getItem(STORAGE_KEY)
    if (!raw) return { ...DEFAULT_VOICE_PREFS }
    const parsed = JSON.parse(raw) as Partial<VoicePrefs>
    const eng = parsed.ttsEngine
    const ttsEngine: WebTTSEngine = eng === 'browser' || eng === 'server-tts' || eng === 'hub-local' || eng === 'auto'
      ? eng
      : 'auto'
    return {
      ttsEngine,
      pocketVoice: typeof parsed.pocketVoice === 'string' && parsed.pocketVoice ? parsed.pocketVoice : 'alba',
      voiceURI: typeof parsed.voiceURI === 'string' ? parsed.voiceURI : '',
      rate: clampVoiceRate(typeof parsed.rate === 'number' ? parsed.rate : 1.0),
      shortReplies: typeof parsed.shortReplies === 'boolean' ? parsed.shortReplies : true,
      handsFree: typeof parsed.handsFree === 'boolean' ? parsed.handsFree : true,
    }
  } catch {
    return { ...DEFAULT_VOICE_PREFS }
  }
}

export function saveVoicePrefs(patch: Partial<VoicePrefs>): VoicePrefs {
  const next: VoicePrefs = {
    ...loadVoicePrefs(),
    ...patch,
  }
  next.rate = clampVoiceRate(next.rate)
  try {
    localStorage.setItem(STORAGE_KEY, JSON.stringify(next))
    window.dispatchEvent(new CustomEvent(PREFS_EVENT, { detail: next }))
  } catch {
    // ignore storage quota errors
  }
  return next
}

export async function fetchTTSStatus(): Promise<TTSStatus> {
  try {
    const res = await fetch('/api/v1/tts', { credentials: 'same-origin' })
    if (!res.ok) return { available: false, engine: 'pocket-tts', voices: DEFAULT_POCKET_VOICES, default_voice: 'alba' }
    const data = await res.json() as Partial<TTSStatus>
    return {
      available: !!data.available,
      engine: data.engine || 'pocket-tts',
      voices: Array.isArray(data.voices) && data.voices.length ? data.voices : DEFAULT_POCKET_VOICES,
      default_voice: data.default_voice || 'alba',
    }
  } catch {
    return { available: false, engine: 'pocket-tts', voices: DEFAULT_POCKET_VOICES, default_voice: 'alba' }
  }
}

/** Resolves which backend actually speaks for the current engine preference and availability. */
export function resolveTTSEngine(
  pref: WebTTSEngine,
  hubReady: boolean,
  serverAvailable: boolean,
): 'hub-local' | 'pocket-tts' | 'browser' {
  if (pref === 'browser') return 'browser'
  if (pref === 'hub-local') return hubReady ? 'hub-local' : (serverAvailable ? 'pocket-tts' : 'browser')
  if (pref === 'server-tts') return serverAvailable ? 'pocket-tts' : (hubReady ? 'hub-local' : 'browser')
  // auto: prefer instant on-device Pocket Hub model -> server PocketTTS -> browser
  if (hubReady) return 'hub-local'
  if (serverAvailable) return 'pocket-tts'
  return 'browser'
}

export function subscribeVoicePrefs(cb: (prefs: VoicePrefs) => void): () => void {
  const onLocal = (e: Event) => cb((e as CustomEvent<VoicePrefs>).detail || loadVoicePrefs())
  const onStorage = (e: StorageEvent) => { if (e.key === STORAGE_KEY) cb(loadVoicePrefs()) }
  window.addEventListener(PREFS_EVENT, onLocal)
  window.addEventListener('storage', onStorage)
  return () => {
    window.removeEventListener(PREFS_EVENT, onLocal)
    window.removeEventListener('storage', onStorage)
  }
}

/** Strips markdown, code fences, links, tables, and URLs into clean spoken prose. */
export function cleanSpeechText(raw: string): string {
  let text = raw.replace(/\r\n/g, '\n')
  const hadCode = /```[\s\S]*?```/.test(text)
  text = text.replace(/```[\s\S]*?```/g, ' ')
  // Images ![alt](url) -> alt, links [label](url) -> label
  text = text.replace(/!\[([^\]]*)\]\([^)]+\)/g, '$1')
  text = text.replace(/\[([^\]]+)\]\([^)]+\)/g, '$1')
  // Bare and angle-bracket URLs
  text = text.replace(/<https?:\/\/[^>]+>/g, '')
  text = text.replace(/https?:\/\/\S+/g, '')
  // Markdown table separators and pipes
  text = text.replace(/^\s*\|?[\s:|-]+\|\s*$/gm, '')
  text = text.replace(/\|/g, ', ')
  // Horizontal rules
  text = text.replace(/^\s*([-*_])\1{2,}\s*$/gm, '')
  // Headings, blockquotes, list markers
  text = text.replace(/^\s{0,3}#{1,6}\s+/gm, '')
  text = text.replace(/^\s*>\s?/gm, '')
  text = text.replace(/^\s*[-*+•]\s+/gm, '')
  text = text.replace(/^\s*\d+[.)]\s+/gm, '')
  // Inline code and emphasis markers
  text = text.replace(/`/g, '')
  text = text.replace(/\*\*/g, '')
  text = text.replace(/__/g, '')
  text = text.replace(/~~/g, '')
  text = text.replace(/(?<!\w)\*(?=\w)|(?<=\w)\*(?!\w)/g, '')
  // Paragraph breaks -> pause, single newlines -> space
  text = text.replace(/\n{2,}/g, '. ')
  text = text.replace(/\n/g, ' ')
  text = text.replace(/\.\s*\./g, '.')
  text = text.replace(/\s+/g, ' ').trim()

  if (!text && hadCode) return 'I shared a code snippet in the chat.'
  return text
}

/** Splits growing streaming markdown into speakable sentences and long clauses without speaking code blocks. */
export class SentenceStreamSplitter {
  private consumed = 0
  private inCodeFence = false
  private sawCodeFence = false
  private emittedAny = false

  reset() {
    this.consumed = 0
    this.inCodeFence = false
    this.sawCodeFence = false
    this.emittedAny = false
  }

  consume(fullText: string): string[] {
    if (fullText.length <= this.consumed) return []
    const tail = fullText.slice(this.consumed)
    const out: string[] = []
    let cursor = 0
    let segStart = 0

    while (cursor < tail.length) {
      if (tail.startsWith('```', cursor)) {
        if (!this.inCodeFence) {
          const before = tail.slice(segStart, cursor)
          const cleaned = this.cleanIfAny(before)
          if (cleaned) out.push(cleaned)
          this.inCodeFence = true
          this.sawCodeFence = true
        } else {
          this.inCodeFence = false
        }
        cursor += 3
        segStart = cursor
        continue
      }

      if (!this.inCodeFence) {
        const ch = tail[cursor]
        const next = tail[cursor + 1]

        // Paragraph break
        if (ch === '\n' && next === '\n') {
          const cleaned = this.cleanIfAny(tail.slice(segStart, cursor))
          if (cleaned) out.push(cleaned)
          cursor += 2
          segStart = cursor
          continue
        }

        // Sentence boundary
        if ((ch === '.' || ch === '!' || ch === '?') && (next === ' ' || next === '\n')) {
          const piece = tail.slice(segStart, cursor + 1)
          if (piece.trim().length >= 8) {
            const cleaned = this.cleanIfAny(piece)
            if (cleaned) out.push(cleaned)
            cursor += 2
            segStart = cursor
            continue
          }
        }

        // Clause boundary for long streaming sentences so TTS begins early
        if ((ch === ',' || ch === ';' || ch === ':' || ch === '—') && next === ' ') {
          const piece = tail.slice(segStart, cursor + 1)
          if (piece.trim().length >= 65) {
            const cleaned = this.cleanIfAny(piece)
            if (cleaned) out.push(cleaned)
            cursor += 2
            segStart = cursor
            continue
          }
        }
      }
      cursor += 1
    }

    this.consumed += segStart
    return out
  }

  flush(fullText: string): string[] {
    if (fullText.length <= this.consumed) {
      if (!this.emittedAny && this.sawCodeFence) {
        this.emittedAny = true
        return ['I shared a code snippet in the chat.']
      }
      return []
    }
    const tail = fullText.slice(this.consumed)
    this.consumed = fullText.length
    if (this.inCodeFence) {
      this.inCodeFence = false
      if (!this.emittedAny) {
        this.emittedAny = true
        return ['I shared a code snippet in the chat.']
      }
      return []
    }
    const cleaned = this.cleanIfAny(tail)
    if (cleaned) return [cleaned]
    if (!this.emittedAny && this.sawCodeFence) {
      this.emittedAny = true
      return ['I shared a code snippet in the chat.']
    }
    return []
  }

  private cleanIfAny(raw: string): string | null {
    const cleaned = cleanSpeechText(raw)
    if (!cleaned) return null
    this.emittedAny = true
    return cleaned
  }
}

const NOVELTY_VOICES = /albert|bad news|bahh|bells|boing|bubbles|cellos|deranged|good news|hysterical|jester|junior|kathy|organ|superstar|trinoids|whisper|wobble|zarvox/i

export function listSpeechVoices(): SpeechSynthesisVoice[] {
  if (typeof window === 'undefined' || !('speechSynthesis' in window)) return []
  return window.speechSynthesis.getVoices().filter(v => !NOVELTY_VOICES.test(v.name))
}

export function pickBestVoice(voices: SpeechSynthesisVoice[], preferredURI: string): SpeechSynthesisVoice | null {
  if (!voices.length) return null
  if (preferredURI) {
    const exact = voices.find(v => v.voiceURI === preferredURI)
    if (exact) return exact
  }
  const navLang = (typeof navigator !== 'undefined' ? navigator.language : 'en-US').toLowerCase()
  const baseLang = navLang.split('-')[0] || 'en'
  const matches = voices.filter(v => v.lang.toLowerCase().startsWith(baseLang))
  const pool = matches.length ? matches : voices.filter(v => v.lang.toLowerCase().startsWith('en'))
  const candidates = pool.length ? pool : voices
  // Prefer high-quality natural/enhanced/Siri/Google voices over robotic defaults
  const preferred = candidates.find(v => /premium|enhanced|natural|neural|siri|google|samantha|ava|allison|daniel/i.test(v.name))
  return preferred || candidates.find(v => v.default) || candidates[0] || null
}

type SpeakerPrefs = Pick<VoicePrefs, 'voiceURI' | 'rate'> & Partial<Pick<VoicePrefs, 'ttsEngine' | 'pocketVoice'>>

interface ServerQueueItem {
  text: string
  prefs: SpeakerPrefs
  ctrl: AbortController
  blobPromise: Promise<Blob | null>
}

function setPreservesPitch(el: HTMLAudioElement) {
  const a = el as HTMLAudioElement & { preservesPitch?: boolean; mozPreservesPitch?: boolean; webkitPreservesPitch?: boolean }
  if ('preservesPitch' in a) a.preservesPitch = true
  if ('webkitPreservesPitch' in a) a.webkitPreservesPitch = true
  if ('mozPreservesPitch' in a) a.mozPreservesPitch = true
}

/**
 * Streams sentences through:
 *  1) Pocket Hub on-device Neural Engine PocketTTS (`window.pocketHub.tts`) when downloaded (~80 ms latency)
 *  2) Server Kyutai PocketTTS (`POST /api/v1/tts` -> HTMLAudioElement)
 *  3) Browser `speechSynthesis` fallback
 */
export class WebVoiceSpeaker {
  private pending = 0
  private closed = false
  private token = 0
  private keepAlive: number | null = null
  private pulseTimer: number | null = null
  private phase = 0
  private serverQueue: ServerQueueItem[] = []
  private draining = false
  private audio: HTMLAudioElement | null = null
  private activeUrl: string | null = null

  private usingHubLocal = false
  private hubStartedTurn = false
  private unsubHub: (() => void) | null = null

  /** Updated from GET /api/v1/tts and window.pocketHub.tts.status(). */
  serverAvailable = true
  hubLocalReady = false

  onLevel?: (level: number) => void
  onFinished?: () => void

  constructor() {
    const bridge = getHubTTSBridge()
    if (bridge) {
      this.unsubHub = bridge.onEvent(ev => {
        if (!this.usingHubLocal) return
        if (ev.type === 'level' && typeof ev.level === 'number') {
          this.onLevel?.(ev.level)
        } else if (ev.type === 'finished') {
          this.usingHubLocal = false
          this.hubStartedTurn = false
          this.onLevel?.(0)
          this.onFinished?.()
        }
      })
    }
  }

  dispose() {
    this.stop(false)
    this.unsubHub?.()
    this.unsubHub = null
  }

  private ensureAudio(): HTMLAudioElement | null {
    if (typeof window === 'undefined' || typeof Audio === 'undefined') return null
    if (!this.audio) {
      const el = new Audio()
      el.preload = 'auto'
      setPreservesPitch(el)
      this.audio = el
    }
    return this.audio
  }

  /** Call from a user gesture to unlock Safari/WKWebView audio playback. */
  unlock() {
    const el = this.ensureAudio()
    if (!el) return
    el.muted = true
    el.src = 'data:audio/wav;base64,UklGRigAAABXQVZFZm10IBIAAAABAAEARKwAAIhYAQACABAAAABkYXRhAgAAAAEA'
    void el.play().then(() => {
      el.pause()
      el.muted = false
    }).catch(() => {
      el.muted = false
    })
  }

  prewarm(voice?: string) {
    if (this.hubLocalReady) {
      getHubTTSBridge()?.prewarm(voice)
    }
  }

  beginTurn() {
    this.stop(false)
    this.token += 1
    this.pending = 0
    this.closed = false
    this.usingHubLocal = false
    this.hubStartedTurn = false
  }

  enqueue(sentence: string, prefs: SpeakerPrefs) {
    const trimmed = sentence.trim()
    if (!trimmed) return
    if (typeof window === 'undefined') return

    const mode = resolveTTSEngine(prefs.ttsEngine || 'auto', this.hubLocalReady, this.serverAvailable)
    if (mode === 'hub-local') {
      const bridge = getHubTTSBridge()
      if (bridge) {
        this.usingHubLocal = true
        if (!this.hubStartedTurn) {
          this.hubStartedTurn = true
          bridge.beginTurn({ voice: prefs.pocketVoice || 'alba', rate: clampVoiceRate(prefs.rate) })
        }
        bridge.enqueue(trimmed)
        return
      }
    }

    if (mode === 'pocket-tts' && typeof fetch === 'function') {
      this.enqueueServer(trimmed, prefs)
    } else {
      this.enqueueBrowser(trimmed, prefs)
    }
  }

  private enqueueServer(trimmed: string, prefs: SpeakerPrefs) {
    const tok = this.token
    const ctrl = new AbortController()
    const voice = prefs.pocketVoice || 'alba'
    this.pending += 1
    this.startPulse()

    const blobPromise: Promise<Blob | null> = fetch('/api/v1/tts', {
      method: 'POST',
      credentials: 'same-origin',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ text: trimmed, voice }),
      signal: ctrl.signal,
    })
      .then(res => (res.ok ? res.blob() : null))
      .catch(() => null)

    this.serverQueue.push({ text: trimmed, prefs, ctrl, blobPromise })
    if (!this.draining) {
      void this.drainServerQueue(tok)
    }
  }

  private async drainServerQueue(tok: number) {
    this.draining = true
    while (this.token === tok && this.serverQueue.length > 0) {
      const item = this.serverQueue.shift()!
      const blob = await item.blobPromise
      if (this.token !== tok) break
      if (blob && blob.size > 44) {
        const played = await this.playBlob(blob, clampVoiceRate(item.prefs.rate), tok)
        if (this.token !== tok) break
        if (!played) {
          this.enqueueBrowser(item.text, item.prefs)
        }
      } else {
        this.enqueueBrowser(item.text, item.prefs)
      }
      if (this.token !== tok) break
      this.pending = Math.max(0, this.pending - 1)
    }
    this.draining = false
    if (this.token === tok) {
      this.checkDone()
    }
  }

  private playBlob(blob: Blob, rate: number, tok: number): Promise<boolean> {
    return new Promise(resolve => {
      const el = this.ensureAudio()
      if (!el || this.token !== tok) { resolve(false); return }
      if (this.activeUrl) { URL.revokeObjectURL(this.activeUrl); this.activeUrl = null }
      const url = URL.createObjectURL(blob)
      this.activeUrl = url
      let settled = false
      const finish = (ok: boolean) => {
        if (settled) return
        settled = true
        el.onended = null
        el.onerror = null
        if (this.activeUrl === url) { URL.revokeObjectURL(url); this.activeUrl = null }
        resolve(ok)
      }
      el.onended = () => finish(true)
      el.onerror = () => finish(false)
      el.muted = false
      el.volume = 1
      el.src = url
      setPreservesPitch(el)
      el.playbackRate = rate
      el.play().then(() => {
        setPreservesPitch(el)
        el.playbackRate = rate
      }).catch(() => finish(false))
    })
  }

  private enqueueBrowser(trimmed: string, prefs: SpeakerPrefs) {
    if (typeof window === 'undefined' || !('speechSynthesis' in window)) return
    const synth = window.speechSynthesis
    const tok = this.token
    const u = new SpeechSynthesisUtterance(trimmed)
    const voice = pickBestVoice(listSpeechVoices(), prefs.voiceURI)
    if (voice) {
      u.voice = voice
      u.lang = voice.lang
    }
    u.rate = clampVoiceRate(prefs.rate)
    u.volume = 1

    this.pending += 1
    this.startPulse()
    this.startSpeechKeepAlive()

    const done = () => {
      if (this.token !== tok) return
      this.pending = Math.max(0, this.pending - 1)
      this.checkDone()
    }
    u.onend = done
    u.onerror = done
    synth.speak(u)
  }

  finishTurn() {
    this.closed = true
    if (this.usingHubLocal) {
      getHubTTSBridge()?.finishTurn()
      return
    }
    this.checkDone()
  }

  stop(notify = false) {
    this.token += 1
    this.pending = 0
    this.closed = false
    this.draining = false
    if (this.usingHubLocal || this.hubStartedTurn) {
      this.usingHubLocal = false
      this.hubStartedTurn = false
      getHubTTSBridge()?.stop()
    }
    for (const item of this.serverQueue) {
      try { item.ctrl.abort() } catch { /* ignore */ }
    }
    this.serverQueue = []
    if (this.audio) {
      this.audio.onended = null
      this.audio.onerror = null
      try { this.audio.pause() } catch { /* ignore */ }
      this.audio.removeAttribute('src')
      try { this.audio.load() } catch { /* ignore */ }
    }
    if (this.activeUrl) {
      URL.revokeObjectURL(this.activeUrl)
      this.activeUrl = null
    }
    this.stopTimers()
    this.onLevel?.(0)
    if (typeof window !== 'undefined' && 'speechSynthesis' in window) {
      try { window.speechSynthesis.cancel() } catch { /* ignore */ }
    }
    if (notify) this.onFinished?.()
  }

  private checkDone() {
    if (!this.closed || this.pending > 0 || this.draining || this.serverQueue.length > 0) return
    this.stopTimers()
    this.onLevel?.(0)
    this.onFinished?.()
  }

  private startPulse() {
    if (this.pulseTimer === null && typeof window !== 'undefined') {
      this.pulseTimer = window.setInterval(() => {
        this.phase += 0.35
        this.onLevel?.(0.32 + 0.36 * Math.abs(Math.sin(this.phase)))
      }, 75)
    }
  }

  private startSpeechKeepAlive() {
    if (this.keepAlive === null && typeof window !== 'undefined') {
      this.keepAlive = window.setInterval(() => {
        const s = window.speechSynthesis
        if (s.speaking && !s.paused) {
          s.pause()
          s.resume()
        }
      }, 10_000)
    }
  }

  private stopTimers() {
    if (this.pulseTimer !== null) { clearInterval(this.pulseTimer); this.pulseTimer = null }
    if (this.keepAlive !== null) { clearInterval(this.keepAlive); this.keepAlive = null }
  }
}

let testSpeaker: WebVoiceSpeaker | null = null

export function speakVoiceTest(prefs: SpeakerPrefs, serverAvailable = true, hubLocalReady = false) {
  if (typeof window === 'undefined') return
  const mode = resolveTTSEngine(prefs.ttsEngine || 'auto', hubLocalReady, serverAvailable)
  if (mode === 'hub-local') {
    const bridge = getHubTTSBridge()
    if (bridge) {
      bridge.test({ voice: prefs.pocketVoice || 'alba', rate: clampVoiceRate(prefs.rate) })
      return
    }
  }
  if (!testSpeaker) testSpeaker = new WebVoiceSpeaker()
  testSpeaker.serverAvailable = serverAvailable
  testSpeaker.hubLocalReady = hubLocalReady
  testSpeaker.beginTurn()
  testSpeaker.enqueue('Testing voice playback speed on Pocket AI.', prefs)
  testSpeaker.finishTurn()
}
