import { Select } from 'antd'
import { APPROVER_TEMPLATE_TYPES, approverTemplateTypeLabel } from '../../utils/approvalFlow'

export interface ApproverTemplateOption {
  id: string
  name: string
  issue_type?: string
  tenant_id?: string
}

export function toTemplateOptions(list: unknown): ApproverTemplateOption[] {
  const rows = Array.isArray(list) ? list : []
  return rows
    .map((item: { id?: string; name?: string; issue_type?: string; tenant_id?: string }) => ({
      id: String(item?.id || ''),
      name: String(item?.name || item?.id || ''),
      issue_type: String(item?.issue_type || ''),
      tenant_id: String(item?.tenant_id || ''),
    }))
    .filter((item) => item.id)
}

const TEMPLATE_TYPE_VALUES = new Set(APPROVER_TEMPLATE_TYPES.map((item) => item.value))

export function templateOptionLabel(item: ApproverTemplateOption, resourceTenantId?: string) {
  const base = item.issue_type ? `${item.name}（${approverTemplateTypeLabel(item.issue_type)}）` : `${item.name}（未分类，四种工单都用）`
  const owner = String(item.tenant_id || '').trim()
  const resource = String(resourceTenantId || '').trim()
  if (owner && resource && owner !== resource) return `${base}，将改归属到该租户`
  return base
}

export function boundTemplateIds(legacyId?: string, byType?: Record<string, string>) {
  const ids: string[] = []
  const push = (id?: string) => {
    const value = String(id || '').trim()
    if (value && !ids.includes(value)) ids.push(value)
  }
  push(legacyId)
  for (const item of APPROVER_TEMPLATE_TYPES) push(byType?.[item.value])
  return ids
}

// 按选择顺序写入。未分类只留最后一个，同一工单类型也只留最后一个。
export function bindingsFromTemplateIds(
  ids: string[],
  templates: ApproverTemplateOption[],
  previous?: { legacyId?: string; byType?: Record<string, string> },
) {
  const known = new Map(templates.map((item) => [item.id, item]))
  const prevLegacy = String(previous?.legacyId || '').trim()
  const prevBy = previous?.byType || {}
  let legacyId = ''
  const byType: Record<string, string> = {}
  for (const raw of ids) {
    const id = String(raw || '').trim()
    if (!id) continue
    const item = known.get(id)
    if (!item) {
      if (id === prevLegacy) legacyId = id
      else {
        const type = Object.keys(prevBy).find((key) => String(prevBy[key] || '').trim() === id && TEMPLATE_TYPE_VALUES.has(key))
        if (type) byType[type] = id
      }
      continue
    }
    const type = String(item.issue_type || '').trim()
    if (!type) legacyId = id
    else if (TEMPLATE_TYPE_VALUES.has(type)) byType[type] = id
  }
  return { legacyId, byType }
}

export function ApproverTemplateFields({
  templates,
  legacyId,
  byType,
  onChange,
  hint,
  resourceTenantId,
  excludeTypes = [],
}: {
  templates: ApproverTemplateOption[]
  legacyId?: string
  byType?: Record<string, string>
  onChange: (next: { legacyId: string; byType: Record<string, string> }) => void
  hint?: string
  resourceTenantId?: string
  excludeTypes?: string[]
}) {
  const excluded = new Set(excludeTypes)
  const current = byType || {}
  const visibleByType = { ...current }
  for (const key of excluded) delete visibleByType[key]
  const visibleTemplates = templates.filter((item) => !excluded.has(String(item.issue_type || '')))
  const selected = boundTemplateIds(legacyId, visibleByType)
  const known = new Set(visibleTemplates.map((item) => item.id))
  const options = [
    ...visibleTemplates.map((item) => ({ value: item.id, label: templateOptionLabel(item, resourceTenantId) })),
    ...selected.filter((id) => !known.has(id)).map((id) => ({ value: id, label: id })),
  ]
  const emptyHint = templates.length ? '' : '该租户还没有模版，请先切换到这个租户再新建。'
  return (
    <div>
      <Select
        mode="multiple"
        allowClear
        showSearch
        maxTagCount="responsive"
        value={selected}
        placeholder="选择审核人模版，同一类型只保留最后选中的一个"
        style={{ width: '100%' }}
        optionFilterProp="label"
        options={options}
        onChange={(values) => {
          const next = (Array.isArray(values) ? values : []).map((id) => String(id || '').trim()).filter(Boolean)
          const added = next.filter((id) => !selected.includes(id))
          const kept = next.filter((id) => selected.includes(id))
          const bound = bindingsFromTemplateIds([...kept, ...added], visibleTemplates, { legacyId, byType: visibleByType })
          for (const key of excluded) {
            const keptId = String(current[key] || '').trim()
            if (keptId) bound.byType[key] = keptId
          }
          onChange(bound)
        }}
      />
      {emptyHint ? <div className="type-hint" style={{ marginTop: 6 }}>{emptyHint}</div> : null}
      {hint ? <div className="type-hint" style={{ marginTop: 6 }}>{hint}</div> : null}
    </div>
  )
}
