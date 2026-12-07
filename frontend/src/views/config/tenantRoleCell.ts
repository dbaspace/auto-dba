export type TenantMembership = {
  user_id?: string
  tenant_id: string
  tenant_name: string
  role_ids: string[]
}

export type TenantRoleView =
  | { kind: 'current'; roleIds: string[] }
  | { kind: 'single'; roleIds: string[] }
  | { kind: 'groups'; groups: { tenantId: string; tenantName: string; roleIds: string[] }[] }
  | { kind: 'empty' }
  | { kind: 'outsider' }

// tenantRoleCell 决定用户管理里「租户角色」一格怎么显示。
// 当前租户已有角色时仍只用当前租户。管理员在对方不属于当前租户时，改看其它已加入的租户。
export function tenantRoleCell(input: {
  privileged: boolean
  inCurrentTenant: boolean
  currentRoleIds: string[]
  others: TenantMembership[]
}): TenantRoleView {
  const current = (input.currentRoleIds || []).filter(Boolean)
  if (input.inCurrentTenant && current.length) {
    return { kind: 'current', roleIds: current }
  }
  if (input.inCurrentTenant || !input.privileged) {
    return { kind: 'outsider' }
  }
  const groups = (input.others || [])
    .map((item) => ({
      tenantId: String(item.tenant_id || '').trim(),
      tenantName: String(item.tenant_name || item.tenant_id || '').trim(),
      roleIds: (item.role_ids || []).map((id) => String(id || '').trim()).filter(Boolean),
    }))
    .filter((item) => item.tenantId && item.roleIds.length)
  if (!groups.length) return { kind: 'empty' }
  if (groups.length === 1) return { kind: 'single', roleIds: groups[0].roleIds }
  return { kind: 'groups', groups }
}
