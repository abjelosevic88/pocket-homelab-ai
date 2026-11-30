import { test } from 'node:test'
import assert from 'node:assert/strict'
import { explainSelection, lookupTerms } from '../src/lib/lookup.ts'

test('code and bold terms, once, in order, without labels, addresses or fenced code', () => {
  const reply = [
    'It uses a SQLite command (`VACUUM INTO`) into `snapshots/2026-12-01/`.',
    '',
    '**Why:** the worst it can damage is a copy. **Fixed.** Done.',
    '',
    'Converted to **Parquet**. **DuckDB** sits on top; **parquet** again at `https://x.example.com`.',
    '- `app`: which app  - `record_id`: its ID  - `ts`: when  - `42`',
    '```sql',
    'SELECT `ignored`; -- **not this**',
    '```',
    'Also **bold `code` inside** and `` `ticks` ``.',
  ].join('\n')
  assert.deepEqual(lookupTerms(reply), ['VACUUM INTO', 'snapshots/2026-12-01/', 'Parquet', 'DuckDB', 'app', 'record_id', 'ts', 'bold code inside', '`ticks`'])
  assert.deepEqual(lookupTerms('`a1` `b2` `c3`', 2), ['a1', 'b2'])
})

test('a short selection is a term, a long one a quoted passage', () => {
  assert.equal(explainSelection(' DuckDB ').label, 'DuckDB')
  assert.match(explainSelection('line one\nline two').question, /> line one\n> line two/)
})
