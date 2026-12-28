import React from 'react'
import { renderToStaticMarkup } from 'react-dom/server'
import { Modal } from 'antd'
import { afterAll, describe, expect, it, vi } from 'vitest'
import { tenantChanges, tenantEditFields } from '../config/Tenants'
import { confirmPublication, useDdlMatch } from './DdlMatch'
import { serviceBlock, testTicketPolicy, validServiceView } from './ddlService'

vi.mock('../../api/request', () => ({ default: { post: vi.fn() }, getAuthEpoch: () => 1 }))
vi.mock('../../store', () => ({}))
vi.mock('../../store/authSlice', () => ({}))

describe('生产 DDL 租户关联要求', () => {
  vi.stubGlobal('React', React)
  afterAll(() => vi.unstubAllGlobals())

  it('旧租户默认开启，关闭值可回显，保存只发送修改的开关', () => {
    const tenant = { id: '1', code: 'abc', name: 'A', status: 'active' }
    const initial = tenantEditFields(tenant)
    expect(initial.ddl_require_test_ticket).toBe(1)
    const same = tenantChanges(tenant, initial)
    expect(same.changed).toBe(false)
    expect(same.fields).not.toHaveProperty('ddl_require_test_ticket')
    expect(same.fields).not.toHaveProperty('admin_user_ids')
    const next = tenantChanges(tenant, { ...initial, ddl_require_test_ticket: 0 })
    expect(next.changed).toBe(true)
    expect(next.fields.ddl_require_test_ticket).toBe(0)
    expect(next.fields).not.toHaveProperty('ddl_require_service')
    const off = { ...tenant, ddl_require_test_ticket: 0 }
    expect(tenantEditFields(off).ddl_require_test_ticket).toBe(0)
    const service = tenantChanges(off, { ...tenantEditFields(off), ddl_require_service: 1 })
    expect(service.fields.ddl_require_service).toBe(1)
    expect(service.fields).not.toHaveProperty('ddl_require_test_ticket')
  })

  it.each([[false, false], [false, true], [true, false], [true, true]])('服务开关 %s、关联开关 %s', (required, link) => {
    const view = { required, require_test_ticket: link }
    expect(validServiceView(view)).toBe(true)
    expect(!!serviceBlock(view, '', false)).toBe(required)
    const policy = testTicketPolicy('prod', '', view)
    expect(policy).toEqual({ showPicker: link, match: link, expected: link })
    expect(testTicketPolicy('prod', 'test', view)).toEqual({ showPicker: link, match: true, expected: link })
    expect(testTicketPolicy('test', '', view)).toEqual({ showPicker: false, match: false, expected: undefined })
  })

  it('缺字段按开启处理，类型错误时不能接受配置', () => {
    const legacy = { required: false }
    expect(validServiceView(legacy)).toBe(true)
    expect(testTicketPolicy('prod', '', legacy)).toEqual({ showPicker: true, match: true, expected: undefined })
    for (const value of [null, 0, 1, 'false', 'true']) {
      expect(validServiceView({ ...legacy, require_test_ticket: value })).toBe(false)
    }
    expect(validServiceView(undefined)).toBe(false)
  })

  it('关闭后候选尚未加载也可独立提交，不附加差异和范围确认', async () => {
    let approval: Promise<unknown> | undefined
    function Disabled() {
      const match = useDdlMatch(false, { database_id: 'db', db_name: 'demo', instance_id: 'i', domain: 'd',
        need_rollback: '{}', biz_service_id: '' }, '', 'draft', '', vi.fn(), vi.fn())
      expect(match.invalid).toBe(false)
      expect(match.reference).toBeUndefined()
      expect(match.ids).toEqual([])
      approval = match.confirm([], [], vi.fn())
      return null
    }
    renderToStaticMarkup(React.createElement(Disabled))
    expect(await approval).toEqual({})
  })

  it('配置或目标变化时原确认作废，不能在新表单提交', async () => {
    const abort = new AbortController()
    const destroy = vi.fn()
    const modal = vi.spyOn(Modal, 'confirm').mockReturnValue({ destroy, update: vi.fn() })
    try {
      const approval = confirmPublication({ message: '', items: [], valid: true, confirmation: 'stale' }, [], [], false, vi.fn(), abort.signal)
      abort.abort()
      expect(await approval).toBe(false)
      expect(destroy).toHaveBeenCalledOnce()
    } finally { modal.mockRestore() }
  })
})
