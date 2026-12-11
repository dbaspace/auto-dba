/** 发版后旧入口仍在，懒加载会去要已经不存在的分包。只刷新一次。 */
export const CHUNK_RELOAD_KEY = 'auto-dba-chunk-reload'
export const CHUNK_RELOAD_WINDOW_MS = 10_000

export function isChunkLoadError(err: unknown): boolean {
  const msg = err instanceof Error ? `${err.name} ${err.message}` : String(err ?? '')
  return /Failed to fetch dynamically imported module|error loading dynamically imported module|Importing a module script failed|ChunkLoadError/i.test(msg)
}

/** 窗口内已刷新过则返回 null，否则返回要写入的时间戳。 */
export function claimChunkReload(previous: string | null, now: number): string | null {
  if (previous && now - Number(previous) < CHUNK_RELOAD_WINDOW_MS) return null
  return String(now)
}

/** 带一次性查询参数打开同一哈希路由，绕过被缓存的 index.html。 */
export function staleChunkReloadURL(
  loc: { origin: string; pathname: string; hash: string },
  now: number,
): string {
  const path = loc.pathname || '/'
  const hash = loc.hash || ''
  return `${loc.origin}${path}?_=${now}${hash}`
}

function openStaleChunkDocument(): void {
  window.location.replace(staleChunkReloadURL(window.location, Date.now()))
}

export function reloadOnceForStaleChunk(): boolean {
  if (import.meta.env.DEV) return false
  let stamp: string | null
  try {
    stamp = claimChunkReload(sessionStorage.getItem(CHUNK_RELOAD_KEY), Date.now())
    if (!stamp) return false
    sessionStorage.setItem(CHUNK_RELOAD_KEY, stamp)
  } catch {
    return false
  }
  openStaleChunkDocument()
  return true
}

/** 只删自动刷新标记，不动查询窗草稿、Tab、登录态等其它键。 */
export function clearChunkReloadStamp(): void {
  try {
    sessionStorage.removeItem(CHUNK_RELOAD_KEY)
  } catch {
    /* ignore */
  }
}

/** 用户点「刷新页面」：清标记后带时间戳打开同一路由，避免 10 秒窗口内卡住。 */
export function reloadForStaleChunkManual(): void {
  clearChunkReloadStamp()
  openStaleChunkDocument()
}

const STALE_CHUNK_DOM_ID = 'auto-dba-stale-chunk-fallback'

/** 壳层未挂载或 vite preload 失败且已自动刷新过时，用原生 DOM 兜底，避免白屏。 */
export function showStaleChunkDomFallback(): void {
  if (typeof document === 'undefined') return
  if (document.getElementById(STALE_CHUNK_DOM_ID)) return
  const root = document.createElement('div')
  root.id = STALE_CHUNK_DOM_ID
  root.setAttribute('role', 'alert')
  root.style.cssText =
    'position:fixed;inset:0;z-index:99999;display:grid;place-items:center;padding:24px;background:#fff;font-family:system-ui,sans-serif;color:#1f2937'
  root.innerHTML = `
    <div style="max-width:420px;text-align:center">
      <div style="font-size:20px;font-weight:600;margin-bottom:8px">页面资源已更新</div>
      <div style="font-size:14px;color:#667085;margin-bottom:20px;line-height:1.5">请刷新后再打开。不会清理查询窗口、已打开的页签和登录状态。</div>
      <button type="button" id="auto-dba-stale-chunk-reload" style="appearance:none;border:0;border-radius:6px;background:#1677ff;color:#fff;padding:8px 20px;font-size:14px;cursor:pointer">刷新页面</button>
    </div>
  `
  document.body.appendChild(root)
  document.getElementById('auto-dba-stale-chunk-reload')?.addEventListener('click', () => {
    reloadForStaleChunkManual()
  })
}

/** vite:preloadError：始终 preventDefault；能自动刷新则刷新，否则出 DOM 兜底。 */
export function handleVitePreloadError(event: Event): void {
  event.preventDefault()
  if (reloadOnceForStaleChunk()) return
  showStaleChunkDomFallback()
}
