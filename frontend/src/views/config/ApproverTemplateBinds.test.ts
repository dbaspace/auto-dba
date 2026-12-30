import { describe, expect, it } from 'vitest'
import { createElement } from 'react'
import { renderToStaticMarkup } from 'react-dom/server'
import { APPROVER_TEMPLATE_TYPES, RESOURCE_APPROVER_TEMPLATE_TYPES, TENANT_ONLY_TEMPLATE_TYPES, approverTemplateTypeLabel } from '../../utils/approvalFlow'
import { clientApplyTemplateHint, TemplateScopeField, templatePolicy } from './ApproverTemplateScope'
import { ApproverTemplateFields, toTemplateOptions, bindingsFromTemplateIds, boundTemplateIds, templateOptionLabel, tenantBindingPayload, tenantTemplateOptions, type ApproverTemplateOption } from './ApproverTemplateBinds'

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

describe('审核人模版应用范围', () => {
  it('只允许有全局权限的用户在新建时选择范围，旧接口仍然默认租户', () => {
    expect(templatePolicy(false)).toMatchObject({ canChoose: false, scope: 'tenant' })
    expect(templatePolicy(true)).toMatchObject({ canChoose: true, scope: 'tenant' })
    expect(templatePolicy(true, {})).toMatchObject({ canChoose: false, scope: 'tenant', readOnly: false })
    expect(templatePolicy(false, { scope: 'global' })).toMatchObject({ readOnly: true, canChoose: false })
  })

  it('使用平台总量锁定删除和类型，管理权限不允许修改范围', () => {
    const empty = { databases: 0, instances: 0, tenants: 0, affected_tenants: 0 }
    expect(templatePolicy(true, { scope: 'global', global_usage: empty })).toMatchObject({
      readOnly: false, canChoose: false, locked: false,
    })
    for (const key of ['databases', 'instances', 'tenants']) {
      expect(templatePolicy(true, { scope: 'global', global_usage: { ...empty, [key]: 1 } }).locked).toBe(true)
    }
    expect(templatePolicy(true, { scope: 'global' }).locked).toBe(true)
  })

  it('同名模版按 ID 绑定，只有其他租户的可转移模版显示改归属', () => {
    const rows = toTemplateOptions([
      { id: 'a', scope: 'tenant', tenant_id: 'A', name: '导出', issue_type: 'dql' },
      { id: 'g', scope: 'global', tenant_id: '', name: '导出', issue_type: 'dql' },
    ])
    expect(templateOptionLabel(rows[0], 'A')).toBe('[租户] 导出（数据导出）')
    expect(templateOptionLabel(rows[0], 'B')).toContain('将改归属')
    expect(templateOptionLabel(rows[1], 'B')).toBe('[全局] 导出（数据导出）')
    expect(bindingsFromTemplateIds(['a', 'g'], rows).byType).toEqual({ dql: 'g' })
    expect(bindingsFromTemplateIds(['g', 'a'], rows).byType).toEqual({ dql: 'a' })
  })

  it('旧客户端或选项加载失败时保留仍被选中的绑定', () => {
    const previous = { legacyId: 'old', byType: { ddl: 'g', cloud_apply: 'c' } }
    expect(bindingsFromTemplateIds(['old', 'g', 'c'], [], previous)).toEqual(previous)
    expect(bindingsFromTemplateIds(['g', 'q1'], templates, previous).byType).toEqual({ ddl: 'g', dql: 'q1' })
  })
})

describe('新建和编辑弹窗中的应用范围', () => {
  const defaults = { tenantName: '甲租户', editing: null, canManageGlobal: false, scope: 'tenant' as const, onChange: () => {} }

  it('普通用户只看到所属租户，平台管理员新建时显示下拉框', () => {
    const local = renderToStaticMarkup(createElement(TemplateScopeField, defaults))
    expect(local).toContain('租户模版（甲租户）')
    expect(local).not.toContain('combobox')
    const admin = renderToStaticMarkup(createElement(TemplateScopeField, { ...defaults, canManageGlobal: true }))
    expect(admin).toContain('combobox')
    expect(admin).toContain('租户模版（甲租户）')
  })

  it('已绑定的全局模版只读显示范围和跨租户影响数量', () => {
    const global = renderToStaticMarkup(createElement(TemplateScopeField, {
      ...defaults, canManageGlobal: true, scope: 'global',
      editing: { scope: 'global', global_usage: { databases: 3, instances: 1, tenants: 2, affected_tenants: 4 } },
    }))
    expect(global).not.toContain('combobox')
    expect(global).toContain('所有租户可选用')
    expect(global).toContain('涉及 4 个租户')
    expect(global).toContain('全部改绑或解绑')
  })
})

