import { describe, expect, it } from 'vitest'
import { clickHouseCredentials, clickHouseTarget, initialProtocol, protocolTags } from './clickHouseCredentials'

describe('ClickHouse 登记和测试连接', () => {
  const saved = { id: '1', password_set: true, username: 'reader' }
  it('空账号使用 default，免密时不发送密码', () => {
    expect(clickHouseCredentials({ username: ' ', password: '' })).toEqual({ username: 'default' })
    expect(clickHouseCredentials({ username: 'reader' })).toEqual({ username: 'reader' })
    expect(clickHouseCredentials({ password: 'secret' })).toEqual({ username: 'default', password: 'secret' })
  })
  it('编辑留空保留旧密码，明确清除时不发送密码', () => {
    expect(clickHouseCredentials(saved)).toEqual({ username: 'reader' })
    expect(clickHouseCredentials({ ...saved, password: 'new' })).toEqual({ username: 'reader', password: 'new' })
    expect(clickHouseCredentials({ ...saved, password: 'old', clear_password: true })).toEqual({ username: 'reader', clear_password: true })
  })
  it('新实例按端口选择协议，非标准端口需显式指定', () => {
    expect(initialProtocol()).toBe('auto')
    expect([9000, 9440, 8123, 8443].map(p => clickHouseTarget('auto', p).label))
      .toEqual(['Native TCP', 'Native TLS', 'HTTP', 'HTTPS'])
    expect(clickHouseTarget('auto', 9009).error).toContain('节点间')
    expect(clickHouseTarget('auto', 19000).error).toContain('非标准')
    expect(clickHouseTarget('native_tls', 19000)).toEqual({ label: 'Native TLS', port: 19000 })
  })
  it('旧实例保留 HTTP 映射，变更协议时保留普通标签', () => {
    expect(initialProtocol('saved', ['idc=test'])).toBe('legacy')
    expect(clickHouseTarget('legacy', 9000)).toEqual({ label: 'HTTP', port: 8123 })
    const tags = protocolTags(['idc=test', 'clickhouse_protocol=http'], 'native')
    expect(tags).toEqual(['idc=test', 'clickhouse_protocol=native'])
    expect(initialProtocol('saved', tags)).toBe('native')
  })
})
