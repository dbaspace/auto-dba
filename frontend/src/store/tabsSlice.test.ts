import { describe, expect, it, vi } from 'vitest'
import reducer, { openTab, resolveOpenTabTitle, loadTabsState, saveTabsState } from './tabsSlice'

describe('resolveOpenTabTitle', () => {
  it('ddl release tab follows the page route title', () => {
    expect(resolveOpenTabTitle('/ops/ddl-release', 'DDL 上线对照')).toBe('DDL 版本管理')
  })

  it('云资源页签用登记标题，不用菜单短名', () => {
    expect(resolveOpenTabTitle('/ops/cloud/postgres', 'PostgreSQL')).toBe('云 PostgreSQL')
    expect(resolveOpenTabTitle('/ops/cloud/mysql', 'MySQL')).toBe('云 MySQL')
    expect(resolveOpenTabTitle('/ops/cloud/redis', 'Redis')).toBe('云 Redis')
    expect(resolveOpenTabTitle('/ops/cloud/kafka', 'Kafka')).toBe('云 Kafka')
    expect(resolveOpenTabTitle('/ops/cloud/hosts', '主机')).toBe('云主机')
    expect(resolveOpenTabTitle('/ops/cloud/policies', '自愈策略')).toBe('云自愈策略')
  })

  it('资源申请页签用各引擎申请标题', () => {
    expect(resolveOpenTabTitle('/ops/cloud-apply', undefined)).toBe('云资源申请')
    expect(resolveOpenTabTitle('/ops/cloud/postgres/apply', 'PostgreSQL')).toBe('云资源申请')
    expect(resolveOpenTabTitle('/ops/cloud/mysql/apply', undefined)).toBe('云资源申请')
    expect(resolveOpenTabTitle('/ops/cloud/redis/apply', undefined)).toBe('云资源申请')
    expect(resolveOpenTabTitle('/ops/cloud/kafka/apply', undefined)).toBe('云资源申请')
    expect(resolveOpenTabTitle('/ops/cloud/hosts/apply', undefined)).toBe('云资源申请')
    expect(resolveOpenTabTitle('/ops/cloud/postgres', 'PostgreSQL')).toBe('云 PostgreSQL')
  })

  it('实例页保留传入的类型名', () => {
    expect(resolveOpenTabTitle('/config/instances', 'PostgreSQL')).toBe('PostgreSQL')
  })
})

describe('openTab', () => {
  it('云资源申请切换引擎时仍是同一个页签', () => {
    let state = reducer(undefined, { type: '@@INIT' })
    state = reducer(state, openTab({ path: '/ops/cloud-apply', search: '?engine=postgres' }))
    state = reducer(state, openTab({ path: '/ops/cloud-apply', search: '?engine=mysql' }))
    const tabs = state.tabs.filter((tab) => tab.path === '/ops/cloud-apply')
    expect(tabs).toHaveLength(1)
    expect(tabs[0].key).toBe('/ops/cloud-apply')
    expect(tabs[0].search).toBe('?engine=mysql')
  })
})

it('restores independent tab order, query strings and selections over multiple releases', () => {
  const storage = new Map<string, string>()
  vi.stubGlobal('localStorage', {
    getItem: (key: string) => storage.get(key) ?? null,
    setItem: (key: string, value: string) => storage.set(key, value),
  })
  try {
    const users = [
      ['/ops/query', '/config/databases'],
      ['/ops/ddl', '/tickets/detail'],
      ['/ops/cdc', '/ops/migration'],
      ['/config/instances', '/config/tenants'],
      Array.from({ length: 12 }, (_, i) => '/tickets/detail/' + i),
    ]
    const snapshots = users.map((paths, id) => {
      storage.set('user', JSON.stringify({ id: String(id) }))
      let state = loadTabsState()
      for (const path of paths) state = reducer(state, openTab({ path, search: '?id=' + id }))
      saveTabsState(state)
      return state
    })
    for (let release = 0; release < 4; release++) {
      snapshots.forEach((snapshot, id) => {
        storage.set('user', JSON.stringify({ id: String(id) }))
        const restored = loadTabsState()
        expect(restored.tabs.map(t => [t.key, t.search])).toEqual(snapshot.tabs.map(t => [t.key, t.search]))
        expect(restored.activeKey).toBe(snapshot.activeKey)
        saveTabsState(restored)
      })
    }
  } finally {
    vi.unstubAllGlobals()
  }
})
