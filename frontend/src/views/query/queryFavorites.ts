import api from '../../api/request'

export type FavItem = {
  id: string
  name: string
  dbId: string
  dbName: string
  env: string
  ts: number
  version: string
  preview: string
  // 本机旧记录没有可写入的服务端绑定，预览永远不能作为保存内容。
  local?: true
  sql?: string
}

export type FavoriteCounts = { saved: number; available: number; unavailable: number; matched: number }
export type UnavailableFavorite = {
  display_name: string
  updated_at: string
  ref: string
  reason: 'unbound' | 'registration_changed' | 'inaccessible'
}
export type UnavailableContent = {
  sql: string
  reason: UnavailableFavorite['reason'] | 'restored' | 'catalog_error'
}
type UnavailablePage = { total: number; items: UnavailableFavorite[]; cursor: string }
export type UnavailableCache = { page?: UnavailablePage }
export const unavailablePageSize = 20

// 按编号排序只用来找共同前缀，不改变服务端的更新时间顺序。
export function unavailableLabels(items: UnavailableFavorite[]) {
  const names = new Map<string, number>()
  for (const item of items) names.set(item.display_name, (names.get(item.display_name) || 0) + 1)
  const refs = items.map(item => item.ref).sort()
  const codes = new Map<string, string>()
  refs.forEach((ref, i) => {
    let n = 8
    while (n < ref.length && (refs[i - 1]?.startsWith(ref.slice(0, n)) || refs[i + 1]?.startsWith(ref.slice(0, n)))) n++
    codes.set(ref, ref.slice(0, n))
  })
  return items.map(({ display_name: name, ref }) => {
    if (name === '收藏 #' + ref.slice(0, 8)) return '收藏 #' + codes.get(ref)
    return names.get(name)! > 1 ? name + ' #' + codes.get(ref) : name
  })
}
export type FavoriteState = {
  rows: FavItem[]
  bindings: FavItem[]
  counts?: FavoriteCounts
  legacy: boolean
  loading: boolean
  more: boolean
  cursor: string
  error: string
  countFailed: boolean
  unavailable?: UnavailablePage
  unavailableLoading?: boolean
  unavailableFailed?: boolean
  canViewUnavailable?: boolean
}
export const emptyFavorites = (): FavoriteState => ({
  rows: [], bindings: [], legacy: false, loading: false, more: false, cursor: '', error: '', countFailed: false,
})

type FavoriteRow = {
  user_id?: string; tenant_id?: string
  id: string; name: string; database_id: string; db_name: string; env: string; sql_preview?: string
  updated_at: string; created_at?: string; version?: string; sql?: string
}
type FavoriteResponse = {
  user_id: string; tenant_id: string; data: FavoriteRow[]; next_cursor?: string
  counts?: FavoriteCounts; bindings?: FavoriteRow[]
  unavailable_items?: UnavailableFavorite[]; unavailable_next_cursor?: string
  can_view_unavailable?: boolean
}

// 只保留只读字段。数量、游标或编号对不上时，不能拼接两个权限快照的结果。
function unavailablePage(data: FavoriteResponse, total: number, previous?: UnavailablePage): UnavailablePage | undefined {
  const batch = data.unavailable_items
  if (!Array.isArray(batch) || !batch.length || batch.length > unavailablePageSize) return
  const items = previous?.items.slice() || []
  const refs = new Set(items.map(item => item.ref))
  for (const { display_name, updated_at, ref, reason } of batch) {
    if (typeof display_name !== 'string' || !display_name || typeof updated_at !== 'string' ||
      typeof ref !== 'string' || !ref || refs.has(ref)) return
    refs.add(ref)
    items.push({ display_name, updated_at, ref, reason })
  }
  const cursor = data.unavailable_next_cursor || ''
  if (items.length > total || !!cursor !== (items.length < total) || cursor === previous?.cursor) return
  return { total, items, cursor }
}

export function favoriteItem(row: FavoriteRow): FavItem {
  return {
    id: row.id, name: row.name || row.db_name || '未命名', dbId: row.database_id, dbName: row.db_name || '',
    env: row.env || '', version: row.version || '', ts: Date.parse(row.updated_at || row.created_at || '') || 0,
    preview: row.sql_preview ?? row.sql?.slice(0, 160) ?? '', sql: row.sql,
  }
}

export function sameTarget(item: FavItem, tab: { dbId: string; dbName: string; env?: string }) {
  return item.dbId === tab.dbId && (!item.dbName || item.dbName === tab.dbName) &&
    (!item.env || item.env === (tab.env || '未分组'))
}

export function favoriteWindow(length: number, top: number, height: number) {
  const rowHeight = 84
  const start = Math.max(0, Math.floor(top / rowHeight) - 5)
  return { start, end: Math.min(length, Math.ceil((top + height) / rowHeight) + 5), rowHeight }
}

