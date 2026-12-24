import { beforeEach, describe, expect, it, vi } from 'vitest'
import api from '../../api/request'
import {
  emptyFavorites, favoriteItem, FavoriteReader, favoriteStatus, favoriteWindow, sameTarget, unavailableLabels,
  type UnavailableCache, type UnavailableFavorite,
} from './queryFavorites'

vi.mock('../../api/request', () => ({ default: { post: vi.fn(), get: vi.fn() } }))
const post = vi.mocked(api.post)
const get = vi.mocked(api.get)
const row = (id: string) => ({
  id, name: '订单' + id, version: '3', database_id: 'db1', db_name: 'orders', env: 'sea',
  updated_at: '2026-12-24T01:01:01Z', sql_preview: '查询'.repeat(80),
})
const counts = { saved: 150, available: 120, unavailable: 30, matched: 120 }
function response(rows: ReturnType<typeof row>[], extra: Record<string, unknown> = {}) {
  return { data: { user_id: 'u', tenant_id: 't', data: rows, ...extra } }
}
function workspace(cache?: UnavailableCache) {
  let state = emptyFavorites()
  const reader = new FavoriteReader('u', 't', data => { state = data }, cache)
  return { reader, state: () => state }
}
function pending<T>() {
  let resolve!: (t: T) => void
  const promise = new Promise<T>(r => { resolve = r })
  return { promise, resolve }
}

beforeEach(() => { post.mockReset(); get.mockReset() })

function unavailable(i: number): UnavailableFavorite {
  return { display_name: '月末核对', ref: '12345678' + i.toString(16).padStart(4, '0') + '0'.repeat(52),
    updated_at: '2026-12-24T01:01:01Z', reason: 'inaccessible' }
}

function unavailableBatch(total: number, start = 0, available = 0) {
  const end = Math.min(total, start + 20)
  return response([], {
    counts: start ? undefined : { saved: total + available, available, unavailable: total, matched: available },
    unavailable_items: total ? Array.from({ length: end - start }, (_, i) => unavailable(start + i)) : undefined,
    unavailable_next_cursor: end < total ? String(end) : '',
  })
}

describe('暂不可用收藏只读正文', () => {
  async function ready() {
    const w = workspace()
    const summary = unavailableBatch(2)
    Object.assign(summary.data, { can_view_unavailable: true })
    post.mockResolvedValueOnce(summary)
    await w.reader.load('', [], false)
    return w
  }

  it('无查询页签时仅单击才读一条，长正文和空正文均不写入列表或绑定', async () => {
    const { reader, state } = await ready()
    const item = state().unavailable.items[0]
    const before = JSON.stringify(state())
    expect(post).toHaveBeenCalledTimes(1)
    for (const sql of ['-- <script>\n' + 'x'.repeat(100 * 1024), '']) {
      post.mockResolvedValueOnce(response([], { unavailable_detail: { ...item, sql, reason: 'catalog_error' } }))
      expect(await reader.readUnavailable(item)).toEqual({ sql, reason: 'catalog_error' })
      expect(post.mock.calls.at(-1)[1]).toEqual({ mode: 'unavailable_detail', ref: item.ref, updated_at: item.updated_at })
      expect(JSON.stringify(state())).toBe(before)
    }
    expect(post).toHaveBeenCalledTimes(3)
    expect(get).not.toHaveBeenCalled()
  })

  it('拒绝身份、租户、收藏或时间不匹配的响应，不降级调用旧接口', async () => {
    const { reader, state } = await ready()
    const item = state().unavailable.items[0]
    const detail = { ...item, sql: 'private' }
    for (const wrong of [
      { user_id: 'v' }, { tenant_id: 'x' }, { unavailable_detail: { ...detail, ref: unavailable(1).ref } },
      { unavailable_detail: { ...detail, updated_at: 'later' } }, { unavailable_detail: null },
    ]) {
      post.mockResolvedValueOnce(response([], { unavailable_detail: detail, ...wrong }))
      await expect(reader.readUnavailable(item)).rejects.toThrow('无法访问')
    }
    for (const status of [400, 404, 403, 500]) {
      post.mockRejectedValueOnce({ response: { status, data: { message: 'not found' } } })
      await expect(reader.readUnavailable(item)).rejects.toThrow(status === 400 || status === 404 ? '当前版本' : '收藏')
    }
    expect(get).not.toHaveBeenCalled()
    expect(JSON.stringify(state())).not.toContain('private')
  })

  it('旧版本及列表以外的编号不触发读取', async () => {
    const old = workspace()
    post.mockResolvedValueOnce(unavailableBatch(1))
    await old.reader.load('', [], false)
    expect(await old.reader.readUnavailable(unavailable(0))).toBeUndefined()
    const { reader } = await ready()
    expect(await reader.readUnavailable(unavailable(5))).toBeUndefined()
    expect(post.mock.calls.map(c => (c[1] as any).mode)).toEqual(['summary', 'summary'])
  })

  it('快速切换、关闭弹窗及离开页面丢弃在途响应，原库恢复后只返回状态', async () => {
    const { reader, state } = await ready()
    const [a, b] = state().unavailable.items
    const first = pending<any>()
    post.mockReturnValueOnce(first.promise).mockResolvedValueOnce(response([], {
      unavailable_detail: { ...b, reason: 'restored', sql: 'new' },
    }))
    const stale = reader.readUnavailable(a)
    expect(await reader.readUnavailable(b)).toEqual({ reason: 'restored', sql: 'new' })
    expect(post.mock.calls[1][2]?.signal.aborted).toBe(true)
    first.resolve(response([], { unavailable_detail: { ...a, sql: 'stale' } }))
    expect(await stale).toBeUndefined()
    for (const cancel of [() => reader.cancelDetail(), () => reader.dispose()]) {
      const slow = pending<any>()
      post.mockReturnValueOnce(slow.promise)
      const opening = reader.readUnavailable(a)
      cancel()
      expect(post.mock.calls.at(-1)[2]?.signal.aborted).toBe(true)
      slow.resolve(response([], { unavailable_detail: { ...a, sql: 'stale' } }))
      expect(await opening).toBeUndefined()
    }
    expect(state().bindings).toHaveLength(0)
  })
})

