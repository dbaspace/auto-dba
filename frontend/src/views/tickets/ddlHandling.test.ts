import React from 'react'
import { renderToStaticMarkup } from 'react-dom/server'
import { describe, expect, it, vi } from 'vitest'
import ReleaseActions from './ReleaseActions'
import { CaseActions, type CaseView } from './DdlHandling'
import { canPrepare, coverage, type Release, statusOf } from './ddlRelease'
import { ordinaryCorrection, reviewableRows } from './DdlForceStatus'

vi.mock('../../api/request', () => ({ default: {}, getAuthEpoch: () => 1 }))

const row: Release = {
  inspect_handling: true, test_ticket_id: 'test', tenant: '默认租户', tenant_id: 'A',
  test_tickets: [{ ticket_id: 'test', ticket_no: 'Td559dd51faed', status: 'executed' }],
  test_db: 'db_report', engine: 'postgres', require_service: false,
  sql_snippet: '', logical_sha: '', conclusion: '', prod_done: 0, prod_scope: 0,
  auto_status: '待核实', review: true, writable: true, kind: 'test', can_create: true,
}
const view: CaseView = { basis: 'preview', working: '大数据', owners: '大数据', notice: '核实原工单归属', actions: ['verify', 'close', 'undo'] }
const render = (mode: 'transfer' | 'isolate', r: Release, data?: CaseView) =>
  renderToStaticMarkup(React.createElement(CaseActions, { mode, row: r, view: data, reload: vi.fn() }))

describe('历史 DDL 处理', () => {
  it('仅显示当前核验的操作，未授权、仅摘要、未完成预览和旧服务端无操作', () => {
    expect(render('transfer', row)).toBe('')
    expect(render('transfer', { ...row, inspect_handling: undefined }, view)).toBe('')
    expect(render('transfer', { ...row, restricted: true }, view)).toBe('')
    expect(render('transfer', row, { ...view, basis: '' })).not.toContain('<button')
    expect(render('isolate', row, view)).toBe('')
    const html = render('transfer', row, view)
    for (const label of ['默认租户', '大数据', '工作租户', '核实库划转', '撤销划转处理']) expect(html).toContain(label)
    expect(html).not.toContain('结束原租户待办')
    for (const [action, label] of [['remove', '移出版本管理'], ['restore', '恢复到版本管理']] as const) {
      const text = render('isolate', row, { ...view, actions: [action] })
      expect(text).toContain(label)
      expect(text).not.toContain('核实库划转')
    }
  })
  it('移出与恢复不依赖普通管理权限，有权限时位于解除关联之后', () => {
    for (const manage of [false, true]) {
      const handling = React.createElement(CaseActions, {
        mode: 'isolate', row, reload: vi.fn(), view: { ...view, actions: ['remove'] },
      })
      const html = renderToStaticMarkup(React.createElement(ReleaseActions, { row, manage, handling, reload: vi.fn(), targets: [] }))
      expect(html.split('移出版本管理')).toHaveLength(2)
      expect(html.includes('解除关联')).toBe(manage)
      expect(html.indexOf('移出版本管理')).toBeGreaterThan(html.indexOf('解除关联'))
    }
  })

  it('关闭跟踪和错单移出均不增加覆盖，不参与本页核查或建单', () => {
    const closed = { ...row, tracking_closed: true, tracking: '已划转 · 原租户无需跟进' }
    const removed = { ...row, removed: true, tracking: '已移出版本管理' }
    expect(statusOf({ ...row, tracking: '已核实库划转' })).toBe('待核实')
    expect(reviewableRows([row, removed, closed], true)).toEqual([row])
    for (const r of [closed, removed]) {
      expect(coverage(r)).toBe('范围待确认')
      expect(statusOf(r)).toBe(r.tracking)
      expect(ordinaryCorrection(r)).toBe(false)
      expect(canPrepare(r, { instance_id: 'sg', instance_name: 'prod', db_name: 'db_report', landed: false })).toBe(false)
    }
  })
})