export function favoriteStatus(state: FavoriteState, searching: boolean): string {
  if (state.error && !state.rows.length) return state.error
  if (state.legacy) return '当前仅显示旧接口返回的收藏'
  if (state.countFailed) return '数量暂不可用'
  const c = state.counts
  if (!c) return state.loading ? '收藏加载中…' : '统计中…'
  const detail = searching ? `可用匹配 ${c.matched} 条 · 全部暂不可用` : `可用 ${c.available} 条 · 暂不可用`
  return `已保存 ${c.saved} 条 · ${detail} ${c.unavailable} 条` +
    (c.unavailable && !state.unavailable ? '，当前版本暂不支持显示名称' : '')
}

// 每轮刷新独立持有请求、游标和去重集合。后到的旧响应不能写入新的页面。
export class FavoriteReader {
  private controller = new AbortController()
  private opening?: AbortController
  private ids = new Set<string>()
  private cursors = new Set<string>()
  private state = emptyFavorites()
  private keyword = ''
  private retry?: () => Promise<void>
  private generation = 0

  constructor(
    private user: string, private tenant: string, private notify: (state: FavoriteState) => void,
    private cache: UnavailableCache = {}, private showStatus = true,
  ) {}

  cancelDetail() {
    this.opening?.abort()
    this.opening = undefined
  }
  dispose() {
    this.controller.abort()
    this.cancelDetail()
  }

  private update(patch: Partial<FavoriteState>) {
    if (this.controller.signal.aborted) return
    this.state = { ...this.state, ...patch }
    this.notify(this.state)
  }

  private async request(body: Record<string, unknown>, signal = this.controller.signal) {
    const { data } = await api.post<FavoriteResponse>('/query/favorites/search', body, { signal, silent: true })
    if (data?.user_id !== this.user || data?.tenant_id !== this.tenant || !Array.isArray(data.data)) {
      throw new Error('收藏身份校验失败')
    }
    return data
  }

  async load(keyword: string, bound: string[], showPage: boolean, recheck = true): Promise<void> {
    if (this.controller.signal.aborted) return
    this.generation++
    this.keyword = keyword
    this.retry = recheck ? () => this.load(keyword, bound, showPage, false) : undefined
    this.ids.clear()
    this.cursors.clear()
    const previous = this.cache.page
    const summary = { mode: 'summary', keyword, include_unavailable: this.showStatus && !previous }
    this.state = emptyFavorites()
    this.update({ loading: true, unavailable: previous })
    try {
      const data = await this.request(showPage
        ? { mode: 'page', keyword, bound_ids: bound, limit: 50 }
        : { ...summary, bound_ids: bound })
      if (this.controller.signal.aborted) return
      const bindings = (data.bindings || []).map(favoriteItem)
      if (!showPage) {
        return this.applySummary(data, bindings)
      }
      this.append(data, bindings)
    } catch (error: any) {
      if (this.controller.signal.aborted) return
      if (error.response?.status === 404 && error.response.data?.message === 'not found') {
        try {
          const { data } = await api.get<{ data: FavoriteRow[] }>('/query/favorites', {
            signal: this.controller.signal, silent: true,
          })
          const all = data.data.filter(row => (!row.user_id || row.user_id === this.user) &&
            (!row.tenant_id || row.tenant_id === this.tenant)).map(favoriteItem)
          const rows = all.filter(f => !keyword || (f.name + ' ' + f.sql).toLowerCase().includes(keyword.toLowerCase()))
          this.update({ rows, bindings: all, loading: false, legacy: true, unavailable: undefined })
          return
        } catch { /* 统一显示加载错误 */ }
      }
      this.update({ loading: false, countFailed: !showPage, unavailable: undefined,
        error: showPage ? '收藏加载失败，请重新进入页面' : '收藏加载失败，数量暂不可用' })
      return
    }
    // 统计独立完成，失败不影响列表和点击。
    try {
      const data = await this.request(summary)
      if (this.controller.signal.aborted) return
      const { rows, cursor, more, error } = this.state
      const n = data.counts?.matched
      // 两次读取之间可能发生撤权或跨设备写入。最多重读一次，避免反复刷新。
      if (n != null && !more && !error && (cursor ? n <= rows.length : n !== rows.length)) {
        return this.changed()
      }
      return this.applySummary(data, this.state.bindings)
    } catch {
      this.update({ countFailed: true, unavailable: undefined })
    }
  }

  private changed() {
    this.cancelDetail()
    this.cache.page = undefined
    if (this.retry) return this.retry()
    this.generation++
    this.state = emptyFavorites()
    this.update({ error: '收藏已变化，请重新加载' })
  }

