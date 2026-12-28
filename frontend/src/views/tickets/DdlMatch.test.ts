import React from 'react'
import { renderToStaticMarkup } from 'react-dom/server'
import { afterAll, describe, expect, it, vi } from 'vitest'
import { Modal } from 'antd'
import { publicationScopes, batchAvailability, statusRows, matchHint, confirmPublication, historyRows, PublicationReport, scanWarning, type Analysis } from './DdlMatch'
import { ScopeReport, type ScopeSummary } from './DdlScope'
import { publicationSQL } from './ddlRelease'

vi.mock('../../api/request', () => ({ default: {} }))

describe('生产 DDL 关联历史测试工单', () => {
  vi.stubGlobal('React', React)
  afterAll(() => vi.unstubAllGlobals())

  const scope: ScopeSummary = {
    test_no: 'T001', decision: 'confirmed_subset', matched: 5, envs: 5,
    previous: { count: 0, envs: 0 },
    selected: { count: 1, envs: 1, items: [{ env: '生产 A', instance: 'iA', name: '甲', db: 'db_report' }] },
    excluded: { count: 4, envs: 4, items: [{ env: '生产 B', instance: 'iB', name: '乙', db: 'db_report' }] },
  }
  const preview = {
    items: [], valid: true, message: '',
    release_scope: { basis: 'scope-1', required: true, tests: [scope] },
  }
  const addresses = ['iA', 'iB', 'private'].map((id) => ({ instance_id: id, name: id, key: id, domain: id + '.example' }))

  it('5 选 1 时显示未选库和可见地址，返回补充不产生确认参数', async () => {
    const modal = vi.spyOn(Modal, 'confirm').mockReturnValue({ destroy: vi.fn(), update: vi.fn() })
    const focus = vi.fn()
    try {
      const result = confirmPublication(preview, addresses, addresses.slice(0, 1), false, focus)
      const options = modal.mock.calls[0][0]
      expect(options.cancelText).toBe('返回补充')
      expect(options.okText).toBe('确认仅提交已选范围')
      const html = renderToStaticMarkup(React.createElement('div', null, options.content))
      expect(html).toContain('5 个生产环境，5 个库')
      expect(html).toContain('未选择 · 4 个环境，4 个库')
      expect(html).toContain('iB.example')
      expect(html).not.toContain('private.example')
      expect(html).toContain('3 个库仅显示数量')
      options.onCancel?.()
      options.afterClose?.()
      expect(await result).toBe(false)
      expect(focus).toHaveBeenCalledTimes(1)
    } finally { modal.mockRestore() }
  })

  it('同一窗口确认范围和 SQL 差异，两种确认值独立提交', async () => {
    const modal = vi.spyOn(Modal, 'confirm').mockReturnValue({ destroy: vi.fn(), update: vi.fn() })
    const focus = vi.fn()
    try {
      const result = confirmPublication({ ...preview, confirmation: 'sql-1', analysis: {
        Minimum: 50, Matched: 1, Tests: 1, Production: 2, TestSQL: 1, ProdSQL: 2,
        Extra: ['extra_sql'], Hints: null, Warnings: null, Remaining: null, Hits: {},
      } }, addresses, [], true, focus)
      expect(modal).toHaveBeenCalledTimes(1)
      const options = modal.mock.calls[0][0]
      const html = renderToStaticMarkup(React.createElement('div', null, options.content))
      expect(html).toContain('extra_sql')
      expect(html).toContain('仅支持单库提交')
      options.onOk?.()
      options.afterClose?.()
      expect(await result).toEqual({ ddl_scope: { basis: 'scope-1', confirmed: true }, ddl_confirmation: 'sql-1' })
      expect(focus).not.toHaveBeenCalled()
    } finally { modal.mockRestore() }
  })

  it('全选无需范围弹窗，旧预览不发送新字段', async () => {
    const modal = vi.spyOn(Modal, 'confirm').mockReturnValue({ destroy: vi.fn(), update: vi.fn() })
    try {
      const full = await confirmPublication({ ...preview, release_scope: { ...preview.release_scope, required: false } }, [], [], false, vi.fn())
      expect(full).toEqual({ ddl_scope: { basis: 'scope-1', confirmed: false } })
      expect(JSON.stringify(await confirmPublication({ ...preview, release_scope: undefined }, [], [], false, vi.fn()))).toBe('{}')
      expect(modal).not.toHaveBeenCalled()
    } finally { modal.mockRestore() }
  })

  it('审批和历史记录显示确认人、时间、已纳入和排除范围', () => {
    const saved: ScopeSummary = { ...scope, actor: 'alice', at: '2026-12-24T00:00:00Z', previous: { count: 1, envs: 1 }, excluded: { count: 3, envs: 3 } }
    const html = renderToStaticMarkup(React.createElement(ScopeReport, { scope: saved }))
    for (const text of ['T001', '提交时匹配 5 个生产环境', '确认人 alice', '2026', '此前已纳入', '已确认本次不发', 'db_report']) expect(html).toContain(text)
  })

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

  it('测试分库可以再次用于四个非分库目标，前缀冲突仍留在不可关联列表', () => {
    const test = { ...index, no: 'T9616f55e1c7a', db: 'db_member_000', basis: '测试分库 db_member_000 → 生产单库 db_member',
      production: 2, available: 2, total: 2, prior_batch: true, target_count: 4 }
    const conflict = { ...test, id: 'c', no: 'Tc11111111111', reason: '测试分库前缀 db_member_1 无法匹配 db_member_000' }
    const rows = historyRows([test], statusRows({ items: [test], excluded: [conflict], comparison: 'ready' }), 'db_member')
    expect(rows.matching).toEqual([test])
    expect(rows.unavailable).toEqual([conflict])
    expect(rows.released).toEqual([])
    expect(batchAvailability(test)).toBe('此前已关联 · 本次 4 库均可发 2/2 条')
    expect(publicationSQL(rows.visible, [test.id])).toBe(publicationSQL([index], [index.id]))
    expect(statusRows({ items: [], excluded: [{ ...conflict, mine: false }], comparison: 'ready' })).toEqual([])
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

describe('v1.12.256 发布状态分类', () => {
  const no = 'T46ce81ccbe98'
  const old = { no, id: 'secret', mine: false, user: 'admin', score: 0, matched: 0, production: 0, at: '', db: '', basis: '', parts: null }
  it('原版排除项不可推断，未发、在途和已发分别只进入一类', () => {
    const counts = (state?: 'pending' | 'published') => {
      const items = state ? [] : [{ ...old, matched: 2, score: 100, production: 2 }]
      const rows = statusRows({ items, comparison: 'ready', matched_statuses: state ? [{ no, total: 2, state }] : [] })
      const result = historyRows(items, rows, no.toLowerCase())
      return [result.visible.length, result.unavailable.length, result.released.length]
    }
    expect(counts()).toEqual([1, 0, 0])
    expect(counts('pending')).toEqual([0, 1, 0])
    expect(counts('published')).toEqual([0, 0, 1])
    const missing = historyRows([], statusRows({ items: [], excluded: [] }), '')
    expect([missing.visible.length, missing.unavailable.length, missing.released.length]).toEqual([0, 0, 0])
  })

  it('不放开旧排除数据，仅展示经服务端核验的只读记录', () => {
    expect(statusRows({ items: [], excluded: [old] })).toEqual([])
    for (const state of ['pending','published','mixed'] as const) {
      const status = { no, total: 2, state }
      const rows = statusRows({ items: [], comparison: 'ready', excluded: [old], matched_statuses: [status,status] })
      const result = historyRows([],rows,'')
      expect(rows).toHaveLength(1)
      expect(result.matching).toEqual([])
      expect(result.visible).toEqual([])
      expect(result.released).toHaveLength(state === 'published' ? 1 : 0)
      expect(result.unavailable).toHaveLength(state === 'published' ? 0 : 1)
      expect(JSON.stringify(rows)).not.toContain('secret')
      expect(historyRows([],rows,'','mine').released).toEqual([])
      expect(statusRows({ items: [old], comparison: 'ready', matched_statuses: [status] })).toEqual([])
    }
  })
  it('识别空输入、比对失败和未完成的查询', () => {
    expect(matchHint({ comparison: 'empty' })).toContain('填写')
    expect(matchHint({ comparison: 'invalid' })).toContain('无法比对')
    expect(matchHint({ reference_incomplete: true })).toContain('暂未完成')
    expect(matchHint({ comparison: 'ready' })).toBe('')
  })
})

describe('分批引用同一测试工单', () => {
  it('分库、实例、库、租户会话切换会使原选择失效，SQL 或服务变化也不能沿用旧确认', () => {
    const target = { database_id: 'cn-00', instance_id: 'cn', db_name: 'db_member_00', domain: 'cn.example',
      need_rollback: JSON.stringify({ shard_db: true, shard_db_prefix: 'db_member_', data_source_ids: ['cn'] }), biz_service_id: 'member-system' }
    const original = publicationScopes(true, target, '', 1, 'statement')
    for (const change of [
      { database_id: 'cn-01' }, { instance_id: 'eu' }, { db_name: 'db_member' },
      { need_rollback: JSON.stringify({ shard_db: false, data_source_ids: ['eu', 'us', 'sea', 'pobeice'] }) },
    ]) {
      const updated = publicationScopes(true, { ...target, ...change }, '', 1, 'statement')
      expect(updated.scope).not.toBe(original.scope)
      expect(updated.inputScope).not.toBe(original.inputScope)
    }
    expect(publicationScopes(true, target, '', 2, 'statement').scope).not.toBe(original.scope)
    expect(publicationScopes(true, target, '', 1, 'changed').inputScope).not.toBe(original.inputScope)
    expect(publicationScopes(true, { ...target, biz_service_id: 'other' }, '', 1, 'statement').inputScope).not.toBe(original.inputScope)
  })

  it('按本次选库展示共同待发语句，摘要隐藏此前关联，旧响应沿用原文案', () => {
    const current = { parts: null, available: 2, total: 2, target_count: 4, prior_batch: true }
    expect(batchAvailability(current)).toBe('此前已关联 · 本次 4 库均可发 2/2 条')
    expect(batchAvailability({ ...current, target_count: 1 })).toBe('此前已关联 · 本次 1 库可发 2/2 条')
    expect(batchAvailability({ ...current, summary_only: true })).toBe('本次 4 库均可发 2/2 条')
    expect(batchAvailability({ ...current, available: 1 })).toContain('4 库共同可发 1/2 条')
    expect(batchAvailability({ parts: null, available: 2, total: 2 })).toBe('2/2')
    expect(batchAvailability({ parts: null, available: 1, total: 2 })).toContain('仅剩 1/2')
  })

  it('已发、在途和部分重叠的提示不覆盖新选择中可用的同一张测试单', () => {
    const no = 'T46ce81ccbe98'
    const ticket = { id: 't', no, user: 'dev', db: 'db_member_00', mine: false, parts: null, at: '', score: 100, matched: 2, production: 2, basis: '分库与基础库匹配' }
    for (const state of ['pending', 'published', 'mixed'] as const) {
      const result = { comparison: 'ready' as const, matched_statuses: [{ no, state, total: 2 }] }
      const rows = statusRows({ ...result, items: [] })
      expect(rows).toHaveLength(1)
      expect(rows[0].published).toBe(state === 'published')
      expect(statusRows({ ...result, items: [ticket] })).toHaveLength(0)
      expect(historyRows([ticket], [], no.toLowerCase()).matching).toEqual([ticket])
    }
  })
})

describe('会员库测试单关联', () => {
  const no = 'Teb57cb457e18'
  const lookup = no.toLowerCase()
  it('管理员诊断只对精确搜索可见，不进入关联和批量回填', () => {
    const result = { items: [], comparison: 'invalid' as const, local_diagnostic: { no, reason: '测试执行证据不足' } }
    expect(statusRows(result)).toEqual([])
    expect(statusRows(result, lookup.slice(0, 9))).toEqual([])
    expect(statusRows(result, 't0123456789ab')).toEqual([])
    const rows = statusRows(result, lookup)
    expect(rows).toHaveLength(1)
    expect(rows[0]).toMatchObject({ no, mine: false, parts: null, summary_only: true, user: '', db: '' })
    expect(historyRows([], rows, lookup).matching).toEqual([])
    expect(historyRows([], rows, lookup).unavailable).toEqual(rows)
    expect(historyRows([], rows, lookup, 'mine').unavailable).toEqual([])
    expect(statusRows({ items: [], excluded: rows }, lookup)).toEqual([])
  })
  it('生产解析诊断和分表提示兼容旧接口', () => {
    const comparison_reason = '生产 SQL 第 2 条语句（第 4 行，第 1 列）无法识别数组类型'
    expect(matchHint({ comparison: 'invalid', comparison_reason })).toBe(comparison_reason)
    expect(matchHint({ comparison: 'invalid' })).toContain('语句边界')
    expect(matchHint({ comparison: 'ready', suggestion: 'tbl_customer_order_' })).toContain('tbl_customer_order_')
  })
  it('差异确认同时绑定表名匹配规则和原确认值', async () => {
    const modal = vi.spyOn(Modal, 'confirm').mockReturnValue({ destroy: vi.fn(), update: vi.fn() })
    vi.stubGlobal('React', React)
    try {
      const analysis: Analysis = {
        Matched: 1, Minimum: 50, Tests: 2, Production: 2, TestSQL: 4, ProdSQL: 16,
        Extra: ['第 2 条等 8 条 · 首次建单时的顾客身份类型值'], Remaining: ['顾客身份类型值'],
        Hints: ['生产有 8 条列注释未匹配'], Warnings: ['测试 2 张分表 → 生产 8 张分表'], Hits: {},
      }
      const result = confirmPublication({ analysis, confirmation: 'token', valid: true, message: '', items: [], table_rule: 'table-family-v1' }, [], [], false, vi.fn())
      const options = modal.mock.calls[0][0]
      const html = renderToStaticMarkup(React.createElement('div', null, options.content))
      expect(html).toContain('50%')
      expect(html).toContain('生产有 8 条列注释未匹配')
      expect(html).toContain('首次建单时的顾客身份类型值')
      options.onOk?.()
      expect(await result).toMatchObject({ ddl_table_match: 'table-family-v1', ddl_confirmation: 'token' })
    } finally {
      modal.mockRestore()
      vi.unstubAllGlobals()
    }
  })
})
