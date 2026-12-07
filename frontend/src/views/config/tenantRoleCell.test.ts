import { describe, expect, it } from 'vitest'
import { tenantRoleCell } from './tenantRoleCell'

describe('tenantRoleCell', () => {
  it('keeps the current tenant roles', () => {
    const view = tenantRoleCell({
      privileged: true,
      inCurrentTenant: true,
      currentRoleIds: ['role-admin'],
      others: [{ tenant_id: 'other', tenant_name: '其它', role_ids: ['role-dev'] }],
    })
    expect(view).toEqual({ kind: 'current', roleIds: ['role-admin'] })
  })

  it('shows other tenant roles for an admin when the user is outside the current tenant', () => {
    const view = tenantRoleCell({
      privileged: true,
      inCurrentTenant: false,
      currentRoleIds: [],
      others: [
        { tenant_id: 'a', tenant_name: '大数据', role_ids: ['role-dev'] },
        { tenant_id: 'b', tenant_name: '测试', role_ids: ['role-dev'] },
      ],
    })
    expect(view.kind).toBe('groups')
    if (view.kind === 'groups') {
      expect(view.groups.map((item) => item.tenantName)).toEqual(['大数据', '测试'])
    }
  })

  it('shows a dash when an admin user has joined no tenant', () => {
    const view = tenantRoleCell({
      privileged: true,
      inCurrentTenant: false,
      currentRoleIds: [],
      others: [],
    })
    expect(view).toEqual({ kind: 'empty' })
  })

  it('keeps the outsider text for a non-admin', () => {
    const view = tenantRoleCell({
      privileged: false,
      inCurrentTenant: false,
      currentRoleIds: [],
      others: [{ tenant_id: 'a', tenant_name: '大数据', role_ids: ['role-dev'] }],
    })
    expect(view).toEqual({ kind: 'outsider' })
  })
})
