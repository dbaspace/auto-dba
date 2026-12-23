const WORKSPACE_PREFIX = 'auto-dba-query-workspace.'
const LEGACY_WORKSPACE_KEY = 'auto-dba-query-workspace'

export function queryWorkspaceKey(userId: string, tenantId: string) {
  return `${WORKSPACE_PREFIX}${userId}.${tenantId}`
}

export function queryFavoriteKey(userId: string, tenantId: string) {
  return `auto-dba-query-favorites.${userId}.${tenantId}`
}

export function queryHistoryKey(userId: string, tenantId: string) {
  return `auto-dba-query-history.${userId}.${tenantId}`
}

// 旧的租户级缓存无法确认用户归属，不自动导入，也不删除原始内容。
export function readQueryWorkspace(userId: string, tenantId: string): string | null {
  if (!userId || !tenantId) return null
  return localStorage.getItem(queryWorkspaceKey(userId, tenantId))
}

export function writeQueryWorkspace(userId: string, tenantId: string, raw: string) {
  if (!userId || !tenantId) return
  localStorage.setItem(queryWorkspaceKey(userId, tenantId), raw)
}

/** 退出登录时清掉会话里的旧页签，避免下一个账号读到上一份 SQL。按用户存在 localStorage 的页签保留。 */
export function clearQueryWorkspaces() {
  const drop: string[] = []
  for (let i = 0; i < sessionStorage.length; i++) {
    const key = sessionStorage.key(i)
    if (!key) continue
    if (key === LEGACY_WORKSPACE_KEY || key.startsWith(WORKSPACE_PREFIX)) drop.push(key)
  }
  drop.forEach((key) => sessionStorage.removeItem(key))
}
