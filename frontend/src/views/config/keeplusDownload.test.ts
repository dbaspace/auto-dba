import { describe, expect, it } from 'vitest'
import { matchKeeplusName } from './keeplusDownload'

describe('matchKeeplusName', () => {
  it('matches mac and linux chips', () => {
    expect(matchKeeplusName('macOS', 'arm')).toBe('keeplus-darwin-arm64')
    expect(matchKeeplusName('MacIntel', 'x86')).toBe('keeplus-darwin-amd64')
    expect(matchKeeplusName('Linux', 'x86_64')).toBe('keeplus-linux-amd64')
    expect(matchKeeplusName('Linux', 'aarch64')).toBe('keeplus-linux-arm64')
  })

  it('does not guess when the chip is unknown', () => {
    expect(matchKeeplusName('MacIntel', '')).toBe('')
    expect(matchKeeplusName('Win32', 'x86')).toBe('')
  })
})
