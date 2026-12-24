import api from '../../api/request'
import { queryFavoriteKey } from './querySession'
import type { FavItem } from './queryFavorites'

export type LocalFavorite = FavItem & { local: true; sql: string }

// 不枚举同源的其他缓存。尤其不能读取旧版仅按租户区分的共享键。
export function currentFavoriteOwner(userId: string, tenantId: string) {
  try {
    const user = JSON.parse(localStorage.getItem('user') || 'null')
    return !!userId && !!tenantId && user?.id === userId && user?.current_tenant?.id === tenantId
  } catch { return false }
}

function knownKey(userId: string, tenantId: string) {
  return 'auto-dba-query-favorites-known.' + userId + '.' + tenantId
}

function knownIDs(userId: string, tenantId: string): Set<string> {
  const ids = JSON.parse(localStorage.getItem(knownKey(userId, tenantId)) || '[]')
  if (!Array.isArray(ids)) throw new Error('无法读取本机收藏核对记录')
  return new Set(ids)
}

// 曾确认在服务端存在的编号不再从本机补回，避免以后删除时又显示旧副本。
// 仅记录编号，不改写原始备份，不存储正文。
export function markFavoriteKnown(userId: string, tenantId: string, ids: string[]) {
  if (!ids.length || !currentFavoriteOwner(userId, tenantId)) return
  try {
    const seen = knownIDs(userId, tenantId)
    for (const id of ids) seen.add(id)
    localStorage.setItem(knownKey(userId, tenantId), JSON.stringify([...seen]))
  } catch { /* 本机空间不足时仍以本次服务端核对结果为准 */ }
}

function localItem(row: any, userId: string, tenantId: string): LocalFavorite | undefined {
  if (!row || typeof row.id !== 'string' || !row.id.trim() || row.id.length > 128 || row.id.includes('\0') ||
    [row.user_id, row.userId].some(id => id != null && id !== userId) ||
    [row.tenant_id, row.tenantId].some(id => id != null && id !== tenantId) ||
    typeof row.sql !== 'string' || !row.sql.trim() || typeof row.name !== 'string' ||
    typeof row.dbId !== 'string' || typeof row.dbName !== 'string' ||
    (row.env != null && typeof row.env !== 'string')) return
  return {
    local: true, id: row.id, name: row.name.trim() || '未命名', dbId: row.dbId, dbName: row.dbName,
    env: row.env || '未分组', sql: row.sql, ts: Number.isFinite(row.ts) ? row.ts : 0,
    preview: row.sql.slice(0, 160), version: '',
  }
}

export async function checkLocalFavorites(userId: string, tenantId: string, signal: AbortSignal) {
  const scope = { user_id: userId, tenant_id: tenantId }
  const current = () => !signal.aborted && currentFavoriteOwner(userId, tenantId)
  if (!current()) return []
  const raw = localStorage.getItem(queryFavoriteKey(userId, tenantId))
  if (!raw) return []
  const rows = JSON.parse(raw)
  if (!Array.isArray(rows)) throw new Error('无法读取本机收藏')
  const known = knownIDs(userId, tenantId)
  const candidates = new Map<string, LocalFavorite>()
  for (const row of rows) {
    const item = localItem(row, userId, tenantId)
    if (!item || known.has(item.id)) continue
    if (!candidates.has(item.id) || item.ts > candidates.get(item.id)!.ts) candidates.set(item.id, item)
  }
  const all = [...candidates.keys()]
  const existing: string[] = []
  for (let i = 0; i < all.length; i += 200) {
    const ids = all.slice(i, i + 200)
    const { data } = await api.post('/query/favorites/local/check', { ...scope, ids }, { signal, silent: true })
    if (!current()) return []
    if (data?.user_id !== userId || data?.tenant_id !== tenantId || !Array.isArray(data.existing_ids) ||
      data.existing_ids.some((id: unknown) => typeof id !== 'string' || !ids.includes(id))) {
      throw new Error('本机收藏核对失败')
    }
    for (const id of data.existing_ids) {
      candidates.delete(id)
      existing.push(id)
    }
  }
  markFavoriteKnown(userId, tenantId, existing)
  return [...candidates.values()].sort((a, b) => b.ts - a.ts)
}
