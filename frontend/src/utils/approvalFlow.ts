export interface FlowStage {
  title: string
  approvers: string[]
}

export interface FlowHit {
  template_id?: string
  template_scope?: string
  resource_tenant_id?: string
  template_name?: string
  stages?: FlowStage[]
  data?: { name?: string }[]
  message?: string
}

export interface MergedFlow {
  active: boolean
  mismatch: string
  templateId: string
  templateName: string
  stages: FlowStage[]
  message: string
  flatNames: string[]
}

function namesOf(hit: FlowHit): string[] {
  return (hit.data || []).map((item) => String(item?.name || '').trim()).filter(Boolean)
}

function union(lists: string[][]): string[] {
  const seen = new Set<string>()
  const out: string[] = []
  for (const list of lists) {
    for (const name of list) {
      const key = name.toLowerCase()
      if (seen.has(key)) continue
      seen.add(key)
      out.push(name)
    }
  }
  return out
}

/** 多个目标的审核人预览。模版不一致时给出 mismatch，页面应禁止提交。 */
export function mergeApproverHits(hits: FlowHit[]): MergedFlow {
  const flatNames = union(hits.map(namesOf))
  const ids = hits.map((hit) => String(hit.template_id || '').trim())
  const bound = ids.filter(Boolean)
  if (!bound.length) {
    return { active: false, mismatch: '', templateId: '', templateName: '', stages: [], message: '', flatNames }
  }
  const unique = [...new Set(bound)]
  const tenants = new Set(hits.map((hit) => String(hit.resource_tenant_id || '').trim()))
  if (hits.length > 1 && hits.some((hit) => hit.template_scope === 'global') && (tenants.size !== 1 || tenants.has(''))) {
    return {
      active: true,
      mismatch: '共用全局模版的目标必须属于同一租户，请按租户分开提交',
      templateId: '',
      templateName: '',
      stages: [],
      message: '',
      flatNames: [],
    }
  }
  if (unique.length > 1 || bound.length !== hits.length) {
    return {
      active: true,
      mismatch: '所选目标的审核人模版不一致，请分开提交',
      templateId: '',
      templateName: '',
      stages: [],
      message: '',
      flatNames,
    }
  }
  const sample = hits.find((hit) => String(hit.template_id || '').trim() === unique[0])
  const stages = (sample?.stages || []).map((stage, index) => ({
    title: stage.title,
    approvers: index === 0 ? flatNames : [...(stage.approvers || [])],
  }))
  const message = hits.map((hit) => String(hit.message || '').trim()).find(Boolean) || ''
  return {
    active: true,
    mismatch: '',
    templateId: unique[0],
    templateName: String(sample?.template_name || ''),
    stages,
    message,
    flatNames,
  }
}

export const RESOURCE_APPROVER_TEMPLATE_TYPES = [
  { value: 'dql', label: '数据导出' },
  { value: 'ddl', label: 'DDL' },
  { value: 'dml', label: 'DML' },
  { value: 'flashback', label: '闪回' },
]

const TENANT_APPLICATION_TYPES = [
  { value: 'cloud_apply', label: '云资产申请' },
  { value: 'client_access_apply', label: '客户端访问申请' },
]

export const TENANT_ONLY_TEMPLATE_TYPES = TENANT_APPLICATION_TYPES.map((item) => item.value)
export const APPROVER_TEMPLATE_TYPES = [...RESOURCE_APPROVER_TEMPLATE_TYPES, ...TENANT_APPLICATION_TYPES]

export function approverTemplateTypeLabel(issueType?: string) {
  const found = APPROVER_TEMPLATE_TYPES.find((item) => item.value === String(issueType || ''))
  return found ? found.label : '未分类'
}

/** 模版里已经有的 DBA、安全级别。同一级标题同时包含两边时，两边都不算。 */
export function templateCompliance(stages: { title?: string }[]) {
  let dba = false
  let security = false
  for (const stage of stages) {
    const title = String(stage.title || '')
    const hasDba = title.toLowerCase().includes('dba')
    const hasSecurity = title.includes('安全')
    if (hasDba && hasSecurity) continue
    if (hasDba) dba = true
    if (hasSecurity) security = true
  }
  return { dba, security }
}

/** 缺的 DBA、安全关插在库审批之后，自定义级别保持原有相对顺序。 */
export function insertComplianceStages<T extends { title?: string }>(flowStages: T[], extra: T[]): T[] {
  if (!extra.length) return flowStages
  if (flowStages[0]?.title === '库审批') return [flowStages[0], ...extra, ...flowStages.slice(1)]
  return [...extra, ...flowStages]
}

/** 按级别标题留住已经选过的人。标题对不上时再用这一级单独记下的人选。 */
export function retainStageAssignees(
  previous: { title: string; assignee: string }[],
  next: { title: string; approvers: string[] }[],
  savedByTitle: Record<string, string> = {},
): string[] {
  const byTitle = new Map<string, string>()
  for (const item of previous) {
    const name = String(item.assignee || '').trim()
    if (name) byTitle.set(item.title, name)
  }
  const listed = (approvers: string[], name: string) =>
    approvers.some((item) => item.toLowerCase() === name.toLowerCase())
  return next.map((stage) => {
    const kept = byTitle.get(stage.title) || ''
    if (kept && listed(stage.approvers, kept)) return kept
    const saved = String(savedByTitle[stage.title] || '').trim()
    if (saved && listed(stage.approvers, saved)) return saved
    return ''
  })
}

/** 刷新候选人时保留已经手选、且仍在名单里的人。不因为只有一个候选人就选中。 */
export function keptStageAssignees(prev: string[], stages: FlowStage[]): string[] {
  return stages.map((stage, index) => {
    const cur = String(prev[index] || '').trim()
    if (cur && stage.approvers.some((name) => name.toLowerCase() === cur.toLowerCase())) return cur
    return ''
  })
}

export function flowAssigneesReady(stages: FlowStage[], assignees: string[]): boolean {
  if (!stages.length) return true
  return stages.every((stage, index) => {
    const picked = String(assignees[index] || '').trim()
    return Boolean(picked) && stage.approvers.some((name) => name.toLowerCase() === picked.toLowerCase())
  })
}
