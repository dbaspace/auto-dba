import { describe, expect, it } from 'vitest'
import { insertComplianceStages, keptStageAssignees, retainStageAssignees, templateCompliance } from './approvalFlow'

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

describe('insertComplianceStages', () => {
  const flow = [
    { title: '库审批', approvers: ['daiyong'] },
    { title: '业务负责人', approvers: ['zhanghui'] },
  ]
  const extra = [
    { title: 'DBA审批', approvers: ['dba1'] },
    { title: '安全审批', approvers: ['sec1'] },
  ]

  it('places the missing gates after library approval', () => {
    expect(insertComplianceStages(flow, extra).map((stage) => stage.title)).toEqual([
      '库审批',
      'DBA审批',
      '安全审批',
      '业务负责人',
    ])
  })

  it('leaves an existing gate where the template put it', () => {
    const withDba = [...flow, { title: 'DBA审批', approvers: ['dba-in-template'] }]
    expect(insertComplianceStages(withDba, [extra[1]]).map((stage) => stage.title)).toEqual([
      '库审批',
      '安全审批',
      '业务负责人',
      'DBA审批',
    ])
  })
})

describe('retainStageAssignees', () => {
  it('keeps a custom stage choice when two gates are inserted', () => {
    const previous = [
      { title: '库审批', assignee: 'daiyong' },
      { title: '业务负责人', assignee: 'zhanghui' },
    ]
    const next = [
      { title: '库审批', approvers: ['daiyong'] },
      { title: 'DBA审批', approvers: ['dba1'] },
      { title: '安全审批', approvers: ['sec1'] },
      { title: '业务负责人', approvers: ['zhanghui'] },
    ]
    expect(retainStageAssignees(previous, next, { DBA审批: 'dba1' })).toEqual(['daiyong', 'dba1', '', 'zhanghui'])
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
