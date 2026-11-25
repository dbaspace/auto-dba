import { describe, expect, it } from 'vitest'
import { applySuggestion, buildSuggestions, extendsPrefix, foreignSchema, quoteIdent, sqlContext, suggestAnchor, suggestTableNames } from './sqlComplete'

const cols = {
  debezium_signal: [
    { name: 'id', data_type: 'varchar', nullable: false, comment: '主键' },
    { name: 'data', data_type: 'text', nullable: true },
  ],
  t: [
    { name: 'id', data_type: 'int' },
    { name: 'name', data_type: 'text' },
  ],
  u: [
    { name: 'id', data_type: 'int' },
    { name: 'title', data_type: 'text' },
  ],
}

function labels(sql: string, cursor = sql.length) {
  const ctx = sqlContext(sql, cursor)
  return buildSuggestions({ ctx, tableNames: ['debezium_signal', 'orders', 't', 'u'], columns: cols, dialect: 'mysql' }).map((item) => item.insert)
}

describe('sqlContext', () => {
  it('suggests tables after FROM', () => {
    const sql = 'select * from de'
    const got = labels(sql)
    expect(got[0]).toBe('debezium_signal')
    expect(got.some((item) => item === 'WHERE')).toBe(false)
  })

  it('suggests columns in SELECT before FROM', () => {
    const sql = 'SELECT i FROM debezium_signal LIMIT 50'
    const cursor = sql.indexOf('i ')
    const got = labels(sql, cursor + 1)
    expect(got).toContain('id')
    expect(got).not.toContain('debezium_signal')
  })

  it('suggests columns after WHERE and keeps tables after the cursor', () => {
    const sql = 'select id from debezium_signal where d'
    expect(labels(sql)).toContain('data')
  })

  it('suggests qualified columns', () => {
    const sql = 'select id from t s where s.n'
    expect(labels(sql)).toContain('name')
    expect(labels(sql).some((item) => item.endsWith('('))).toBe(false)
  })

  it('offers an equality snippet on JOIN ON', () => {
    const sql = 'select * from t join u on '
    const got = labels(sql)
    expect(got).toContain('t.id = u.id')
  })

  it('ignores text inside strings', () => {
    const sql = "select id from t where name = 'abc"
    expect(sqlContext(sql, sql.length).kind).toBe('none')
  })

  it('uses the current statement only', () => {
    const sql = 'select id from t; select * from u where '
    const ctx = sqlContext(sql, sql.length)
    expect(ctx.tables.map((t) => t.name)).toEqual(['u'])
  })

  it('uses the inner select', () => {
    const sql = 'select * from t where id in (select ti from u)'
    const cursor = sql.indexOf('ti')
    const ctx = sqlContext(sql, cursor + 2)
    expect(ctx.tables.map((t) => t.name)).toEqual(['u'])
    expect(labels(sql, cursor + 2)).toContain('title')
  })

  it('quotes keywords and special characters', () => {
    expect(quoteIdent('order', 'mysql')).toBe('`order`')
    expect(quoteIdent('a-b', 'pg')).toBe('"a-b"')
    expect(quoteIdent('id', 'mysql')).toBe('id')
  })

  it('ignores the outer query while a subquery is still open', () => {
    const sql = 'select * from t where id in (select ti from u'
    const cursor = sql.indexOf('ti') + 2
    expect(sqlContext(sql, cursor).tables.map((t) => t.name)).toEqual(['u'])
    expect(labels(sql, cursor)).toContain('title')
  })

  it('suggests the next table after a comma', () => {
    const sql = 'select * from t, or'
    expect(labels(sql)).toContain('orders')
  })

  it('suggests columns after ORDER BY', () => {
    const sql = 'select * from t order by n'
    expect(labels(sql)).toContain('name')
  })

  it('lists columns after WHERE and a space, with comment in the label', () => {
    const sql = 'select * from ods_tbl_l18n_text where '
    const ctx = sqlContext(sql, sql.length)
    expect(ctx.kind).toBe('column')
    expect(ctx.tables.map((t) => t.name)).toEqual(['ods_tbl_l18n_text'])
    const items = buildSuggestions({
      ctx,
      tableNames: ['ods_tbl_l18n_text'],
      columns: {
        ods_tbl_l18n_text: [
          { name: 'id', data_type: 'bigint', comment: ' 主键 ' },
          { name: 'text', data_type: 'text', nullable: true, comment: '   ' },
          { name: 'lang', data_type: 'varchar' },
        ],
      },
      dialect: 'mysql',
    })
    const id = items.find((item) => item.insert === 'id')
    const text = items.find((item) => item.insert === 'text')
    const lang = items.find((item) => item.insert === 'lang')
    expect(id?.label).toBe('id-主键')
    expect(text?.label).toBe('text')
    expect(lang?.label).toBe('lang')
    expect(items.filter((item) => item.insert === 'id').every((item) => !item.label.includes('bigint'))).toBe(true)
    expect(items.findIndex((item) => item.group === 'column')).toBeLessThan(items.findIndex((item) => item.group === 'keyword'))
    const byComment = buildSuggestions({
      ctx: { ...ctx, prefix: '主键' },
      tableNames: ['ods_tbl_l18n_text'],
      columns: { ods_tbl_l18n_text: [{ name: 'id', comment: '主键' }] },
      dialect: 'mysql',
    })
    expect(byComment.some((item) => item.insert === 'id')).toBe(false)
  })

  it('uses the other database tables after its name and a dot', () => {
    const sql = 'select * from db_ods_expiry.ods_tbl_'
    const ctx = sqlContext(sql, sql.length)
    expect(ctx.kind).toBe('table')
    expect(ctx.qualifier).toBe('db_ods_expiry')
    expect(foreignSchema(ctx.qualifier, 'db_ods')).toBe('db_ods_expiry')
    const current = ['ods_tbl_order_master', 'ods_tbl_order_item']
    const other = ['ods_tbl_expiry_only']
    expect(suggestTableNames(ctx.kind, ctx.qualifier, 'db_ods', current, undefined)).toEqual([])
    expect(suggestTableNames(ctx.kind, ctx.qualifier, 'db_ods', current, other)).toEqual(other)
    const items = buildSuggestions({ ctx, tableNames: other, columns: {}, dialect: 'mysql' })
    expect(items.map((item) => item.insert)).toEqual(['ods_tbl_expiry_only'])
  })

  it('keeps the current database tables when no other schema is written', () => {
    expect(foreignSchema('', 'db_ods')).toBe('')
    expect(foreignSchema('db_ods', 'DB_ODS')).toBe('')
    const sql = 'select * from ods_tbl_'
    const ctx = sqlContext(sql, sql.length)
    const current = ['ods_tbl_order_master', 'other']
    expect(suggestTableNames(ctx.kind, ctx.qualifier, 'db_ods', current, ['ods_tbl_expiry_only'])).toEqual(current)
    const items = buildSuggestions({ ctx, tableNames: current, columns: {}, dialect: 'mysql' })
    expect(items[0]?.insert).toBe('ods_tbl_order_master')
    expect(items.some((item) => item.insert === 'ods_tbl_expiry_only')).toBe(false)
  })

  it('suggests tables after a database dot in FROM', () => {
    const sql = 'select * from db_ods.'
    const ctx = sqlContext(sql, sql.length)
    expect(ctx.kind).toBe('table')
    expect(ctx.prefix).toBe('')
    const got = labels(sql)
    expect(got).toContain('debezium_signal')
    expect(got).not.toContain('id')
    const typed = 'select * from db_ods.de'
    expect(sqlContext(typed, typed.length).kind).toBe('table')
    expect(sqlContext(typed, typed.length).prefix).toBe('de')
    expect(labels(typed)[0]).toBe('debezium_signal')
    const next = applySuggestion(typed, sqlContext(typed, typed.length), 'debezium_signal')
    expect(next.sql).toBe('select * from db_ods.debezium_signal')
  })

  it('keeps columns after an alias dot', () => {
    const sql = 'select id from t s where s.'
    expect(sqlContext(sql, sql.length).kind).toBe('qual')
    expect(labels(sql)).toContain('name')
  })

  it('opens columns right after WHERE', () => {
    const sql = 'SELECT * from db_ods.ods_bo_shop_tbl_area where '
    const ctx = sqlContext(sql, sql.length)
    expect(ctx.kind).toBe('column')
    expect(ctx.tables.map((t) => t.name)).toContain('db_ods.ods_bo_shop_tbl_area')
    expect(suggestAnchor(sql, sql.length, ctx)).toBe('clause')
    const cols = buildSuggestions({
      ctx: { ...ctx, prefix: '', from: sql.length, to: sql.length },
      tableNames: ['ods_bo_shop_tbl_area'],
      columns: { ods_bo_shop_tbl_area: [{ name: 'area_id', comment: '区域' }] },
      dialect: 'mysql',
    })
    expect(cols.some((item) => item.insert === 'area_id' && item.label === 'area_id-区域')).toBe(true)
    const glued = 'SELECT * from db_ods.ods_bo_shop_tbl_area where'
    const gluedCtx = sqlContext(glued, glued.length)
    expect(suggestAnchor(glued, glued.length, gluedCtx)).toBe('clause')
    const placed = applySuggestion(glued, { ...gluedCtx, prefix: '', from: glued.length, to: glued.length }, 'area_id')
    expect(placed.sql).toBe(glued + 'area_id')
    const broken = 'SELECT * from db_ods.ods_bo_shop_tbl_area where\n'
    expect(suggestAnchor(broken, broken.length, sqlContext(broken, broken.length))).toBe('none')
    const finished = 'select * from t where name '
    expect(suggestAnchor(finished, finished.length, sqlContext(finished, finished.length))).toBe('none')
  })

  it('matches a table name by a middle segment', () => {
    const sql = 'select * from shop'
    const ctx = sqlContext(sql, sql.length)
    const tables = ['dim_item_commission_user', 'dim_shop_real_item_prep_station', 'ods_bo_shop_tbl_area', 'ods_corporation']
    const items = buildSuggestions({ ctx, tableNames: tables, columns: {}, dialect: 'mysql' })
    const names = items.filter((item) => item.group === 'table').map((item) => item.insert)
    expect(names).toContain('dim_shop_real_item_prep_station')
    expect(names).toContain('ods_bo_shop_tbl_area')
    expect(names).not.toContain('ods_corporation')
    expect(extendsPrefix(items, 'shop')).toBe(true)
  })

  it('ranks prefix table names before names that only contain the text', () => {
    const sql = 'select * from dim'
    const ctx = sqlContext(sql, sql.length)
    const items = buildSuggestions({
      ctx,
      tableNames: ['tbl_dim_area_view', 'dim_item_commission_user', 'ods_corporation'],
      columns: {},
      dialect: 'mysql',
    })
    const names = items.filter((item) => item.group === 'table').map((item) => item.insert)
    expect(names.indexOf('dim_item_commission_user')).toBeLessThan(names.indexOf('tbl_dim_area_view'))
    expect(names).not.toContain('ods_corporation')
  })

  it('matches a column by the middle of its name', () => {
    const sql = 'select * from t where discount'
    const ctx = sqlContext(sql, sql.length)
    const items = buildSuggestions({
      ctx,
      tableNames: ['t'],
      columns: { t: [{ name: 'actual_discount_amount', comment: '优惠' }, { name: 'id' }] },
      dialect: 'mysql',
    })
    expect(items.some((item) => item.insert === 'actual_discount_amount')).toBe(true)
    expect(items.some((item) => item.insert === 'id')).toBe(false)
    expect(extendsPrefix(items, 'discount')).toBe(true)
  })

  it('stops when the column name is already complete', () => {
    const sql = 'select id from t where name'
    const ctx = sqlContext(sql, sql.length)
    const items = buildSuggestions({ ctx, tableNames: ['t'], columns: cols, dialect: 'mysql' })
    expect(extendsPrefix(items, ctx.prefix)).toBe(false)
    expect(extendsPrefix(items, 'n')).toBe(true)
    const withLonger = buildSuggestions({
      ctx,
      tableNames: ['t'],
      columns: { t: [{ name: 'name' }, { name: 'username' }] },
      dialect: 'mysql',
    })
    expect(extendsPrefix(withLonger, 'name')).toBe(false)
  })

  it('opens only beside the current statement', () => {
    const done = 'select id from t where name ;'
    const semi = done.indexOf(';')
    expect(suggestAnchor(done, semi, sqlContext(done, semi))).toBe('semi')
    const one = 'select id from t ;'
    const oneSpace = one.indexOf(';') - 1
    expect(suggestAnchor(one, oneSpace, sqlContext(one, oneSpace))).toBe('semi')
    const spaced = 'select id from t  ;'
    const atSpace = spaced.indexOf(';') - 1
    expect(suggestAnchor(spaced, atSpace, sqlContext(spaced, atSpace))).toBe('semi')
    const blank = 'select id from t\n\n'
    expect(suggestAnchor(blank, blank.length, sqlContext(blank, blank.length))).toBe('none')
    const after = 'select id from t;\n'
    expect(suggestAnchor(after, after.length, sqlContext(after, after.length))).toBe('none')
    const mid = 'select * from t where  id = 1'
    const gap = mid.indexOf('  ') + 1
    expect(suggestAnchor(mid, gap + 1, sqlContext(mid, gap + 1))).toBe('none')
  })

  it('replaces the typed prefix', () => {
    const sql = 'select * from de'
    const ctx = sqlContext(sql, sql.length)
    const next = applySuggestion(sql, ctx, 'debezium_signal')
    expect(next.sql).toBe('select * from debezium_signal')
  })

  it('does not suggest columns from the next select when there is no semicolon', () => {
    const sql = [
      'select * from db_ods.ods_tbl_order_master where corpo',
      'select source_db_name, count(1) from ods_tbl_order_save_fail',
      'group by source_db_name;',
    ].join('\n')
    const cursor = sql.indexOf('corpo') + 'corpo'.length
    const ctx = sqlContext(sql, cursor)
    expect(ctx.kind).toBe('column')
    expect(ctx.tables.map((t) => t.name)).toEqual(['db_ods.ods_tbl_order_master'])
    const items = buildSuggestions({
      ctx,
      tableNames: [],
      columns: {
        'db_ods.ods_tbl_order_master': [
          { name: 'corporation_id', comment: '集团id' },
          { name: 'local_order_id', comment: '订单' },
        ],
        ods_tbl_order_save_fail: [
          { name: 'corporation_id', comment: '集团id' },
          { name: 'corporation_name', comment: '集团名称' },
        ],
      },
      dialect: 'mysql',
    })
    expect(items.some((item) => item.insert === 'corporation_id' && !item.label.includes('ods_tbl_order_save_fail'))).toBe(true)
    expect(items.some((item) => item.insert === 'corporation_name')).toBe(false)
    expect(items.some((item) => item.label.includes('ods_tbl_order_save_fail'))).toBe(false)
  })

  it('does not suggest the previous statement after a semicolon', () => {
    const sql = 'select id from t where name; select * from u where ti'
    const ctx = sqlContext(sql, sql.length)
    expect(ctx.tables.map((t) => t.name)).toEqual(['u'])
    const got = labels(sql)
    expect(got).toContain('title')
    expect(got).not.toContain('name')
  })

  it('starts at the select containing the cursor when earlier selects have no semicolon', () => {
    const sql = 'select id from t where name\nselect * from u where ti'
    const ctx = sqlContext(sql, sql.length)
    expect(ctx.tables.map((t) => t.name)).toEqual(['u'])
    const got = labels(sql)
    expect(got).toContain('title')
    expect(got).not.toContain('name')
  })

  it('keeps join, union, and a subquery in the current statement', () => {
    const joined = 'select * from t join u on '
    expect(sqlContext(joined, joined.length).tables.map((t) => t.name)).toEqual(['t', 'u'])
    expect(labels(joined)).toContain('t.id = u.id')
    const unioned = 'select id from t union all select title from u where '
    expect(sqlContext(unioned, unioned.length).tables.map((t) => t.name)).toEqual(['t', 'u'])
    expect(labels(unioned)).toContain('name')
    expect(labels(unioned)).toContain('title')
    const nested = 'select * from t where id in (select ti from u)'
    const cursor = nested.indexOf('ti') + 2
    expect(sqlContext(nested, cursor).tables.map((t) => t.name)).toEqual(['u'])
    expect(labels(nested, cursor)).toContain('title')
    expect(labels(nested, cursor)).not.toContain('name')
  })

  it('still suggests columns of a table written after the cursor', () => {
    const sql = 'select na from t where id = 1'
    const cursor = sql.indexOf('na') + 2
    const ctx = sqlContext(sql, cursor)
    expect(ctx.tables.map((t) => t.name)).toEqual(['t'])
    expect(labels(sql, cursor)).toContain('name')
  })
})
