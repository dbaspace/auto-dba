import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import api from '../../api/request'
import { checkLocalFavorites, markFavoriteKnown } from './localFavorites'
import { queryFavoriteKey } from './querySession'

vi.mock('../../api/request', () => ({ default: { post: vi.fn() } }))
const post = vi.mocked(api.post)
const key = queryFavoriteKey('u', 't')
const user = JSON.stringify({ id: 'u', current_tenant: { id: 't' } })
const cache = new Map<string, string>()
const read = vi.fn((key: string) => cache.get(key))
const check = (controller = new AbortController()) => checkLocalFavorites('u', 't', controller.signal)
const row = (id: string) => ({
  id, name: '旧收藏', dbId: 'A', dbName: 'db', env: 'sea', ts: 10, sql: '原文'.repeat(200),
})
const ok = (ids: string[]) => ({ data: { user_id: 'u', tenant_id: 't', existing_ids: ids } })

beforeEach(() => {
  cache.clear()
  cache.set('user', user)
  post.mockReset()
  read.mockClear()
  vi.stubGlobal('localStorage', { getItem: read, setItem: (k: string, v: string) => cache.set(k, v) })
})
afterEach(() => vi.unstubAllGlobals())

describe('本机收藏兼容', () => {
  it('服务端全零时保留可找回的完整正文，核对只提交 ID，原缓存不变', async () => {
    const original = JSON.stringify([row('1'), row('2'), row('3')])
    cache.set(key, original)
    post.mockResolvedValueOnce(ok([]))
    const items = await check()
    expect(items).toHaveLength(3)
    expect(items[0]).toMatchObject({ ...row('1'), local: true, version: '', preview: row('1').sql.slice(0, 160) })
    expect(post.mock.calls[0].slice(0, 2)).toEqual([
      '/query/favorites/local/check', { user_id: 'u', tenant_id: 't', ids: ['1', '2', '3'] },
    ])
    expect(cache.get(key)).toBe(original)
  })

  it('不读取共享键、无关用户、其他租户和未登录状态的数据', async () => {
    const other = ['auto-dba-query-favorites.t', queryFavoriteKey('other', 't'), queryFavoriteKey('u', 'other')]
    for (const k of other) cache.set(k, JSON.stringify([row('x')]))
    expect(await check()).toEqual([])
    for (const k of other) expect(read).not.toHaveBeenCalledWith(k)
    cache.set(key, JSON.stringify([{ ...row('1'), user_id: 'other' }, { ...row('2'), tenantId: 'other' }, {}, null]))
    expect(await check()).toEqual([])
    cache.set(key, JSON.stringify([row('1')]))
    cache.delete('user')
    expect(await check()).toEqual([])
    expect(post).not.toHaveBeenCalled()
  })

  it('去重、分批核对，已同步、已见过的删除项和已保存的来源不再补回', async () => {
    const records = Array.from({ length: 401 }, (_, i) => row(String(i)))
    cache.set(key, JSON.stringify([...records, { ...row('301'), ts: 30, sql: '新内容' }]))
    post.mockImplementation(async (_, body: { ids: string[] }) => ok(body.ids.filter(id => id !== '301')))
    const result = await check()
    expect(result.map(r => r.sql)).toEqual(['新内容'])
    expect(post.mock.calls.map(call => (call[1] as any).ids.length)).toEqual([200, 200, 1])
    markFavoriteKnown('u', 't', ['301'])
    post.mockReset()
    expect(await check()).toEqual([])
    expect(post).not.toHaveBeenCalled()
    expect([...cache.values()].filter(v => v.includes('原文'))).toHaveLength(1)
  })

  it('服务端失败、混合版本和响应归属不匹配时不返回 SQL', async () => {
    const original = JSON.stringify([row('a')])
    cache.set(key, original)
    for (const response of [{}, { ...ok([]).data, tenant_id: 'other' }, { ...ok([]).data, user_id: 'other' },
      ok(['not-requested']).data]) {
      post.mockResolvedValueOnce({ data: response })
      await expect(check()).rejects.toThrow()
    }
    post.mockRejectedValueOnce(new Error('offline'))
    await expect(check()).rejects.toThrow()
    expect(cache.get(key)).toBe(original)
    cache.set(key, '{')
    await expect(check()).rejects.toThrow()
    expect(cache.get(key)).toBe('{')
  })

  it('取消或核对中切换账号，不接收晚到的结果', async () => {
    cache.set(key, JSON.stringify([row('a'), row('b')]))
    const controller = new AbortController()
    post.mockResolvedValue(ok(['b']))
    const pending = check(controller)
    controller.abort()
    expect(await pending).toEqual([])
    const switched = check()
    cache.set('user', JSON.stringify({ id: 'other', current_tenant: { id: 't' } }))
    expect(await switched).toEqual([])
    cache.set('user', user)
    post.mockResolvedValueOnce(ok([]))
    expect(await check()).toHaveLength(2)
  })
})
