import React, { useLayoutEffect, useMemo, useRef, useState } from 'react'
import { Button, Input, Modal } from 'antd'
import { favoriteWindow, unavailableLabels, unavailablePageSize, type FavItem, type UnavailableFavorite } from './queryFavorites'
import type { useQueryFavorites } from './useQueryFavorites'

type StatusProps = {
  favorites: ReturnType<typeof useQueryFavorites>
  formatTime: (ts: number) => string
}

const reasonText = {
  unbound: '未关联数据库',
  registration_changed: '数据库登记信息已变化',
  inaccessible: '原数据库当前不可访问',
  restored: '原数据库已恢复可用，关闭后将刷新收藏',
  catalog_error: '暂时无法核对原数据库的访问状态',
}

export function FavoriteContentModal({ view, onClose, formatTime }: {
  view: StatusProps['favorites']['view']
  onClose: () => void
  formatTime: StatusProps['formatTime']
}) {
  if (!view) return null
  const { item, label, content, error } = view
  return (
    <Modal open title="收藏内容" width={760} footer={null} onCancel={onClose}>
      <div className="favorite-content-name">{label}</div>
      <div className="favorite-status">
        最近更新 {formatTime(Date.parse(item.updated_at)) || '时间未知'} · {reasonText[content?.reason || item.reason]}
      </div>
      <p className="favorite-status">仅查看已保存的 SQL，未连接原数据库。可选中文本复制。</p>
      {content?.sql.trim() ? (
        <Input.TextArea className="favorite-content-sql" readOnly value={content.sql} rows={12}
          aria-label="已保存的 SQL（只读）" spellCheck={false} autoComplete="off" />
      ) : (
        <div role="status">{error || (content ? '没有已保存的 SQL' : '正在加载收藏内容…')}</div>
      )}
    </Modal>
  )
}

// 名称允许换行，不能套用可用列表的固定行高。离开可视区的整批只保留实测高度。
function UnavailableGroup({ items, labels, formatTime, viewContent }: {
  items: UnavailableFavorite[]
  labels: string[]
  formatTime: StatusProps['formatTime']
  viewContent?: StatusProps['favorites']['viewContent']
}) {
  const group = useRef<HTMLDivElement>(null)
  const [spacer, setSpacer] = useState(0)
  useLayoutEffect(() => {
    const el = group.current!
    const observer = new IntersectionObserver(([entry]) => {
      setSpacer(entry.isIntersecting ? 0 : entry.boundingClientRect.height)
    }, { root: el.parentElement, rootMargin: '160px 0px' })
    observer.observe(el)
    return () => observer.disconnect()
  }, [])
  return (
    <div ref={group} style={spacer ? { height: spacer } : undefined}>
      {!spacer && items.map((item, index) => (
        <div key={item.ref} className="favorite-unavailable-item">
          <div className="favorite-unavailable-title">
            <span>{labels[index]}</span>
            <span className="favorite-unavailable-actions">
              <span className="favorite-unavailable-tag">暂不可用</span>
              {viewContent && (
                <Button type="link" size="small" onClick={() => void viewContent(item, labels[index])}>
                  查看内容
                </Button>
              )}
            </span>
          </div>
          <div>最近更新 {formatTime(Date.parse(item.updated_at)) || '时间未知'} · {reasonText[item.reason]}</div>
        </div>
      ))}
    </div>
  )
}

function allUnavailable({ state, catalogError, localCount }: StatusProps['favorites']) {
  return !catalogError && !localCount && state.counts?.available === 0 && state.counts.unavailable > 0
}

