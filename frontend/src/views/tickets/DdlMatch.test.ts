import React from 'react'
import { renderToStaticMarkup } from 'react-dom/server'
import { afterAll, describe, expect, it, vi } from 'vitest'
import { historyRows, PublicationReport, scanWarning, type Analysis } from './DdlMatch'
import { publicationSQL } from './ddlRelease'

vi.mock('../../api/request', () => ({ default: {} }))

describe('生产 DDL 关联历史测试工单', () => {
  vi.stubGlobal('React', React)
  afterAll(() => vi.unstubAllGlobals())

  it('未完成目标校验时原样显示所有缺库域名，不增加操作入口', () => {
    const message = '未登记目标库「db_financial_split」\npg-a.example\npg-b.example'
    const result = { valid: false, items: null, message }
    const html = renderToStaticMarkup(scanWarning(result))
    expect(html).toContain(message)
    expect(html).not.toContain('<button')
    expect(html).not.toContain('<a ')
    expect(scanWarning({ ...result, excluded: [] })).toBeNull()
    expect(scanWarning({ ...result, excluded: null })).toBeNull()
    expect(scanWarning({ ...result, valid: true })).toBeNull()
  })

  const table = {
    id: 'a', no: 'T111111111111', user: 'owner', mine: true, at: '2026-12-09',
    db: 'db_sc_platform_1', basis: '同前缀分库', score: 100, matched: 1, production: 3,
    parts: [{ sql: 'CREATE TABLE tbl_agent_invocation(id BIGINT);', used: false, ord: 1 }],
  }
  const index = {
    ...table, id: 'b', no: 'T222222222222', at: '2026-12-15',
    db: 'db_sc_platform_0', basis: '同名库', matched: 2,
    parts: ['id', 'org'].map((name, i) => ({
      sql: 'CREATE INDEX idx_' + name + ' ON tbl_agent_invocation(' + name + ');', used: false, ord: i + 1,
    })),
  }

  it('按表名找到建表单和索引单，按工单号筛选后只批量选择搜索结果', () => {
    const items = [table, index]
    expect(historyRows(items, [], 'tbl_agent_invocation').matching).toEqual([index, table])
    expect(historyRows(items, [], table.no.toLowerCase()).matching).toEqual([table])
    expect(items).toEqual([table, index])
  })

  it('不可关联和已发布的工单可按编号查找，不能被勾选', () => {
    const blocked = { ...table, parts: [], reason: '人工映射不匹配' }
    const released = { ...index, parts: [], published: true }
    const rows = historyRows([], [blocked, released], table.no.toLowerCase())
    expect(rows.unavailable).toEqual([blocked])
    expect(rows.released).toEqual([])
    expect(rows.matching).toEqual([])
    expect(historyRows([], [blocked, released], index.no.toLowerCase()).released).toEqual([released])
  })

  it('跨提交人按关联度、匹配数、本人和执行时间排序，筛选不会改变回填执行顺序', () => {
    const mine = { ...table, score: 0, matched: 0 }
    const other = { ...index, mine: false, user: 'alice' }
    const tied = { ...table, id: 'c', mine: false, user: 'bob', at: '2026-12-20' }
    const older = { ...tied, id: 'd', at: '2026-12-18' }
    const items = [mine, other, older, tied]
    const all = historyRows(items, [], '')
    expect(all.visible).toEqual([other, tied, older, mine])
    expect(all.matching).toEqual([other, tied, older])
    expect(historyRows([tied, table], [], '').visible).toEqual([table, tied])
    expect(historyRows(items, [], '', 'mine').visible).toEqual([mine])
    expect(historyRows(items, [], '', 'user:bob').matching).toEqual([tied, older])
    expect(historyRows(items, [], 'alice').visible).toEqual([other])
    expect(publicationSQL(items, [other.id, mine.id])).toMatch(/^CREATE TABLE/)
  })

  it('指定提交人筛选作用于三个分类，受限工单只允许关联，禁止搜索和部分回填原文', () => {
    const shared = { ...index, mine: false, user: 'other', summary_only: true, parts: null, available: 2, total: 2 }
    const blocked = { ...shared, id: 'c', reason: '服务不一致' }
    const published = { ...shared, id: 'd', published: true }
    const rows = historyRows([table, shared], [blocked, published, { ...table, id: 'e' }], '', 'user:other')
    expect(rows.visible).toEqual([shared])
    expect(rows.matching).toEqual([shared])
    expect(rows.unavailable).toEqual([blocked])
    expect(rows.released).toEqual([published])
    expect(rows.authors.map((option) => option.value)).toEqual(['all', 'mine', 'user:other', 'user:owner'])
    expect(historyRows([shared], [], shared.no.toLowerCase()).visible).toEqual([shared])
    expect(historyRows([{ ...shared, parts: index.parts }], [], 'idx_org').visible).toEqual([])
    expect(publicationSQL([table, shared], [table.id, shared.id])).toBe('')
    expect(publicationSQL([table, shared], [table.id])).toBe(table.parts[0].sql)
  })

  it('仅关联索引单时展示未覆盖的建表语句，合并两单后覆盖完整', () => {
    const a: Analysis = {
      Minimum: 50, Matched: 2, Tests: 2, TestSQL: 2, Production: 3, ProdSQL: 3,
      Extra: [table.parts[0].sql], Hints: null, Warnings: null, Remaining: null, Hits: {},
    }
    const render = (a: Analysis) => renderToStaticMarkup(React.createElement(PublicationReport, { a }))
    const partial = render(a)
    expect(partial).toContain('历史关联度 100%')
    expect(partial).toContain('生产 SQL 覆盖率 66.67%')
    expect(partial).toContain('CREATE TABLE tbl_agent_invocation')
    const full = render({ ...a, Matched: 3, Tests: 3, TestSQL: 3, Extra: null })
    expect(full).toContain('生产 SQL 覆盖率 100%')
    expect(full).not.toContain('未匹配的生产 SQL')
  })
})
