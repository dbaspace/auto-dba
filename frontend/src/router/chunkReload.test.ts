import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import {
  CHUNK_RELOAD_KEY,
  CHUNK_RELOAD_WINDOW_MS,
  claimChunkReload,
  clearChunkReloadStamp,
  handleVitePreloadError,
  isChunkLoadError,
  reloadForStaleChunkManual,
  failedAsset,
  loadPageChunk,
  checkRestoredEntry,
  newerEntry,
  reloadOnceForStaleChunk,
  staleChunkReloadURL,
} from './chunkReload'
import { pageErrorKind } from './PageErrorBoundary'

function memoryStorage(): Storage {
  const map = new Map<string, string>()
  return {
    get length() {
      return map.size
    },
    clear() {
      map.clear()
    },
    getItem(key: string) {
      return map.has(key) ? map.get(key)! : null
    },
    key(index: number) {
      return [...map.keys()][index] ?? null
    },
    removeItem(key: string) {
      map.delete(key)
    },
    setItem(key: string, value: string) {
      map.set(key, String(value))
    },
  }
}

describe('isChunkLoadError', () => {
  it('matches stale dynamic import failures', () => {
    expect(isChunkLoadError(new TypeError('Failed to fetch dynamically imported module: https://keeplus.example/assets/AgentManage-0vxH10zP.js'))).toBe(true)
    expect(isChunkLoadError(new Error('error loading dynamically imported module'))).toBe(true)
    expect(isChunkLoadError('Importing a module script failed.')).toBe(true)
    expect(isChunkLoadError(new Error('ChunkLoadError: Loading chunk 3 failed'))).toBe(true)
  })

  it('ignores other failures', () => {
    expect(isChunkLoadError(new Error('网络错误'))).toBe(false)
    expect(isChunkLoadError(null)).toBe(false)
  })
})

describe('claimChunkReload', () => {
  it('allows one reload and blocks the next one inside the window', () => {
    const now = 1_700_000_000_000
    const stamp = claimChunkReload(null, now)
    expect(stamp).toBe(String(now))
    expect(claimChunkReload(stamp, now + CHUNK_RELOAD_WINDOW_MS - 1)).toBeNull()
    expect(claimChunkReload(stamp, now + CHUNK_RELOAD_WINDOW_MS)).toBe(String(now + CHUNK_RELOAD_WINDOW_MS))
  })
})

describe('clearChunkReloadStamp', () => {
  beforeEach(() => {
    vi.stubGlobal('sessionStorage', memoryStorage())
    vi.stubGlobal('localStorage', memoryStorage())
  })
  afterEach(() => {
    vi.unstubAllGlobals()
  })

  it('removes only the chunk reload key', () => {
    const draftKey = 'auto-dba-query-draft-test'
    sessionStorage.setItem(CHUNK_RELOAD_KEY, '1700000000000')
    sessionStorage.setItem(draftKey, '{"sql":"select 1"}')
    localStorage.setItem('token', 'keep-me')
    localStorage.setItem('user', '{"id":"u1"}')
    clearChunkReloadStamp()
    expect(sessionStorage.getItem(CHUNK_RELOAD_KEY)).toBeNull()
    expect(sessionStorage.getItem(draftKey)).toBe('{"sql":"select 1"}')
    expect(localStorage.getItem('token')).toBe('keep-me')
    expect(localStorage.getItem('user')).toBe('{"id":"u1"}')
  })

  it('allows claim again after clear inside the window', () => {
    const now = 1_700_000_000_000
    const stamp = claimChunkReload(null, now)
    expect(claimChunkReload(stamp, now + 100)).toBeNull()
    sessionStorage.setItem(CHUNK_RELOAD_KEY, stamp!)
    clearChunkReloadStamp()
    expect(claimChunkReload(sessionStorage.getItem(CHUNK_RELOAD_KEY), now + 200)).toBe(String(now + 200))
  })
})

describe('reloadForStaleChunkManual', () => {
  beforeEach(() => {
    vi.stubGlobal('sessionStorage', memoryStorage())
    vi.stubGlobal('localStorage', memoryStorage())
  })
  afterEach(() => {
    vi.unstubAllGlobals()
  })

  it('clears stamp then opens the same hash without wiping other storage', () => {
    const draftKey = 'auto-dba-query-draft-test'
    sessionStorage.setItem(CHUNK_RELOAD_KEY, '1700000000000')
    sessionStorage.setItem(draftKey, 'keep')
    localStorage.setItem('token', 'keep')
    const replace = vi.fn()
    vi.stubGlobal('window', {
      location: {
        origin: 'https://keeplus.test.restosuite.cn',
        pathname: '/',
        hash: '#/ops/dml',
        replace,
      },
    })
    reloadForStaleChunkManual()
    expect(sessionStorage.getItem(CHUNK_RELOAD_KEY)).toBeNull()
    expect(sessionStorage.getItem(draftKey)).toBe('keep')
    expect(localStorage.getItem('token')).toBe('keep')
    expect(replace).toHaveBeenCalledTimes(1)
    const url = String(replace.mock.calls[0][0])
    expect(url.startsWith('https://keeplus.test.restosuite.cn/?_=')).toBe(true)
    expect(url.endsWith('#/ops/dml')).toBe(true)
  })
})

