// Voice conversation helpers: markdown-to-speech cleaning, incremental sentence
// splitting for SSE streaming, browser speechSynthesis playback, and saved preferences.

export interface VoicePrefs {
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
    return {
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

/** Wraps browser speechSynthesis for streaming sentence queues, rate control, and clean barge-in. */
export class WebVoiceSpeaker {
  private pending = 0
  private closed = false
  private token = 0
  private keepAlive: number | null = null
  private pulseTimer: number | null = null
  private phase = 0

  onLevel?: (level: number) => void
  onFinished?: () => void

  beginTurn() {
    this.stop(false)
    this.token += 1
    this.pending = 0
    this.closed = false
  }

  enqueue(sentence: string, prefs: Pick<VoicePrefs, 'voiceURI' | 'rate'>) {
    const trimmed = sentence.trim()
    if (!trimmed) return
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
    this.startPulseAndKeepAlive()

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
    this.checkDone()
  }

  stop(notify = false) {
    this.token += 1
    this.pending = 0
    this.closed = false
    this.stopTimers()
    this.onLevel?.(0)
    if (typeof window !== 'undefined' && 'speechSynthesis' in window) {
      try { window.speechSynthesis.cancel() } catch { /* ignore */ }
    }
    if (notify) this.onFinished?.()
  }

  private checkDone() {
    if (!this.closed || this.pending > 0) return
    this.stopTimers()
    this.onLevel?.(0)
    this.onFinished?.()
  }

  private startPulseAndKeepAlive() {
    if (this.pulseTimer === null && typeof window !== 'undefined') {
      this.pulseTimer = window.setInterval(() => {
        this.phase += 0.35
        this.onLevel?.(0.32 + 0.36 * Math.abs(Math.sin(this.phase)))
      }, 75)
    }
    // Chrome pauses long speechSynthesis queues around 15s unless nudged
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

export function speakVoiceTest(prefs: Pick<VoicePrefs, 'voiceURI' | 'rate'>) {
  if (typeof window === 'undefined' || !('speechSynthesis' in window)) return
  window.speechSynthesis.cancel()
  const u = new SpeechSynthesisUtterance('Testing voice playback speed on Pocket AI.')
  const voice = pickBestVoice(listSpeechVoices(), prefs.voiceURI)
  if (voice) { u.voice = voice; u.lang = voice.lang }
  u.rate = clampVoiceRate(prefs.rate)
  u.volume = 1
  window.speechSynthesis.speak(u)
}
