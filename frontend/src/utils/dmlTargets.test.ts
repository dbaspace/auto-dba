import { describe, expect, it } from 'vitest'
import { approverPairs, collapseDbNames, commonDatabaseNames } from './dmlTargets'
import { unionApproverNames } from './ticketEnv'

describe('dml targets', () => {
  const records = [
    { instance_id: 'a', db_name: 'db_order' },
    { instance_id: 'a', db_name: 'db_only_a' },
    { instance_id: 'b', db_name: 'db_order' },
    { instance_id: 'b', db_name: 'db_only_b' },
  ]

  it('keeps every database of one source', () => {
    expect(commonDatabaseNames(records, ['a'])).toEqual(['db_order', 'db_only_a'])
  })

  it('lists only databases present on every source', () => {
    expect(commonDatabaseNames(records, ['a', 'b'])).toEqual(['db_order'])
  })

  it('collapses to one database when a second source is added', () => {
    expect(collapseDbNames(2, ['db_order', 'db_only_a'], ['db_order'])).toEqual(['db_order'])
    expect(collapseDbNames(2, ['db_only_a'], ['db_order'])).toEqual([])
    expect(collapseDbNames(1, ['db_order', 'db_only_a'], ['db_order', 'db_only_a'])).toEqual([
      'db_order',
      'db_only_a',
    ])
  })

  it('unions approvers across sources or databases', () => {
    const multiSource = approverPairs(
      [
        { instance_id: 'a', domain: 'pg.a' },
        { instance_id: 'b', domain: 'pg.b' },
      ],
      ['db_order'],
    )
    expect(multiSource).toEqual([
      { instance_id: 'a', db_name: 'db_order' },
      { instance_id: 'b', db_name: 'db_order' },
    ])
    const multiDb = approverPairs([{ instance_id: 'a', domain: 'pg.a' }], ['db1', 'db2'])
    expect(multiDb.map((p) => p.db_name)).toEqual(['db1', 'db2'])
    expect(unionApproverNames([['wanlexiang'], ['other']])).toEqual(['wanlexiang', 'other'])
  })
})
