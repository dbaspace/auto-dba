import React from 'react'
import { renderToStaticMarkup } from 'react-dom/server'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { Modal, message } from 'antd'
import { PublicationReport, SubmissionReport, type Analysis } from './DdlNotices'
import { confirmPublication } from './DdlMatch'

vi.mock('../../api/request', () => ({ default: {} }))

const sample: Analysis = {
  Matched: 1, Minimum: 50, Tests: 2, Production: 2, TestSQL: 4, ProdSQL: 16, Hits: {},
  Extra: ['第 2 条等 8 条 · comment on column'], Remaining: ['原注释'],
  Hints: ['生产 8 条加列与测试一致', '生产有 8 条列注释未匹配'],
  Warnings: ['识别 8 个分片目标', '测试 2 张分表 → 生产 8 张分表', '按分库前缀匹配'],
}
const clean = { ...sample, Matched: 4, Tests: 4, Production: 4, ProdSQL: 4, Hints: null, Warnings: null, Extra: null, Remaining: null }
const detail = (a: Analysis, collapsible = true) => renderToStaticMarkup(React.createElement(PublicationReport, { a, collapsible }))
const header = (html: string) => html.split('</summary>')[0].replace(/<[^>]*>/g, '')
const success = { valid: true, message: '', release_scope: { required: true }, confirmation: 'hash' }
const submit = (result: React.ComponentProps<typeof SubmissionReport>['result']) => renderToStaticMarkup(React.createElement(SubmissionReport, { result }))

describe('DDL 提示与确认', () => {
  afterEach(() => { vi.restoreAllMocks(); vi.unstubAllGlobals() })

  it('工单详情默认折叠，风险、条数和两个 SQL 区域独立', () => {
    const html = detail(sample)
    expect(html).toContain('历史关联度 50%（最低 50%） · 生产 SQL 覆盖率 50%（1/2 项）')
    expect(header(html)).toContain('关联度低于 80% · 生产 1 项未匹配 · 共 7 条提示')
    expect(html).toContain('需核对（5 条）')
    expect(html).toContain('匹配说明（2 条）')
    expect(html).toContain('生产有 8 条列注释未匹配')
    expect(html.match(/<details[^>]*>/g)).toEqual(['<details class="ddl-notices" data-level="warning">', '<details open="">', '<details>'])
    expect(detail(sample, false)).not.toContain('展开提示')
    expect(detail(sample, false)).toContain('生产有 8 条列注释未匹配')
  })

  it('按原始分数判定 80% 和 50% 边界，忽略空组，保留重复提示', () => {
    expect(detail(clean)).not.toContain('展开提示')
    expect(detail({ ...clean, Tests: 5 })).not.toContain('低于 80%')
    expect(detail({ ...clean, Tests: 6 })).toContain('低于 80%')
    expect(header(detail({ ...sample, Production: 3, Extra: ['a', 'b'] }))).toContain('错误 · 关联度低于 80% · 生产 2 项未匹配')
    expect(header(detail(sample))).not.toContain('错误')
    expect(header(detail({ ...clean, Warnings: ['a', 'a'] }))).toContain('有 2 条需核对 · 共 2 条提示')
    expect(header(detail({ ...clean, Hints: ['a'] }))).toContain('匹配说明 · 共 1 条提示')
    expect(header(detail({ ...clean, Matched: 0, Tests: 0, Production: 0 }))).toContain('历史关联度 —（最低 50%） · 生产 SQL 覆盖率 —')
  })

  it('提交摘要分别保留通过、待办与警告，阻断状态不依赖展开', () => {
    const message = '请确认测试库 db_member_000 与生产库 db_member 属于同一业务'
    const html = submit({ ...success, analysis: { ...clean, Warnings: [message] } })
    expect(header(html)).toContain('校验通过 · 1 条警告')
    expect(header(html)).toContain('关联度 100% · 生产覆盖率 100%')
    expect(header(html)).toContain('提交时需确认差异和发布范围')
    expect(header(html)).not.toContain('db_member')
    expect(html).toContain(message)
    expect(html).toContain('（4/4 项）')
    const blocked = submit({ analysis: { ...sample, Tests: 7, Production: 6, Matched: 5 }, valid: false, message: '第 6 条索引与新增列指向不同表' })
    for (const text of ['无法提交', '71.43%', '83.33%', '第 6 条索引与新增列指向不同表', '生产 1 项未匹配']) expect(header(blocked)).toContain(text)
    expect(blocked).not.toContain('校验通过')
  })

  it('无分析不增加控件，兼容提示始终可见，跨租户引用和范围独立确认', () => {
    const result = { valid: false, message: '加载失败' }
    expect(submit(result)).toContain('加载失败')
    expect(submit(result)).not.toContain('展开提示')
    expect(submit({ ...success, analysis: clean, release_scope: undefined }).split('</details>')[1]).toContain('未提供范围确认')
    expect(header(submit({ ...success, analysis: clean, confirmation: undefined, referenced: true }))).toContain('确认引用和发布范围')
    expect(header(submit({ ...success, analysis: clean, release_scope: { required: false } }))).toContain('确认差异')
    expect(header(submit({ ...success, analysis: clean, confirmation: undefined }))).toContain('确认发布范围')
  })

  it('新规则只随确认后的请求回传，旧服务端无规则字段时不附加', async () => {
    vi.stubGlobal('React', React)
    const modal = vi.spyOn(Modal, 'confirm').mockReturnValue({ destroy: vi.fn(), update: vi.fn() })
    const group = 'table-groups-v2'
    const base = { valid: true, items: [], message: '', analysis: sample }
    const promise = confirmPublication({ ...base, confirmation: 'ok', table_rule: group }, [], [], false, vi.fn())
    const options = modal.mock.calls[0][0]
    expect(renderToStaticMarkup(React.createElement('div', null, options.content))).not.toContain('展开提示')
    options.onOk?.()
    expect(await promise).toMatchObject({ ddl_confirmation: 'ok', ddl_table_match: group })
    expect(await confirmPublication(base, [], [], false, vi.fn())).not.toHaveProperty('ddl_table_match')
    const warn = vi.spyOn(message, 'warning').mockImplementation(vi.fn())
    expect(await confirmPublication({ ...base, table_rule: 'future' }, [], [], false, vi.fn())).toBe(false)
    expect(warn).toHaveBeenCalledTimes(1)
  })
})
