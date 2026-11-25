import { describe, expect, it } from 'vitest'
import { matchDqlMask, needPlainApprovers, showEncryptSwitch } from './dqlMask'

describe('dql mask switch', () => {
  it('hides the switch when the sql does not export a masked column', () => {
    const m = matchDqlMask('select id, name from admin_user LIMIT 500', ['username'], ['id', 'username', 'name'])
    expect(m.hit).toBe(false)
    expect(showEncryptSwitch(m.hit, 500)).toBe(false)
    expect(needPlainApprovers(m.hit, false, 500)).toBe(false)
  })

  it('matches username on select star from table columns', () => {
    const m = matchDqlMask('select * from admin_user LIMIT 500', ['username'], ['id', 'UserName'])
    expect(m.hit).toBe(true)
    expect(m.names).toEqual(['username'])
    expect(showEncryptSwitch(true, 500)).toBe(true)
    expect(showEncryptSwitch(true, 501)).toBe(false)
  })

  it('requires approvers when encryption is off and hides the switch above 500 rows', () => {
    expect(needPlainApprovers(true, false, 500)).toBe(true)
    expect(needPlainApprovers(true, true, 500)).toBe(false)
    expect(needPlainApprovers(true, true, 501)).toBe(true)
    expect(showEncryptSwitch(true, 501)).toBe(false)
  })

  it('treats a failed column lookup of select star as a hit', () => {
    const m = matchDqlMask('select * from admin_user LIMIT 10', ['username'], null)
    expect(m.hit).toBe(true)
    expect(m.pending).toBe(false)
  })

  it('waits while table columns are still loading', () => {
    const m = matchDqlMask('select * from admin_user LIMIT 10', ['username'])
    expect(m.pending).toBe(true)
    expect(m.hit).toBe(false)
  })
})
