import { describe, expect, it } from 'vitest'
import { mergeApproverHits, insertComplianceStages, keptStageAssignees, retainStageAssignees, templateCompliance } from './approvalFlow'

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

describe('共用全局模版的工单预览', () => {
  const hit = {
    template_id: 'g', template_scope: 'global', resource_tenant_id: 'A',
    stages: [{ title: '库审批', approvers: ['alice'] }, { title: '复核', approvers: ['pm'] }],
    data: [{ name: 'alice' }],
  }
  it('同租户合并库审核人，保留自定义级别', () => {
    const merged = mergeApproverHits([hit, { ...hit, data: [{ name: 'bob' }] }])
    expect(merged.mismatch).toBe('')
    expect(merged.stages.map((v) => v.approvers)).toEqual([['alice', 'bob'], ['pm']])
  })
  it('不合并来自不同租户或归属不明的库审核人', () => {
    for (const tid of ['B', '', undefined]) {
      const merged = mergeApproverHits([hit, { ...hit, resource_tenant_id: tid }])
      expect(merged.mismatch).toContain('按租户分开提交')
      expect(merged.flatNames).toEqual([])
      expect(merged.stages).toEqual([])
    }
  })
  it('兼容旧预览和无模版，模版不同或部分绑定仍拦截', () => {
    const old = { template_id: 't' }
    expect(mergeApproverHits([old, old]).mismatch).toBe('')
    expect(mergeApproverHits([{}, {}]).active).toBe(false)
    expect(mergeApproverHits([hit, { ...hit, template_id: 'g2' }]).mismatch).toContain('不一致')
    expect(mergeApproverHits([old, {}]).mismatch).toContain('不一致')
  })
})
