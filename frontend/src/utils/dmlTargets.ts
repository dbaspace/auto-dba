import { dbExplicitlyHasDomain } from './instanceSource'

export interface DmlDbRecord {
  instance_id?: string
  db_name?: string
  domains?: string[]
  tags?: string[]
}

export interface DmlSourceRef {
  instance_id: string
  domain?: string
}

export interface DmlApproverPair {
  instance_id: string
  db_name: string
}

export interface DmlDbOption {
  value: string
  label: string
}

export interface DmlStoredTarget {
  instance_id: string
  domain: string
  db_name: string
}

function uniqueSources(sources: DmlSourceRef[]): DmlSourceRef[] {
  const out: DmlSourceRef[] = []
  const seen = new Set<string>()
  for (const source of sources || []) {
    const instance_id = String(source?.instance_id || '').trim()
    const domain = String(source?.domain || '').trim()
    if (!instance_id || !domain) continue
    const key = `${instance_id}\n${domain.toLowerCase()}`
    if (seen.has(key)) continue
    seen.add(key)
    out.push({ instance_id, domain })
  }
  return out
}

function databaseNamesOnInstance(records: DmlDbRecord[], instanceId: string): string[] {
  const seen = new Set<string>()
  const out: string[] = []
  for (const row of records || []) {
    if (String(row.instance_id || '').trim() !== instanceId) continue
    const name = String(row.db_name || '').trim()
    if (!name || seen.has(name)) continue
    seen.add(name)
    out.push(name)
  }
  return out
}

/** 该地址上明确登记的库名。没有绑定域名的库不算登记在这个地址上。 */
function databaseNamesOnAddress(records: DmlDbRecord[], source: DmlSourceRef): Set<string> {
  const names = new Set<string>()
  for (const row of records || []) {
    if (String(row.instance_id || '').trim() !== source.instance_id) continue
    const name = String(row.db_name || '').trim()
    if (!name || !dbExplicitlyHasDomain(row, source.domain || '')) continue
    names.add(name)
  }
  return names
}

/**
 * 多个地址时列出每个地址明确登记的库名并集，同名只保留一次。
 * 没绑域名的库不进入多地址名单。一个地址时保留该实例的库名，没绑域名的库仍算在内。
 */
export function commonDatabaseNames(records: DmlDbRecord[], sources: DmlSourceRef[]): string[] {
  const selected = uniqueSources(sources)
  if (!selected.length) return []
  if (selected.length === 1) return databaseNamesOnInstance(records, selected[0].instance_id)
  const seen = new Set<string>()
  const out: string[] = []
  for (const source of selected) {
    for (const name of databaseNamesOnAddress(records, source)) {
      if (seen.has(name)) continue
      seen.add(name)
      out.push(name)
    }
  }
  out.sort((a, b) => a.localeCompare(b))
  return out
}

/** 下拉选项。每个地址都有的库名只显示库名；只在部分地址上的库名带上那些域名。值始终是库名。 */
export function commonDatabaseOptions(records: DmlDbRecord[], sources: DmlSourceRef[]): DmlDbOption[] {
  const selected = uniqueSources(sources)
  const names = commonDatabaseNames(records, sources)
  if (selected.length <= 1) return names.map((name) => ({ value: name, label: name }))
  const sets = selected.map((source) => databaseNamesOnAddress(records, source))
  return names.map((name) => {
    const domains = selected.filter((_, index) => sets[index].has(name)).map((source) => source.domain || '')
    const label = domains.length === selected.length || domains.length === 0 ? name : `${name} @ ${domains.join('、')}`
    return { value: name, label }
  })
}

/** 每个地址只保留自己登记且被选中的库。一个地址时按勾选顺序带上全部已选库。 */
export function dmlExecutionTargets(records: DmlDbRecord[], sources: DmlSourceRef[], dbNames: string[]): DmlStoredTarget[] {
  const selected = uniqueSources(sources)
  const dbs = dbNames.map((name) => String(name || '').trim()).filter(Boolean)
  if (!selected.length || !dbs.length) return []
  if (selected.length === 1) {
    const source = selected[0]
    return dbs.map((db) => ({ instance_id: source.instance_id, domain: source.domain || '', db_name: db }))
  }
  const out: DmlStoredTarget[] = []
  for (const source of selected) {
    const names = databaseNamesOnAddress(records, source)
    for (const db of dbs) {
      if (!names.has(db)) continue
      out.push({ instance_id: source.instance_id, domain: source.domain || '', db_name: db })
    }
  }
  return out
}

/** 多地址时，库名没有任何地址登记，或某个地址一个选中库都轮不到，返回原因。 */
export function dmlSelectionProblem(records: DmlDbRecord[], sources: DmlSourceRef[], dbNames: string[]): string {
  const selected = uniqueSources(sources)
  const dbs = dbNames.map((name) => String(name || '').trim()).filter(Boolean)
  if (selected.length <= 1 || !dbs.length) return ''
  const targets = dmlExecutionTargets(records, sources, dbs)
  for (const name of dbs) {
    if (!targets.some((target) => target.db_name === name)) return `库 ${name} 没有登记在所选数据源上`
  }
  for (const source of selected) {
    const covered = targets.some(
      (target) => target.instance_id === source.instance_id && target.domain === (source.domain || ''),
    )
    if (!covered) return `${source.domain || source.instance_id} 没有选中任何已登记的库`
  }
  return ''
}

/** 有多个地址的已保存目标时按地址列出。单个地址或旧工单仍用顿号连接库名。 */
export function dmlDetailDatabaseText(targets: DmlStoredTarget[], fallbackNames: string[]): string {
  const rows = (targets || [])
    .map((target) => ({
      instance_id: String(target?.instance_id || '').trim(),
      domain: String(target?.domain || '').trim(),
      db_name: String(target?.db_name || '').trim(),
    }))
    .filter((target) => target.db_name && (target.instance_id || target.domain))
  const fallback = fallbackNames.map((name) => String(name || '').trim()).filter(Boolean)
  if (!rows.length) return fallback.join('、')
  const keys: string[] = []
  const grouped = new Map<string, string[]>()
  for (const row of rows) {
    const key = row.domain || row.instance_id
    if (!grouped.has(key)) {
      keys.push(key)
      grouped.set(key, [])
    }
    const names = grouped.get(key)!
    if (!names.includes(row.db_name)) names.push(row.db_name)
  }
  if (keys.length <= 1) return (grouped.get(keys[0]) || []).join('、')
  return keys.map((key) => `${key}：${(grouped.get(key) || []).join('、')}`).join('；')
}

/** 只保留仍在允许名单里的库，并保持勾选顺序。 */
export function collapseDbNames(_sourceCount: number, dbNames: string[], allowed: string[]): string[] {
  const names = dbNames.map((name) => String(name || '').trim()).filter(Boolean)
  const allow = new Set(allowed.map((name) => String(name || '').trim()).filter(Boolean))
  return names.filter((name) => allow.has(name))
}

/** 审核人只覆盖真正会执行的地址加库。 */
export function approverPairs(records: DmlDbRecord[], sources: DmlSourceRef[], dbNames: string[]): DmlApproverPair[] {
  return dmlExecutionTargets(records, sources, dbNames).map((target) => ({
    instance_id: target.instance_id,
    db_name: target.db_name,
  }))
}
