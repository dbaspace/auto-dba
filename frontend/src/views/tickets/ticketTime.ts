import dayjs, { type Dayjs } from 'dayjs'

const withZone = /(?:Z|[+-]\d{2}:\d{2})$/
const localFormat = 'YYYY-MM-DD HH:mm:ss'

// 在选择时固定时刻。直接按时间戳去掉隐藏的秒和毫秒，避免夏令时回拨时换到另一个小时。
export function selectedSchedule(value: Dayjs | null): string {
  if (!value) return ''
  return dayjs(Math.floor(value.valueOf() / 60000) * 60000).format()
}

export function ticketSchedule(raw: string) {
  const text = (raw || '').trim()
  if (!text) return { value: null, payload: '', hint: '按浏览器当地时间执行', error: '' }

  const legacy = !withZone.test(text)
  const value = dayjs(text)
  const local = text.replace('T', ' ') + (text.length === 16 ? ':00' : '')
  // 日期溢出和夏令时跳过的时刻可能被浏览器自动顺延，旧草稿需先核对。
  if (!value.isValid() || (legacy && value.format(localFormat) !== local)) {
    return { value: null, payload: '', hint: '', error: '预约时间无效，请重新选择' }
  }
  const zone = 'UTC' + value.format('Z')
  const hint = legacy ? '旧草稿未记录时区，将按本地时间 ' + zone + ' 提交' : '本地时间 ' + zone
  if (legacy) {
    // 回拨时同一钟点对应两个时刻，旧草稿没有偏移，不能替用户选择。
    const change = value.utcOffset() - value.add(1, 'day').utcOffset()
    if (change > 0 && value.add(change, 'minute').format(localFormat) === local) {
      return { value, payload: '', hint, error: '该时刻在本地出现两次，请重新选择并核对时区' }
    }
  }
  return { value, payload: legacy ? selectedSchedule(value) : text, hint, error: '' }
}

export function formatTicketTime(raw: string, milliseconds = false): string {
  if (!raw) return '-'
  const text = String(raw).trim()
  if (!withZone.test(text)) return text + '（未记录时区）'
  const value = dayjs(text)
  if (!value.isValid()) return text
  return value.format(localFormat + (milliseconds ? '.SSS' : '') + ' [UTC]Z')
}