describe('客户端访问申请模版', () => {
  it('在全局和租户模版说明中提示同级备用人选，保留各自的生效范围', () => {
    expect(clientApplyTemplateHint('tenant')).toContain('修改只影响本租户的新申请')
    expect(clientApplyTemplateHint('global')).toContain('未绑定租户模版的客户端访问申请使用此全局模版')
    for (const scope of ['global', 'tenant'] as const) {
      expect(clientApplyTemplateHint(scope)).toContain('请在同一级增加其他可用审核人')
    }
  })
  const kind = 'client_access_apply'

  it('新建、编辑和筛选共用一个选项，库、实例和批量操作排除此类型', () => {
    expect(APPROVER_TEMPLATE_TYPES.filter((item) => item.value === kind)).toEqual([{ value: kind, label: '客户端访问申请' }])
    expect(approverTemplateTypeLabel(kind)).toBe('客户端访问申请')
    expect(TENANT_ONLY_TEMPLATE_TYPES).toContain(kind)
    expect(TENANT_ONLY_TEMPLATE_TYPES).toContain('cloud_apply')
    expect(RESOURCE_APPROVER_TEMPLATE_TYPES.map((item) => item.value)).toEqual(['dql', 'ddl', 'dml', 'flashback'])
  })

  it('租户配置资格和全局模版管理权限分开，旧响应默认只读', () => {
    const tenant = { scope: 'tenant' as const, issue_type: kind }
    const global = { scope: 'global' as const, issue_type: kind, global_usage: { affected_tenants: 0, tenants: 0, databases: 0, instances: 0 } }
    expect(templatePolicy(true, tenant).readOnly).toBe(true)
    expect(templatePolicy(false, tenant, true).readOnly).toBe(false)
    expect(templatePolicy(false, global, true).readOnly).toBe(true)
    expect(templatePolicy(true, global, false).readOnly).toBe(false)
    expect(templatePolicy(false, { ...tenant, issue_type: 'ddl' }).readOnly).toBe(false)
    const html = renderToStaticMarkup(createElement(TemplateScopeField, {
      editing: global, tenantName: 'A', scope: 'global', canManageGlobal: true, clientApply: true, onChange: () => {},
    }))
    expect(html).toContain('未绑定租户模版时使用')
  })

  it('在原多选框只允许选择本租户的客户端模版，替换、清空时保留其他类型', () => {
    const list = [
      { id: 'local', name: '访问复核', issue_type: kind, scope: 'tenant', tenant_id: 'A' },
      { id: 'other', name: '其他流程', issue_type: kind, scope: 'tenant', tenant_id: 'A' },
      { id: 'global', name: '全局默认', issue_type: kind, scope: 'global' },
      { id: 'foreign', name: '外租户', issue_type: kind, scope: 'tenant', tenant_id: 'B' },
      { id: 'cloud', name: '云复核', issue_type: 'cloud_apply' },
      { id: 'ddl', name: '变更复核', issue_type: 'ddl' },
    ]
    expect(tenantTemplateOptions(list, 'A', false).map(t => t.id)).toEqual(['cloud', 'ddl'])
    const options = tenantTemplateOptions(list, 'A', true)
    expect(options.map(t => t.id)).toEqual(['local', 'other', 'cloud', 'ddl'])
    const original = { cloud_apply: 'cloud', ddl: 'ddl', client_access_apply: 'local' }
    const ids = boundTemplateIds('', original)
    const replaced = bindingsFromTemplateIds([...ids, 'other'], options, { byType: original })
    expect(tenantBindingPayload('', replaced.byType, original, true)).toEqual({
      template_id: '', by_type: { ...original, client_access_apply: 'other' }, write_by_type: true, expected_client_binding: 'local',
    })
    const cleared = bindingsFromTemplateIds(ids.filter(id => id !== 'local'), options).byType
    expect(tenantBindingPayload('', cleared, original, true).by_type).toEqual({ ...original, client_access_apply: '' })
    expect(tenantBindingPayload('', original, undefined, true).expected_client_binding).toBe('')
    for (const payload of [tenantBindingPayload('', original, original, true), tenantBindingPayload('', cleared, original, false)]) {
      expect(payload.by_type).toEqual({ cloud_apply: 'cloud', ddl: 'ddl' })
      expect(payload).not.toHaveProperty('expected_client_binding')
    }
  })

  it('沿用租户编辑的单个模版选择框，有权限时回显已绑定模版，无权限时隐藏该项', () => {
    const list: ApproverTemplateOption[] = [
      { id: 'local', name: '访问复核', issue_type: kind, scope: 'tenant', tenant_id: 'A' },
    ]
    for (const allowed of [false, true]) {
      let result: Record<string, string> | undefined
      const field = ApproverTemplateFields({
        templates: tenantTemplateOptions(list, 'A', allowed),
        resourceTenantId: 'A', excludeTypes: allowed ? [] : [kind],
        byType: { [kind]: 'local' }, onChange: next => { result = next.byType },
      })
      const html = renderToStaticMarkup(field)
      expect(html.match(/role="combobox"/g)).toHaveLength(1)
      expect(html).not.toContain('type="checkbox"')
      // 响应式标签要先测量容器宽度，服务端渲染时检查传给 Select 的值和选项。
      const select = field.props.children[0]
      expect(select.props.value).toEqual(allowed ? ['local'] : [])
      expect(select.props.options).toEqual(allowed ? [{ value: 'local', label: '[租户] 访问复核（客户端访问申请）' }] : [])
      select.props.onChange([])
      expect(result).toEqual(allowed ? {} : { [kind]: 'local' })
    }
  })
})
