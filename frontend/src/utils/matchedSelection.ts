/** 把当前匹配项并进已选。未出现在匹配结果里的已选项保持原顺序。 */
export function selectMatchedKeys(selected: string[], matched: string[]): string[] {
  const seen = new Set<string>()
  const out: string[] = []
  for (const key of [...selected, ...matched]) {
    const value = String(key || '')
    if (!value || seen.has(value)) continue
    seen.add(value)
    out.push(value)
  }
  return out
}

/** 只去掉当前匹配项。匹配之外的已选项保持原顺序。空匹配不改已选。 */
export function deselectMatchedKeys(selected: string[], matched: string[]): string[] {
  if (!matched.length) return selected.map((key) => String(key || '')).filter(Boolean)
  const remove = new Set(matched.map((key) => String(key || '')).filter(Boolean))
  return selected.map((key) => String(key || '')).filter((key) => key && !remove.has(key))
}

/** 只翻转当前匹配项。未匹配的已选项留在前面，新勾上的匹配项按匹配顺序接在后面。空匹配不改已选。 */
export function invertMatchedKeys(selected: string[], matched: string[]): string[] {
  const current = selected.map((key) => String(key || '')).filter(Boolean)
  const hits = matched.map((key) => String(key || '')).filter(Boolean)
  if (!hits.length) return current
  const hitSet = new Set(hits)
  const picked = new Set(current)
  const kept = current.filter((key) => !hitSet.has(key))
  for (const key of hits) {
    if (!picked.has(key)) kept.push(key)
  }
  return kept
}

/** 全选框只看当前匹配项：全部已选为勾选，部分已选为半选，没有匹配项时不可用。 */
export function matchedCheckState(selected: string[], matched: string[]): { checked: boolean; indeterminate: boolean } {
  const hits = matched.map((key) => String(key || '')).filter(Boolean)
  if (!hits.length) return { checked: false, indeterminate: false }
  const picked = new Set(selected.map((key) => String(key || '')).filter(Boolean))
  let count = 0
  for (const key of hits) {
    if (picked.has(key)) count++
  }
  return {
    checked: count === hits.length,
    indeterminate: count > 0 && count < hits.length,
  }
}
