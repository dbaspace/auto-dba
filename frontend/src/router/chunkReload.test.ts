import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import {
  CHUNK_RELOAD_KEY,
  CHUNK_RELOAD_WINDOW_MS,
  claimChunkReload,
  clearChunkReloadStamp,
  isChunkLoadError,
  reloadForStaleChunkManual,
} from './chunkReload'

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

  it('clears stamp then reloads without wiping other storage', () => {
    const draftKey = 'auto-dba-query-draft-test'
    sessionStorage.setItem(CHUNK_RELOAD_KEY, '1700000000000')
    sessionStorage.setItem(draftKey, 'keep')
    localStorage.setItem('token', 'keep')
    const reload = vi.fn()
    vi.stubGlobal('window', { location: { reload } })
    reloadForStaleChunkManual()
    expect(sessionStorage.getItem(CHUNK_RELOAD_KEY)).toBeNull()
    expect(sessionStorage.getItem(draftKey)).toBe('keep')
    expect(localStorage.getItem('token')).toBe('keep')
    expect(reload).toHaveBeenCalledTimes(1)
  })
})
