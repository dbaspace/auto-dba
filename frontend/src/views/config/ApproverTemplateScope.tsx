import { Select } from 'antd'

export type TemplateScope = 'tenant' | 'global'

export function clientApplyTemplateHint(scope: TemplateScope) {
  const usage = scope === 'global'
    ? '未绑定租户模版的客户端访问申请使用此全局模版。请从第一级开始配置审核人，修改只影响新申请。'
    : '请从第一级开始配置审核人。在「租户管理」中绑定后，优先使用本模版。修改只影响本租户的新申请。'
  return usage + '普通审核人本人也需要申请时，请在同一级增加其他可用审核人。'
}

export interface ScopedTemplate {
  scope?: TemplateScope
  global_usage?: {
    affected_tenants: number
    databases: number
    instances: number
    tenants: number
  }
}

export function templatePolicy(canManageGlobal: boolean, row?: (ScopedTemplate & { issue_type?: string }) | null, canConfigureClient = false) {
  const scope = row?.scope || 'tenant'
  const global = scope === 'global'
  const usage = row?.global_usage
  const locked = global && (!usage || usage.databases + usage.instances + usage.tenants > 0)
  return {
    scope,
    canChoose: !row && canManageGlobal,
    readOnly: global ? !canManageGlobal : row?.issue_type === 'client_access_apply' && !canConfigureClient,
    locked,
  }
}

export function TemplateScopeField({ tenantName, editing, canManageGlobal, scope, onChange, clientApply }: {
  clientApply?: boolean
  tenantName: string
  editing: ScopedTemplate | null
  canManageGlobal: boolean
  scope: TemplateScope
  onChange: (scope: TemplateScope) => void
}) {
  const policy = templatePolicy(canManageGlobal, editing)
  const usage = editing?.global_usage
  const tenantLabel = `租户模版（${tenantName || '当前租户'}）`
  const globalLabel = clientApply ? '全局模版（未绑定租户模版时使用）' : '全局模版（所有租户可选用）'

  return (
    <div style={{ marginBottom: 12 }}>
      <div style={{ marginBottom: 4 }}>应用范围</div>
      {policy.canChoose ? (
        <Select<TemplateScope>
          aria-label="应用范围"
          style={{ width: '100%' }}
          value={scope}
          options={[{ value: 'tenant', label: tenantLabel }, { value: 'global', label: globalLabel }]}
          onChange={onChange}
        />
      ) : (
        <div>{scope === 'global' ? globalLabel : tenantLabel}</div>
      )}
      {scope === 'global' && !clientApply && (
        <div style={{ marginTop: 6, fontSize: 13, color: '#6941c6' }}>
          各租户绑定后生效。后续修改会影响所有已绑定租户的新工单。
          {usage && (
            <div>
              涉及 {usage.affected_tenants} 个租户，直接绑定 {usage.databases} 个库、{usage.instances} 个实例、{usage.tenants} 个租户。
            </div>
          )}
          {policy.locked && <div>全部改绑或解绑后才能修改适用工单或删除模版。</div>}
        </div>
      )}
    </div>
  )
}
