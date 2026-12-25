import DOMPurify from 'dompurify'
import { Marked } from 'marked'

const md = new Marked({ gfm: true, breaks: false })

// Links open in a new tab; nothing the agent writes can run script.
DOMPurify.addHook('afterSanitizeAttributes', node => {
  if (node.tagName === 'A') { node.setAttribute('target', '_blank'); node.setAttribute('rel', 'noopener noreferrer') }
})

// DOMPurify's own list of link schemes plus file:. Antigravity writes every
// path as [x.ts](file:///home/me/x.ts); without it the sanitizer dropped the
// href and the link was dead text. Markdown.tsx turns such a link into one to
// the file viewer on the conversation's machine (lib/filelinks.ts); a browser
// does not open a file: link from a web page by itself.
const LINK_SCHEMES = /^(?:(?:(?:f|ht)tps?|mailto|tel|callto|sms|cid|xmpp|matrix|file):|[^a-z]|[a-z+.\-]+(?:[^a-z+.\-:]|$))/i

const cache = new Map<string, string>()

export function renderMarkdown(src: string): string {
  if (!src) return ''
  const hit = cache.get(src)
  if (hit !== undefined) return hit
  let html: string
  try { html = md.parse(src, { async: false }) as string } catch { html = `<pre>${escapeHtml(src)}</pre>` }
  // marked ends every code block with a newline; selecting the last line
  // (double/triple click) would take it too and paint the empty row below.
  html = html.replace(/\n+(<\/code><\/pre>)/g, '$1')
  const clean = DOMPurify.sanitize(html, { USE_PROFILES: { html: true }, ALLOWED_URI_REGEXP: LINK_SCHEMES })
  if (src.length < 20000) {
    if (cache.size > 400) cache.clear()
    cache.set(src, clean)
  }
  return clean
}

export function escapeHtml(s: string): string {
  return s.replace(/[&<>"']/g, c => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c]!))
}

/** Search snippets: everything escaped except <mark>…</mark>. */
export function safeSnippet(s: string): string {
  return DOMPurify.sanitize(s, { ALLOWED_TAGS: ['mark'], ALLOWED_ATTR: [] })
}
