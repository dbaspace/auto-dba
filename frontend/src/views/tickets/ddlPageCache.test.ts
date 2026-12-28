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

it('evicts large responses before exceeding the original 240-row budget', () => {
  const cache = new DdlPageCache<number>()
  cache.put('1:200', 'a', 1, 200)
  cache.put('1:30', 'b', 2, 30)
  cache.put('1:10', 'c', 3, 10)
  expect(cache.get('1:200')?.etag).toBe('a')
  cache.put('2:200', 'd', 4, 200)
  expect(cache.get('1:200')).toBeUndefined()
  expect(cache.get('1:30')?.etag).toBe('b')
  expect(cache.get('2:200')?.etag).toBe('d')
  cache.put('2:200', '', 5, 200)
  expect(cache.get('2:200')).toBeUndefined()
})
