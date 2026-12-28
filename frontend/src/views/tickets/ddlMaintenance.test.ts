import React from 'react'
import { renderToStaticMarkup } from 'react-dom/server'
import { describe, expect, it, vi } from 'vitest'
import { TicketPublicationScope, type ScopeSummary } from './DdlScope'
import { DdlServiceEditor, editableNumbers, serviceDiff } from './DdlServiceEditor'

vi.mock('../../api/request', () => ({ default: {}, getAuthEpoch: () => 1 }))

describe('生产 DDL 发布范围', () => {
  const scope: ScopeSummary = {
    test_no: 'T1', decision: 'confirmed_subset', envs: 7, matched: 7,
    previous: { count: 0, envs: 0 }, selected: { count: 5, envs: 5 }, excluded: { count: 2, envs: 2 },
  }
  const match = { id: '测试工单关联', tests: 1, targets: 5, reason: '可在关联版本查看逐库发布进度' }
  const render = (extra: Partial<React.ComponentProps<typeof TicketPublicationScope>['match']>) =>
    renderToStaticMarkup(React.createElement(TicketPublicationScope, { match: { ...match, ...extra } }))
  it('默认收起，数字取自各组，未授权库仅显示数量', () => {
    const html = render({ release_scopes: [scope] })
    expect(html).not.toMatch(/<details[^>]* open/)
    const summary = html.split('</summary>')[0]
    for (const text of ['关联测试单 1 张', '提交时匹配 7 环境 / 7 库', '本次提交 5 环境 / 5 库', '已确认本次不发 2 环境 / 2 库', '展开明细', '收起明细']) {
      expect(summary).toContain(text)
    }
    expect(html).toContain('其中 5 个库仅显示数量')
    expect(html).toContain('其中 2 个库仅显示数量')
    expect(html).toContain(match.reason)
    expect(summary).not.toContain(match.reason)
  })
  it('多单不累加，历史单不出现空折叠，异常留在折叠区外', () => {
    expect(render({})).not.toContain('<details')
    const html = render({ tests: 3, release_scopes: [scope,scope], changed: true, remaining: '剩余待核实' })
    expect(html.split('<details')[0]).toContain('剩余待核实')
    expect(html.split('<details')[0]).toContain('版本或目标已变化')
    expect(html).toContain('可核对 2 条范围记录')
    expect(html).toContain('含本次不发范围')
    expect(html).not.toContain('14 库')
  })
  it('跨租户提示常显，区分本次和此前的范围', () => {
    const html = render({ id: '已引用跨租户测试单', reason: '仅统计当前租户的生产执行记录',
      release_scopes: [{ ...scope, test_no: '跨租户测试单', decision: 'all_selected',
        previous: { count: 2, envs: 1 }, excluded: { count: 0, envs: 0 } }] }).split('</summary>')[0]
    expect(html).toContain('仅统计当前租户的生产执行记录')
    expect(html).toContain('此前已纳入 1 环境 / 2 库')
    expect(html).toContain('已全部纳入')
  })
})

describe('服务维护', () => {
  it('逐张判断，去重，默认不可维护', () => {
    const no = { ticket_no: 'T1', ticket_id: '1', can_edit_service: true }
    const numbers = editableNumbers([no, no, { ticket_no: 'T2', ticket_id: '2' }])
    expect(numbers).toEqual(['T1'])
    const render = (tickets: string[]) => renderToStaticMarkup(React.createElement(DdlServiceEditor, { tickets, reload: vi.fn() }))
    expect(render([])).toBe('')
    expect(render(numbers)).toContain('维护服务')
  })
  it('补绑、改绑、空集、旧服务不可用、仅改变顺序', () => {
    expect(serviceDiff([], ['a'], ['a']).valid).toBe(true)
    expect(serviceDiff(['x','a'], ['b','a'], ['a','b'])).toEqual({ added: ['b'], removed: ['x'], valid: true })
    for (const ids of [[], ['x'], ['b','a']]) expect(serviceDiff(['a','b'], ids, ['a','b']).valid).toBe(false)
  })
})
