import { describe, expect, it } from 'vitest'
import { keptStageAssignees, templateCompliance } from './approvalFlow'

describe('templateCompliance', () => {
  it('treats separate dba and security titles as present', () => {
    expect(templateCompliance([{ title: 'dba审批' }, { title: '安全审批' }])).toEqual({ dba: true, security: true })
  })

  it('does not let one title stand in for both', () => {
    expect(templateCompliance([{ title: 'DBA与安全' }])).toEqual({ dba: false, security: false })
  })

  it('leaves library approval unmatched', () => {
    expect(templateCompliance([{ title: '库审批' }, { title: '产品经理' }])).toEqual({ dba: false, security: false })
  })
})

describe('keptStageAssignees', () => {
  const stages = [{ title: '库审批', approvers: ['admin'] }, { title: 'dba', approvers: ['admin'] }]

  it('does not pick the only candidate', () => {
    expect(keptStageAssignees([], stages)).toEqual(['', ''])
  })

  it('keeps a name the user already chose', () => {
    expect(keptStageAssignees(['admin', ''], stages)).toEqual(['admin', ''])
  })
})
