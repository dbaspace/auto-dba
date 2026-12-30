import { describe, expect, it } from 'vitest'
import { dqlFlowStatus, isDqlFlowOnly, parseTicketFlow, ticketSnapshotSteps } from './ticketFlow'

const stages = [
  { title: '库审批', assignee: 'owner', approved_by: 'owner' },
  { title: 'DBA审批', assignee: 'dba', approved_by: 'admin' },
  { title: '安全审批', assignee: 'sec', approved_by: 'sec' },
  { title: '业务负责人', assignee: 'lead', approved_by: '' },
]

function detail(status: string, extra = {}) {
  return {
    issue_type: 'dql', approval_flow_only: true, status,
    approval_flow: JSON.stringify({ current: 3, stages, ...extra }),
  }
}

describe('DQL 安全审批回看', () => {
  it('保持四关顺序、代审人和当前待审人', () => {
    const item = detail('pending')
    expect(isDqlFlowOnly(item)).toBe(true)
    const steps = ticketSnapshotSteps(item)!
    expect(steps.map(s => s.title)).toEqual(['库审批', 'DBA审批', '安全审批', '业务负责人'])
    expect(steps.map(s => s.state)).toEqual(['done', 'done', 'done', 'active'])
    expect(steps[1]).toMatchObject({ user: 'dba', approvedBy: 'admin' })
    expect(steps[3].user).toBe('lead')
  })

  it('后续驳回或取消时保留已审节点和未开始的节点', () => {
    const longer = [...stages, { title: '终审', assignee: 'final' }]
    const rejected = detail('rejected', { stages: longer, rejected_title: '业务负责人', rejected_by: 'proxy' })
    const canceled = detail('canceled', { stages: longer })
    for (const item of [rejected, canceled]) {
      expect(ticketSnapshotSteps(item)!.map(s => s.state)).toEqual(['done', 'done', 'done', 'danger', 'wait'])
    }
    expect(ticketSnapshotSteps(rejected)![3].rejectedBy).toBe('proxy')
    expect(ticketSnapshotSteps(canceled)![3].rejectedBy).toBe('')
  })

  it('审批结束后显示导出状态，重开时恢复当前待审关', () => {
    const final = stages.map(s => ({ ...s, approved_by: s.approved_by || s.assignee }))
    for (const status of ['approved', 'running', 'executed', 'failed', 'stopped']) {
      const steps = ticketSnapshotSteps(detail(status, { stages: final }))!
      expect(steps.map(s => s.state)).toEqual(['done', 'done', 'done', 'done'])
      expect(dqlFlowStatus(status)).not.toMatch(/点击|下载/)
    }
    expect(ticketSnapshotSteps(detail('pending', { stages: final }))![3].state).toBe('active')
  })

  it('旧响应、普通模板和其他工单不启用只读模式', () => {
    const item = detail('canceled')
    const normal = { ...item, approval_flow_only: undefined }
    expect(isDqlFlowOnly(normal)).toBe(false)
    expect(isDqlFlowOnly({ ...item, issue_type: 'ddl' })).toBe(false)
    expect(ticketSnapshotSteps(normal)![3].state).toBe('wait')
    const original = JSON.stringify({ current: 0, stages: [{ title: '审批', approvers: ['a', 'b'], assignee: 'a' }] })
    expect(parseTicketFlow(original)?.stages[0].approvers).toEqual(['a', 'b'])
    expect(ticketSnapshotSteps({ issue_type: 'ddl', status: 'pending', approval_flow: original })![0].state).toBe('active')
    for (const raw of ['', '{}', '{', null]) expect(parseTicketFlow(raw)).toBeNull()
  })
})