export function FavoriteStatus({ favorites, formatTime }: StatusProps) {
  const { state, unavailable, moreUnavailable } = favorites
  const viewContent = state.canViewUnavailable ? favorites.viewContent : undefined
  const items = unavailable?.items
  const groups = useMemo(() => {
    if (!items) return null
    const labels = unavailableLabels(items)
    return Array.from({ length: Math.ceil(items.length / unavailablePageSize) }, (_, i) => {
      const start = i * unavailablePageSize
      const end = start + unavailablePageSize
      return <UnavailableGroup key={items[start].ref} items={items.slice(start, end)}
        labels={labels.slice(start, end)} formatTime={formatTime} viewContent={viewContent} />
    })
  }, [items, formatTime, viewContent])
  const list = useRef<HTMLDivElement>(null)
  const canLoad = !!(state.counts && unavailable?.cursor && !state.unavailableFailed && !state.unavailableLoading)
  useLayoutEffect(() => {
    const box = list.current
    if (!box || !canLoad) return
    const checkEnd = () => {
      if (box.clientHeight && box.scrollHeight - box.scrollTop - box.clientHeight <= 80) moreUnavailable()
    }
    // 直接检查剩余距离，快速拖到末尾或调整侧栏高度时也能续页。
    const observer = new ResizeObserver(checkEnd)
    observer.observe(box)
    box.addEventListener('scroll', checkEnd)
    return () => {
      box.removeEventListener('scroll', checkEnd)
      observer.disconnect()
    }
  }, [canLoad, unavailable?.cursor, moreUnavailable])

  const all = allUnavailable(favorites)
  return (
    <>
      <div className="favorite-status" role="status">{favorites.status}</div>
      {items && state.counts && !viewContent && <div className="favorite-status">当前版本暂不支持查看内容</div>}
      {all && <div className="favorite-status">当前没有可用收藏</div>}
      {items && (
        <div ref={list} className={'favorite-unavailable' + (all ? ' favorite-unavailable-all' : '')}>
          {groups}
          <div role="status">
            {state.unavailableFailed ? '部分暂不可用收藏未能加载' : state.unavailableLoading ? '加载中…' : ''}
          </div>
        </div>
      )}
    </>
  )
}

export default function FavoriteList({ favorites, open, remove, busy, formatTime }: StatusProps & {
  open: (item: FavItem) => void
  remove: (item: FavItem) => void
  busy: boolean
}) {
  const { rows, state, more } = favorites
  const list = useRef<HTMLDivElement>(null)
  const [top, setTop] = useState(0)
  const [height, setHeight] = useState(0)
  useLayoutEffect(() => {
    const box = list.current!
    const measure = () => setHeight(box.clientHeight)
    const observer = new ResizeObserver(measure)
    observer.observe(box)
    measure()
    return () => observer.disconnect()
  }, [])
  useLayoutEffect(() => {
    if (list.current) list.current.scrollTop = 0
    setTop(0)
  }, [favorites.resetKey])
  const { start, end, rowHeight } = favoriteWindow(rows.length, top, height)
  useLayoutEffect(() => {
    if (height > 0 && state.cursor && !state.more && end >= rows.length) more()
  }, [height, end, rows.length, state.cursor, state.more, more])

  return (
    <>
      <Input size="small" allowClear placeholder="搜索收藏（收藏名称、SQL内容）"
        value={favorites.input} onChange={e => favorites.setInput(e.target.value)}
        onCompositionStart={() => favorites.setComposing(true)}
        onCompositionEnd={e => {
          favorites.setInput(e.currentTarget.value)
          favorites.setComposing(false)
        }}
      />
      <FavoriteStatus favorites={favorites} formatTime={formatTime} />
      <div ref={list} className="store-list" hidden={allUnavailable(favorites)} onScroll={e => setTop(e.currentTarget.scrollTop)}>
        <div style={{ height: rows.length * rowHeight, position: 'relative' }}>
          {rows.slice(start, end).map((item, index) => (
            <div key={item.local ? 'local-' + item.id : item.id} className="store-item favorite-item" onClick={() => open(item)}
              style={{ top: (start + index) * rowHeight, height: rowHeight }}>
              <div className="store-title">
                <span title={item.name}>{item.name}</span>
                {item.local ? <span className="favorite-unavailable-tag">仅本机</span> :
                  <Button type="text" danger size="small" disabled={busy}
                    onClick={e => { e.stopPropagation(); remove(item) }}>删除</Button>}
              </div>
              <div className="store-sub">{item.dbName}{item.env ? ' · ' + item.env : ''} · {formatTime(item.ts)}</div>
              <div className="store-sql">{item.preview}</div>
            </div>
          ))}
        </div>
        {state.more && <div className="store-empty">加载中…</div>}
        {state.error && !!rows.length && <div className="store-empty">{state.error}</div>}
        {!rows.length && !state.loading && !state.error && !favorites.catalogError && !allUnavailable(favorites) && (
          <div className="store-empty">
            {favorites.localPending ? '正在核对本机收藏…' : favorites.keyword ? '无匹配收藏'
              : !favorites.localNotice && (state.counts?.saved === 0 || state.legacy) ? '暂无收藏' : ''}
          </div>
        )}
      </div>
    </>
  )
}
