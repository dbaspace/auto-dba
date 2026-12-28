import { createElement } from 'react'
import { renderToStaticMarkup } from 'react-dom/server'
import dayjs from 'dayjs'
import { describe, expect, it, vi } from 'vitest'
import QueryAudits from './QueryAudits'
import { auditTimeParams } from './queryAuditTime'

vi.mock('../../api/request', () => ({ default: { get: vi.fn() } }))

describe('查询审计时间范围', () => {
  const start = dayjs('2026-12-28T17:50:44+08:00')
  const end = dayjs('2026-12-28T17:50:47+08:00')

  it('初始和清空时省略两个参数', () => {
    expect(auditTimeParams(null)).toEqual({})
    expect(auditTimeParams([null, null])).toEqual({})
  })

  it('使用带时区的整秒，同一秒和跨日均可查询', () => {
    expect(auditTimeParams([start, end])).toEqual({
      date_from: '2026-12-28T09:50:44Z', date_to: '2026-12-28T09:50:47Z',
    })
    expect(auditTimeParams([start, start])).toEqual({
      date_from: '2026-12-28T09:50:44Z', date_to: '2026-12-28T09:50:44Z',
    })
    expect(auditTimeParams([dayjs('2026-12-28T00:00:00+08:00'), dayjs('2026-12-28T23:59:59.999+08:00')])).toEqual({
      date_from: '2026-12-27T16:00:00Z', date_to: '2026-12-28T15:59:59Z',
    })
  })

  it('拒绝不完整、无效或倒置的范围', () => {
    expect(auditTimeParams([start, null])).toEqual({ error: '请选择完整的时间范围' })
    expect(auditTimeParams([null, end])).toEqual({ error: '请选择完整的时间范围' })
    expect(auditTimeParams([start, dayjs('invalid')])).toEqual({ error: '请输入有效的时间' })
    expect(auditTimeParams([end, start])).toEqual({ error: '开始时间不能晚于结束时间' })
  })

  it('时间范围框紧跟语句关键字，沿用唯一的查询按钮', () => {
    const html = renderToStaticMarkup(createElement(QueryAudits))
    const toolbar = html.split('class="toolbar"')[1].split('class="ops-table"')[0]
    expect(toolbar).toMatch(/语句关键字.*placeholder="开始时间".*placeholder="结束时间".*ant-btn-primary.*查\s*询/s)
    expect(toolbar).not.toContain('审计时间')
    expect(toolbar.match(/ant-btn-primary/g)).toHaveLength(1)
  })
})
