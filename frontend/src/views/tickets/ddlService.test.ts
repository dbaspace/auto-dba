import React from 'react'
import { renderToStaticMarkup } from 'react-dom/server'
import { afterAll, describe, expect, it, vi } from 'vitest'
import { resolveService, serviceBlock, type ServiceView } from './ddlService'
import { useDdlMatch } from './DdlMatch'
import DdlServiceHistory from './DdlServiceHistory'

vi.mock('../../api/request', () => ({ default: {}, getAuthEpoch: () => 1 }))

describe('DDL 服务与测试工单', () => {
  vi.stubGlobal('React', React)
  afterAll(() => vi.unstubAllGlobals())
  const view: ServiceView = {
    required: true, suggested: ['a'], services: [{ id: 'a', name: '甲' }, { id: 'b', name: '乙' }],
  }
  const target = {
    database_id: 'db', db_name: 'db_sc_order_0', instance_id: 'pg', need_rollback: '{}',
    domain: 'pg', biz_service_id: '', sql_content: '',
  }

  it('优先使用历史锁定，其次保留用户已选的完整服务集合，再使用唯一映射', () => {
    expect(resolveService({ ...view, locked: true, service_id: 'a,b' }, ['b']).id).toBe('a,b')
    expect(resolveService(view, ['b', 'a', 'a']).id).toBe('a,b')
    expect(resolveService(view, ['b']).id).toBe('b')
    expect(resolveService(view).id).toBe('a')
    expect(resolveService(view, []).id).toBe('')
    expect(resolveService({ ...view, suggested: ['a', 'b'] }).id).toBe('')
    expect(resolveService({ ...view, suggested: ['a', 'b'] }, undefined, 'b').id).toBe('b')
    expect(resolveService({ required: false }, ['a']).id).toBe('')
  })

  it('多选中任意服务失效，整组重新选择，不会自动切换为另一服务', () => {
    const next = resolveService(view, ['a', 'revoked'])
    expect(next.id).toBe('')
    expect(next.hint).toContain('重新选择')
    expect(serviceBlock(view, next.id, false)).toContain('选择服务')
  })

  it('加载中、加载失败、策略拒绝和未选服务均禁用关联入口', () => {
    function Panel({ reason }: { reason: string }) {
      const match = useDdlMatch(true, target, reason, '', '', vi.fn(), vi.fn())
      expect(match.invalid).toBe(true)
      expect(match.confirmation).toBeUndefined()
      return match.panel
    }
    for (const reason of [
      serviceBlock(undefined, 'a', false), serviceBlock(undefined, '', true),
      serviceBlock({ ...view, message: '未授权' }, 'a', false), serviceBlock(view, '', false),
    ]) {
      expect(reason).toBeTruthy()
      const html = renderToStaticMarkup(React.createElement(Panel, { reason }))
      expect(html).toContain(reason)
      expect(html).toMatch(/<button[^>]*disabled/)
      expect(html).not.toContain('服务不一致')
    }
    expect(serviceBlock({ required: false }, '', false)).toBe('')
    expect(serviceBlock(view, 'a', false)).toBe('')
  })

  it('未选服务时可按测试工单号反查，不能自动代选', () => {
    const apply = vi.fn()
    const html = renderToStaticMarkup(React.createElement(DdlServiceHistory, {
      view, request: target, selection: '', selectedTickets: [], apply,
    }))
    expect(html).toContain('按测试工单号查找服务')
    expect(apply).not.toHaveBeenCalled()
  })
})
