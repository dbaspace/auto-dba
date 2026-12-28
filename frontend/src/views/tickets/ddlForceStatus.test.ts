import React from 'react'
import { renderToStaticMarkup } from 'react-dom/server'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import api from '../../api/request'
import { correctionHint, Release, canPrepare } from './ddlRelease'
import { canForce, CorrectionRow, ForceActions, ordinaryCorrection, reviewableRows, submitForced } from './DdlForceStatus'
import { StatusCorrection } from './ReleaseActions'

vi.mock('../../api/request', () => ({ default: { post: vi.fn() }, getAuthEpoch: () => 1 }))
// Render modal contents inline in the node test environment, without a browser portal.
vi.mock('antd', async importOriginal => ({
  ...await importOriginal<typeof import('antd')>(),
  Modal: ({ title, children, okButtonProps }: any) => React.createElement('div', { 'data-disabled': okButtonProps?.disabled }, title, children),
}))

function row(id: string, review = false): Release {
  return {
    kind: 'test', test_ticket_id: id, test_tickets: [{ ticket_id: id, ticket_no: 'T' + id, status: 'executed' }],
    tenant_id: 'A', tenant: '供应链', test_db: 'db_sc_knowledge', test_submitter: 'user', test_created_at: '2026-12-02',
    engine: 'postgres', prod_done: 0, prod_scope: 5, sql_snippet: 'DDL', require_service: false, logical_sha: 'sha',
    conclusion: '', auto_status: review ? '待核实' : '待提交生产单', completeness: review ? '待核实' : '不完整',
    reasons: review ? ['测试与生产 SQL 或分库规则不一致，请对比工单'] : [],
    basis: 'basis-' + id, force_status_protected: true, can_force_status: true,
  }
}
const first = row('1')
const second = row('2', true)
const ordinary = { ...second, force_status_protected: false, can_force_status: false, writable: true }
const saved = { ...first, override: '已上线', can_reset_force_status: true, reset_auto_status: '待提交生产单' }
const draft = { batch: true, confirmed: true, reason: '  已核对  ', proof: {}, value: '未上线' }

