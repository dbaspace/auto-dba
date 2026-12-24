import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { checkLocalFavorites, currentFavoriteOwner, type LocalFavorite } from './localFavorites'
import { queryFavoriteKey } from './querySession'
import {
  emptyFavorites, FavoriteReader, type FavItem, favoriteStatus, type UnavailableCache,
  type UnavailableContent, type UnavailableFavorite,
} from './queryFavorites'

type ContentView = {
  item: UnavailableFavorite
  label: string
  content?: UnavailableContent
  error?: string
}

export function useQueryFavorites(options: {
  userId: string; tenantId: string; active: boolean; showPage: boolean; showStatus: boolean
  boundIds: string[]; allowed: (item: FavItem) => boolean; catalogError: boolean
  catalogLoading?: boolean
}) {
  const { userId, tenantId, active, showPage, showStatus, allowed, catalogError } = options
  const [state, setState] = useState(emptyFavorites)
  const [round, setRound] = useState(0)
  const [input, setInput] = useState('')
  const [composing, setComposing] = useState(false)
  const [keyword, setKeyword] = useState('')
  const reader = useRef<FavoriteReader>()
  const [view, setView] = useState<ContentView>()
  const selected = useRef<ContentView>()
  const closeContent = useCallback(() => {
    if (!selected.current) return
    selected.current = undefined
    reader.current?.cancelDetail()
    setView(undefined)
  }, [])
  const viewContent = useCallback(async (item: UnavailableFavorite, label: string) => {
    const current = reader.current
    if (!current || selected.current?.item === item) return
    const selection = { item, label }
    selected.current = selection
    setView(selection)
    try {
      const content = await current.readUnavailable(item)
      if (reader.current !== current || selected.current !== selection) return
      if (!content) return closeContent()
      setView({ item, label, content })
    } catch (error) {
      if (reader.current !== current || selected.current !== selection) return
      setView({ item, label, error: error instanceof Error ? error.message : '收藏内容加载失败' })
    }
  }, [closeContent])
  // 仅切换搜索词时沿用本人已加载的只读明细。切换身份、目录或重新激活都重新核对。
  const unavailableCache = useMemo<UnavailableCache>(() => ({}),
    [userId, tenantId, active, showPage, showStatus, round])
  const refresh = useCallback(() => {
    closeContent()
    reader.current?.dispose()
    setRound(n => n + 1)
  }, [closeContent])
  // 点击列表已拿到绑定摘要，切换页签无需把长列表重置到第一页。
  const bound = useRef<string[]>([])
  bound.current = options.boundIds

  useEffect(() => {
    if (composing) return
    const text = input.trim()
    if (!text) { setKeyword(''); return }
    const timer = setTimeout(() => setKeyword(text), 300)
    return () => clearTimeout(timer)
  }, [input, composing])

  useEffect(() => {
    closeContent()
    if (!active) return
    const ids = [...new Set(bound.current)].slice(0, 100)
    const request = new FavoriteReader(userId, tenantId, next => {
      // 已绑定页签在搜索和刷新期间仍可按原 ID 保存，失败时不拿其他记录替代。
      setState(prev => {
        if (!next.loading) return next
        const wanted = new Set(ids)
        const bindings = [...prev.bindings, ...prev.rows].filter(row => wanted.delete(row.id))
        return { ...next, bindings, legacy: prev.legacy }
      })
    }, unavailableCache, showStatus)
    reader.current = request
    // 同一轮渲染只启动最后一次请求（含开发模式的重复挂载）。
    let disposed = false
    queueMicrotask(() => {
      if (!disposed) void request.load(showPage ? keyword : '', ids, showPage)
    })
    return () => {
      disposed = true
      request.dispose()
      reader.current = undefined
    }
  }, [active, userId, tenantId, keyword, showPage, showStatus, unavailableCache, closeContent])

  // 本机数据单独核对，不占用分页游标、服务端计数和编辑器绑定。搜索时不反复读缓存。
  const checkLocal = active && showStatus && !catalogError && !options.catalogLoading
  const [local, setLocal] = useState<{ items?: LocalFavorite[]; failed?: boolean }>({})
  useEffect(() => {
    setLocal({})
    if (!checkLocal) return
    const controller = new AbortController()
    const signal = controller.signal
    const reconcile = async () => {
      try {
        const items = await checkLocalFavorites(userId, tenantId, signal)
        if (!signal.aborted) setLocal({ items })
      } catch {
        if (!signal.aborted) setLocal({ failed: true })
      }
    }
    const idle = window.requestIdleCallback?.(reconcile, { timeout: 500 })
    const timer = idle == null ? setTimeout(reconcile, 0) : undefined
    const onStorage = (event: StorageEvent) => {
      if (!event.key || (event.key === 'user' && !currentFavoriteOwner(userId, tenantId)) ||
          event.key === queryFavoriteKey(userId, tenantId)) {
        controller.abort()
        setLocal({ items: [] })
      }
    }
    window.addEventListener('storage', onStorage)
    return () => {
      clearTimeout(timer)
      if (idle != null) window.cancelIdleCallback(idle)
      controller.abort()
      window.removeEventListener('storage', onStorage)
    }
  }, [checkLocal, userId, tenantId, round])

  const serverRows = useMemo(() => state.rows.filter(allowed), [state.rows, allowed])
  const checked = checkLocal && state.counts && !state.error && !state.legacy
  const missing = useMemo(() => {
    if (!checked || !local.items?.length) return []
    // 服务端翻页与本机核对并行，优先使用较晚返回的服务端记录。
    const remote = new Set([...state.rows, ...state.bindings].map(item => item.id))
    return local.items.filter(item => !remote.has(item.id))
  }, [checked, local.items, state.rows, state.bindings])
  const localRows = useMemo(() => missing.filter(item => item.dbId && item.dbName && allowed(item)), [missing, allowed])
  const rows = useMemo(() => {
    if (!localRows.length || !showPage) return serverRows
    const q = keyword.toLowerCase()
    const matches = q ? localRows.filter(item => item.name.toLowerCase().includes(q) ||
      item.sql.toLowerCase().includes(q)) : localRows
    return [...matches, ...serverRows]
  }, [localRows, keyword, serverRows, showPage])
  const byId = useMemo(() => {
    const map = new Map<string, FavItem>()
    for (const item of state.bindings) if (allowed(item)) map.set(item.id, item)
    for (const item of serverRows) map.set(item.id, item)
    return map
  }, [serverRows, state.bindings, allowed])
  const more = useCallback(() => { void reader.current?.more() }, [])
  const moreUnavailable = useCallback(() => { void reader.current?.moreUnavailable() }, [])
  const detail = useCallback((item: FavItem) => reader.current?.detail(item), [])
  const cancelDetail = useCallback(() => reader.current?.cancelDetail(), [])
  const summary = favoriteStatus(state, !!keyword && showPage)
  let status = catalogError ? '数据库目录加载失败 · ' + summary : summary
  if (checked && local.failed) status += ' · 本机收藏核对失败，已保留原缓存'
  if (missing.length) {
    const unavailable = missing.length - localRows.length
    status = '服务端' + status + ' · 仅本机 ' + missing.length + ' 条'
    if (unavailable) status += '（' + unavailable + ' 条原库不可用）'
    if (localRows.length) status += '。本机内容可能已在别处删除，打开后可用“收藏”保存到服务端。'
  }
  return {
    unavailable: active && showStatus ? state.unavailable : undefined, moreUnavailable, catalogError,
    view: active && showStatus ? view : undefined, viewContent, closeContent,
    localCount: localRows.length, localPending: checked && !local.items && !local.failed,
    localNotice: checked && (local.failed || !!missing.length),
    rows, byId, state, status, input, setInput, setComposing, keyword, more, refresh, detail, cancelDetail,
    resetKey: JSON.stringify([keyword, round, showPage]),
  }
}
