interface Todo {
  issue_type?: string
  source?: string
  status: string
  client_view?: 'review' | 'submitted' | 'read_only'
  can_approve?: boolean
}

export function canApproveTodo(row: Todo, impersonating: boolean) {
  if (row.issue_type === 'client_access_apply') {
    return !impersonating && row.status === 'pending' && row.client_view === 'review' && row.can_approve === true
  }
  return row.status === 'pending' || (row.source === 'migration' && row.status === 'init')
}

export function clientTodoLabel(row: Todo, impersonating: boolean) {
  if (row.status === 'executed') return '已开通'
  if (row.status !== 'pending') return ''
  if (impersonating || row.client_view === 'read_only') return '租户模式 · 只读'
  if (row.client_view === 'submitted') return '我发起 · 待他人审批'
  return canApproveTodo(row, impersonating) ? '待我审批' : '待审批'
}

export function todoCounts(data: { list: Todo[]; pending_count: number; pagination?: { total?: number } }) {
  if (!Array.isArray(data?.list) || !Number.isInteger(data.pending_count)) throw new Error('待办数据不可用')
  return { pending: data.pending_count, total: data.pagination?.total ?? data.pending_count }
}
