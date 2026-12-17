import { expect, it } from 'vitest'
import { sampleFollowerJournals, type JournalHistory } from './srFollowerJournal'

it('only flags repeated stalls with advancing leader and resets on progress or leader change', () => {
  const sample = (old: JournalHistory, id: string, replayed = '30', leader = 'a') =>
    sampleFollowerJournals(old, {
      [leader]: { role: 'LEADER', alive: 'true', replayed_journal_id: id },
      b: { role: 'FOLLOWER', alive: 'true', replayed_journal_id: replayed },
    })
  const first = sample({}, '101')
  expect(sample(first, '101').b.count).toBe(1)
  const stalled = sample(sample(first, '102'), '103')
  expect(stalled.b.count).toBe(3)
  expect(sample(stalled, '104', '31').b.count).toBe(1)
  expect(sample(stalled, '104', '30', 'c').b.count).toBe(1)
  expect(sample(stalled, '104', '-')).toEqual({})
  expect(sample(stalled, '104', '104')).toEqual({})
})
