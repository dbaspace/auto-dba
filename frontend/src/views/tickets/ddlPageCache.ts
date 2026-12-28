// Per mounted board, never persisted. Only a server-validated 304 can reuse a page.
export class DdlPageCache<T> {
  private pages = new Map<string, { etag: string; data: T; rows: number; until: number }>()

  get(key: string) {
    const entry = this.pages.get(key)
    if (entry && entry.until > Date.now()) return entry
    this.pages.delete(key)
  }

  put(key: string, etag: string, data: T, rows = 1) {
    this.pages.delete(key)
    // Keep the old upper bound of 12 pages of 20 rows, even for 200-row responses.
    const maxRows = 240
    if (!etag || rows > maxRows) return
    let total = rows
    for (const entry of this.pages.values()) total += entry.rows
    for (const [oldest, entry] of this.pages) {
      if (this.pages.size < 12 && total <= maxRows) break
      this.pages.delete(oldest)
      total -= entry.rows
    }
    this.pages.set(key, { etag, data, rows, until: Date.now() + 30_000 })
  }

  clear() {
    this.pages.clear()
  }
}
