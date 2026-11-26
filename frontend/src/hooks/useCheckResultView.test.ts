import { describe, expect, it } from 'vitest'
import { initialCheckLevelFilter } from './useCheckResultView'

describe('initialCheckLevelFilter', () => {
  it('keeps all rows when the list is short', () => {
    expect(initialCheckLevelFilter(3, 2)).toBe('all')
    expect(initialCheckLevelFilter(20, 1)).toBe('all')
    expect(initialCheckLevelFilter(21, 0)).toBe('all')
  })

  it('opens on errors when there are many rows and at least one error', () => {
    expect(initialCheckLevelFilter(21, 1)).toBe('error')
  })
})