describe('历史状态权限和核查弹窗', () => {
  it('只按逐行权限提供操作，旧服务端、受限摘要、跨租户及普通修正不可绕过', () => {
    const buttons = (r: Release) => renderToStaticMarkup(React.createElement(ForceActions, { row: r, open: vi.fn() }))
    expect(buttons(first)).toContain('强制修正状态')
    expect(buttons(first)).not.toContain('恢复自动判定')
    expect(buttons(saved)).toContain('恢复自动判定')
    expect(buttons({ ...saved, can_force_status: false })).not.toContain('强制修正状态')
    for (const r of [ordinary, { ...first, restricted: true }, { ...first, can_force_status: false }, { ...first, basis: '' }]) {
      expect(buttons(r)).toBe('')
    }
    expect(ordinaryCorrection({ ...first, writable: true })).toBe(false)
    expect(ordinaryCorrection(ordinary)).toBe(true)
    expect(correctionHint(second, false, true)).toBe('')
    expect(correctionHint({ ...second, can_force_status: false, force_status_switch: true }, true, true)).toContain('供应链')
    expect(canPrepare({ ...saved, can_create: true }, { instance_id: 'i', instance_name: 'name', db_name: 'db', landed: false })).toBe(false)
  })

  it('两个状态均可逐条勾选，人工结论不进入批量，普通修正单独提交', () => {
    const page = [first, second, saved, ordinary, { ...first, can_force_status: false }]
    expect(reviewableRows(page, false)).toEqual([first, second])
    expect(reviewableRows(page, true)).toEqual([first, second, ordinary])
    const modal = (rows: Release[]) => renderToStaticMarkup(React.createElement(StatusCorrection, {
      rows, batch: true, close: vi.fn(), reload: vi.fn(), report: vi.fn(), initial: '',
    }))
    const html = modal([second])
    for (const text of ['已选 0 / 1', 'data-disabled="true"', '不增加生产覆盖', 'SQL 或分库规则不一致', '未关联', '0/5', '供应链', 'db_sc_knowledge']) {
      expect(html).toContain(text)
    }
    expect(modal([first, ordinary])).toContain('本页核查类型')
    expect(modal([ordinary])).toContain('逐项核查并修正')
    expect(renderToStaticMarkup(React.createElement(CorrectionRow, { row: saved }))).toContain('当前 已上线 · 系统判定 待提交生产单')
  })

  it('大页可以选择第 200 条，单次仍限 20 条，保留每条记录的权限检查', () => {
    const rows = Array.from({ length: 200 }, (_, i) => row(String(i + 1), i % 2 === 0))
    const items = reviewableRows(rows, true)
    expect(items).toHaveLength(200)
    expect(items[199].test_ticket_id).toBe('200')
    expect(canForce(items.slice(-20), draft)).toBe(true)
    expect(canForce(items.slice(-21), draft)).toBe(false)
    expect(reviewableRows([{ ...items[199], restricted: true }], true)).toEqual([])
  })

  it('逐条校验依据和范围，禁止混入异租户、普通修正、空原因及重复结论', () => {
    for (const rows of [[], [first, ordinary], [saved], [first, { ...second, tenant_id: 'B' }], Array(21).fill(first)]) {
      expect(canForce(rows, draft)).toBe(false)
    }
    for (const patch of [{ value: '' }, { value: '执行成功' }, { confirmed: false }, { value: '待核实' }, { reason: '  ' }]) {
      expect(canForce([second], { ...draft, ...patch })).toBe(false)
    }
    const partial = { ...draft, value: '部分执行', proof: { '1': { evidence: '证据', completed: '北京' }, '2': { evidence: '工单' } } }
    expect(canForce([first, second], partial)).toBe(false)
    expect(canForce([first], partial)).toBe(true)
    expect(canForce([first, second], { ...partial, value: '已上线' })).toBe(true)
    expect(canForce([first, second], { ...draft, value: '已上线' })).toBe(false)
  })
})

describe('强制修正逐单请求', () => {
  const post = vi.mocked(api.post)
  beforeEach(() => { post.mockReset() })
  it('顺序独立提交，保留冲突和失败，权限失效后停止', async () => {
    let id = 0
    post.mockResolvedValueOnce({}).mockRejectedValueOnce({ response: { status: 409, data: { message: '已变化' } } })
      .mockRejectedValueOnce({ response: { status: 500 } }).mockRejectedValueOnce({ response: { status: 403 } })
    const results = await submitForced([first, second, row('3'), row('4'), row('5')], draft, () => true, () => String(++id))
    expect(results.map(r => r.status)).toEqual(['成功', '冲突', '失败', '失败', '未处理'])
    expect(results[1]).toMatchObject({ no: 'T2', reason: '已变化' })
    expect(post).toHaveBeenCalledTimes(4)
    expect(post.mock.calls[1][0]).toBe('/tickets/ddl-release-events')
    expect(post.mock.calls[1][1]).toMatchObject({ test: '2', basis: 'basis-2', kind: 'force_status', reason: '已核对', tenant_id: 'A', request_id: '2', confirmed: true })
  })

  it('切换会话立即停止剩余项，恢复只允许单条', async () => {
    const results = await submitForced([first, second], draft, () => post.mock.calls.length === 0, () => 'a')
    expect(results.map(r => r.status)).toEqual(['成功', '未处理'])
    const reset = { ...draft, value: '恢复自动判定' }
    expect(canForce([saved], reset)).toBe(false)
    expect(canForce([first], { ...reset, batch: false })).toBe(false)
    await submitForced([saved], { ...reset, batch: false }, () => true, () => 'b')
    expect(post.mock.calls[1][1]).toMatchObject({ kind: 'force_status_reset', value: '', batch: false })
  })
})
