type TicketFlow = {
  current: number
  rejected_title?: string
  rejected_by?: string
  stages: { title: string; approvers?: string[]; assignee: string; approved_by?: string }[]
}

type FlowItem = {
  issue_type?: string
  approval_flow?: unknown
  approval_flow_only?: boolean
  status?: string
}

export function parseTicketFlow(raw: unknown): TicketFlow | null {
  if (!raw || typeof raw !== 'string') return null
  try {
    const flow = JSON.parse(raw)
    if (!flow || !Array.isArray(flow.stages) || !flow.stages.length) return null
    return flow
  } catch {
    return null
  }
}

export function isDqlFlowOnly(item: FlowItem | null): boolean {
  return item?.issue_type === 'dql' && item?.approval_flow_only === true
}

// 回看时卡片和工作流共用同一序列。未轮到的关卡保留为未开始。
export function ticketSnapshotSteps(item: FlowItem | null) {
  const flow = parseTicketFlow(item?.approval_flow)
  if (!flow) return null
  const current = Number(flow.current || 0)
  const only = isDqlFlowOnly(item)
  return flow.stages.map((stage, index) => {
    const rejectedBy = flow.rejected_title === stage.title && (!only || index === current) ? flow.rejected_by || '' : ''
    const active = index === current && item.status === 'pending'
    const canceled = only && index === current && item.status === 'canceled'
    const done = index < current || item.status === 'approved' || stage.approved_by
    const state = rejectedBy || canceled ? 'danger' : done && !(only && active) ? 'done' : active ? 'active' : 'wait'
    return {
      key: 'flow-' + index,
      title: stage.title || '审批',
      user: stage.assignee || '',
      approvedBy: stage.approved_by || '',
      rejectedBy,
      index,
      state,
    }
  })
}

export function dqlFlowStatus(status: string) {
  const labels: Record<string, string> = {
    pending: '待审批', approved: '已通过，等待发起人导出', rejected: '已驳回', canceled: '已取消',
    running: '导出中', executed: '已导出', failed: '导出失败', stopped: '已终止',
  }
  return labels[status] || status
}
