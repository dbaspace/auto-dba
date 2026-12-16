export type TicketRef = { ticket_id: string; ticket_no: string; status?: string }
export type Target = {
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
export type Release = {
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
  if (row.override || row.auto_status) return row.override || row.auto_status!
  if (row.review) return '待核实'
  if (row.intent && !row.prod_tickets?.length) return row.intent
  if (row.conclusion === '历史已执行') return row.conclusion
  if (row.prod_scope > 0 && row.prod_done === row.prod_scope && row.prod_tickets?.length) return '已上线'
  const statuses = new Set(row.prod_tickets?.map((t) => t.status))
  if (statuses.has('failed')) return '执行失败'
  if (row.prod_done && row.prod_done < row.prod_scope) return '部分执行'
  for (const key of ['running', 'pending', 'approved', 'rejected', 'stopped']) {
    if (statuses.has(key)) return labels[key]
  }
  if (statuses.has('executed')) return '生产已执行'
  return row.prod_tickets?.length ? '待核实' : '未关联生产单'
}

export function coverage(row: Release) {
  if (row.conclusion === '历史已执行') return '历史记录'
  const n = new Set(row.databases?.map((d) => d.env).filter(Boolean)).size
  return row.prod_scope
    ? row.prod_done + '/' + row.prod_scope + (n ? ' · ' + n + ' 个环境' : '')
    : row.prod_tickets?.length
      ? '范围待确认'
      : '未匹配生产库'
}

// 仅概括首条语句，无法识别的方言保留原文；不用于判断 SQL 是否等价。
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
    !!r.can_create &&
    !r.override &&
    r.test_tickets.length === 1 &&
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
