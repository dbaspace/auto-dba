import React from 'react'
import { renderToStaticMarkup } from 'react-dom/server'
import { describe, expect, it, vi } from 'vitest'
import api from '../../api/request'
import ReleaseActions, { saveReleaseEdit } from './ReleaseActions'
import { intentChoices, notifyIntentChange, watchIntentChanges, type IntentPreview } from './ddlIntent'
import { CaseActions, type CaseView } from './DdlHandling'
import { canPrepare, coverage, type Release, statusOf } from './ddlRelease'
import { ordinaryCorrection, reviewableRows } from './DdlForceStatus'

vi.mock('../../api/request', () => ({ default: { post: vi.fn() }, getAuthEpoch: () => 1 }))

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

describe('划转历史测试单的发布意图', () => {
  const preview: IntentPreview = {
    row, test: 'test', epoch: 1, request: 'request-id-123',
    policy: { basis: 'preview', notice: '核验通过', values: ['已废弃', '暂缓', '仅测试'] },
  }
  it('只允许核验通过的值，切单、切租户和刷新后不沿用核验结果', () => {
    const checked = intentChoices(row, 'test', 1, preview)
    expect(checked.proof).toEqual({ basis: 'preview', request_id: 'request-id-123' })
    expect(checked.values).toEqual(['仅测试', '暂缓', '已废弃'])
    for (const pending of [
      intentChoices(row, 'test', 1),
      intentChoices(row, 'other', 1, preview),
      intentChoices(row, 'test', 2, preview),
      intentChoices({ ...row }, 'test', 1, preview),
      intentChoices(row, 'test', 1, { ...preview, request: '' }),
    ]) {
      expect(pending.proof).toBeUndefined()
      expect(pending.values).toEqual([])
    }
  })
  it('阻断时显示后端原因，普通意图不带历史核验字段，恢复需明确选择', () => {
    const blocked = intentChoices(row, 'test', 1, { ...preview, policy: { notice: '缺少登记库 ID' } })
    expect(blocked.notice).toContain('登记库 ID')
    expect(blocked.values).toEqual([])
    expect(blocked.proof).toBeUndefined()
    const restore = intentChoices(row, 'test', 1, { ...preview, policy: { basis: 'ok', values: ['', '已替代'] } })
    expect(restore.values).toEqual([''])
    const ordinary = intentChoices(row, 'test', 1, { ...preview, policy: { ordinary: true } })
    expect(ordinary).toEqual(intentChoices(row, '', 1))
    expect(ordinary.values).toContain('已替代')
    expect(ordinary.proof).toBeUndefined()
  })
  it('保留原判断和范围，历史意图退出本页核查，恢复后重新计算', () => {
    const current = { ...row, intent_status: '已废弃', intent: '已废弃' }
    expect(statusOf(current)).toBe('已废弃')
    expect(current.auto_status).toBe('待核实')
    expect(coverage(current)).toBe('范围待确认')
    expect(ordinaryCorrection(current)).toBe(false)
    expect(reviewableRows([current], true)).toEqual([])
    expect(statusOf({ ...current, intent_status: undefined })).toBe('待核实')
    expect(statusOf({ ...current, override: '已上线' })).toBe('已上线')
    expect(statusOf({ ...current, tracking: '已移出版本管理', removed: true })).toBe('已移出版本管理')
  })
  it('按单保存，过期会话和非法意图不发请求，冲突不刷新，成功才刷新看板及候选', async () => {
    const post = vi.mocked(api.post)
    const edit = { kind: 'intent' as const, test: 'test', value: '已废弃', reason: '无需上线', prod: '', targets: ['old'] }
    const choices = intentChoices(row, 'test', 1, preview)
    const reload = vi.fn()
    const refresh = vi.fn()
    const stop = watchIntentChanges(refresh)
    await saveReleaseEdit(edit, choices, 2, reload)
    await saveReleaseEdit({ ...edit, value: '已替代' }, choices, 1, reload)
    await saveReleaseEdit({ ...edit, reason: ' ' }, choices, 1, reload)
    await saveReleaseEdit(edit, intentChoices(row, 'test', 1), 1, reload)
    expect(post).not.toHaveBeenCalled()
    post.mockRejectedValueOnce({ response: { status: 409 } }).mockResolvedValue({})
    await expect(saveReleaseEdit(edit, choices, 1, reload)).rejects.toMatchObject({ response: { status: 409 } })
    expect(reload).not.toHaveBeenCalled()
    expect(refresh).not.toHaveBeenCalled()
    await saveReleaseEdit(edit, choices, 1, reload)
    expect(post.mock.calls[1][0]).toBe('/tickets/ddl-release-events')
    expect(post.mock.calls[1][1]).toEqual({ kind: 'intent', test: 'test', reason: '无需上线', value: '已废弃', ...choices.proof })
    expect(post.mock.calls[0][1]).toEqual(post.mock.calls[1][1])
    expect(refresh).toHaveBeenCalledOnce()
    expect(reload).toHaveBeenCalledOnce()
    await saveReleaseEdit(edit, intentChoices(row, '', 1), 1, reload)
    expect(post.mock.calls[2][1]).toEqual(edit)
    expect(refresh).toHaveBeenCalledOnce()
    stop()
  })
  it('通知打开的提单表单重新核验候选，已关闭表单不再刷新', () => {
    const refresh = vi.fn()
    const stop = watchIntentChanges(refresh)
    notifyIntentChange()
    stop()
    notifyIntentChange()
    expect(refresh).toHaveBeenCalledOnce()
  })
})
