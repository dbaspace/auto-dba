import { describe, expect, it } from 'vitest'
import { sqlToExecute } from './sqlToExecute'

const union = `select 1 from ods_tbl_order_refund_master
union all
select 2 from ods_tbl_order_refund_master_rt`

describe('sqlToExecute', () => {
  it('runs only the selected branch of a single union', () => {
    const second = 'select 2 from ods_tbl_order_refund_master_rt'
    const got = sqlToExecute(union, second)
    expect(got.fromSelection).toBe(true)
    expect(got.sql).toBe(second)
  })

  it('runs the whole editor when nothing is selected', () => {
    const got = sqlToExecute(union, '')
    expect(got.fromSelection).toBe(false)
    expect(got.sql).toBe(union)
  })

  it('runs the selected statement when several are separated by semicolons', () => {
    const full = 'select 1; select 2'
    const got = sqlToExecute(full, 'select 2')
    expect(got.sql).toBe('select 2')
  })
})
