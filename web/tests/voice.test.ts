import { test } from 'node:test'
import assert from 'node:assert/strict'
import { clampVoiceRate, cleanSpeechText, formatVoiceRate, SentenceStreamSplitter } from '../src/lib/voice.ts'

test('cleanSpeechText strips markdown, code fences, and URLs', () => {
  const raw = [
    '### Done',
    'I updated [ThreadPage.tsx](file:///tmp/ThreadPage.tsx) and removed `unusedFlag`.',
    '```ts',
    'const hidden = 123',
    '```',
    'See https://example.com/logs for details.',
  ].join('\n')
  const cleaned = cleanSpeechText(raw)
  assert.match(cleaned, /Done/)
  assert.match(cleaned, /ThreadPage\.tsx/)
  assert.match(cleaned, /unusedFlag/)
  assert.doesNotMatch(cleaned, /hidden/)
  assert.doesNotMatch(cleaned, /https:\/\//)
})

test('code-only reply gets spoken summary', () => {
  assert.equal(cleanSpeechText('```bash\nls -la\n```'), 'I shared a code snippet in the chat.')
})

test('SentenceStreamSplitter streams sentences incrementally and skips code fences', () => {
  const s = new SentenceStreamSplitter()
  assert.deepEqual(s.consume('First sentence is ready.'), [])
  assert.deepEqual(s.consume('First sentence is ready. Second sentence is still streaming'), ['First sentence is ready.'])
  const full = 'First sentence is ready. Second sentence is still streaming!\n```js\nconsole.log(1)\n```\nAnd closing thought'
  assert.deepEqual(s.consume(full), ['Second sentence is still streaming!'])
  assert.deepEqual(s.flush(full), ['And closing thought'])
})

test('clampVoiceRate bounds and formats cleanly', () => {
  assert.equal(clampVoiceRate(0.2), 0.75)
  assert.equal(clampVoiceRate(3.0), 1.5)
  assert.equal(clampVoiceRate(1.14), 1.15)
  assert.equal(formatVoiceRate(1.0), '1.0×')
  assert.equal(formatVoiceRate(1.25), '1.25×')
})
