import api from '../../api/request'

export type QueryTreeCache = {
  tenantId: string
  databases: any[]
  instances: any[]
  envOptions: string[]
}

const STORAGE_PREFIX = 'auto-dba.query-tree.'

export function dbTags(db: any): string[] {
  const raw = db?.tags
  if (Array.isArray(raw)) return raw.map((t) => String(t || '').trim()).filter(Boolean)
  if (typeof raw === 'string') {
    const s = raw.trim()
    if (!s) return []
    try {
      const parsed = JSON.parse(s)
      if (Array.isArray(parsed)) return dbTags({ tags: parsed })
    } catch { /* 不是 JSON */ }
    return s.split(/[,，]/).map((t) => t.trim()).filter(Boolean)
  }
  return []
}

export function resolveDbEnv(db: any, inst?: any): string {
  for (const raw of dbTags(db)) {
    const i = raw.indexOf('=')
    if (i <= 0) continue
    if (raw.slice(0, i).trim().toLowerCase() === 'idc') {
      const v = raw.slice(i + 1).trim()
      if (v) return v
    }
  }
  return String(inst?.idc || '').trim()
}

export function matchesQueryTarget(item: { dbId: string; dbName?: string; instanceId?: string; env?: string }, db: any, inst: any) {
  return Boolean(db && inst && item.dbId === db.id && db.instance_id === inst.id &&
    (!item.dbName || item.dbName === db.db_name) &&
    (!item.instanceId || item.instanceId === db.instance_id) &&
    (!item.env || item.env === (resolveDbEnv(db, inst) || '未分组')))
}

function engineName(t: any): string {
  return String(t || '').toLowerCase().trim()
}

export function buildQueryTreeCache(tenantId: string, payload: any): QueryTreeCache {
  const instances = Array.isArray(payload?.instances) ? payload.instances : []
  const instById: Record<string, any> = Object.create(null)
  const seen = new Set<string>()
  for (const inst of instances) if (inst?.id) instById[inst.id] = inst
  const databases = (Array.isArray(payload?.databases) ? payload.databases : []).filter((db: any) => {
    if (!db?.id || seen.has(db.id) || !instById[db.instance_id]) return false
    const t = engineName(instById[db.instance_id].db_type)
    if (t === 'kafka' || t === 'redis') return false
    seen.add(db.id)
    return true
  })
  const envSet = new Set<string>()
  for (const db of databases) {
    const env = resolveDbEnv(db, instById[db.instance_id])
    envSet.add(env || '未分组')
  }
  const envOptions = [...envSet].sort((a, b) => a.localeCompare(b, 'zh-CN', { numeric: true, sensitivity: 'base' }))
  return { tenantId, databases, instances, envOptions }
}

// 目录是权限快照，只复用同一身份的在途请求，不从旧 sessionStorage 回显。
const pending = new Map<string, Promise<QueryTreeCache | null>>()

export function refreshQueryCatalog(userId: string, tenantId: string): Promise<QueryTreeCache | null> {
  if (!userId || !tenantId) return Promise.resolve(null)
  const key = JSON.stringify([userId, tenantId])
  const existing = pending.get(key)
  if (existing) return existing
  const promise = api.get('/query/catalog').then(({ data }) => {
    const payload = data?.data
    if (pending.get(key) !== promise || payload?.user_id !== userId || payload?.tenant_id !== tenantId) return null
    if (!Array.isArray(payload.databases) || !Array.isArray(payload.instances)) return null
    return buildQueryTreeCache(tenantId, payload)
  }).catch(() => null).finally(() => {
    if (pending.get(key) === promise) pending.delete(key)
  })
  pending.set(key, promise)
  return promise
}

export function clearQueryTreeCache() {
  pending.clear()
  try {
    const drop: string[] = []
    for (let i = 0; i < sessionStorage.length; i++) {
      const key = sessionStorage.key(i)
      if (key && key.startsWith(STORAGE_PREFIX)) drop.push(key)
    }
    drop.forEach((key) => sessionStorage.removeItem(key))
  } catch {
    /* 无会话存储时忽略 */
  }
}
