import { describe, expect, it } from 'vitest'
import { groupShardTables, groupShardTablesWithParents } from './cdc'

const parentMaps = [
  { source_tables: ['tbl_order_save_fail_0', 'tbl_order_save_fail_1'], target_table: 'tbl_order_save_fail', is_shard_group: true, shard_pattern: 'tbl_order_save_fail_*' },
  { source_tables: ['tbl_plain'], target_table: 'tbl_plain' },
]

describe('groupShardTablesWithParents', () => {
  it('single new shard joins parent group', () => {
    const r = groupShardTablesWithParents(['tbl_order_save_fail_23', 'tbl_misc'], parentMaps)
    expect(r.singles).toEqual(['tbl_misc'])
    expect(r.groups).toHaveLength(1)
    expect(r.groups[0]).toMatchObject({
      targetTable: 'tbl_order_save_fail',
      pattern: 'tbl_order_save_fail_*',
      members: ['tbl_order_save_fail_23'],
      joinParent: true,
    })
  })

  it('marks existing group with same target', () => {
    const r = groupShardTablesWithParents(['tbl_order_save_fail_3', 'tbl_order_save_fail_4'], parentMaps)
    expect(r.groups).toHaveLength(1)
    expect(r.groups[0].joinParent).toBe(true)
    expect(r.groups[0].members).toEqual(['tbl_order_save_fail_3', 'tbl_order_save_fail_4'])
  })

  it('no parent shard groups behaves like groupShardTables', () => {
    const names = ['a_1', 'a_2', 'b_1', 'c']
    expect(groupShardTablesWithParents(names, [{ source_tables: ['x'], target_table: 'x' }])).toEqual(groupShardTables(names))
  })
})
