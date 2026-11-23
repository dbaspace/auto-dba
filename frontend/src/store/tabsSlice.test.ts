import { describe, expect, it } from 'vitest'
import { resolveOpenTabTitle } from './tabsSlice'

describe('resolveOpenTabTitle', () => {
  it('云资源页签用登记标题，不用菜单短名', () => {
    expect(resolveOpenTabTitle('/ops/cloud/postgres', 'PostgreSQL')).toBe('云 PostgreSQL')
    expect(resolveOpenTabTitle('/ops/cloud/mysql', 'MySQL')).toBe('云 MySQL')
    expect(resolveOpenTabTitle('/ops/cloud/redis', 'Redis')).toBe('云 Redis')
    expect(resolveOpenTabTitle('/ops/cloud/kafka', 'Kafka')).toBe('云 Kafka')
    expect(resolveOpenTabTitle('/ops/cloud/hosts', '主机')).toBe('云主机')
    expect(resolveOpenTabTitle('/ops/cloud/policies', '自愈策略')).toBe('云自愈策略')
  })

  it('资源申请页签用各引擎申请标题', () => {
    expect(resolveOpenTabTitle('/ops/cloud/postgres/apply', 'PostgreSQL')).toBe('云 PostgreSQL 资源申请')
    expect(resolveOpenTabTitle('/ops/cloud/mysql/apply', undefined)).toBe('云 MySQL 资源申请')
    expect(resolveOpenTabTitle('/ops/cloud/redis/apply', undefined)).toBe('云 Redis 资源申请')
    expect(resolveOpenTabTitle('/ops/cloud/kafka/apply', undefined)).toBe('云 Kafka 资源申请')
    expect(resolveOpenTabTitle('/ops/cloud/hosts/apply', undefined)).toBe('云主机资源申请')
    expect(resolveOpenTabTitle('/ops/cloud/postgres', 'PostgreSQL')).toBe('云 PostgreSQL')
  })

  it('实例页保留传入的类型名', () => {
    expect(resolveOpenTabTitle('/config/instances', 'PostgreSQL')).toBe('PostgreSQL')
  })
})
