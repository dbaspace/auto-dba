import { describe, expect, it } from 'vitest'
import {
  automaticCandidate,
  completenessOptions,
  previewField,
  publicationSQL,
  correctionHint,
  targetProgress,
  canPrepare,
  compareLines,
  type Target,
  coverage,
  planCoverage,
  statementProgress,
  Release,
  statusOf,
  summarize,
} from './ddlRelease'

describe('DDL 字段预览', () => {
  it('最多展示十个 UTF-8 字节，短内容保持完整', () => {
    expect(previewField('')).toBe('')
    expect(previewField('新建表')).toBe('新建表')
    expect(previewField('ADD COLUMN IF NOT EXISTS')).toBe('ADD COLUMN')
    expect(previewField('数据库A')).toBe('数据库A')
    expect(previewField('数据库表')).toBe('数据库')
    expect(previewField('123456😀a')).toBe('123456😀')
    expect(previewField('1234567😀')).toBe('1234567')
  })
})

describe('DDL 上线对照', () => {
  it('已确认的范围使用计划进度，全量覆盖与原补单入口保留', () => {
    const row = {
      kind: 'test', test_tickets: [{ ticket_id: 't' }], prod_scope: 5, prod_done: 1, can_create: true,
      auto_status: '已上线', statement_done: 6, statement_total: 30,
      release_plan: { done: 1, total: 1, envs: 1, statement_done: 6, statement_total: 6 },
      databases: ['A', 'B', 'C', 'D', 'E'].map((env) => ({ env, landed: env === 'A', outside_plan: env !== 'A' })),
    } as Release
    expect(planCoverage(row)).toBe('计划 1/1 库 · 1 个环境')
    expect(statementProgress(row)).toBe('6/6')
    expect(coverage(row)).toBe('1/5 库 · 5 个环境')
    expect(statusOf(row)).toBe('已上线')
    expect(canPrepare(row, row.databases![0])).toBe(false)
    expect(canPrepare(row, row.databases![1])).toBe(true)
    expect(statementProgress({ ...row, release_plan: undefined })).toBe('6/30')
    expect(statementProgress({ ...row, release_plan: { ...row.release_plan!, statement_done: 0 } })).toBe('0/6')
  })
  it('无匹配生产库的测试单和缺少生产工单的变更分开展示', () => {
    const row = { kind: 'test', prod_scope: 0, prod_done: 0, prod_tickets: [] } as Release
    expect(statusOf(row)).toBe('测试已完成')
    expect(coverage(row)).toBe('无匹配生产库')
    expect(statusOf({ ...row, prod_scope: 10 })).toBe('待提交生产单')
    expect(coverage({ ...row, prod_scope: 10 })).toBe('0/10')
    expect(statusOf({ ...row, intent: '仅测试', prod_scope: 10 })).toBe('仅测试')
    expect(statusOf({ ...row, review: true })).toBe('待核实')
    expect(coverage({ ...row, review: true })).toBe('范围待确认')
  })
  it('完整性与执行状态、人工确认互不覆盖', () => {
    const row = { kind: 'process', prod_scope: 0, completeness: '完整', test_tickets: [{ status: 'failed' }] } as Release
    expect(statusOf(row)).toBe('执行失败')
    expect(statusOf({ ...row, auto_status: '执行失败', override: '待核实' })).toBe('待核实')
    expect(statusOf({ ...row, auto_status: '待审批' })).toBe('待审批')
  })
  it('按服务端完整性统计显示选项，保留零记录的筛选项', () => {
    expect(completenessOptions({ 完整: 25, 不完整: 6, 独立生产单: 3 }).map((option) => option.label))
      .toEqual(['全部 · 34', '完整 · 25', '不完整 · 6', '待核实 · 0', '独立生产单 · 3'])
  })
  it('历史工单缺少逐库明细时不显示零成功', () => {
    const db = { historical: true, landed: false } as Target
    expect(targetProgress([db])).toBe('1 个库 · 缺少逐库明细')
    expect(targetProgress([db, { ...db, landed: true }])).toBe('1/2 个库 · 其中 1 个库缺少明细')
  })
  it('待核实给出权限和租户指引', () => {
    const row = { kind: 'test', tenant: 'A', writable: true } as Release
    expect(correctionHint(row, true, false)).toBe('')
    expect(correctionHint(row, false, false)).toContain('修正 DDL 上线状态')
    expect(correctionHint({ ...row, writable: false }, true, false)).toContain('「A」')
    expect(correctionHint(row, true, true)).toContain('审计模式')
  })
  it('区分未知范围和成功，保留历史证据限制', () => {
    const r = { prod_scope: 0, prod_done: 0, prod_tickets: [{ status: 'executed' }] } as Release
    expect(coverage(r)).toBe('范围待确认')
    expect(statusOf(r)).toBe('生产已执行')
    expect(statusOf({ ...r, review: true })).toBe('待核实')
    expect(statusOf({ ...r, auto_status: '待核实', override: '已上线' })).toBe('已上线')
    expect(statusOf({ ...r, conclusion: '历史已执行' })).toBe('历史已执行')
  })
  it('同组生产工单有成功和失败记录时保留实际覆盖', () => {
    const r = { prod_scope: 14, prod_done: 10, prod_tickets: [{ status: 'failed' }, { status: 'executed' }] } as Release
    expect(statusOf(r)).toBe('生产已执行')
    expect(coverage(r)).toBe('10/14')
    expect(statusOf({ ...r, prod_done: 14 })).toBe('已上线')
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

it('独立生产单及未完成测试单无法创建生产补单', () => {
  const db = { landed: false } as Target
  for (const kind of ['prod', 'process', 'other']) {
    const row = { kind, can_create: true, test_tickets: [{}], auto_status: '定时执行' } as Release
    expect(canPrepare(row, db)).toBe(false)
    expect(statusOf(row)).toBe('定时执行')
  }
})

describe('变更组生产目标', () => {
  it('多次测试合并后只能向冻结范围内尚未执行的库提交', () => {
    const row = { kind: 'test', can_create: true, ready_to_publish: true,
      change: { id: 'g', targets: ['a'] }, test_tickets: [{}, {}] } as Release
    const db = { registered_id: 'a', landed: false } as Target
    expect(canPrepare(row, db)).toBe(true)
    expect(canPrepare(row, {...db, registered_id:'b'})).toBe(false)
    expect(canPrepare({...row, ready_to_publish:false}, db)).toBe(false)
    expect(canPrepare({...row, review:true}, db)).toBe(false)
    expect(canPrepare({...row, change:undefined}, db)).toBe(false)
  })
})

describe('生产工单自动选择', () => {
  const exact = {id:'a',grade:'A'}
  it('模拟和推荐模式不自动勾选', () => {
    for(const mode of ['simulate','recommend']) expect(automaticCandidate(mode,[exact])).toBeUndefined()
  })
  it('仅在自动模式下选中唯一的 A 级候选', () => {
    expect(automaticCandidate('auto',[exact])).toBe('a')
    expect(automaticCandidate('auto',[exact,{id:'b',grade:'B'}])).toBeUndefined()
    expect(automaticCandidate('auto',[{id:'c',grade:'B'}])).toBeUndefined()
    expect(automaticCandidate('auto',null)).toBeUndefined()
  })
})

it('生产回填按执行顺序合并所选工单，略过已发布语句并保留末尾注释', () => {
  const items = [
    {id:'a', parts:[{sql:'SELECT 1;',used:true},{sql:'SELECT 2 -- note',used:false}]},
    {id:'b', parts:[{sql:'SELECT 3;',used:false}]},
    {id:'c', parts:[{sql:'SELECT 4;',used:false}]},
  ]
  expect(publicationSQL(items,['c','a'])).toBe('SELECT 2 -- note\n;\nSELECT 4;')
  expect(publicationSQL(items,[])).toBe('')
})
