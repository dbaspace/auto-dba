import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import {
  CHUNK_RELOAD_KEY,
  CHUNK_RELOAD_WINDOW_MS,
  claimChunkReload,
  clearChunkReloadStamp,
  handleVitePreloadError,
  isChunkLoadError,
  reloadForStaleChunkManual,
  showStaleChunkDomFallback,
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

describe('handleVitePreloadError', () => {
  beforeEach(() => {
    vi.stubGlobal('sessionStorage', memoryStorage())
  })
  afterEach(() => {
    vi.unstubAllGlobals()
    vi.restoreAllMocks()
  })

  it('always preventDefault; shows DOM fallback when auto reload already used', () => {
    sessionStorage.setItem(CHUNK_RELOAD_KEY, String(Date.now()))
    const nodes: { id: string; html: string; click?: () => void }[] = []
    const body = {
      appendChild(node: { id: string }) {
        nodes.push(node as { id: string; html: string })
        return node
      },
    }
    vi.stubGlobal('document', {
      getElementById(id: string) {
        if (id === 'auto-dba-stale-chunk-fallback') return nodes.find((n) => n.id === id) || null
        if (id === 'auto-dba-stale-chunk-reload') {
          return {
            addEventListener(_ev: string, fn: () => void) {
              const host = nodes.find((n) => n.id === 'auto-dba-stale-chunk-fallback')
              if (host) host.click = fn
            },
          }
        }
        return null
      },
      createElement(_tag: string) {
        const el: { id: string; html: string; style: { cssText: string }; setAttribute: () => void; innerHTML: string } = {
          id: '',
          html: '',
          style: { cssText: '' },
          setAttribute() {},
          get innerHTML() {
            return this.html
          },
          set innerHTML(v: string) {
            this.html = v
          },
        }
        return el
      },
      body,
    })
    const preventDefault = vi.fn()
    handleVitePreloadError({ preventDefault } as unknown as Event)
    expect(preventDefault).toHaveBeenCalledTimes(1)
    expect(nodes.some((n) => n.id === 'auto-dba-stale-chunk-fallback')).toBe(true)
    expect(nodes[0]?.html).toContain('页面资源已更新')
  })

  it('showStaleChunkDomFallback is idempotent', () => {
    const appended: string[] = []
    const existing: { id: string } | null = null
    let created: { id: string } | null = null
    vi.stubGlobal('document', {
      getElementById(id: string) {
        if (id === 'auto-dba-stale-chunk-fallback') return existing || created
        return null
      },
      createElement() {
        created = { id: '' }
        return {
          id: '',
          style: { cssText: '' },
          setAttribute() {},
          set innerHTML(_v: string) {},
        }
      },
      body: {
        appendChild(node: { id: string }) {
          appended.push(node.id || 'auto-dba-stale-chunk-fallback')
          created = { id: 'auto-dba-stale-chunk-fallback' }
          node.id = 'auto-dba-stale-chunk-fallback'
          return node
        },
      },
    })
    showStaleChunkDomFallback()
    showStaleChunkDomFallback()
    expect(appended).toHaveLength(1)
  })
})
