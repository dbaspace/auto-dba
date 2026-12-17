import { describe, expect, it } from 'vitest'
import { clickHouseCredentials, clickHouseHTTPPort } from './clickHouseCredentials'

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
  it('显示实际 HTTP 端口', () => {
    expect([9000, 9009, 9440, 8123, 18080].map(clickHouseHTTPPort)).toEqual([8123, 8123, 8123, 8123, 18080])
  })
})
