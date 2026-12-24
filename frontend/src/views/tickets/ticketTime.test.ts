import dayjs from 'dayjs'
import { describe, expect, it } from 'vitest'
import { selectedSchedule, ticketSchedule, formatTicketTime } from './ticketTime'
import { buildDdlExecGroups } from './ddlExecGroups'

describe('工单定时执行', () => {
  it('选择时写入所选日期偏移，清除隐藏的秒和毫秒，清空保持立即执行', () => {
    const picked = dayjs('2026-12-23 22:00:59.999')
    const value = selectedSchedule(picked)
    expect(value).toBe('2026-12-23T22:00:00' + picked.format('Z'))
    expect(ticketSchedule(value).payload).toBe(value)
    expect(ticketSchedule(value).hint).toContain('UTC' + picked.format('Z'))
    expect(ticketSchedule(selectedSchedule(null))).toMatchObject({ value: null, payload: '', error: '' })
  })

  it('还原东八区预约与明细时刻，切换查看时区不改变时刻或 7 ms 耗时', () => {
    const original = '2026-12-23T22:00:00+08:00'
    const when = ticketSchedule(original)
    expect(when.value?.toISOString()).toBe('2026-12-23T14:00:00.000Z')
    expect(when.payload).toBe(original)
    const local = dayjs('2026-12-23T14:00:00Z')
    expect(formatTicketTime(original)).toBe(local.format('YYYY-MM-DD HH:mm:ss [UTC]Z'))
    const { groups } = buildDdlExecGroups([{
      sql: 'mock', db: 'db', host: 'host', status: 'success',
      started_at: '2026-12-23T14:00:01.350Z',
      ended_at: '2026-12-23T14:00:01.357Z',
    }], { execSuccess: true })
    expect(groups[0].rows[0]).toMatchObject({
      start: local.add(1350, 'ms').format('YYYY-MM-DD HH:mm:ss.SSS [UTC]Z'),
      end: local.add(1357, 'ms').format('YYYY-MM-DD HH:mm:ss.SSS [UTC]Z'),
      cost: '7',
    })
    if (local.utcOffset() === 480) {
      expect(groups[0].rows[0].start).toBe('2026-12-23 22:00:01.350 UTC+08:00')
      expect(formatTicketTime('2026-12-23T22:00:01.350Z', true)).toBe('2026-12-24 06:00:01.350 UTC+08:00')
    }
  })

  it('旧草稿标注时区并补偏移，历史记录仅显示原文，非法值不能静默提交', () => {
    const old = '2026-12-23 22:00:00'
    expect(ticketSchedule(old).hint).toContain('旧草稿未记录时区')
    expect(ticketSchedule(old).payload).toBe(selectedSchedule(dayjs(old)))
    expect(ticketSchedule(old.slice(0, 16)).payload).toBe(ticketSchedule(old).payload)
    expect(ticketSchedule(old.replace(' ', 'T')).payload).toBe(ticketSchedule(old).payload)
    expect(formatTicketTime(old)).toBe(old + '（未记录时区）')
    expect(formatTicketTime('')).toBe('-')
    for (const invalid of ['2026-02-30 01:02:03', 'invalid']) expect(ticketSchedule(invalid).error).toBeTruthy()
  })

  it('夏令时切换日按所选日期取偏移，保留显式指定的第二个同名时刻', () => {
    for (const month of ['01', '07']) {
      const raw = '2026-' + month + '-15 19:00:00'
      expect(ticketSchedule(raw).payload).toBe(dayjs(raw).format())
    }
    if (Intl.DateTimeFormat().resolvedOptions().timeZone === 'America/New_York') {
      expect(ticketSchedule('2026-03-08 02:30:00').error).toBeTruthy()
      expect(ticketSchedule('2026-11-01 01:30:00').error).toContain('两次')
      expect(selectedSchedule(dayjs('2026-11-01T01:30:59-05:00'))).toBe('2026-11-01T01:30:00-05:00')
    }
  })
})
