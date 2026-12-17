// Per mounted board, never persisted. Only a server-validated 304 can reuse a page.
export class DdlPageCache<T> {
  private pages = new Map<string, { etag: string; data: T; until: number }>()

  get(key: string) {
    const entry = this.pages.get(key)
    if (entry && entry.until > Date.now()) return entry
    this.pages.delete(key)
  }

  put(key: string, etag: string, data: T) {
    this.pages.delete(key)
    if (!etag) return
    if (this.pages.size >= 12) this.pages.delete(this.pages.keys().next().value!)
    this.pages.set(key, { etag, data, until: Date.now() + 30_000 })
  }

  clear() {
    this.pages.clear()
  }
}
