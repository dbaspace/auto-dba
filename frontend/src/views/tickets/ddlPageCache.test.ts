import { expect, it, vi } from 'vitest'
import { DdlPageCache } from './ddlPageCache'

it('keeps pages separate and expires cached responses after 30s', () => {
  vi.useFakeTimers()
  try {
    const cache = new DdlPageCache<number>()
    cache.put('已上线:1', 'a', 1)
    expect(cache.get('已上线:2')).toBeUndefined()
    expect(cache.get('已上线:1')?.etag).toBe('a')
    vi.advanceTimersByTime(30000)
    expect(cache.get('已上线:1')).toBeUndefined()
  } finally {
    vi.useRealTimers()
  }
})

it('bounds cached results and clears all filters on refresh', () => {
  const cache = new DdlPageCache<number>()
  for (let i = 0; i < 13; i++) cache.put(String(i), 'tag', i)
  expect(cache.get('0')).toBeUndefined()
  expect(cache.get('12')?.data).toBe(12)
  cache.clear()
  expect(cache.get('12')).toBeUndefined()
})