describe('staleChunkReloadURL', () => {
  it('keeps the hash route and adds a cache-bust query', () => {
    expect(
      staleChunkReloadURL(
        { origin: 'https://keeplus.test.restosuite.cn', pathname: '/', hash: '#/ops/dml' },
        1730000000000,
      ),
    ).toBe('https://keeplus.test.restosuite.cn/?_=1730000000000#/ops/dml')
  })
})

describe('pageErrorKind', () => {
  it('maps chunk load failures to chunk fallback', () => {
    expect(pageErrorKind(new TypeError('Failed to fetch dynamically imported module'))).toBe('chunk')
    expect(pageErrorKind(new Error('网络错误'))).toBe('generic')
  })
})

describe('分包加载与版本检查', () => {
  const current = '/assets/index-old.js'
  const asset = '/assets/DdlOrder-old.js'
  const error = new TypeError('Failed to fetch dynamically imported module: https://app.test' + asset)
  const request = vi.fn()
  const replace = vi.fn()
  const dispatchEvent = vi.fn()
  beforeEach(() => {
    vi.stubEnv('DEV', false)
    vi.stubGlobal('sessionStorage', memoryStorage())
    vi.stubGlobal('navigator', { onLine: true })
    vi.stubGlobal('window', {
      location: { origin: 'https://app.test', pathname: '/', hash: '#/ops/ddl?secret=1', replace },
      dispatchEvent: dispatchEvent.mockReturnValue(true),
    })
    vi.stubGlobal('document', { querySelector: () => ({ getAttribute: () => current }) })
    vi.stubGlobal('fetch', request)
  })
  afterEach(() => {
    vi.unstubAllGlobals()
    vi.unstubAllEnvs()
    vi.restoreAllMocks()
    vi.resetAllMocks()
  })

  function updated() {
    request.mockResolvedValueOnce({ status: 404 })
      .mockResolvedValueOnce(new Response('<script type="module" src="/assets/index-next.js"></script>'))
      .mockResolvedValueOnce(new Response('', { headers: { 'content-type': 'application/javascript' } }))
  }

  it('keeps execution errors visible to the tab boundary without leaking route parameters', async () => {
    const log = vi.spyOn(console, 'error').mockImplementation(() => {})
    const payload = new ReferenceError('missing variable')
    const event = Object.assign(new Event('vite:preloadError', { cancelable: true }), { payload })
    handleVitePreloadError(event)
    expect(event.defaultPrevented).toBe(false)
    expect(log).toHaveBeenCalledWith(expect.any(String), expect.objectContaining({
      error: 'missing variable', route: '#/ops/ddl', entry: current,
    }))
    expect(await reloadOnceForStaleChunk(payload)).toBe(false)
    expect(request).not.toHaveBeenCalled()
  })

  it('recognizes Vite CSS and JS failures, excluding external addresses', () => {
    expect(failedAsset(error)).toBe(asset)
    const css = new Error('Unable to preload CSS for /assets/foo-bar.css?v=123')
    expect(pageErrorKind(css)).toBe('chunk')
    expect(failedAsset(css)).toBe('/assets/foo-bar.css')
    expect(failedAsset('https://other.test/assets/foo.js')).toBe('')
  })

  it('does not reload on offline, temporary or same-version errors', async () => {
    vi.stubGlobal('navigator', { onLine: false })
    expect(await newerEntry(asset, current)).toBe('')
    expect(request).not.toHaveBeenCalled()
    vi.stubGlobal('navigator', { onLine: true })
    request.mockRejectedValueOnce(new Error('network')).mockResolvedValueOnce({ status: 502 })
      .mockResolvedValueOnce({ status: 410 }).mockResolvedValueOnce(new Response('<script src="/assets/index-old.js">'))
    for (let i = 0; i < 3; i++) expect(await reloadOnceForStaleChunk(error)).toBe(false)
    expect(replace).not.toHaveBeenCalled()
  })

  it('recovers a missing chunk served as SPA HTML only with a different verified entry', async () => {
    const html = () => new Response('<html>', { headers: { 'content-type': 'text/html; charset=utf-8' } })
    request.mockResolvedValueOnce(html()).mockResolvedValueOnce(new Response('<script src="/assets/index-old.js">'))
    expect(await reloadOnceForStaleChunk(error)).toBe(false)
    request.mockResolvedValueOnce(html()).mockResolvedValueOnce(new Response('<script src="/assets/index-next.js">'))
      .mockResolvedValueOnce(new Response('', { headers: { 'content-type': 'application/javascript' } }))
    expect(await reloadOnceForStaleChunk(error)).toBe(true)
    expect(replace).toHaveBeenCalledTimes(1)
  })

  it('restores cached documents only when a new executable entry is available', async () => {
    request.mockResolvedValueOnce(new Response('<script src="/assets/index-old.js">'))
    expect(await checkRestoredEntry()).toBe(false)
    request.mockResolvedValueOnce(new Response('<script src="/assets/index-next.js">'))
      .mockResolvedValueOnce(new Response('', { headers: { 'content-type': 'application/javascript' } }))
    expect(await checkRestoredEntry()).toBe(true)
    expect(replace).toHaveBeenCalledTimes(1)
  })

  it.each(['CommonQuery-BEuzjLCs', 'Databases-B5HHF-9d', 'ResourceList-1234abcd', 'DdlOrder-abcdefgh'])(
    'retries only the matching page chunk %s once', async file => {
      const name = file.slice(0, -9)
      vi.useFakeTimers()
      try {
        const failure = new TypeError('Failed to fetch dynamically imported module: https://app.test/assets/' + file + '.js')
        const load = vi.fn().mockRejectedValue(failure)
        const retry = vi.fn().mockResolvedValueOnce('loaded').mockRejectedValue(failure)
        const result = loadPageChunk(name, load, retry)
        await vi.advanceTimersByTimeAsync(500)
        expect(await result).toBe('loaded')
        expect(retry).toHaveBeenCalledWith(expect.stringContaining('/assets/' + file + '.js?retry='))
        const rejected = expect(loadPageChunk(name, load, retry)).rejects.toBe(failure)
        await vi.advanceTimersByTimeAsync(500)
        await rejected
        expect(retry).toHaveBeenCalledTimes(2)
        expect(replace).not.toHaveBeenCalled()
      } finally {
        vi.useRealTimers()
      }
    },
  )

  it('restores a failed stylesheet before running the original module factory', async () => {
    const link = { href: '', onload: () => {} }
    vi.stubGlobal('document', { createElement: () => link, head: { appendChild: () => link.onload() } })
    const load = vi.fn().mockRejectedValueOnce(new Error('Unable to preload CSS for /assets/Tab-12345678.css'))
      .mockResolvedValueOnce('styled')
    const retry = vi.fn()
    expect(await loadPageChunk('Tab', load, retry)).toBe('styled')
    expect(link.href).toMatch(/^\/assets\/Tab-12345678.css\?retry=/)
    expect(retry).not.toHaveBeenCalled()
  })

  it('never substitutes a dependency, external script or execution error for the query page', async () => {
    const retry = vi.fn()
    for (const err of [error, new ReferenceError('missing variable'),
      new TypeError('Failed to fetch dynamically imported module: https://other.test/assets/CommonQuery-BEuzjLCs.js')]) {
      await expect(loadPageChunk('CommonQuery', () => Promise.reject(err), retry)).rejects.toBe(err)
    }
    expect(retry).not.toHaveBeenCalled()
  })

  it('blocks HTML returned instead of the new entry', async () => {
    request.mockResolvedValueOnce({ status: 404 })
      .mockResolvedValueOnce(new Response('<script src="/assets/index-next.js">'))
      .mockResolvedValueOnce(new Response('<html>', { headers: { 'content-type': 'text/html' } }))
    expect(await reloadOnceForStaleChunk(error)).toBe(false)
  })

  it('allows pending draft storage to veto a reload', async () => {
    updated()
    dispatchEvent.mockReturnValueOnce(false)
    expect(await reloadOnceForStaleChunk(error)).toBe(false)
    expect(replace).not.toHaveBeenCalled()
  })

  it('refreshes once per confirmed target even after a slow reload', async () => {
    updated()
    expect(await reloadOnceForStaleChunk(error)).toBe(true)
    sessionStorage.setItem(CHUNK_RELOAD_KEY, String(Date.now() - 60000))
    updated()
    expect(await reloadOnceForStaleChunk(error)).toBe(false)
    expect(replace).toHaveBeenCalledTimes(1)
  })
})
