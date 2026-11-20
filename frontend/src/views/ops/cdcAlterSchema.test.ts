import { describe, expect, it } from 'vitest'
import { alterColumnSelectable, alterSubmitColumn, buildBatchAlterSchemaPlan, groupBatchAlterSchemaPlan, mergeAlterDiffItems, normSql } from './cdc'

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

describe('groupBatchAlterSchemaPlan', () => {
  const shard = (id: string, db: string, target = 'sr1', tdb = 'db_supply') => ({
    id,
    name: db,
    source_db: db,
    target_instance_id: target,
    target_db: tdb,
    synced_tables: ['tbl_inout'],
  })
  const build = (parents: any[]) =>
    buildBatchAlterSchemaPlan({
      parents,
      tables: ['tbl_inout'],
      mappings: [{ target_table: 'tbl_inout', source_tables: ['tbl_inout'] }],
      selected: [{ target_table: 'tbl_inout', columns_to_add: [col('a')] }],
      diffByParent: {},
    })

  it('merges shard parents sharing one SR target into a single group', () => {
    const groups = groupBatchAlterSchemaPlan(build([shard('p1', 'inv_1'), shard('p0', 'inv_0')]))
    expect(groups).toHaveLength(1)
    expect(groups[0].primary_parent_id).toBe('p1')
    expect(groups[0].parent_ids).toEqual(['p1', 'p0'])
    expect(groups[0].alter_tables).toHaveLength(1)
    expect(groups[0].alter_tables[0].columns.map((c) => c.name)).toEqual(['a'])
  })

  it('keeps parents with different targets or missing target info apart', () => {
    expect(groupBatchAlterSchemaPlan(build([shard('p1', 'a'), shard('p2', 'b', 'sr2')]))).toHaveLength(2)
    expect(groupBatchAlterSchemaPlan(build([shard('p1', 'a', ''), shard('p2', 'b', '')]))).toHaveLength(2)
  })
})

describe('normSql', () => {
  it('ignores line ending and surrounding whitespace differences', () => {
    expect(normSql('A;\r\nB;\n')).toBe(normSql('A;\nB;'))
    expect(normSql('A;')).not.toBe(normSql('B;'))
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

describe('alter column definition', () => {
  it('submit keeps source constraint, default and comment', () => {
    expect(
      alterSubmitColumn(col('doc_no', { pg_type_full: 'varchar(100)', not_null: true, pg_default: "''::character varying", comment: '单号', note: 'x' })),
    ).toEqual({
      name: 'doc_no',
      pg_type: 'int4',
      sr_type: 'INT',
      selected: true,
      pg_type_full: 'varchar(100)',
      not_null: true,
      pg_default: "''::character varying",
      comment: '单号',
    })
    expect(alterSubmitColumn(col('a'))).toEqual({ name: 'a', pg_type: 'int4', sr_type: 'INT', selected: true })
  })

  it('merge across parents: NOT NULL only when all agree, first comment, conflicting default dropped', () => {
    const out = mergeAlterDiffItems([
      [{ target_table: 't', columns_to_add: [col('a', { not_null: true, pg_default: '0', sr_default: '"0"' })] }],
      [{ target_table: 't', columns_to_add: [col('a', { not_null: false, pg_default: '1', comment: '备注' })] }],
    ])
    const a = out[0].columns_to_add![0]
    expect(a.not_null).toBe(false)
    expect(a.comment).toBe('备注')
    expect(a.pg_default).toBeUndefined()
    expect(a.sr_default).toBeUndefined()
  })
})
