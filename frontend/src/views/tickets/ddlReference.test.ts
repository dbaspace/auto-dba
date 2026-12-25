import React from 'react'
import { renderToStaticMarkup } from 'react-dom/server'
import { Modal } from 'antd'
import { afterAll, describe, expect, it, vi } from 'vitest'
import { confirmPublication, historyRows, publicationSelection, referenceCandidate } from './DdlMatch'
import { publicationSQL, type Release } from './ddlRelease'
import ReleaseActions from './ReleaseActions'
import { historyTime, previewLabel } from './HistoryLink'

vi.mock('../../api/request', () => ({ default: {}, getAuthEpoch: () => 1 }))

describe('历史修复与跨租户测试摘要', () => {
  vi.stubGlobal('React', React)
  afterAll(() => vi.unstubAllGlobals())

  const ref = referenceCandidate({ ref: 'ref.123.signed', user: 'b', no: 'T…4321', count: 2, at: '2026-11-01' })
  const own = { ...ref, id: 'local', reference: false, user: 'a', mine: true }
  it('跨租户只显示摘要，不参加批量选择和回填', () => {
    const rows = historyRows([own, ref], [], '')
    expect(rows.visible).toEqual([own, ref])
    expect(rows.matching).toEqual([own])
    expect(historyRows([own, ref], [], '', 'mine').visible).toEqual([own])
    expect(publicationSQL([ref], [ref.id])).toBe('')
    expect(publicationSelection([ref.id])).toEqual({ test_ticket_ids: [], ddl_test_ref: ref.id })
    expect(publicationSelection(['local'])).toEqual({ test_ticket_ids: ['local'] })
  })

  it('无服务的匹配摘要不透露提交人，也不生成提交人筛选项', () => {
    const anonymous = referenceCandidate({ ref: 'ref.opaque', user: '', no: 'T…abcd', count: 2, at: '2026-11-01' })
    const result = historyRows([anonymous], [], '')
    expect(result.visible[0].basis).toContain('匿名')
    expect(result.authors.map(a => a.value)).toEqual(['all', 'mine'])
    expect(historyRows([anonymous], [], '', 'user:b').visible).toEqual([])
    expect(publicationSQL([anonymous], [anonymous.id])).toBe('')
    expect(publicationSelection([anonymous.id])).toEqual({ test_ticket_ids: [], ddl_test_ref: anonymous.id })
  })

  it('跨租户确认沿用范围确认并保留当前生产 SQL', async () => {
    const modal = vi.spyOn(Modal, 'confirm').mockReturnValue({ destroy: vi.fn(), update: vi.fn() })
    try {
      const result = confirmPublication({ items: [], referenced: true, valid: true, message: '',
        confirmation: 'confirm', release_scope: { basis: 'frozen', required: false, tests: [] } }, [], [], false, vi.fn())
      const options = modal.mock.calls[0][0]
      expect(renderToStaticMarkup(React.createElement('div', null, options.content))).toContain('不会在测试库执行操作')
      options.onOk?.()
      expect(await result).toEqual({ ddl_confirmation: 'confirm', ddl_scope: { basis: 'frozen', confirmed: false } })
    } finally { modal.mockRestore() }
  })

  const actions = (fields: Partial<Release>, manage = false) =>
    renderToStaticMarkup(React.createElement(ReleaseActions, {
      row: { kind: 'test', tenant: '甲', test_ticket_id: 't', test_tickets: [], ...fields } as Release,
      manage, targets: [], reload: async () => {},
    }))

  it('只有独立授权才显示历史操作，不开放其他管理操作', () => {
    expect(actions({})).not.toContain('关联生产工单')
    const html = actions({ history_link: true })
    expect(html).toContain('关联生产工单')
    expect(html).not.toContain('设置发布意图')
    expect(html).not.toContain('解除关联')
    expect(actions({ history_undo: ['p'] })).toContain('解除关联')
    expect(actions({ history_switch: true })).toContain('切换到工单所属租户')
    expect(actions({ history_link: true }, true).match(/关联生产工单/g)).toHaveLength(1)
    expect(actions({}, true)).toContain('设置生产库映射')
  })

  it('用筛选器的 UTC+8 时区显示跨日提交时间', () => {
    expect(historyTime('2026-10-31T16:00:00Z')).toContain('2026/11/1')
    expect(historyTime('2026-11-01T16:00:00Z')).toContain('2026/11/2')
  })

  it('历史已执行不展示推断覆盖', () => {
    expect(previewLabel({ completeness: '完整', state: '历史已执行', done: 0, total: 14,
      items: [], test: {} as never, basis: 'test' })).toBe('完整 · 历史已执行 · 历史记录')
  })
})
