import { test } from 'node:test'
import assert from 'node:assert/strict'
import { goneTabIds } from '../src/lib/tabPrune.ts'

const base = {
  threadsLoaded: true,
  isFileTab: (id: string) => id.startsWith('file:'),
  isPanelTab: (id: string) => id.startsWith('panel:'),
  isTermTab: (id: string) => id.startsWith('term:'),
  termsLoaded: true,
  hasTermGroup: () => true,
}

test('drops inactive archived tabs so archived conversations disappear from the tab bar', () => {
  const gone = goneTabIds({
    ...base,
    tabs: ['arch-1', 'arch-2', 'active-1'],
    active: 'active-1',
    extra: {
      'arch-1': { title: '[Athena] Daily…', provider: 'claude', archived: true },
      'arch-2': { title: 'Morning server…', provider: 'claude', archived: true },
    },
    hasThread: id => id === 'active-1',
  })
  assert.deepEqual(gone, ['arch-1', 'arch-2'])
})

test('keeps an explicitly opened archived conversation only while it is the active tab', () => {
  const whileViewing = goneTabIds({
    ...base,
    tabs: ['arch-1', 'live-1'],
    active: 'arch-1',
    extra: {
      'arch-1': { title: 'Old report', provider: 'claude', archived: true },
    },
    hasThread: id => id === 'live-1',
  })
  assert.deepEqual(whileViewing, [])

  const afterLeaving = goneTabIds({
    ...base,
    tabs: ['arch-1', 'live-1'],
    active: 'live-1',
    extra: {
      'arch-1': { title: 'Old report', provider: 'claude', archived: true },
    },
    hasThread: id => id === 'live-1',
  })
  assert.deepEqual(afterLeaving, ['arch-1'])
})

test('keeps active panel, panel participant, file, live terminal, and restored thread tabs', () => {
  const gone = goneTabIds({
    ...base,
    tabs: ['panel:p1', 'seat-1', 'file:0:/tmp/a', 'term:t1', 'term:dead', 'restored-1', 'deleted-1', 'live-1'],
    active: 'live-1',
    extra: {
      'panel:p1': { title: 'Council', kind: 'council', status: 'done' },
      'seat-1': { title: 'Claude seat', provider: 'claude' },
      'restored-1': { title: 'Restored', provider: 'claude', archived: true },
    },
    hasThread: id => id === 'live-1' || id === 'restored-1',
    hasTermGroup: id => id === 'term:t1',
  })
  assert.deepEqual(gone, ['term:dead', 'deleted-1'])
})

test('drops panels marked gone when inactive', () => {
  const gone = goneTabIds({
    ...base,
    tabs: ['panel:gone', 'live-1'],
    active: 'live-1',
    extra: {
      'panel:gone': { title: 'Old panel', kind: 'ask', gone: true },
    },
    hasThread: id => id === 'live-1',
  })
  assert.deepEqual(gone, ['panel:gone'])
})
