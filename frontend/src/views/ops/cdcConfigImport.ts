import { isSensitiveConfigKey } from './cdc'

export type Format = 'auto' | 'kv' | 'json'
type Entry = { key: string; value: string }
export type ConfigRow = Entry & { id: string; isNew: boolean }
export type Change = Entry & { previous?: string; action: '新增' | '覆盖' | '无变化' | '跳过' }

export function validateKeys(entries: Entry[]) {
  const keys = new Set<string>()
  entries.forEach(({ key }, index) => {
    const name = key.trim()
    if (!name) throw new Error(`第 ${index + 1} 项缺少 Key`)
    if (keys.has(name)) throw new Error(`第 ${index + 1} 项 Key 重复（${name}），请先修正`)
    keys.add(name)
  })
}

// 逐项读取扁平 JSON，保留重复键和数字原文，避免直接解析对象时被覆盖或舍入。
function parseJson(text: string): Entry[] {
  const fragment = !text.startsWith('{')
  if (!fragment && !text.endsWith('}')) throw new Error('JSON 缺少结束大括号')
  const body = fragment ? text.replace(/,$/, '') : text.slice(1, -1)
  const pair = /\s*("(?:[^"\\]|\\.)*")\s*:\s*("(?:[^"\\]|\\.)*"|true|false|-?(?:0|[1-9]\d*)(?:\.\d+)?(?:[Ee][+-]?\d+)?)\s*(,|$)/y
  const entries: Entry[] = []
  const invalid = () => new Error(`JSON 第 ${entries.length + 1} 项格式错误，值仅支持字符串、数字和布尔值`)
  while (true) {
    const match = pair.exec(body)
    if (!match) throw invalid()
    const [, key, value, comma] = match
    try {
      entries.push({ key: JSON.parse(key).trim(), value: value.startsWith('"') ? JSON.parse(value) : value })
    } catch {
      throw invalid()
    }
    if (!comma) return entries
  }
}

export function parseConfig(text: string, format: Format = 'auto'): Entry[] {
  const input = text.trim()
  const entries: Entry[] = []
  if (format === 'json' || (format === 'auto' && /^["{]/.test(input))) {
    entries.push(...parseJson(input))
  } else {
    text.split(/\r?\n/).forEach((line, index) => {
      if (!line.trim() || line.trimStart().startsWith('#')) return
      const pos = line.indexOf('=')
      const key = line.slice(0, pos).trim()
      if (pos < 0 || !key) throw new Error(`第 ${index + 1} 行格式错误，请使用 Key=Value`)
      entries.push({ key, value: line.slice(pos + 1).trim() })
    })
  }
  if (!entries.length) throw new Error('请输入配置项')
  validateKeys(entries)
  return entries
}

export function previewConfig(rows: Entry[], entries: Entry[], overwrite: boolean): Change[] {
  validateKeys(rows)
  const current = new Map(rows.map(r => [r.key.trim(), r.value]))
  return entries.map(({ key, value }) => {
    const previous = current.get(key)
    const placeholder = isSensitiveConfigKey(key) && ['', '***', '********'].includes(value.trim())
    if (placeholder && previous === undefined) throw new Error(`${key} 不能使用空值或脱敏占位符新增`)
    const action = previous === undefined ? '新增' : previous === value ? '无变化'
      : !overwrite || placeholder ? '跳过' : '覆盖'
    return { key, value, previous, action }
  })
}

export function mergeConfig(rows: ConfigRow[], changes: Change[], nextId: () => string): ConfigRow[] {
  const updates = new Map(changes.filter(c => c.action === '覆盖').map(c => [c.key, c.value]))
  const merged = rows.map(row => {
    const value = updates.get(row.key.trim())
    return value === undefined ? row : { ...row, value }
  })
  for (const { key, value, action } of changes) {
    if (action === '新增') merged.push({ id: nextId(), key, value, isNew: true })
  }
  return merged
}

export function configChanged(rows: Entry[], original: Record<string, string>) {
  return rows.length !== Object.keys(original).length || rows.some(r => original[r.key.trim()] !== r.value)
}
