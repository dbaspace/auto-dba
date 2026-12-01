import { describe, expect, it } from 'vitest'
import {
  approverPairs,
  collapseDbNames,
  commonDatabaseNames,
  commonDatabaseOptions,
  dmlDetailDatabaseText,
  dmlSelectionProblem,
} from './dmlTargets'
import { unionApproverNames } from './ticketEnv'

describe('dml targets', () => {
  const records = [
    { instance_id: 'a', db_name: 'db_order', domains: ['pg.a'] },
    { instance_id: 'a', db_name: 'db_only_a', domains: ['pg.a'] },
    { instance_id: 'b', db_name: 'db_order', domains: ['pg.b'] },
    { instance_id: 'b', db_name: 'db_only_b', domains: ['pg.b'] },
    { instance_id: 'a', db_name: 'db_unbound' },
    { instance_id: 'b', db_name: 'db_unbound' },
  ]
  const sources = [
    { instance_id: 'a', domain: 'pg.a' },
    { instance_id: 'b', domain: 'pg.b' },
  ]

  it('keeps every database of one source, including ones without a domain', () => {
    expect(commonDatabaseNames(records, [{ instance_id: 'a', domain: 'pg.a' }])).toEqual([
      'db_order',
      'db_only_a',
      'db_unbound',
    ])
  })

  it('lists the union of databases registered on the selected addresses', () => {
    expect(commonDatabaseNames(records, sources)).toEqual(['db_only_a', 'db_only_b', 'db_order'])
    const options = commonDatabaseOptions(records, sources)
    expect(options.find((item) => item.value === 'db_order')?.label).toBe('db_order')
    expect(options.find((item) => item.value === 'db_only_a')?.label).toBe('db_only_a @ pg.a')
    expect(options.map((item) => item.value)).not.toContain('db_unbound')
  })

  it('unions two domains on the same instance by their registered bindings', () => {
    const sameInstance = [
      { instance_id: 'a', db_name: 'db_both', domains: ['pg.sea', 'pg.bj'] },
      { instance_id: 'a', db_name: 'db_sea', domains: ['pg.sea'] },
      { instance_id: 'a', db_name: 'db_tag', tags: ['domain=pg.sea', 'domain=pg.bj'] },
      { instance_id: 'a', db_name: 'db_unbound' },
    ]
    expect(
      commonDatabaseNames(sameInstance, [
        { instance_id: 'a', domain: 'pg.sea' },
        { instance_id: 'a', domain: 'pg.bj' },
      ]),
    ).toEqual(['db_both', 'db_sea', 'db_tag'])
  })

  it('keeps selected databases that remain in the intersection, in selection order', () => {
    expect(collapseDbNames(2, ['db_only_a', 'db_order', 'db_gone'], ['db_order', 'db_only_a'])).toEqual([
      'db_only_a',
      'db_order',
    ])
    expect(collapseDbNames(2, ['db_only_a'], ['db_order'])).toEqual([])
    expect(collapseDbNames(1, ['db_order', 'db_only_a'], ['db_order', 'db_only_a'])).toEqual([
      'db_order',
      'db_only_a',
    ])
  })

  it('covers approvers only for addresses that registered the database', () => {
    const multiSource = approverPairs(records, sources, ['db_order'])
    expect(multiSource).toEqual([
      { instance_id: 'a', db_name: 'db_order' },
      { instance_id: 'b', db_name: 'db_order' },
    ])
    const partial = approverPairs(records, sources, ['db_only_a', 'db_only_b'])
    expect(partial).toEqual([
      { instance_id: 'a', db_name: 'db_only_a' },
      { instance_id: 'b', db_name: 'db_only_b' },
    ])
    const multiDb = approverPairs(records, [{ instance_id: 'a', domain: 'pg.a' }], ['db1', 'db2'])
    expect(multiDb.map((p) => p.db_name)).toEqual(['db1', 'db2'])
    expect(unionApproverNames([['wanlexiang'], ['other']])).toEqual(['wanlexiang', 'other'])
  })

  it('rejects a database registered nowhere and an address with nothing selected', () => {
    expect(dmlSelectionProblem(records, sources, ['db_only_a'])).toBe('pg.b 没有选中任何已登记的库')
    expect(dmlSelectionProblem(records, sources, ['db_missing'])).toBe('库 db_missing 没有登记在所选数据源上')
    expect(dmlSelectionProblem(records, sources, ['db_only_a', 'db_only_b'])).toBe('')
    expect(dmlSelectionProblem(records, [{ instance_id: 'a', domain: 'pg.a' }], ['db_unbound'])).toBe('')
  })

  it('groups saved targets by address and keeps the old flat list otherwise', () => {
    expect(
      dmlDetailDatabaseText(
        [
          { instance_id: 'a', domain: 'pg.bill01', db_name: 'db_0' },
          { instance_id: 'a', domain: 'pg.bill01', db_name: 'db_1' },
          { instance_id: 'b', domain: 'pg.bill02', db_name: 'db_9' },
        ],
        ['db_0', 'db_1', 'db_9'],
      ),
    ).toBe('pg.bill01：db_0、db_1；pg.bill02：db_9')
    expect(dmlDetailDatabaseText([], ['db_0', 'db_1'])).toBe('db_0、db_1')
    expect(
      dmlDetailDatabaseText(
        [
          { instance_id: 'a', domain: 'pg.a', db_name: 'db_0' },
          { instance_id: 'a', domain: 'pg.a', db_name: 'db_1' },
        ],
        [],
      ),
    ).toBe('db_0、db_1')
  })
})
