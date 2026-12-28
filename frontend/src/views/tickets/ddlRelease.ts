export type TicketRef = {
  check_intent?: boolean
  can_edit_service?: boolean
  service_ids?: string[]
  ambiguous?: boolean
  target_id?: string
  env?: string
  submitter?: string
  created?: string
  restricted?: boolean
  ticket_id: string
  ticket_no: string
  status?: string
}
export type Target = {
  outside_plan?: boolean
  statement_done?: number
  statement_total?: number
  registered_id?: string
  env?: string
  tickets?: TicketRef[]
  blocked?: string
  instance_id: string
  instance_name: string
  db_name: string
  landed: boolean
  historical?: boolean
}
export type ProductionDB = { env?: string; id: string; instance: string; name: string; db: string; engine: string }
export type ChangeEvent = {
  force_status?: { version: number; auto: string; total: number; evidence?: string; completed?: string; batch?: boolean }
  done?: number
  history_versions?: number[]
  prod_id?: string
  publication?: { analysis?: import('./DdlMatch').Analysis; confirmation?: string; Production: number[]; Ordinals: number[] }
  previous?: string
  tickets?: string[]
  scope?: string[]
  services?: Record<string, string>
  kind: string
  at: string
  actor: string
  value?: string
  reason: string
  test_id: string
  targets?: string[]
}
const completenessTypes = ['完整', '不完整', '待核实', '独立生产单'] as const
type Completeness = typeof completenessTypes[number]

export function completenessOptions(counts: Partial<Record<Completeness, number>> = {}) {
  const total = completenessTypes.reduce((n, key) => n + (counts[key] || 0), 0)
  return [
    { value: '', label: '全部 · ' + total },
    ...completenessTypes.map((value) => ({ value, label: value + ' · ' + (counts[value] || 0) })),
  ]
}

export type Release = {
  removed?: boolean
  inspect_handling?: boolean
  tracking?: string
  tracking_closed?: boolean
  history_hint?: string
  history_matches?: string[]
  force_status_protected?: boolean
  can_force_status?: boolean
  can_reset_force_status?: boolean
  force_status_switch?: boolean
  reset_auto_status?: string
  history_link?: boolean
  history_undo?: string[]
  history_switch?: boolean
  referenced?: boolean
  release_scopes?: import('./DdlScope').ScopeSummary[]
  release_plan?: { done: number; total: number; envs: number; statement_done: number; statement_total: number; added?: number }
  statement_done?: number
  statement_total?: number
  change?: {match_rule?:string;match_reason?:string;covered?:Record<string,number[]>;counts?:Record<string,number>;remaining?:string;id:string; name:string; revision:number; previous?:string; targets?:string[]; prods?:string[]; dispositions?:Record<string,string>}
  change_instance?:string
  change_services?:string
  ready_to_publish?:boolean
  planned_done?:number
  kind?: string
  link_state?: string
  completeness?: Completeness
  completeness_reason?: string
  tenant_id?: string
  writable?: boolean
  restricted?: boolean
  snapshot?: ChangeEvent & { done?: number }
  new_targets?: string[]
  auto_status?: string
  override?: string
  reasons?: string[]
  other?: ProductionDB[]
  prefix?: string
  basis?: string
  can_create?: boolean
  intent?: string
  intent_status?: string
  release_version?: string
  method?: string
  review?: boolean
  mapping?: string[]
  events?: ChangeEvent[]

  test_ticket_id: string
  test_tickets: TicketRef[]
  prod_tickets?: TicketRef[]
  tenant: string
  test_db: string
  engine: string
  require_service: boolean
  service_names?: string[]
  test_created_at?: string
  test_submitter?: string
  sql_snippet: string
  logical_sha: string
  conclusion: string
  prod_done: number
  prod_scope: number
  databases?: Target[]
}

export const labels: Record<string, string> = {
  scheduled: '定时执行',
  paused: '已暂停',
  pending: '待审批',
  approved: '待执行',
  running: '执行中',
  failed: '执行失败',
  stopped: '已停止',
  rejected: '已拒绝',
  executed: '执行成功',
  canceled: '已取消',
}

export function statusOf(row: Release) {
  if (row.tracking && (row.removed || row.tracking_closed)) return row.tracking
  if (row.override || row.intent_status || row.auto_status) return row.override || row.intent_status || row.auto_status!
  const testStatus = row.test_tickets?.[0]?.status
  if (row.kind === 'other' && testStatus) return labels[testStatus] || testStatus
  if (row.review) return '待核实'
  if (row.kind === 'process' && testStatus) return labels[testStatus] || testStatus
  if (row.intent && !row.prod_tickets?.length) return row.intent
  if (row.conclusion === '历史已执行') return row.conclusion
  if (row.prod_scope > 0 && row.prod_done === row.prod_scope && row.prod_tickets?.length) return '已上线'
  const statuses = new Set(row.prod_tickets?.map((t) => t.status))
  if (statuses.has('failed')) return statuses.has('executed') ? '生产已执行' : '执行失败'
  if (row.prod_done && row.prod_done < row.prod_scope) return '部分执行'
  for (const key of ['running', 'pending', 'approved', 'rejected', 'stopped']) {
    if (statuses.has(key)) return labels[key]
  }
  if (statuses.has('executed')) return '生产已执行'
  if (row.prod_tickets?.length) return '待核实'
  return row.prod_scope > 0 ? '待提交生产单' : '测试已完成'
}

