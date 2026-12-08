// keywordIncludes 大小写不敏感的包含匹配。空关键字匹配任意文本。
export function keywordIncludes(text: string, keyword: string): boolean {
  const q = keyword.trim().toLowerCase()
  if (!q) return true
  return String(text || '').toLowerCase().includes(q)
}

// sourceSearchText 把域名和实例名拼在一起。只展示域名的下拉不要用它。
export function sourceSearchText(source: { domain?: string; name?: string }): string {
  return `${source.domain || ''} ${source.name || ''}`.trim()
}

// domainOptionSearch 是只展示域名的数据源下拉的匹配文本。实例名不写入这里。
export function domainOptionSearch(source: { domain?: string }): string {
  return String(source.domain || '').trim()
}

// domainSelectFilter 给 Ant Design Select 用，只按选项上的域名匹配。
export function domainSelectFilter(
  input: string,
  option?: { search?: unknown; label?: unknown; data?: { search?: unknown; label?: unknown } } | null,
): boolean {
  const raw = option?.search ?? option?.data?.search
  if (raw != null && String(raw) !== '') {
    return domainMatchesKeyword({ domain: String(raw) }, input)
  }
  const label = option?.label ?? option?.data?.label
  return domainMatchesKeyword({ domain: typeof label === 'string' ? label : '' }, input)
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
