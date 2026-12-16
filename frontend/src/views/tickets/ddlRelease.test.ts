import { describe, expect, it } from 'vitest'
import { canPrepare, compareLines, type Target, coverage, Release, statusOf, summarize } from './ddlRelease'

describe('DDL 上线对照', () => {
  it('区分未知范围和成功，保留历史证据限制', () => {
    const r = { prod_scope: 0, prod_done: 0, prod_tickets: [{ status: 'executed' }] } as Release
    expect(coverage(r)).toBe('范围待确认')
    expect(statusOf(r)).toBe('生产已执行')
    expect(statusOf({ ...r, review: true })).toBe('待核实')
    expect(statusOf({ ...r, auto_status: '待核实', override: '已上线' })).toBe('已上线')
    expect(statusOf({ ...r, conclusion: '历史已执行' })).toBe('历史已执行')
  })
  it('工单失败和逐库进度可以同时展示', () => {
    const r = { prod_scope: 4, prod_done: 1, prod_tickets: [{ status: 'failed' }] } as Release
    expect(coverage(r)).toBe('1/4')
    expect(statusOf(r)).toBe('执行失败')
    expect(statusOf({ ...r, prod_tickets: [] })).toBe('部分执行')
  })
  it('展示对象，未知语法保留摘要', () => {
    expect(summarize('ALTER TABLE orders ADD COLUMN id INT').object).toBe('orders')
    expect(summarize('CREATE UNIQUE INDEX idx ON t(id)').summary).toBe('新建索引')
    expect(summarize('custom ddl').summary).toBe('custom ddl')
  })
})

it('仅允许未完成且无在途单的目标创建工单', () => {
  const row = { can_create: true, test_tickets: [{}] } as Release
  const db = { landed: false } as Target
  expect(canPrepare(row, db)).toBe(true)
  expect(canPrepare({ ...row, override: '已上线' }, db)).toBe(false)
  expect(canPrepare({ ...row, intent: '暂缓' }, db)).toBe(false)
  expect(canPrepare(row, { ...db, blocked: '已有在途生产工单' })).toBe(false)
  expect(canPrepare(row, { ...db, landed: true })).toBe(false)
  expect(canPrepare({ ...row, review: true }, db)).toBe(false)
})
it('SQL 对比保留大小写和缺失行', () => {
  expect(compareLines('A', 'a')).toContain('+ 1  a')
  expect(compareLines('a', 'a')).toBe('')
  expect(compareLines('a\nb', 'a')).toContain('- 2  b')
})
