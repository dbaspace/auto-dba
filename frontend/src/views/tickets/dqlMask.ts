/** 导出 SQL 与配置中心脱敏列的命中结果。known 为 null 表示字段没查到，按可能命中处理。 */
export type DqlMaskMatch = {
  hit: boolean
  names: string[]
  pending: boolean
}

function stripSQLComments(sql: string) {
  return String(sql || '')
    .replace(/\/\*[\s\S]*?\*\//g, ' ')
    .replace(/--[^\n]*/g, ' ')
}

function splitComma(list: string) {
  const parts: string[] = []
  let depth = 0
  let start = 0
  let quote = ''
  for (let i = 0; i < list.length; i++) {
    const ch = list[i]
    if (quote) {
      if (ch === quote) quote = ''
      continue
    }
    if (ch === "'" || ch === '"' || ch === '`') {
      quote = ch
      continue
    }
    if (ch === '(') depth++
    else if (ch === ')' && depth > 0) depth--
    else if (ch === ',' && depth === 0) {
      parts.push(list.slice(start, i).trim())
      start = i + 1
    }
  }
  const tail = list.slice(start).trim()
  if (tail) parts.push(tail)
  return parts.filter(Boolean)
}

function classifySelectItem(part: string): string {
  let expr = part.trim().replace(/\s+as\s+.+$/i, '').trim()
  const bare = expr.replace(/[`"]/g, '')
  if (/^(?:[\w$]+\.)?\*$/.test(bare)) return '*'
  if (/^[\w$]+(?:\.[\w$]+)*$/.test(bare)) {
    const bits = bare.split('.')
    return bits[bits.length - 1].toLowerCase()
  }
  return ''
}

/** 解析最外层 select 列表。失败返回 null。 */
function parseSelectItems(sql: string): string[] | null {
  const s = stripSQLComments(sql)
  const m = /\bselect\b([\s\S]*?)\bfrom\b/i.exec(s)
  if (!m) return null
  const list = m[1].replace(/^\s*(?:distinct|all)\s+/i, '')
  const parts = splitComma(list)
  if (!parts.length) return null
  return parts.map(classifySelectItem)
}

/**
 * known 未传表示字段还在加载；null 表示加载失败。
 * 脱敏列为空时不算命中。
 */
export function matchDqlMask(
  sql: string,
  maskColumns: string[],
  known?: string[] | null,
): DqlMaskMatch {
  const order: string[] = []
  const want = new Set<string>()
  for (const raw of maskColumns || []) {
    const c = String(raw || '').trim().toLowerCase()
    if (!c || want.has(c)) continue
    want.add(c)
    order.push(c)
  }
  if (!want.size) return { hit: false, names: [], pending: false }
  const parsed = parseSelectItems(sql)
  const knownReady = known !== undefined
  const knownSet = new Set((known || []).map((c) => String(c || '').trim().toLowerCase()).filter(Boolean))
  if (!parsed) {
    if (!knownReady) return { hit: false, names: [], pending: true }
    const names = order.filter((c) => knownSet.has(c))
    if (names.length) return { hit: true, names, pending: false }
    return { hit: true, names: [], pending: false }
  }
  const hit = new Set<string>()
  let star = false
  for (const it of parsed) {
    if (it === '*') star = true
    else if (it && want.has(it)) hit.add(it)
  }
  if (star) {
    if (!knownReady) return { hit: false, names: order.filter((c) => hit.has(c)), pending: true }
    if (known === null) {
      const names = order.filter((c) => hit.has(c))
      return { hit: true, names, pending: false }
    }
    for (const c of knownSet) if (want.has(c)) hit.add(c)
  }
  const names = order.filter((c) => hit.has(c))
  return { hit: names.length > 0, names, pending: false }
}

export function showEncryptSwitch(hit: boolean, rowCount: number) {
  return hit && rowCount <= 500
}

export function needPlainApprovers(hit: boolean, encrypt: boolean, rowCount: number) {
  return rowCount > 500 || (hit && rowCount <= 500 && !encrypt)
}
