import { describe, expect, it } from 'vitest'
import { deselectMatchedKeys, invertMatchedKeys, matchedCheckState, selectMatchedKeys } from './matchedSelection'

describe('matched selection', () => {
  it('adds only the filtered matches and keeps hidden selections', () => {
    expect(selectMatchedKeys(['db_keep', 'db_abc'], ['db_abc', 'db_archive'])).toEqual([
      'db_keep',
      'db_abc',
      'db_archive',
    ])
  })

  it('removes only the filtered matches', () => {
    expect(deselectMatchedKeys(['db_keep', 'db_abc', 'db_archive'], ['db_abc', 'db_archive'])).toEqual(['db_keep'])
  })

  it('inverts only the filtered matches', () => {
    expect(invertMatchedKeys(['db_keep', 'db_abc'], ['db_abc', 'db_archive'])).toEqual(['db_keep', 'db_archive'])
  })

  it('leaves the selection unchanged when nothing matches', () => {
    expect(selectMatchedKeys(['db_keep'], [])).toEqual(['db_keep'])
    expect(deselectMatchedKeys(['db_keep'], [])).toEqual(['db_keep'])
    expect(invertMatchedKeys(['db_keep'], [])).toEqual(['db_keep'])
    expect(matchedCheckState(['db_keep'], [])).toEqual({ checked: false, indeterminate: false })
  })

  it('marks the checkbox from the filtered matches only', () => {
    expect(matchedCheckState(['db_keep', 'db_abc'], ['db_abc', 'db_archive'])).toEqual({
      checked: false,
      indeterminate: true,
    })
    expect(matchedCheckState(['db_abc', 'db_archive'], ['db_abc', 'db_archive'])).toEqual({
      checked: true,
      indeterminate: false,
    })
  })
})
