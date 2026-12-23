import { afterEach, describe, expect, it, vi } from 'vitest'
import api from '../../api/request'
import { clearQueryTreeCache, refreshQueryCatalog } from './queryTreeCache'

vi.mock('../../api/request', () => ({ default: { get: vi.fn() } }))
const get = vi.mocked(api.get)
const reply = (user: string, tenant: string, names: string[]) => ({
  data: { data: {
    user_id: user, tenant_id: tenant,
    instances: [{ id: 'pg', idc: 'sea', db_type: 'postgres' }],
    databases: names.map(name => ({ id: name, db_name: name, instance_id: 'pg' })),
  } },
})

afterEach(() => {
  clearQueryTreeCache()
  get.mockReset()
})

describe('query catalog identity', () => {
  it('shares only concurrent requests for the same user and tenant', async () => {
    get.mockResolvedValueOnce(reply('alice', 'member', ['db_member', 'db_marketing']))
      .mockResolvedValueOnce(reply('lixin', 'sc', ['db_sc_platform']))
      .mockResolvedValueOnce(reply('alice', 'sc', []))
    const member = refreshQueryCatalog('alice', 'member')
    expect(refreshQueryCatalog('alice', 'member')).toBe(member)
    const sc = refreshQueryCatalog('lixin', 'sc')
    const other = refreshQueryCatalog('alice', 'sc')
    expect((await member)?.databases.map(d => d.id)).toEqual(['db_member', 'db_marketing'])
    expect((await sc)?.databases.map(d => d.id)).toEqual(['db_sc_platform'])
    expect((await other)?.databases).toEqual([])
    expect(get).toHaveBeenCalledTimes(3)
  })

  it('does not trust a previous success after revocation or failure', async () => {
    get.mockResolvedValueOnce(reply('lixin', 'sc', ['db_bill_1']))
      .mockResolvedValueOnce(reply('lixin', 'sc', []))
      .mockRejectedValueOnce(new Error('offline'))
    expect((await refreshQueryCatalog('lixin', 'sc'))?.databases).toHaveLength(1)
    expect((await refreshQueryCatalog('lixin', 'sc'))?.databases).toEqual([])
    expect(await refreshQueryCatalog('lixin', 'sc')).toBeNull()
  })

  it('rejects mismatched and abandoned responses', async () => {
    get.mockResolvedValueOnce(reply('admin', 'sc', ['db_bill_1']))
      .mockResolvedValueOnce(reply('lixin', 'bill', ['db_bill_1']))
      .mockResolvedValueOnce(reply('lixin', 'sc', ['db_sc_platform']))
    expect(await refreshQueryCatalog('lixin', 'sc')).toBeNull()
    expect(await refreshQueryCatalog('lixin', 'sc')).toBeNull()
    const pending = refreshQueryCatalog('lixin', 'sc')
    clearQueryTreeCache()
    expect(await pending).toBeNull()
  })
})
