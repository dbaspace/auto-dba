import { describe, expect, it } from 'vitest'
import { canApproveTodo, clientTodoLabel, todoCounts } from './workbenchTodos'

describe('工作台待办', () => {
  const base = { issue_type: 'client_access_apply', status: 'pending' }
  const review = { ...base, can_approve: true, client_view: 'review' as const }
  const tracking = { ...base, can_approve: false, client_view: 'submitted' as const }
  it('分开统计待审批和跟踪行，兼容旧响应', () => {
    expect(todoCounts({ list: [tracking], pending_count: 0, pagination: { total: 1 } })).toEqual({ pending: 0, total: 1 })
    expect(todoCounts({ list: [base], pending_count: 12 })).toEqual({ pending: 12, total: 12 })
    expect(todoCounts({ list: [], pending_count: 0 })).toEqual({ pending: 0, total: 0 })
    expect(() => todoCounts({} as never)).toThrow()
  })
  it('仅明确获得当前级权限时显示通过', () => {
    expect(clientTodoLabel(tracking, false)).toBe('我发起 · 待他人审批')
    expect(clientTodoLabel(review, false)).toBe('待我审批')
    expect(canApproveTodo(review, false)).toBe(true)
    for (const row of [base, tracking, { ...review, status: 'executed' }, { ...review, client_view: 'read_only' as const }]) {
      expect(canApproveTodo(row, false)).toBe(false)
    }
    expect(canApproveTodo(review, true)).toBe(true)
    expect(clientTodoLabel(review, true)).toBe('待我审批')
    for (const row of [base, tracking, { ...review, can_approve: false }, { ...review, client_view: 'read_only' as const }]) {
      expect(canApproveTodo(row, true)).toBe(false)
      expect(clientTodoLabel(row, true)).toBe('租户模式 · 只读')
    }
  })
  it('保留原有工单和迁移操作', () => {
    for (const issue_type of ['dml', 'ddl', 'dql', 'resource_apply']) {
      expect(canApproveTodo({ issue_type, status: 'pending' }, false)).toBe(true)
      expect(canApproveTodo({ issue_type, status: 'executed' }, false)).toBe(false)
    }
    expect(canApproveTodo({ source: 'migration', status: 'init' }, false)).toBe(true)
  })
})
