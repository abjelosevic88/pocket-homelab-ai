// Full-screen Voice Conversation Mode overlay for any Pocket AI web chat:
// listens (via Pocket Voice on your server or browser SpeechRecognition),
// detects pauses hands-free, sends straight into this thread, streams the
// agent's reply sentence-by-sentence into speechSynthesis, and loops back.
import { useCallback, useEffect, useRef, useState } from 'react'
import { api, upload, V1 } from '../lib/api'
import { threadTitle } from '../lib/format'
import type { Item, Thread } from '../lib/types'
import {
  clampVoiceRate,
  cleanSpeechText,
  DEFAULT_POCKET_VOICES,
  EMPTY_HUB_TTS,
  fetchHubTTSStatus,
  fetchTTSStatus,
  formatVoiceRate,
  getHubTTSBridge,
  type HubTTSStatus,
  listSpeechVoices,
  loadVoicePrefs,
  normalizeHubTTSStatus,
  resolveTTSEngine,
  saveVoicePrefs,
  SentenceStreamSplitter,
  speakVoiceTest,
  subscribeVoicePrefs,
  type TTSStatus,
  type VoicePrefs,
  type WebTTSEngine,
  WebVoiceSpeaker,
} from '../lib/voice'
import { Icon } from './icons'
import { RequestCard } from './RequestCard'
import { errMsg } from './ui'

type Phase = 'idle' | 'listening' | 'transcribing' | 'waiting' | 'speaking'

interface SpeechEventLike {
  resultIndex: number
  results: ArrayLike<{ isFinal: boolean; 0: { transcript: string } }>
}
interface SpeechRecLike {
  lang: string
  continuous: boolean
  interimResults: boolean
  onresult: ((e: SpeechEventLike) => void) | null
  onerror: ((e: { error: string }) => void) | null
  onend: (() => void) | null
  start: () => void
  stop: () => void
  abort: () => void
}
type SpeechCtor = new () => SpeechRecLike

function pickRecordMime(): string {
  if (typeof MediaRecorder === 'undefined') return 'audio/webm'
  const list = ['audio/webm;codecs=opus', 'audio/webm', 'audio/mp4', 'audio/ogg;codecs=opus']
  return list.find(t => MediaRecorder.isTypeSupported(t)) || ''
}

function recordExt(mime: string): string {
  if (mime.includes('mp4')) return 'm4a'
  if (mime.includes('ogg')) return 'ogg'
  return 'webm'
}

interface Props {
  thread?: Thread
  title?: string
  items?: Item[]
  pending?: Item[]
  onSend: (text: string, sendNow: boolean) => Promise<boolean>
  onInterrupt?: () => Promise<void>
  onRequestDone?: (key: string) => void
  onClose: () => void
}