describe('暂不可用收藏', () => {
  it('查询历史页签只核对原绑定和数量，不附带暂不可用名称', async () => {
    const reader = new FavoriteReader('u', 't', () => {}, {}, false)
    post.mockResolvedValueOnce(response([], { counts }))
    await reader.load('', ['1'], false)
    expect(post.mock.calls[0][1]).toEqual({ mode: 'summary', keyword: '', bound_ids: ['1'], include_unavailable: false })
    expect(post).toHaveBeenCalledOnce()
  })

  it('随统计返回第 3 条，隔离可用页、页签绑定及 SQL', async () => {
    const { reader, state } = workspace()
    const summary = unavailableBatch(1, 0, 2)
    Object.assign(summary.data, { unavailable_items: [{...unavailable(0), ...row('private'), sql: '不应缓存' }] })
    post.mockResolvedValueOnce(response([row('sea'), row('2')], { bindings: [row('2')] }))
      .mockResolvedValueOnce(summary)
    await reader.load('', ['2'], true)
    expect(state().rows.map(item => item.id)).toEqual(['sea', '2'])
    expect(state().bindings.map(item => item.id)).toEqual(['2'])
    expect(favoriteStatus(state(), false)).toBe('已保存 3 条 · 可用 2 条 · 暂不可用 1 条')
    expect(state().unavailable.items).toEqual([unavailable(0)])
    await reader.moreUnavailable()
    expect(post.mock.calls.map(c => c[1])).toEqual([
      { mode: 'page', keyword: '', bound_ids: ['2'], limit: 50 },
      { mode: 'summary', keyword: '', include_unavailable: true },
    ])
    expect(get).not.toHaveBeenCalled()
  })

  it.each([0, 1, 3, 21, 1000])('无页签且全部不可用，按需取完 %i 条，同名同秒仍能区分', async total => {
    const { reader, state } = workspace()
    post.mockResolvedValueOnce(unavailableBatch(total))
    await reader.load('', [], false)
    expect(post.mock.calls[0][1]).toMatchObject({ mode: 'summary', include_unavailable: true })
    expect(post).toHaveBeenCalledTimes(1)
    for (let start = 20; start < total; start += 20) {
      post.mockResolvedValueOnce(unavailableBatch(total, start))
      await Promise.all([reader.moreUnavailable(), reader.moreUnavailable()])
      expect(post.mock.calls.at(-1)[1]).toEqual({ mode: 'unavailable', cursor: String(start) })
    }
    await reader.moreUnavailable()
    expect(state().rows).toHaveLength(0)
    const items = state().unavailable?.items || []
    expect(items).toHaveLength(total)
    expect(new Set(unavailableLabels(items)).size).toBe(total)
    expect(post).toHaveBeenCalledTimes(Math.max(1, Math.ceil(total / 20)))
  })

  it('编号冲突时延长兜底名称，保留正常的长名称', () => {
    const long = '月末'.repeat(300)
    const labels = unavailableLabels([{ ...unavailable(3), display_name: long },
      ...[1, 2].map(i => ({ ...unavailable(i), display_name: '收藏 #12345678' }))])
    expect(labels).toEqual([long, '收藏 #123456780001', '收藏 #123456780002'])
  })

  it('关键词只筛选可用项，复用全部已加载摘要，权限恢复后移出受限区', async () => {
    const cache: UnavailableCache = {}
    const first = workspace(cache)
    post.mockResolvedValueOnce(response([row('a')])).mockResolvedValueOnce(unavailableBatch(21, 0, 1))
      .mockResolvedValueOnce(unavailableBatch(21, 20))
    await first.reader.load('', [], true)
    await first.reader.moreUnavailable()
    first.reader.dispose()
    const next = workspace(cache)
    post.mockResolvedValueOnce(response([])).mockResolvedValueOnce(response([], {
      counts: {saved:22, available:1, unavailable:21, matched:0},
    }))
    await next.reader.load('私有正文', [], true)
    expect(post.mock.calls.at(-1)[1]).toMatchObject({ include_unavailable: false })
    expect(next.state().unavailable.items).toHaveLength(21)
    expect(favoriteStatus(next.state(), true)).toContain('可用匹配 0 条 · 全部暂不可用 21 条')
    const refreshed = workspace()
    post.mockResolvedValueOnce(response([row('a'), row('restored')])).mockResolvedValueOnce(unavailableBatch(20, 0, 2))
    await refreshed.reader.load('', [], true)
    expect(refreshed.state().counts.saved).toBe(22)
    expect(refreshed.state().unavailable.items).toHaveLength(20)
    expect(refreshed.state().rows[1].id).toBe('restored')
  })

  it('兼容旧统计，区分续页失败和数量失败，保留已加载摘要', async () => {
    const old = workspace()
    post.mockResolvedValueOnce(response([], {counts}))
    await old.reader.load('', [], false)
    expect(favoriteStatus(old.state(), false)).toContain('暂不可用 30 条，当前版本暂不支持显示名称')
    const { reader, state } = workspace()
    post.mockResolvedValueOnce(unavailableBatch(21)).mockRejectedValueOnce(new Error('网络错误'))
    await reader.load('', [], false)
    await reader.moreUnavailable()
    await reader.moreUnavailable()
    expect(state().unavailableFailed).toBe(true)
    expect(state().unavailable.items).toHaveLength(20)
    expect(state().countFailed).toBe(false)
    expect(post).toHaveBeenCalledTimes(3)
  })

  it('权限变化导致续页重复，最多重读一次', async () => {
    const { reader, state } = workspace()
    const duplicate = response([], {unavailable_items:[unavailable(0)]})
    post.mockResolvedValueOnce(unavailableBatch(21)).mockResolvedValueOnce(duplicate)
      .mockResolvedValueOnce(unavailableBatch(21)).mockResolvedValueOnce(duplicate)
    await reader.load('', [], false)
    await reader.moreUnavailable()
    await reader.moreUnavailable()
    expect(state().error).toContain('已变化')
    expect(state().unavailable).toBeUndefined()
    expect(post).toHaveBeenCalledTimes(4)
  })

  it('切换账号或租户后不合并在途续页，不接受其他人的明细', async () => {
    const cache: UnavailableCache = {}
    const { reader } = workspace(cache)
    const slow = pending<any>()
    post.mockResolvedValueOnce(unavailableBatch(21)).mockReturnValueOnce(slow.promise)
    await reader.load('', [], false)
    const more = reader.moreUnavailable()
    reader.dispose()
    slow.resolve(unavailableBatch(21, 20))
    await more
    expect(cache.page.items).toHaveLength(20)
    expect(post.mock.calls[1][2]?.signal.aborted).toBe(true)
    for (const wrong of [{user_id:'other'}, {tenant_id:'other'}]) {
      const other = workspace()
      const invalid = unavailableBatch(1)
      Object.assign(invalid.data, wrong)
      post.mockResolvedValueOnce(invalid)
      await other.reader.load('', [], false)
      expect(other.state().unavailable).toBeUndefined()
      expect(other.state().error).toContain('加载失败')
    }
  })
})

