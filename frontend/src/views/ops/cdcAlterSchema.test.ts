import { describe, expect, it } from 'vitest'
import { alterColumnSelectable, buildBatchAlterSchemaPlan, mergeAlterDiffItems } from './cdc'

const col = (name: string, extra: Record<string, any> = {}) => ({ name, pg_type: 'int4', sr_type: 'INT', selected: true, ...extra })

describe('buildBatchAlterSchemaPlan', () => {
  const selected = [{ target_table: 'tbl_inout', columns_to_add: [col('a'), col('b')] }]
  const parents = [
    { id: 'p1', name: 'db_000', source_db: 'db_000', synced_tables: ['tbl_inout'] },
    { id: 'p2', name: 'db_001', source_db: 'db_001', synced_tables: ['tbl_inout'] },
    { id: 'p3', name: 'db_002', source_db: 'db_002', synced_tables: ['other'] },
  ]

  it('synced tables with missing columns are not skipped', () => {
    const rows = buildBatchAlterSchemaPlan({
      parents,
      tables: ['tbl_inout'],
      mappings: [{ target_table: 'tbl_inout', source_tables: ['tbl_inout'] }],
      selected,
      diffByParent: {
        p1: [{ target_table: 'tbl_inout', columns_to_add: [col('a'), col('b')] }],
        p2: [{ target_table: 'tbl_inout', columns_to_add: [] }],
      },
    })
    expect(rows[0].skipped).toBe(false)
    expect(rows[0].columns_to_add).toEqual(['tbl_inout.a', 'tbl_inout.b'])
    expect(rows[1].skipped).toBe(true)
    expect(rows[1].no_diff_tables).toEqual(['tbl_inout'])
    expect(rows[2].skipped).toBe(true)
    expect(rows[2].not_synced_tables).toEqual(['tbl_inout'])
    expect(rows[0].child_name).toBe('db_000_加列')
  })

  it('falls back to the selection when a parent has no diff result', () => {
    const rows = buildBatchAlterSchemaPlan({
      parents: [parents[0]],
      tables: ['tbl_inout'],
      mappings: [],
      selected,
      diffByParent: {},
    })
    expect(rows[0].alter_tables[0].columns.map((c) => c.name)).toEqual(['a', 'b'])
  })
})

describe('mergeAlterDiffItems', () => {
  it('unions columns and keeps the worst shard consistency', () => {
    const merged = mergeAlterDiffItems([
      [{ target_table: 't', columns_to_add: [col('a')] }],
      [{ target_table: 'T', columns_to_add: [col('a', { shard_present_count: 1, shard_total_count: 2, selected: false }), col('b')] }],
    ])
    expect(merged).toHaveLength(1)
    expect(merged[0].columns_to_add!.map((c: any) => c.name)).toEqual(['a', 'b'])
    expect(alterColumnSelectable(merged[0].columns_to_add![0])).toBe(false)
  })
})