export function targetProgress(targets: Target[]) {
  const historical = targets.filter((t) => t.historical && !t.landed).length
  const done = targets.filter((t) => t.landed).length
  if (historical === targets.length && historical) return historical + ' 个库 · 缺少逐库明细'
  return done + '/' + targets.length + ' 个库' + (historical ? ' · 其中 ' + historical + ' 个库缺少明细' : '')
}

export function correctionHint(row: Release, correct: boolean, audit: boolean) {
  if (row.removed || row.tracking_closed) return ''
  if (row.inspect_handling && audit && !row.can_force_status && !row.can_reset_force_status)
    return '当前会话不能做普通状态修正。服务维护、历史关联和划转核实分别校验权限。'
  if (row.force_status_switch) return '请切换到「' + row.tenant + '」租户后核实历史状态。'
  if (row.can_force_status || row.can_reset_force_status) return ''
  if (row.force_status_protected) return '仅内置 admin 可在工单原租户修正符合条件的历史状态，请核对归属和发布占用。'
  if (audit && row.history_undo?.length) return '租户模式仅允许解除本人补上的关联，不能修正状态。'
  if (row.referenced) return '跨租户测试引用在提单时已确认，请核对本租户生产记录。'
  if (audit) return '审计模式仅可查看。请在工单所属租户的正常会话中核实。'
  if (row.restricted) return '当前仅可查看摘要，需先核对库授权。'
  if (row.kind !== 'test' && row.kind !== 'prod') return '请先核对工单执行状态与环境分组。'
  if (!row.writable) return '跨租户仅可查看。请切换到「' + row.tenant + '」租户后核实。'
  if (!correct) return '请联系所属租户管理员，或申请「修正 DDL 上线状态」权限。'
  return ''
}

export function coverage(row: Release) {
  if (row.conclusion === '历史已执行') return '历史记录'
  const n = new Set(row.databases?.map((d) => d.env).filter(Boolean)).size
  return row.prod_scope
    ? row.prod_done + '/' + row.prod_scope + (row.release_plan ? ' 库' : '') + (n ? ' · ' + n + ' 个环境' : '')
    : row.prod_tickets?.length || row.review || row.kind === 'other'
      ? '范围待确认'
      : '无匹配生产库'
}

export function statementProgress(row: Release) {
  const progress = row.release_plan || row
  return progress.statement_total ? (progress.statement_done || 0) + '/' + progress.statement_total : ''
}

export function planCoverage(row: Release) {
  const plan = row.release_plan
  return plan ? '计划 ' + plan.done + '/' + plan.total + ' 库 · ' + plan.envs + ' 个环境' : ''
}

// 仅概括首条语句，无法识别的方言保留原文；不用于判断 SQL 是否等价。
const encoder = new TextEncoder()

// encodeInto stops at a complete UTF-8 character without encoding the rest of a long script.
export function previewField(value: string) {
  const { read } = encoder.encodeInto(value, new Uint8Array(10))
  return value.slice(0, read)
}

export function summarize(sql: string) {
  const text = sql.trim().replace(/\s+/g, ' ')
  const m = text.match(
    /^(create|alter|drop|truncate)\s+(?:unique\s+)?(table|index|view|schema|sequence)\s+(?:if (?:not )?exists\s+)?([^\s(;]+)\s*(.*)$/i,
  )
  if (!m) return { object: '—', summary: text }
  const verbs = { create: '新建', alter: '变更', drop: '删除', truncate: '清空' }
  const kinds = { table: '表', index: '索引', view: '视图', schema: '模式', sequence: '序列' }
  const action = m[1].toLowerCase()
  return { object: m[3], summary: action === 'alter' ? m[4] || text : verbs[action] + kinds[m[2].toLowerCase()] }
}

export function canPrepare(r: Release, db: Target) {
  return (
    !!r.can_create && !r.removed && !r.tracking_closed &&
    (!r.kind || r.kind === 'test') &&
    !r.override &&
    (r.change ? r.ready_to_publish && (!r.change.targets?.length || r.change.targets.includes(db.registered_id||'')) : r.test_tickets.length === 1) &&
    !r.review &&
    !r.intent &&
    r.conclusion !== '历史已执行' &&
    !db.landed &&
    !db.historical &&
    !db.blocked
  )
}

export function compareLines(a: string, b: string) {
  const left = a.split('\n'),
    right = b.split('\n')
  const lines: string[] = []
  for (let i = 0; i < Math.max(left.length, right.length); i++) {
    if (left[i] === right[i]) continue
    if (i < left.length) lines.push('- ' + (i + 1) + '  ' + left[i])
    if (i < right.length) lines.push('+ ' + (i + 1) + '  ' + right[i])
    if (lines.length >= 400) {
      lines.push('差异较多，以下省略，请查看原文')
      break
    }
  }
  return lines.join('\n')
}

// Recheck the whole preview before selecting anything. The server verifies it
// again during submission, including candidates not visible to the submitter.
export function automaticCandidate(policy:string,items?:{id:string;grade:string}[]|null){
  return policy==='auto' && items?.length===1 && items[0].grade==='A' ? items[0].id : undefined
}

// The backend returns tickets in execution order, independent of click order.
export function publicationSQL(
  items: { id: string; summary_only?: boolean; parts: { sql: string; used: boolean }[] | null }[],
  ids: string[],
) {
  const selected = items.filter(t => ids.includes(t.id))
  // A partial fill would silently drop changes from summary-only tickets.
  if (selected.length !== ids.length || selected.some(t => t.summary_only || !t.parts?.length)) return ''
  return selected
    .flatMap(t => (t.parts || []).filter(p => !p.used).map(p => p.sql.endsWith(';') ? p.sql : p.sql + '\n;'))
    .join('\n')
}
