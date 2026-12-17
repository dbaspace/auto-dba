import React from 'react'
import { renderToStaticMarkup } from 'react-dom/server'
import { afterAll, describe, expect, it, vi } from 'vitest'
import { HostDiskCell, hostSampleResult } from './InstanceOverview'

vi.mock('../../api/request', () => ({ default: {} }))
vi.mock('./HostDiskAnalysis', () => ({ default: () => null }))
vi.mock('./PgStorageAnalysis', () => ({ default: () => null }))
vi.mock('../dashboard/ChartBox', () => ({ default: () => null }))

describe('主机磁盘采样', () => {
  vi.stubGlobal('React', React)
  afterAll(() => vi.unstubAllGlobals())
  it('区分全部失败和部分失败', () => {
    expect(hostSampleResult({ host_total: 115, host_failed: 115 })).toContain('采样失败')
    expect(hostSampleResult({ host_total: 115, host_failed: 7 })).toContain('108/115 · 7 台异常')
  })

  it('区分缺失、无独立数据盘与历史记录', () => {
    expect(renderToStaticMarkup(React.createElement(HostDiskCell, { h: { disk_error: '监控查询超时' } }))).toContain('监控查询超时')
    expect(renderToStaticMarkup(React.createElement(HostDiskCell, { h: { collected_at: new Date().toISOString() } }))).toContain('未发现独立数据盘')
    const h = { disk_stale: true, data_used_known: true, data_used_rate: 92 }
    const text = renderToStaticMarkup(React.createElement(HostDiskCell, { h }))
    expect(text).toContain('历史 92.0%')
    expect(text).not.toContain('ov-metric-danger')
  })

  it('仅有应用监控时不展示虚假的磁盘使用率', () => {
    const h = { disk_error: '仅发现其他监控，缺少主机指标' }
    for (const system of [true, false]) {
      const html = renderToStaticMarkup(React.createElement(HostDiskCell, { h, system }))
      expect(html).toContain('缺少主机指标')
      expect(html).not.toContain('%')
    }
  })

  it.each([[0, 'ok'], [79, 'ok'], [80, 'warn'], [90, 'danger']] as const)('系统盘 %s%%', (pct, level) => {
    const html = renderToStaticMarkup(React.createElement(HostDiskCell, { system: true, h: { sys_used_known: true, sys_used_rate: pct } }))
    expect(html).toContain('ov-metric-' + level)
  })
})