export function VoiceMode({ thread, title, items = [], pending = [], onSend, onInterrupt, onRequestDone, onClose }: Props) {
  const [phase, setPhase] = useState<Phase>('idle')
  const [level, setLevel] = useState(0)
  const [heardSpeech, setHeardSpeech] = useState(false)
  const [userText, setUserText] = useState('')
  const [liveText, setLiveText] = useState('')
  const [agentText, setAgentText] = useState('')
  const [statusNote, setStatusNote] = useState('')
  const [error, setError] = useState<string | null>(null)
  const [viaVoice, setViaVoice] = useState<boolean | null>(null)
  const [settingsOpen, setSettingsOpen] = useState(false)
  const [prefs, setPrefs] = useState<VoicePrefs>(() => loadVoicePrefs())
  const [voices, setVoices] = useState<SpeechSynthesisVoice[]>(() => listSpeechVoices())
  const [ttsStatus, setTtsStatus] = useState<TTSStatus>({
    available: true,
    engine: 'pocket-tts',
    voices: DEFAULT_POCKET_VOICES,
    default_voice: 'alba',
  })
  const [hubTTS, setHubTTS] = useState<HubTTSStatus>(EMPTY_HUB_TTS)
  const [dismissedHubBanner, setDismissedHubBanner] = useState(false)

  // Latest state refs for async callbacks
  const activeRef = useRef(true)
  const phaseRef = useRef<Phase>('idle')
  const prefsRef = useRef(prefs)
  prefsRef.current = prefs
  const threadRef = useRef(thread)
  threadRef.current = thread
  const itemsRef = useRef(items)
  itemsRef.current = items
  const pendingRef = useRef(pending)
  pendingRef.current = pending
  const viaVoiceRef = useRef<boolean | null>(viaVoice)
  viaVoiceRef.current = viaVoice
  const onSendRef = useRef(onSend)
  onSendRef.current = onSend
  const onInterruptRef = useRef(onInterrupt)
  onInterruptRef.current = onInterrupt
  const bootedRef = useRef(false)

  const turnTokenRef = useRef(0)
  const sentFirstRef = useRef(false)
  const baselineKeysRef = useRef<Set<string>>(new Set())
  const splitterRef = useRef(new SentenceStreamSplitter())
  const speakerRef = useRef<WebVoiceSpeaker | null>(null)

  // Recording & metering refs
  const mediaStreamRef = useRef<MediaStream | null>(null)
  const recorderRef = useRef<MediaRecorder | null>(null)
  const audioCtxRef = useRef<AudioContext | null>(null)
  const meterTimerRef = useRef<number | null>(null)
  const speechRecRef = useRef<SpeechRecLike | null>(null)
  const silenceTimerRef = useRef<number | null>(null)
  const liveTranscriptRef = useRef('')
  const heardSpeechRef = useRef(false)
  const watchTimerRef = useRef<number | null>(null)
  const reopenTimerRef = useRef<number | null>(null)

  const setPhaseSync = useCallback((next: Phase) => {
    phaseRef.current = next
    setPhase(next)
  }, [])

  const updatePrefs = useCallback((patch: Partial<VoicePrefs>) => {
    setPrefs(saveVoicePrefs(patch))
  }, [])

  // Subscribe to voice list & saved prefs
  useEffect(() => {
    const unsub = subscribeVoicePrefs(setPrefs)
    const refreshVoices = () => setVoices(listSpeechVoices())
    refreshVoices()
    if (typeof window !== 'undefined' && 'speechSynthesis' in window) {
      window.speechSynthesis.addEventListener?.('voiceschanged', refreshVoices)
    }
    return () => {
      unsub()
      if (typeof window !== 'undefined' && 'speechSynthesis' in window) {
        window.speechSynthesis.removeEventListener?.('voiceschanged', refreshVoices)
      }
    }
  }, [])

  // Escape closes Voice Mode
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape') {
        if (settingsOpen) setSettingsOpen(false)
        else onClose()
      }
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [onClose, settingsOpen])

  const clearTimers = useCallback(() => {
    if (meterTimerRef.current !== null) { clearInterval(meterTimerRef.current); meterTimerRef.current = null }
    if (silenceTimerRef.current !== null) { clearTimeout(silenceTimerRef.current); silenceTimerRef.current = null }
    if (watchTimerRef.current !== null) { clearInterval(watchTimerRef.current); watchTimerRef.current = null }
    if (reopenTimerRef.current !== null) { clearTimeout(reopenTimerRef.current); reopenTimerRef.current = null }
  }, [])

  const stopRecording = useCallback((discard: boolean) => {
    if (meterTimerRef.current !== null) { clearInterval(meterTimerRef.current); meterTimerRef.current = null }
    if (silenceTimerRef.current !== null) { clearTimeout(silenceTimerRef.current); silenceTimerRef.current = null }

    const rec = speechRecRef.current
    speechRecRef.current = null
    if (rec) {
      rec.onresult = null
      rec.onerror = null
      rec.onend = null
      try { if (discard) rec.abort(); else rec.stop() } catch { /* ignore */ }
    }

    const mr = recorderRef.current
    recorderRef.current = null
    if (mr) {
      if (discard) mr.onstop = null
      if (mr.state === 'recording') {
        try { mr.stop() } catch { /* ignore */ }
      }
    }

    const stream = mediaStreamRef.current
    mediaStreamRef.current = null
    if (stream) stream.getTracks().forEach(t => t.stop())

    const ctx = audioCtxRef.current
    audioCtxRef.current = null
    if (ctx) { void ctx.close().catch(() => {}) }

    setLevel(0)
  }, [])

  const newTurnAssistantText = useCallback(() => {
    return itemsRef.current
      .filter(it => it.kind === 'assistant' && !baselineKeysRef.current.has(it.key))
      .map(it => it.text || '')
      .join('\n\n')
  }, [])

  // Forward declarations via refs so callbacks can loop cleanly
  const startListeningRef = useRef<() => void>(() => {})

  const handleSpeakerFinished = useCallback(() => {
    if (!activeRef.current) return
    if (prefsRef.current.handsFree) {
      const tok = turnTokenRef.current
      setPhaseSync('idle')
      setStatusNote('Listening next…')
      reopenTimerRef.current = window.setTimeout(() => {
        if (!activeRef.current || turnTokenRef.current !== tok) return
        startListeningRef.current()
      }, 180)
    } else {
      setPhaseSync('idle')
      setStatusNote('Tap to speak')
    }
  }, [setPhaseSync])

  // Initialize speaker once
  useEffect(() => {
    const sp = new WebVoiceSpeaker()
    sp.onLevel = lvl => { if (phaseRef.current === 'speaking') setLevel(lvl) }
    sp.onFinished = () => handleSpeakerFinished()
    speakerRef.current = sp
    return () => {
      activeRef.current = false
      clearTimers()
      stopRecording(true)
      sp.stop(false)
    }
  }, [clearTimers, handleSpeakerFinished, stopRecording])

  const startWatchReply = useCallback((tok: number) => {
    if (watchTimerRef.current !== null) clearInterval(watchTimerRef.current)
    let sawBusy = threadRef.current?.status === 'running' || threadRef.current?.status === 'waiting'
    let startedSpeaking = false
    const startedAt = Date.now()

    watchTimerRef.current = window.setInterval(() => {
      if (!activeRef.current || turnTokenRef.current !== tok) {
        if (watchTimerRef.current !== null) { clearInterval(watchTimerRef.current); watchTimerRef.current = null }
        return
      }
      const st = threadRef.current?.status ?? 'idle'
      const hasPending = pendingRef.current.length > 0
      if (st === 'running' || st === 'waiting') sawBusy = true

      const replyText = newTurnAssistantText()
      if (replyText) {
        setAgentText(cleanSpeechText(replyText))
        const ready = splitterRef.current.consume(replyText)
        for (const sentence of ready) {
          if (!startedSpeaking) {
            startedSpeaking = true
            setPhaseSync('speaking')
            setStatusNote('Speaking…')
            speakerRef.current?.beginTurn()
          }
          speakerRef.current?.enqueue(sentence, prefsRef.current)
        }
      }

      if (!startedSpeaking) {
        if (hasPending) setStatusNote('Waiting for your approval…')
        else if (sawBusy) setStatusNote('Thinking…')
      }

      const done = (st === 'idle' || st === 'error') && !hasPending && (sawBusy || !!replyText || Date.now() - startedAt > 12_000)
      if (done) {
        if (watchTimerRef.current !== null) { clearInterval(watchTimerRef.current); watchTimerRef.current = null }
        const finalText = newTurnAssistantText()
        if (finalText) setAgentText(cleanSpeechText(finalText))
        const tail = splitterRef.current.flush(finalText)
        for (const sentence of tail) {
          if (!startedSpeaking) {
            startedSpeaking = true
            setPhaseSync('speaking')
            setStatusNote('Speaking…')
            speakerRef.current?.beginTurn()
          }
          speakerRef.current?.enqueue(sentence, prefsRef.current)
        }
        if (startedSpeaking) {
          speakerRef.current?.finishTurn()
        } else if (st === 'error' && threadRef.current?.error) {
          setError(threadRef.current.error)
          setPhaseSync('idle')
          setStatusNote('')
        } else {
          handleSpeakerFinished()
        }
      }
    }, 50)
  }, [handleSpeakerFinished, newTurnAssistantText, setPhaseSync])

  const sendUserTurn = useCallback(async (spoken: string) => {
    const tok = turnTokenRef.current
    setUserText(spoken)
    setLiveText('')
    setAgentText('')
    setPhaseSync('waiting')
    setStatusNote('Sending…')

    baselineKeysRef.current = new Set(itemsRef.current.map(it => it.key))
    splitterRef.current.reset()
    speakerRef.current?.prewarm(prefsRef.current.pocketVoice)

    const outgoing = prefsRef.current.shortReplies
      ? `${sentFirstRef.current
          ? '[Voice mode: reply in 1–2 short spoken sentences, plain speech.]'
          : '[Voice mode: reply in 1–2 short spoken sentences. Plain conversational speech only — no markdown, lists, code blocks, or links.]'}\n\n${spoken}`
      : spoken
    sentFirstRef.current = true

    const ok = await onSendRef.current(outgoing, true)
    if (!activeRef.current || turnTokenRef.current !== tok) return
    if (!ok) {
      setError('Could not send message.')
      setPhaseSync('idle')
      setStatusNote('')
      return
    }
    setStatusNote('Thinking…')
    startWatchReply(tok)
  }, [setPhaseSync, startWatchReply])

  const finishVoiceRecording = useCallback(() => {
    if (phaseRef.current !== 'listening') return
    if (viaVoiceRef.current) {
      // Stopping MediaRecorder triggers its onstop handler which uploads to /api/v1/dictation
      const mr = recorderRef.current
      if (meterTimerRef.current !== null) { clearInterval(meterTimerRef.current); meterTimerRef.current = null }
      if (mr && mr.state === 'recording') {
        try { mr.stop() } catch { /* ignore */ }
      }
      setLevel(0)
    } else {
      const text = liveTranscriptRef.current.trim()
      stopRecording(false)
      if (!text) {
        if (prefsRef.current.handsFree && activeRef.current) startListeningRef.current()
        else { setPhaseSync('idle'); setStatusNote('Tap to speak') }
        return
      }
      void sendUserTurn(text)
    }
  }, [sendUserTurn, setPhaseSync, stopRecording])

  const startPocketVoiceRecording = useCallback(async (tok: number) => {
    if (!navigator.mediaDevices?.getUserMedia || typeof MediaRecorder === 'undefined') {
      setError('This browser cannot record audio from the microphone.')
      setPhaseSync('idle')
      return
    }
    let stream: MediaStream
    try {
      stream = await navigator.mediaDevices.getUserMedia({
        audio: { echoCancellation: true, noiseSuppression: true, autoGainControl: true },
      })
    } catch {
      if (turnTokenRef.current === tok) {
        setError('Allow microphone access in your browser to use Voice Mode.')
        setPhaseSync('idle')
      }
      return
    }
    if (!activeRef.current || turnTokenRef.current !== tok) {
      stream.getTracks().forEach(t => t.stop())
      return
    }
    mediaStreamRef.current = stream

    const mime = pickRecordMime()
    const chunks: Blob[] = []
    const mr = mime ? new MediaRecorder(stream, { mimeType: mime }) : new MediaRecorder(stream)
    recorderRef.current = mr
    mr.ondataavailable = e => { if (e.data.size > 0) chunks.push(e.data) }
    mr.onstop = async () => {
      stream.getTracks().forEach(t => t.stop())
      if (mediaStreamRef.current === stream) mediaStreamRef.current = null
      const ctx = audioCtxRef.current
      audioCtxRef.current = null
      if (ctx) { void ctx.close().catch(() => {}) }

      if (!activeRef.current || turnTokenRef.current !== tok) return
      if (!chunks.length) {
        if (prefsRef.current.handsFree) startListeningRef.current()
        else setPhaseSync('idle')
        return
      }

      setPhaseSync('transcribing')
      setStatusNote('Writing it out…')
      try {
        const type = mr.mimeType || mime || 'audio/webm'
        const file = new File(chunks, `voice.${recordExt(type)}`, { type })
        const r = await upload<{ text: string }>(`${V1}/dictation`, 'file', file)
        if (!activeRef.current || turnTokenRef.current !== tok) return
        const spoken = (r.text || '').trim()
        if (!spoken) {
          if (prefsRef.current.handsFree) startListeningRef.current()
          else { setPhaseSync('idle'); setStatusNote('Didn’t catch that') }
          return
        }
        await sendUserTurn(spoken)
      } catch (e) {
        if (!activeRef.current || turnTokenRef.current !== tok) return
        setError(`Dictation: ${errMsg(e)}`)
        setPhaseSync('idle')
        setStatusNote('')
      }
    }

    // Set up Web Audio analyser for live orb animation + adaptive silence detection
    try {
      const AudioCtx = window.AudioContext || (window as unknown as { webkitAudioContext: typeof AudioContext }).webkitAudioContext
      const ctx = new AudioCtx()
      if (ctx.state === 'suspended') { void ctx.resume().catch(() => {}) }
      audioCtxRef.current = ctx
      const src = ctx.createMediaStreamSource(stream)
      const analyser = ctx.createAnalyser()
      analyser.fftSize = 1024
      src.connect(analyser)
      const buf = new Float32Array(analyser.fftSize)

      let noiseFloorDB = -50
      let speechTicks = 0
      let silenceTicks = 0
      let speechTotalTicks = 0
      const startedAt = Date.now()

      meterTimerRef.current = window.setInterval(() => {
        if (!activeRef.current || turnTokenRef.current !== tok || phaseRef.current !== 'listening') return
        analyser.getFloatTimeDomainData(buf)
        let sum = 0
        for (let i = 0; i < buf.length; i += 2) sum += buf[i] * buf[i]
        const rms = Math.sqrt(sum / Math.max(1, buf.length / 2))
        const db = 20 * Math.log10(Math.max(rms, 0.00001))
        const norm = Math.min(1, Math.max(0, (db + 55) / 45))
        setLevel(norm)

        if (!heardSpeechRef.current) {
          if (db < noiseFloorDB) noiseFloorDB = noiseFloorDB * 0.8 + db * 0.2
          else if (db < noiseFloorDB + 8) noiseFloorDB = noiseFloorDB * 0.96 + db * 0.04
          noiseFloorDB = Math.max(-58, Math.min(-34, noiseFloorDB))
        }

        const startThreshold = Math.max(noiseFloorDB + 11, -38)
        const stopThreshold = Math.max(noiseFloorDB + 4, -46)

        if (db >= startThreshold) {
          speechTicks += 1
          silenceTicks = 0
          if (speechTicks >= 4) {
            heardSpeechRef.current = true
            setHeardSpeech(true)
            speechTotalTicks += 1
          }
        } else if (heardSpeechRef.current) {
          if (db >= stopThreshold) {
            silenceTicks = 0
            speechTotalTicks += 1
          } else {
            silenceTicks += 1
          }
          if (prefsRef.current.handsFree && silenceTicks >= 38 && speechTotalTicks >= 5) {
            finishVoiceRecording()
            return
          }
        } else {
          speechTicks = 0
        }

        if (Date.now() - startedAt > 90_000) {
          if (heardSpeechRef.current) finishVoiceRecording()
          else { stopRecording(true); setPhaseSync('idle'); setStatusNote('Paused') }
        }
      }, 50)
    } catch {
      // Metering failed: still record cleanly in manual tap-to-send mode
    }

    mr.start()
  }, [finishVoiceRecording, sendUserTurn, setPhaseSync, stopRecording])

  const startBrowserSpeech = useCallback((tok: number) => {
    const win = window as unknown as { SpeechRecognition?: SpeechCtor; webkitSpeechRecognition?: SpeechCtor }
    const Speech = win.SpeechRecognition || win.webkitSpeechRecognition
    if (!Speech) {
      setError('Browser speech recognition is not supported here. Link Pocket Voice in Pocket Core to dictate in any browser.')
      setPhaseSync('idle')
      return
    }
    const r = new Speech()
    r.lang = navigator.language || 'en-US'
    r.continuous = true
    r.interimResults = true
    let finals = ''

    const bumpSilenceTimer = () => {
      if (silenceTimerRef.current !== null) clearTimeout(silenceTimerRef.current)
      if (!prefsRef.current.handsFree) return
      silenceTimerRef.current = window.setTimeout(() => {
        if (turnTokenRef.current === tok && phaseRef.current === 'listening' && liveTranscriptRef.current.trim()) {
          finishVoiceRecording()
        }
      }, 1900)
    }

    r.onresult = e => {
      if (turnTokenRef.current !== tok) return
      let interim = ''
      for (let i = e.resultIndex; i < e.results.length; i++) {
        const chunk = e.results[i][0].transcript
        if (e.results[i].isFinal) finals += (finals ? ' ' : '') + chunk.trim()
        else interim += chunk
      }
      const combined = (finals + (interim ? ' ' + interim : '')).trim()
      liveTranscriptRef.current = combined
      setLiveText(combined)
      if (combined) {
        heardSpeechRef.current = true
        setHeardSpeech(true)
        setLevel(0.55)
        bumpSilenceTimer()
      }
    }
    r.onerror = e => {
      if (turnTokenRef.current !== tok) return
      if (e.error !== 'aborted' && e.error !== 'no-speech') {
        setError(`Speech recognition: ${e.error}`)
        setPhaseSync('idle')
      }
    }
    r.onend = () => {
      if (!activeRef.current || turnTokenRef.current !== tok || phaseRef.current !== 'listening') return
      const text = liveTranscriptRef.current.trim()
      if (text) {
        void sendUserTurn(text)
      } else if (prefsRef.current.handsFree) {
        startListeningRef.current()
      } else {
        setPhaseSync('idle')
      }
    }
    speechRecRef.current = r
    try {
      r.start()
    } catch {
      setError('Could not start browser speech recognition.')
      setPhaseSync('idle')
    }
  }, [finishVoiceRecording, sendUserTurn, setPhaseSync])

  const startListening = useCallback(() => {
    if (!activeRef.current) return
    turnTokenRef.current += 1
    const tok = turnTokenRef.current
    clearTimers()
    speakerRef.current?.stop(false)
    stopRecording(true)

    setError(null)
    heardSpeechRef.current = false
    setHeardSpeech(false)
    liveTranscriptRef.current = ''
    setLiveText('')
    setPhaseSync('listening')
    setStatusNote(prefsRef.current.handsFree ? 'Listening…' : 'Listening — tap orb when done')

    if (viaVoiceRef.current) {
      void startPocketVoiceRecording(tok)
    } else {
      startBrowserSpeech(tok)
    }
  }, [clearTimers, setPhaseSync, startBrowserSpeech, startPocketVoiceRecording, stopRecording])

  startListeningRef.current = startListening

  // Boot once on mount: unlock WebKit audio + check Pocket Voice & PocketTTS status
  useEffect(() => {
    if (bootedRef.current) return
    bootedRef.current = true
    let cancelled = false
    speakerRef.current?.unlock()
    Promise.all([
      api.get<{ voice: boolean }>(`${V1}/dictation`).then(d => !!d?.voice).catch(() => false),
      fetchTTSStatus(),
      fetchHubTTSStatus(),
    ]).then(([hasVoice, tts, hub]) => {
        if (cancelled || !activeRef.current) return
        setTtsStatus(tts)
        setHubTTS(hub)
        if (speakerRef.current) {
          speakerRef.current.serverAvailable = tts.available
          speakerRef.current.hubLocalReady = hub.ready
          if (hub.ready) speakerRef.current.prewarm(prefsRef.current.pocketVoice)
        }
        setViaVoice(hasVoice)
        viaVoiceRef.current = hasVoice
        if (threadRef.current?.status === 'running') {
          const tok = ++turnTokenRef.current
          const list = itemsRef.current
          let lastUserIdx = -1
          for (let i = list.length - 1; i >= 0; i--) { if (list[i].kind === 'user') { lastUserIdx = i; break } }
          baselineKeysRef.current = new Set(list.slice(0, lastUserIdx + 1).map(it => it.key))
          splitterRef.current.reset()
          setPhaseSync('waiting')
          setStatusNote('Working…')
          startWatchReply(tok)
        } else {
          startListening()
        }
      })
    return () => { cancelled = true }
  // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [])

  const pause = () => {
    turnTokenRef.current += 1
    clearTimers()
    stopRecording(true)
    speakerRef.current?.stop(false)
    setPhaseSync('idle')
    setStatusNote('Paused')
  }

  const interruptSpeakingAndListen = () => {
    turnTokenRef.current += 1
    clearTimers()
    speakerRef.current?.stop(false)
    if (threadRef.current?.status === 'running') void onInterruptRef.current?.()
    startListening()
  }

  const interruptWaiting = async () => {
    turnTokenRef.current += 1
    clearTimers()
    speakerRef.current?.stop(false)
    await onInterruptRef.current?.()
    if (activeRef.current) startListening()
  }

  const replayLast = () => {
    const cleaned = cleanSpeechText(agentText)
    if (!cleaned) return
    clearTimers()
    stopRecording(true)
    setPhaseSync('speaking')
    setStatusNote('Speaking…')
    speakerRef.current?.beginTurn()
    speakerRef.current?.enqueue(cleaned, prefsRef.current)
    speakerRef.current?.finishTurn()
  }

  const handleOrbClick = () => {
    speakerRef.current?.unlock()
    if (phase === 'idle') {
      setError(null)
      startListening()
    } else if (phase === 'listening') {
      if (heardSpeech || liveText.trim()) finishVoiceRecording()
      else pause()
    } else if (phase === 'speaking') {
      interruptSpeakingAndListen()
    }
  }

  const phaseHeadline = phase === 'idle' ? (statusNote || 'Tap to speak')
    : phase === 'listening' ? (heardSpeech ? 'Listening…' : 'Speak now…')
    : phase === 'transcribing' ? 'Writing it out…'
    : phase === 'waiting' ? (statusNote || 'Thinking…')
    : 'Speaking…'

  const phaseHint = phase === 'idle' ? 'Continues right in this conversation'
    : phase === 'listening' ? (prefs.handsFree ? 'Pause to send, or click orb' : 'Click orb when done')
    : phase === 'transcribing' ? (viaVoice ? 'Pocket Voice' : 'Browser speech')
    : phase === 'waiting' ? 'Agent is working in this chat'
    : 'Click orb to interrupt and speak'

  const shownUser = phase === 'listening' && liveText ? liveText : userText
  const orbScale = phase === 'listening' || phase === 'speaking' ? 1 + Math.min(1, level) * 0.32 : 1
  const activeEngine = resolveTTSEngine(prefs.ttsEngine, hubTTS.ready, ttsStatus.available)
  const engineLabel = activeEngine === 'hub-local' ? 'On-device PocketTTS'
    : activeEngine === 'pocket-tts' ? 'PocketTTS (server)'
    : 'Browser voice'
  const pocketVoices = activeEngine === 'hub-local' ? hubTTS.voices : ttsStatus.voices
  const showHubDownloadBanner = hubTTS.supported && !hubTTS.ready && !dismissedHubBanner

  return (
    <div className={`voice-overlay phase-${phase}`} role="dialog" aria-modal="true" aria-label="Voice conversation">
      <div className="voice-top">
        <div className="voice-title-block">
          <div className="voice-title ellipsis">{thread ? threadTitle(thread) : (title || 'New voice chat')}</div>
          <div className="voice-sub">
            {viaVoice === null ? 'Connecting…' : viaVoice ? 'Pocket Voice' : 'Browser mic'}
            {' · '}
            {engineLabel}
            {' · '}
            {formatVoiceRate(prefs.rate)}
          </div>
        </div>
        <div className="voice-top-actions">
          <button type="button" className={`btn ghost icon-only ${settingsOpen ? 'active' : ''}`} aria-label="Voice settings" title="Voice speed and settings" onClick={() => setSettingsOpen(v => !v)}>
            <Icon name="sliders" size={18} />
          </button>
          <button type="button" className="btn ghost icon-only" aria-label="Close voice mode" title="Return to chat (Esc)" onClick={() => { speakerRef.current?.stop(false); stopRecording(true); onClose() }}>
            <Icon name="x" size={18} />
          </button>
        </div>
      </div>

      {settingsOpen && (
        <div className="voice-settings-card">
          <div className="voice-setting-row">
            <label htmlFor="vm-rate">Voice speed</label>
            <div className="voice-rate-ctrl">
              <input id="vm-rate" type="range" min={0.75} max={1.5} step={0.05} value={prefs.rate}
                onChange={e => updatePrefs({ rate: clampVoiceRate(parseFloat(e.target.value)) })} />
              <span className="voice-rate-val tnum">{formatVoiceRate(prefs.rate)}</span>
            </div>
          </div>
          <div className="voice-rate-presets">
            {[0.8, 1.0, 1.2, 1.4].map(r => (
              <button key={r} type="button" className={`btn sm ${Math.abs(prefs.rate - r) < 0.01 ? 'primary' : 'ghost'}`} onClick={() => updatePrefs({ rate: r })}>
                {formatVoiceRate(r)}
              </button>
            ))}
            <button type="button" className="btn sm ghost" style={{ marginLeft: 'auto' }} onClick={() => speakVoiceTest(prefs, ttsStatus.available, hubTTS.ready)}>
              <Icon name="volume" size={14} />Test
            </button>
          </div>
          {(hubTTS.supported || ttsStatus.available) && (
            <div className="voice-setting-row">
              <label htmlFor="vm-engine">Speak with</label>
              <select id="vm-engine" className="voice-select" value={prefs.ttsEngine} onChange={e => updatePrefs({ ttsEngine: e.target.value as WebTTSEngine })}>
                <option value="auto">Automatic ({hubTTS.ready ? 'On-device PocketTTS' : ttsStatus.available ? 'PocketTTS server' : 'Browser'})</option>
                {hubTTS.ready && <option value="hub-local">On-device PocketTTS (Pocket Hub)</option>}
                {ttsStatus.available && <option value="server-tts">PocketTTS Neural (server)</option>}
                <option value="browser">Browser voice</option>
              </select>
            </div>
          )}
          {activeEngine !== 'browser' && pocketVoices.length > 0 ? (
            <div className="voice-setting-row">
              <label htmlFor="vm-pvoice">Voice</label>
              <select id="vm-pvoice" className="voice-select" value={pocketVoices.includes(prefs.pocketVoice) ? prefs.pocketVoice : pocketVoices[0]} onChange={e => updatePrefs({ pocketVoice: e.target.value })}>
                {pocketVoices.map(v => (
                  <option key={v} value={v}>{v.charAt(0).toUpperCase() + v.slice(1)}</option>
                ))}
              </select>
            </div>
          ) : voices.length > 0 ? (
            <div className="voice-setting-row">
              <label htmlFor="vm-voice">Voice</label>
              <select id="vm-voice" className="voice-select" value={prefs.voiceURI} onChange={e => updatePrefs({ voiceURI: e.target.value })}>
                <option value="">Automatic (best available)</option>
                {voices.map(v => (
                  <option key={v.voiceURI} value={v.voiceURI}>{v.name} ({v.lang})</option>
                ))}
              </select>
            </div>
          ) : null}
        </div>
      )}

      {showHubDownloadBanner && (
        <div className="voice-hub-banner">
          {hubTTS.downloading ? (
            <div className="voice-hub-progress">
              <div className="voice-hub-progress-row">
                <span>{hubTTS.label || 'Downloading PocketTTS…'}</span>
                <span className="tnum">{Math.round(hubTTS.progress * 100)}%</span>
                <button type="button" className="btn sm ghost" onClick={() => getHubTTSBridge()?.cancelDownload()}>Cancel</button>
              </div>
              <div className="voice-hub-bar"><span style={{ width: `${Math.round(hubTTS.progress * 100)}%` }} /></div>
            </div>
          ) : (
            <>
              <div className="voice-hub-text">
                <strong>Download PocketTTS to Pocket Hub ({hubTTS.sizeLabel})</strong>
                <span>{hubTTS.error || 'Instant local Neural Engine speech with zero server delay.'}</span>
              </div>
              <button type="button" className="btn sm primary" onClick={() => getHubTTSBridge()?.download()}>
                {hubTTS.error ? 'Retry' : 'Download'}
              </button>
              <button type="button" className="btn sm ghost icon-only" aria-label="Dismiss" onClick={() => setDismissedHubBanner(true)}>
                <Icon name="x" size={14} />
              </button>
            </>
          )}
        </div>
      )}

      {error && (
        <div className="voice-error" role="alert">
          <Icon name="alert" size={15} />
          <span>{error}</span>
          <button type="button" className="btn ghost icon-only sm" aria-label="Dismiss error" onClick={() => setError(null)}><Icon name="x" size={14} /></button>
        </div>
      )}

      <div className="voice-center">
        <button type="button" className={`voice-orb-btn phase-${phase}`} onClick={handleOrbClick} aria-label={phaseHeadline}>
          <span className="voice-orb-halo" style={{ transform: `scale(${orbScale.toFixed(3)})` }} />
          <span className="voice-orb-mid" style={{ transform: `scale(${(1 + (orbScale - 1) * 0.55).toFixed(3)})` }} />
          <span className="voice-orb-core" style={{ transform: `scale(${(1 + (orbScale - 1) * 0.25).toFixed(3)})` }}>
            {phase === 'waiting' || phase === 'transcribing' ? (
              <span className="voice-spinner" />
            ) : (
              <Icon name={phase === 'speaking' ? 'volume' : phase === 'listening' ? 'waveform' : 'mic'} size={34} />
            )}
          </span>
        </button>

        <div className="voice-status">
          <div className="voice-headline">{phaseHeadline}</div>
          <div className="voice-hint">{phaseHint}</div>
        </div>

        <div className="voice-transcript">
          {shownUser && <div className="voice-user-line">{shownUser}</div>}
          {agentText && <div className="voice-agent-line">{agentText}</div>}
        </div>
      </div>

      {thread && pending.length > 0 && pending[0].request && (
        <div className="voice-request">
          <RequestCard threadId={thread.id} req={pending[0].request} onDone={() => onRequestDone?.(pending[0].key)} />
        </div>
      )}

      <div className="voice-bottom">
        <button type="button" className={`voice-pill ${prefs.shortReplies ? 'on' : ''}`} onClick={() => updatePrefs({ shortReplies: !prefs.shortReplies })} title="Ask agent for 1–2 spoken sentences">
          <Icon name="chat" size={17} />
          <span>Short</span>
        </button>

        <div className="voice-center-actions">
          {phase === 'waiting' ? (
            <button type="button" className="btn danger voice-main-pill" onClick={() => void interruptWaiting()}>
              <Icon name="stop" size={15} /><span>Stop</span>
            </button>
          ) : phase === 'speaking' ? (
            <button type="button" className="btn primary voice-main-pill" onClick={interruptSpeakingAndListen}>
              <Icon name="mic" size={16} /><span>Interrupt</span>
            </button>
          ) : phase === 'listening' ? (
            <>
              <button type="button" className="voice-round-btn" aria-label="Pause" onClick={pause}><Icon name="pause" size={18} /></button>
              <button type="button" className="voice-round-btn primary" aria-label="Send now" onClick={finishVoiceRecording}><Icon name="arrow-up" size={20} /></button>
            </>
          ) : (
            <>
              {agentText && (
                <button type="button" className="voice-round-btn" aria-label="Replay last reply" onClick={replayLast}><Icon name="volume" size={18} /></button>
              )}
              <button type="button" className="voice-round-btn accent" aria-label="Speak" onClick={startListening}><Icon name="mic" size={21} /></button>
            </>
          )}
        </div>

        <button type="button" className={`voice-pill ${prefs.handsFree ? 'on' : ''}`} onClick={() => updatePrefs({ handsFree: !prefs.handsFree })} title="Auto-send on pause and reopen mic">
          <Icon name="repeat" size={17} />
          <span>{prefs.handsFree ? 'Auto' : 'Manual'}</span>
        </button>
      </div>
    </div>
  )
}
