// Look up: the words a reply marks as names of things, and the side questions
// that explain them in plain words (as the iOS app's Look up sheet).

/** `code` spans and **bold** phrases, in the order they appear, each once.
 *  Labels (**Why:**), lead-ins (**Fixed.**), web addresses and fenced code are left out. */
export function lookupTerms(markdown: string, limit = 30): string[] {
  const out: string[] = []
  const seen = new Set<string>()
  const add = (raw: string, bold: boolean) => {
    const t = raw.trim()
    if (bold && /[:?!.]$/.test(t)) return
    if (/^https?:\/\//.test(t)) return
    const term = t.replace(/^[.,;:]+|[.,;:]+$/g, '')
    if (term.length < 2 || term.length > 48 || term.includes('\n') || !/\p{L}/u.test(term)) return
    const key = term.toLowerCase()
    if (seen.has(key)) return
    seen.add(key)
    out.push(term)
  }
  let fence = ''
  for (const line of markdown.split('\n')) {
    const t = line.trim()
    if (fence) { if (t.startsWith(fence)) fence = ''; continue }
    const f = /^(`{3,}|~{3,})/.exec(t)
    if (f) { fence = f[1]; continue }
    let i = 0
    while (i < line.length && out.length < limit) {
      const c = line[i]
      if (c === '`') {
        let n = 0
        while (line[i + n] === '`') n++
        const ticks = '`'.repeat(n)
        const end = line.indexOf(ticks, i + n)
        if (end < 0) { i += n; continue }
        add(line.slice(i + n, end), false)
        i = end + n
      } else if ((c === '*' || c === '_') && line[i + 1] === c) {
        const mark = c + c
        const end = line.indexOf(mark, i + 2)
        if (end < 0 || line[i + 2] === ' ') { i += 2; continue }
        add(line.slice(i + 2, end).replace(/`/g, ''), true)
        i = end + 2
      } else i++
    }
  }
  return out
}

export const explainQuestion = (term: string) =>
  `What does "${term}" mean? Explain it in plain words for someone who isn't a programmer: two or three short sentences, then one line on what it does in this conversation.`

export const explainAllQuestion = (terms: string[]) =>
  'Explain each of these terms from the conversation in plain words for someone who isn\'t a programmer, one short line each, as a bulleted list with the term in bold: ' +
  terms.map(t => `"${t}"`).join(', ')

/** A few words are a term; more is a passage, quoted. */
export function explainSelection(text: string): { question: string; label: string } {
  const t = text.trim()
  if (!t.includes('\n') && t.length <= 48) return { question: explainQuestion(t), label: t }
  const quoted = t.length > 2000 ? t.slice(0, 2000) + '…' : t
  const flat = t.replace(/\s+/g, ' ')
  return {
    question: 'Explain this part of the conversation in plain words for someone who isn\'t a programmer, briefly:\n\n> ' + quoted.replace(/\n/g, '\n> '),
    label: '“' + (flat.length > 80 ? flat.slice(0, 80) + '…' : flat) + '”',
  }
}
