// Side questions: ask about a chat without interrupting it. The answer comes
// from a quick, tool-less model call that reads the chat so far; the agent
// keeps working, and nothing is added to its conversation or queue.
// Answers stay on this device (per tab) until dismissed.
// Look up: a reply's terms (its `code` and **bold** words) as chips above the
// answers, each explained in plain words on a click; selected text in a reply
// gets an Explain button.
import { useCallback, useEffect, useRef, useState } from 'react'
import { api, V1 } from '../lib/api'
import { explainAllQuestion, explainQuestion, explainSelection } from '../lib/lookup'
import { Icon } from './icons'
import { Markdown } from './Markdown'
import { errMsg, Spinner, useToast } from './ui'

export interface SideQuestion { id: string; question: string; label?: string; answer?: string; error?: string; model?: string }

const storeKey = (threadId: string) => 'pai-side-' + threadId
const load = (threadId: string): SideQuestion[] => {
  try { return (JSON.parse(sessionStorage.getItem(storeKey(threadId)) || '[]') as SideQuestion[]).filter(q => q.answer || q.error) } catch { return [] }
}

export function useSideQuestions(threadId: string) {
  const [list, setList] = useState<SideQuestion[]>(() => load(threadId))
  const [terms, setTerms] = useState<string[]>([])
  const listRef = useRef(list)
  listRef.current = list
  useEffect(() => { setList(load(threadId)); setTerms([]) }, [threadId])
  useEffect(() => {
    const done = list.filter(q => q.answer || q.error)
    if (done.length) sessionStorage.setItem(storeKey(threadId), JSON.stringify(done.slice(-10)))
    else sessionStorage.removeItem(storeKey(threadId))
  }, [list, threadId])
  /** Asks once: the same question answered or on its way is not asked again. */
  const ask = useCallback(async (question: string, label?: string) => {
    if (listRef.current.some(q => q.question === question && !q.error)) return
    const id = Math.random().toString(36).slice(2)
    setList(l => [...l.filter(q => q.question !== question), { id, question, label }])
    // the server answers a few side questions at a time: wait and try again while it is busy
    for (let tries = 0; ; tries++) {
      try {
        const r = await api.post<{ answer: string; model: string }>(`${V1}/threads/${threadId}/side-question`, { question })
        setList(l => l.map(q => q.id === id ? { ...q, answer: r.answer || '(no answer)', model: r.model } : q))
        return
      } catch (e) {
        if (tries < 5 && /busy/i.test(errMsg(e))) { await new Promise(r => setTimeout(r, 3000)); continue }
        setList(l => l.map(q => q.id === id ? { ...q, error: errMsg(e) } : q))
        return
      }
    }
  }, [threadId])
  const dismiss = useCallback((id: string) => setList(l => l.filter(q => q.id !== id)), [])
  return { list, ask, dismiss, terms, showTerms: setTerms, closeTerms: useCallback(() => setTerms([]), []) }
}