describe('我的收藏', () => {
  it('loads the first page before counts, fetches later pages once and keeps bound tabs', async () => {
    const { reader, state } = workspace()
    const page = (start: number, size: number) => Array.from({ length: size }, (_, k) => row(String(start + k)))
    const slow = pending<any>()
    post.mockResolvedValueOnce(response(page(1, 50), { next_cursor: 'a', bindings: [row('120')] }))
      .mockReturnValueOnce(slow.promise)
      .mockResolvedValueOnce(response(page(51, 50), { next_cursor: 'b' }))
      .mockResolvedValueOnce(response(page(101, 20)))
    const loading = reader.load('', ['120'], true)
    await vi.waitFor(() => expect(state().rows).toHaveLength(50))
    expect(favoriteStatus(state(), false)).toBe('统计中…')
    expect(state().bindings[0].id).toBe('120')
    expect(state().rows[0].sql).toBeUndefined()
    await Promise.all([reader.more(), reader.more()])
    await reader.more()
    await reader.more()
    expect(new Set(state().rows.map(r => r.id)).size).toBe(120)
    slow.resolve(response([], { counts }))
    await loading
    expect(favoriteStatus(state(), false)).toContain('已保存 150 条 · 可用 120 条 · 暂不可用 30 条')
    expect(post.mock.calls.map(c => (c[1] as any).mode)).toEqual(['page', 'summary', 'page', 'page'])
  })

  it('fetches counts only when no tab is open, then refreshes another device without merging expired records', async () => {
    const a = workspace()
    const b = workspace()
    post.mockResolvedValueOnce(response([], { counts }))
    await a.reader.load('', [], false)
    expect(a.state().counts).toEqual(counts)
    expect(post).toHaveBeenCalledTimes(1)
    const latest = { ...row('new'), name: '已改名', version: '4' }
    for (const device of [a, b]) {
      post.mockResolvedValueOnce(response([latest])).mockResolvedValueOnce(response([], {
        counts: { saved: 1, available: 1, unavailable: 0, matched: 1 },
      }))
      await device.reader.load('', [], true)
    }
    expect(a.state().rows).toEqual(b.state().rows)
    expect(a.state().rows[0].name).toBe('已改名')
    a.reader.dispose()
    const next = workspace()
    post.mockResolvedValueOnce(response([])).mockResolvedValueOnce(response([], {
      counts: { saved: 0, available: 0, unavailable: 0, matched: 0 },
    }))
    await next.reader.load('', [], true)
    expect(next.state().rows).toEqual([])
  })

  it('rechecks a deletion between page and summary exactly once', async () => {
    for (const changesAgain of [false, true]) {
      post.mockReset()
      const { reader, state } = workspace()
      const empty = response([], { counts: { saved: 0, available: 0, unavailable: 0, matched: 0 } })
      post.mockResolvedValueOnce(response([row('gone')])).mockResolvedValueOnce(empty)
        .mockResolvedValueOnce(response(changesAgain ? [row('gone')] : [])).mockResolvedValueOnce(empty)
      await reader.load('', [], true)
      expect(state().rows).toHaveLength(0)
      expect(!!state().error).toBe(changesAgain)
      expect(post).toHaveBeenCalledTimes(4)
    }
  })

  it('sends literal SQL search only in the body, opens full text, and checks the environment', async () => {
    const { reader, state } = workspace()
    const needle = 'SQL%_中'
    const body = 'x'.repeat(100 * 1024) + needle
    const item = row('150')
    post.mockResolvedValueOnce(response([item]))
      .mockResolvedValueOnce(response([], { counts: { ...counts, matched: 1 } }))
      .mockResolvedValueOnce(response([{ ...item, ...{ sql: body } }]))
      .mockResolvedValueOnce(response([{ ...item, env: 'other', ...{ sql: body } }]))
    await reader.load(needle, [], true)
    expect(post.mock.calls[0][0]).toBe('/query/favorites/search')
    expect(post.mock.calls[0][1]).toMatchObject({ keyword: needle })
    expect(favoriteStatus(state(), true)).toContain('匹配 1 条')
    expect((await reader.detail(state().rows[0]))?.sql).toBe(body)
    await expect(reader.detail(state().rows[0])).rejects.toThrow('目标已变更')
    expect(sameTarget(favoriteItem(item), { dbId: 'db2', dbName: 'orders', env: 'sea' })).toBe(false)
  })

  it('rejects stale results when changing selection or user while a request is in flight', async () => {
    const { reader, state } = workspace()
    const first = pending<any>()
    const result = pending<any>()
    post.mockReturnValueOnce(first.promise)
      .mockResolvedValueOnce(response([Object.assign(row('b'), { sql: 'select 2' })]))
      .mockReturnValueOnce(result.promise)
    const open = reader.detail(favoriteItem(row('a')))
    const newer = await reader.detail(favoriteItem(row('b')))
    first.resolve(response([Object.assign(row('a'), { sql: 'select 1' })]))
    expect(post.mock.calls[0][2]?.signal?.aborted).toBe(true)
    expect(await open).toBeUndefined()
    expect(newer?.sql).toBe('select 2')
    const old = reader.load('', [], true)
    reader.dispose()
    result.resolve(response([row('old')]))
    await old
    expect(state().rows).toHaveLength(0)
    expect(post).toHaveBeenCalledTimes(3)
  })

  it('stops a repeated cursor and treats count errors independently', async () => {
    const { reader, state } = workspace()
    post.mockResolvedValueOnce(response([row('1')], { next_cursor: 'a' }))
      .mockRejectedValueOnce(new Error('slow'))
      .mockResolvedValueOnce(response([row('1'), row('2')], { next_cursor: 'a' }))
    await reader.load('', [], true)
    expect(favoriteStatus(state(), false)).toBe('数量暂不可用')
    await reader.more()
    await reader.more()
    expect(state().rows.map(r => r.id)).toEqual(['1', '2'])
    expect(state().cursor).toBe('')
    expect(post).toHaveBeenCalledTimes(3)
  })

  it('falls back only on an explicitly unsupported route', async () => {
    for (const err of [
      { response: { status: 403 } }, { response: { status: 404, data: { message: '收藏不存在' } } }, new Error('timeout'),
    ]) {
      post.mockRejectedValueOnce(err)
      const { reader, state } = workspace()
      await reader.load('', [], true)
      expect(state().error).toContain('加载失败')
      expect(state().legacy).toBe(false)
    }
    for (const mismatch of [{ user_id: 'v' }, { tenant_id: 'other' }]) {
      const { reader, state } = workspace()
      post.mockResolvedValueOnce(response([row('other')], mismatch))
      await reader.load('', [], true)
      expect(state().error).toContain('加载失败')
      expect(state().rows).toHaveLength(0)
    }
    expect(get).not.toHaveBeenCalled()
    post.mockRejectedValueOnce({ response: { status: 404, data: { message: 'not found' } } })
    get.mockResolvedValueOnce({ data: { data: [{ ...row('1'), sql: 'select 1' }] } })
    const { reader, state } = workspace()
    await reader.load('SELECT', [], true)
    expect(state().legacy).toBe(true)
    expect(favoriteStatus(state(), false)).toContain('旧接口')
    expect((await reader.detail(state().rows[0]))?.sql).toBe('select 1')
    expect(get).toHaveBeenCalledOnce()
  })

  it('keeps rendering bounded after 20 pages and limits preview payload', () => {
    for (const size of [1024, 100 * 1024]) {
      const rows = Array.from({ length: 50 }, (_, i) => ({ ...row(String(i)), sql_preview: 'x'.repeat(size).slice(0, 160) }))
      expect(new TextEncoder().encode(JSON.stringify(response(rows))).byteLength).toBeLessThan(100 * 1024)
    }
    for (const length of [100, 1000, 10000]) {
      for (let top = 0; top < length * 84; top += 500) {
        const { start, end } = favoriteWindow(length, top, 800)
        expect(end - start).toBeLessThanOrEqual(100)
        expect(start).toBeLessThan(end)
      }
    }
  })
})
