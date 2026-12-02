// keywordIncludes 大小写不敏感的包含匹配。空关键字匹配任意文本。
export function keywordIncludes(text: string, keyword: string): boolean {
  const q = keyword.trim().toLowerCase()
  if (!q) return true
  return String(text || '').toLowerCase().includes(q)
}

// sourceSearchText 是数据源下拉用来匹配的文本：域名和实例名，不含其它展示字段。
export function sourceSearchText(source: { domain?: string; name?: string }): string {
  return `${source.domain || ''} ${source.name || ''}`.trim()
}

// sourceMatchesKeyword 关键字命中域名或实例名即可。
export function sourceMatchesKeyword(source: { domain?: string; name?: string }, keyword: string): boolean {
  if (!keyword.trim()) return true
  return keywordIncludes(source.domain || '', keyword) || keywordIncludes(source.name || '', keyword)
}

// domainMatchesKeyword 只匹配下拉里展示出来的域名。实例名不参与。
export function domainMatchesKeyword(source: { domain?: string }, keyword: string): boolean {
  if (!keyword.trim()) return true
  return keywordIncludes(source.domain || '', keyword)
}