  private applySummary(data: FavoriteResponse, bindings: FavItem[]) {
    const total = data.counts?.unavailable || 0
    let page = this.cache.page
    if (page && total !== page.total && data.counts) return this.changed()
    if (!total) page = undefined
    else if (data.unavailable_items !== undefined) {
      page = unavailablePage(data, total)
      if (!page) return this.changed()
    }
    this.cache.page = page
    this.update({ loading: false, bindings, counts: data.counts, countFailed: !data.counts, unavailable: page,
      canViewUnavailable: !!page && data.can_view_unavailable === true })
  }

  async moreUnavailable() {
    const { unavailable: page, unavailableLoading, unavailableFailed, counts } = this.state
    if (this.controller.signal.aborted || !counts || !page?.cursor || unavailableLoading || unavailableFailed) return
    this.update({ unavailableLoading: true })
    const generation = this.generation
    try {
      const data = await this.request({ mode: 'unavailable', cursor: page.cursor })
      if (this.controller.signal.aborted || generation !== this.generation) return
      const next = unavailablePage(data, page.total, page)
      if (!next) return this.changed()
      this.cache.page = next
      this.update({ unavailable: next, unavailableLoading: false })
    } catch {
      if (generation === this.generation) this.update({ unavailableLoading: false, unavailableFailed: true })
    }
  }

  private append(data: FavoriteResponse, bindings = this.state.bindings) {
    const items: FavItem[] = []
    for (const row of data.data) {
      if (this.ids.has(row.id)) continue
      this.ids.add(row.id)
      items.push(favoriteItem(row))
    }
    const cursor = data.next_cursor || ''
    const repeated = !!cursor && this.cursors.has(cursor)
    if (cursor) this.cursors.add(cursor)
    this.update({
      rows: this.state.rows.concat(items), bindings, cursor: repeated ? '' : cursor, loading: false, more: false,
      error: repeated ? '收藏列表已变化，请重新加载' : '',
    })
  }

  async more() {
    const { cursor, more } = this.state
    if (this.controller.signal.aborted || !cursor || more) return
    this.update({ more: true })
    const generation = this.generation
    try {
      const data = await this.request({ mode: 'page', keyword: this.keyword, cursor, limit: 50 })
      if (!this.controller.signal.aborted && generation === this.generation) this.append(data)
    } catch {
      if (generation !== this.generation) return
      this.update({ more: false, cursor: '', error: '后续收藏加载失败，请重新进入页面' })
    }
  }

  // 只读正文只交给当前弹窗，不合入 rows、bindings、摘要缓存或编辑器。
  async readUnavailable(item: UnavailableFavorite): Promise<UnavailableContent | undefined> {
    if (this.controller.signal.aborted || !this.state.canViewUnavailable ||
      !this.state.unavailable?.items.some(row => row.ref === item.ref && row.updated_at === item.updated_at)) return
    this.cancelDetail()
    const request = new AbortController()
    this.opening = request
    try {
      const { data } = await api.post<{
        user_id: string; tenant_id: string
        unavailable_detail?: UnavailableContent & { ref: string; updated_at: string }
      }>('/query/favorites/search', {
        mode: 'unavailable_detail', ref: item.ref, updated_at: item.updated_at,
      }, { signal: request.signal, silent: true })
      if (request.signal.aborted) return
      const content = data?.unavailable_detail
      if (data?.user_id === this.user && data.tenant_id === this.tenant && content?.ref === item.ref &&
        content.updated_at === item.updated_at && typeof content.sql === 'string' &&
        ['unbound', 'inaccessible', 'registration_changed', 'restored', 'catalog_error'].includes(content.reason)) {
        return { sql: content.sql, reason: content.reason }
      }
    } catch (error: any) {
      if (request.signal.aborted) return
      const status = error.response?.status
      if (status === 400 || status === 405 || (status === 404 && error.response.data?.message === 'not found')) {
        throw new Error('当前版本暂不支持查看内容')
      }
      if (![401, 403, 404].includes(status)) throw new Error('收藏内容加载失败，请稍后重试')
    } finally {
      if (this.opening === request) this.opening = undefined
    }
    throw new Error('收藏不存在或无法访问')
  }

  async detail(item: FavItem): Promise<FavItem | undefined> {
    this.cancelDetail()
    if (this.controller.signal.aborted) return
    if (this.state.legacy) return item
    const request = new AbortController()
    this.opening = request
    try {
      const data = await this.request({ mode: 'detail', id: item.id }, request.signal)
      if (request.signal.aborted) return
      const row = data.data[0]
      if (!row || row.id !== item.id || !row.sql || !row.version || !sameTarget(item, favoriteItem(row))) {
        throw new Error('收藏目标已变更，请重新加载')
      }
      return favoriteItem(row)
    } catch (err) {
      if (!request.signal.aborted) throw err
    }
  }
}