export function SideQuestions({ list, onDismiss, onRetry, terms = [], onAsk, onCloseTerms }: {
  list: SideQuestion[]; onDismiss: (id: string) => void; onRetry: (q: SideQuestion) => void
  terms?: string[]; onAsk?: (question: string, label: string) => void; onCloseTerms?: () => void
}) {
  const { toast } = useToast()
  if (!list.length && !terms.length) return null
  const all = explainAllQuestion(terms.slice(0, 20))
  return (
    <div className="side-qs" aria-label="Side questions">
      {terms.length > 0 && onAsk && (
        <div className="side-terms" aria-label="Look up terms">
          <div className="side-q-h">
            <Icon name="book" size={13} />
            <span className="grow">Look up — click a term to explain it</span>
            {terms.length > 1 && <button type="button" className="link-btn small" disabled={list.some(q => q.question === all && !q.error)} onClick={() => onAsk(all, 'All terms in this reply')}>Explain all</button>}
            {onCloseTerms && <button type="button" className="btn ghost icon-only xs" aria-label="Close" title="Close" onClick={onCloseTerms}><Icon name="x" size={13} /></button>}
          </div>
          <div className="side-term-chips">
            {terms.map(term => {
              const q = list.find(x => x.question === explainQuestion(term) && !x.error)
              return (
                <button key={term} type="button" className={`side-term ${q ? 'asked' : ''}`} title={`Explain ${term}`} onClick={() => onAsk(explainQuestion(term), term)}>
                  {q && !q.answer ? <Spinner size={10} /> : q ? <Icon name="check" size={11} /> : null}{term}
                </button>
              )
            })}
          </div>
        </div>
      )}
      {[...list].reverse().map(q => (
        <div key={q.id} className={`side-q ${q.error ? 'err' : ''}`}>
          <div className="side-q-h">
            <Icon name="help-circle" size={13} />
            <span className="side-q-text grow" title={q.question}>{q.label || q.question}</span>
            {q.answer && <button type="button" className="btn ghost icon-only xs" aria-label="Copy answer" title="Copy answer" onClick={() => { void navigator.clipboard?.writeText(q.answer!).then(() => toast('Copied', 'ok')) }}><Icon name="copy" size={13} /></button>}
            <button type="button" className="btn ghost icon-only xs" aria-label="Dismiss" title="Dismiss" onClick={() => onDismiss(q.id)}><Icon name="x" size={13} /></button>
          </div>
          {q.answer ? <div className="side-q-a"><Markdown text={q.answer} /></div>
            : q.error ? <div className="side-q-a small"><span className="danger-text">{q.error}</span> <button type="button" className="link-btn small" onClick={() => { onDismiss(q.id); onRetry(q) }}>Try again</button></div>
            : <div className="side-q-a muted small"><Spinner size={12} /> Answering on the side — the agent keeps working…</div>}
          {q.answer && <div className="side-q-foot muted xsmall">Side answer{q.model ? ` · ${q.model}` : ''} · not added to the chat</div>}
        </div>
      ))}
    </div>
  )
}

/** An Explain button over text selected in a reply (inside `scope`): asks what it means on the side. */
export function SelectionExplain({ scope, onExplain }: { scope: React.RefObject<HTMLElement | null>; onExplain: (question: string, label: string) => void }) {
  const [at, setAt] = useState<{ x: number; y: number; text: string } | null>(null)
  useEffect(() => {
    let timer = 0
    const check = () => {
      window.clearTimeout(timer)
      timer = window.setTimeout(() => {
        const sel = window.getSelection()
        const text = sel?.toString().trim() || ''
        const root = scope.current
        if (!sel || sel.isCollapsed || !text || text.length > 4000 || !root || !sel.rangeCount) { setAt(null); return }
        const range = sel.getRangeAt(0)
        const node = range.commonAncestorContainer
        const el = node instanceof Element ? node : node.parentElement
        if (!el || !root.contains(el) || !el.closest('.msg.assistant')) { setAt(null); return }
        const r = range.getBoundingClientRect()
        setAt({ x: Math.min(Math.max(r.left + r.width / 2, 60), window.innerWidth - 60), y: r.top, text })
      }, 180)
    }
    const hide = () => setAt(null)
    document.addEventListener('selectionchange', check)
    window.addEventListener('scroll', hide, true)
    return () => { document.removeEventListener('selectionchange', check); window.removeEventListener('scroll', hide, true); window.clearTimeout(timer) }
  }, [scope])
  if (!at) return null
  return (
    <button type="button" className="explain-pill" style={{ left: at.x, top: Math.max(at.y - 40, 8) }}
      onMouseDown={e => e.preventDefault() /* keep the selection */}
      onClick={() => { const { question, label } = explainSelection(at.text); onExplain(question, label); setAt(null); window.getSelection()?.removeAllRanges() }}>
      <Icon name="book" size={13} />Explain
    </button>
  )
}
