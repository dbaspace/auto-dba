import { describe, expect, it } from 'vitest'
import { bindingsFromTemplateIds, boundTemplateIds, templateOptionLabel, type ApproverTemplateOption } from './ApproverTemplateBinds'

const templates: ApproverTemplateOption[] = [
  { id: 'q1', name: '查询甲', issue_type: 'dql' },
  { id: 'q2', name: '查询乙', issue_type: 'dql' },
  { id: 'd1', name: '结构', issue_type: 'ddl' },
  { id: 'u1', name: '通用', issue_type: '' },
  { id: 'u2', name: '旧版', issue_type: '' },
]

describe('approver template single entry', () => {
  it('labels a template with its ticket type', () => {
    expect(templateOptionLabel(templates[0])).toBe('查询甲（数据导出）')
    expect(templateOptionLabel({ ...templates[0], tenant_id: 'other' }, 'tenant-a')).toBe('查询甲（数据导出），将改归属到该租户')
    expect(templateOptionLabel(templates[3])).toBe('通用（未分类，四种工单都用）')
  })

  it('shows the legacy binding and each typed binding once', () => {
    expect(boundTemplateIds('u1', { dql: 'q1', ddl: 'd1', dml: '' })).toEqual(['u1', 'q1', 'd1'])
  })

  it('keeps the last template of the same type and the last untyped template', () => {
    expect(bindingsFromTemplateIds(['q1', 'u1', 'q2', 'd1', 'u2'], templates)).toEqual({
      legacyId: 'u2',
      byType: { dql: 'q2', ddl: 'd1' },
    })
  })

  it('drops a cleared name and keeps the other slots', () => {
    expect(bindingsFromTemplateIds(['q1'], templates, { legacyId: 'u1', byType: { dql: 'q1', ddl: 'd1' } })).toEqual({
      legacyId: '',
      byType: { dql: 'q1' },
    })
  })
})
