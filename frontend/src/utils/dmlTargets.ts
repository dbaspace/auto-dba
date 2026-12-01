export interface DmlDbRecord {
  instance_id?: string
  db_name?: string
}

export interface DmlSourceRef {
  instance_id: string
  domain?: string
}

export interface DmlApproverPair {
  instance_id: string
  db_name: string
}

/** 多个数据源时只保留每个实例都登记了的库名。一个数据源时保留该实例的库名。 */
export function commonDatabaseNames(records: DmlDbRecord[], instanceIds: string[]): string[] {
  const ids = [...new Set(instanceIds.map((id) => String(id || '').trim()).filter(Boolean))]
  if (!ids.length) return []
  if (ids.length === 1) {
    const seen = new Set<string>()
    const out: string[] = []
    for (const row of records || []) {
      if (String(row.instance_id || '').trim() !== ids[0]) continue
      const name = String(row.db_name || '').trim()
      if (!name || seen.has(name)) continue
      seen.add(name)
      out.push(name)
    }
    return out
  }
  const need = new Set(ids)
  const have = new Map<string, Set<string>>()
  for (const row of records || []) {
    const id = String(row.instance_id || '').trim()
    const name = String(row.db_name || '').trim()
    if (!id || !name || !need.has(id)) continue
    let set = have.get(name)
    if (!set) {
      set = new Set()
      have.set(name, set)
    }
    set.add(id)
  }
  const out: string[] = []
  for (const [name, set] of have) {
    if (set.size === need.size) out.push(name)
  }
  out.sort((a, b) => a.localeCompare(b))
  return out
}

/** 多个数据源时数据库收成一个。这个库不在共同库里就清空。 */
export function collapseDbNames(sourceCount: number, dbNames: string[], allowed: string[]): string[] {
  const names = dbNames.map((name) => String(name || '').trim()).filter(Boolean)
  const allow = new Set(allowed.map((name) => String(name || '').trim()).filter(Boolean))
  const kept = names.filter((name) => allow.has(name))
  if (sourceCount > 1) return kept.slice(0, 1)
  return kept
}

/** 多个数据源查同一个库；一个数据源查每个选中的库。 */
export function approverPairs(sources: DmlSourceRef[], dbNames: string[]): DmlApproverPair[] {
  const src = (sources || []).filter((s) => String(s.instance_id || '').trim())
  const dbs = dbNames.map((name) => String(name || '').trim()).filter(Boolean)
  if (src.length > 1) {
    const db = dbs[0] || ''
    if (!db) return []
    return src.map((s) => ({ instance_id: s.instance_id, db_name: db }))
  }
  if (src.length === 1) {
    return dbs.map((db) => ({ instance_id: src[0].instance_id, db_name: db }))
  }
  return []
}
