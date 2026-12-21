import { expect, it } from 'vitest'
import { grantResourceName } from './grantLabels'

it('同一 ID 的不同资源使用各自的名称和编码', () => {
  const labels = { biz_service: new Map([['1', '订单（order-api）']]), instance: new Map([['1', 'pg']]) }
  expect(grantResourceName(labels, 'biz_service', '1')).toBe('订单（order-api）')
  expect(grantResourceName(labels, 'instance', '1')).toBe('pg')
})

it('仅在服务目录成功加载后标记缺失的服务', () => {
  expect(grantResourceName({}, 'biz_service', '1')).toBe('1')
  expect(grantResourceName({ biz_service: null }, 'biz_service', '1')).toContain('名称加载失败')
  expect(grantResourceName({ biz_service: new Map() }, 'biz_service', '1')).toContain('服务已失效')
})
