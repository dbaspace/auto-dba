export interface FlowStage {
  title: string
  approvers: string[]
}

export interface FlowHit {
  template_id?: string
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

export const APPROVER_TEMPLATE_TYPES = [
  { value: 'dql', label: '查询' },
  { value: 'ddl', label: 'DDL' },
  { value: 'dml', label: 'DML' },
  { value: 'flashback', label: '闪回' },
]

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
