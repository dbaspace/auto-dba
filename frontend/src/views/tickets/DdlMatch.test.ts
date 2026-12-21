import React from 'react'
import { renderToStaticMarkup } from 'react-dom/server'
import { afterAll, describe, expect, it, vi } from 'vitest'
import { historyRows, PublicationReport, type Analysis } from './DdlMatch'

vi.mock('../../api/request', () => ({ default: {} }))

describe('生产 DDL 关联历史测试工单', () => {
  vi.stubGlobal('React', React)
  afterAll(() => vi.unstubAllGlobals())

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
