/** 发版后旧入口仍在，懒加载会去要已经不存在的分包。只刷新一次。 */
export const CHUNK_RELOAD_KEY = 'auto-dba-chunk-reload'
export const CHUNK_RELOAD_WINDOW_MS = 10_000

export function isChunkLoadError(err: unknown): boolean {
  const msg = err instanceof Error ? `${err.name} ${err.message}` : String(err ?? '')
  return /Failed to fetch dynamically imported module|error loading dynamically imported module|Importing a module script failed|Unable to preload CSS for|ChunkLoadError/i.test(msg)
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

function entryPath(): string {
  return document.querySelector<HTMLScriptElement>('script[type="module"][src^="/assets/index-"]')?.getAttribute('src') || ''
}

// 只探测本应用的静态文件，日志不携带路由参数和资源查询串。
export function failedAsset(error: unknown): string {
  const message = error instanceof Error ? error.message : String(error ?? '')
  const address = message.match(/(?:https?:\/\/[^\s/]+)?\/assets\/[\w.-]+\.(?:js|css)\b/i)?.[0]
  if (!address) return ''
  try {
    const url = new URL(address, window.location.origin)
    return url.origin === window.location.origin ? url.pathname : ''
  } catch {
    return ''
  }
}

export function handleVitePreloadError(event: Event): void {
  // 不调用 preventDefault，让 Vite 将原始异常传给 lazy 和当前页签的错误边界。
  const error = (event as Event & { payload?: unknown }).payload
  console.error('[KeePlus] 页面模块加载失败', {
    entry: entryPath(), asset: failedAsset(error), route: window.location.hash.split('?')[0],
    error: errorSummary(error),
  })
}

export function errorSummary(error: unknown): string {
  return String(error instanceof Error ? error.message : error ?? '')
    .replace(/[?#][^\s]*/g, '').slice(0, 300)
}

// 所有路由共用一次局部重试。静态依赖或模块执行失败不能替代页面组件。
export async function loadPageChunk<T>(
  name: string,
  load: () => Promise<T>,
  retry: (url: string) => Promise<T>,
): Promise<T> {
  try {
    return await load()
  } catch (error) {
    if (import.meta.env.DEV || !isChunkLoadError(error) || navigator.onLine === false) throw error
    const asset = failedAsset(error)
    if (/^\/assets\/[\w.-]+-[\w-]{8}\.css$/.test(asset)) {
      // Vite 会记住预加载过的样式。先补齐失败的 CSS，再让原工厂加载组件。
      await retryStyle(asset, error)
      return load()
    }
    const match = asset.match(/^\/assets\/([\w.-]+)-[\w-]{8}\.js$/)
    if (!match || match[1] !== name) throw error
    await new Promise(resolve => setTimeout(resolve, 500))
    // 新 URL 避开浏览器记录的失败模块，仍然使用原版本的同源文件。
    return retry(asset + '?retry=' + Date.now())
  }
}

function retryStyle(asset: string, error: unknown): Promise<void> {
  return new Promise((resolve, reject) => {
    const link = document.createElement('link')
    const fail = () => {
      clearTimeout(timer)
      link.remove()
      reject(error)
    }
    const timer = setTimeout(fail, 5000)
    link.rel = 'stylesheet'
    link.href = asset + '?retry=' + Date.now()
    link.onload = () => {
      clearTimeout(timer)
      resolve()
    }
    link.onerror = fail
    document.head.appendChild(link)
  })
}

export async function newerEntry(asset: string, current: string): Promise<string> {
  if (!asset || !current || navigator.onLine === false) return ''
  const controller = new AbortController()
  const timer = setTimeout(() => controller.abort(), 4000)
  const options = { cache: 'no-store', redirect: 'error', signal: controller.signal } as const
  try {
    const result = await fetch(asset, { ...options, method: 'HEAD' })
    // 部分网关会把缺失的 JS/CSS 回退到 SPA 首页，状态码仍然是 200。
    const htmlFallback = result.status === 200 && /^text\/html\b/i.test(result.headers.get('content-type') || '')
    if (!htmlFallback && result.status !== 404 && result.status !== 410) return ''
    return await verifiedEntry(current, options)
  } catch {
    return ''
  } finally {
    clearTimeout(timer)
  }
}

async function verifiedEntry(current: string, options: RequestInit): Promise<string> {
  const index = await fetch('/?_=' + Date.now(), options)
  if (!index.ok) return ''
  const next = (await index.text()).match(/<script\b[^>]*\bsrc=["'](\/assets\/index-[\w-]+\.js)["']/i)?.[1]
  if (!next || next === current) return ''
  const script = await fetch(next, { ...options, method: 'HEAD' })
  return script.ok && /javascript/i.test(script.headers.get('content-type') || '') ? next : ''
}

// 仅在浏览器刷新、恢复旧文档时主动检查，正常切换工作区不强制重载。
export async function checkRestoredEntry(): Promise<boolean> {
  const current = entryPath()
  if (import.meta.env.DEV || !current || navigator.onLine === false) return false
  const route = window.location.href
  const controller = new AbortController()
  const timer = setTimeout(() => controller.abort(), 4000)
  try {
    const target = await verifiedEntry(current, { cache: 'no-store', redirect: 'error', signal: controller.signal })
    return reloadVerifiedEntry(target, route)
  } catch {
    return false
  } finally {
    clearTimeout(timer)
  }
}

export async function reloadOnceForStaleChunk(error: unknown): Promise<boolean> {
  if (import.meta.env.DEV || !isChunkLoadError(error)) return false
  const route = window.location.href
  const target = await newerEntry(failedAsset(error), entryPath())
  return reloadVerifiedEntry(target, route)
}

function reloadVerifiedEntry(target: string, route: string): boolean {
  if (!target || window.location.href !== route) return false
  try {
    const stamp = claimChunkReload(sessionStorage.getItem(CHUNK_RELOAD_KEY), Date.now())
    if (!stamp || sessionStorage.getItem(TARGET_KEY) === target) return false
    if (!window.dispatchEvent(new Event('keeplus:before-chunk-reload', { cancelable: true }))) return false
    sessionStorage.setItem(TARGET_KEY, target)
    sessionStorage.setItem(CHUNK_RELOAD_KEY, stamp)
  } catch {
    return false
  }
  openStaleChunkDocument()
  return true
}

const TARGET_KEY = CHUNK_RELOAD_KEY + '-target'

/** 只删自动刷新标记，不动查询窗草稿、Tab、登录态等其它键。 */
export function clearChunkReloadStamp(): void {
  try {
    sessionStorage.removeItem(CHUNK_RELOAD_KEY)
    sessionStorage.removeItem(TARGET_KEY)
  } catch {
    /* ignore */
  }
}

/** 用户点「刷新页面」：清标记后带时间戳打开同一路由，避免 10 秒窗口内卡住。 */
export function reloadForStaleChunkManual(): void {
  clearChunkReloadStamp()
  openStaleChunkDocument()
}
