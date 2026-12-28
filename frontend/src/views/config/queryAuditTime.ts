import type { Dayjs } from 'dayjs'

export type AuditRange = [Dayjs | null, Dayjs | null] | null
export type AuditTimeParams = { date_from?: string; date_to?: string }

export function auditTimeParams(range: AuditRange): AuditTimeParams | { error: string } {
  const [from, to] = range ?? []
  if (!from && !to) return {}
  if (!from || !to) return { error: '请选择完整的时间范围' }
  if (!from.isValid() || !to.isValid()) return { error: '请输入有效的时间' }
  if (from.isAfter(to, 'second')) return { error: '开始时间不能晚于结束时间' }

  // 界面使用浏览器本地时间，接口与 created_at 使用 UTC 整秒。
  return {
    date_from: from.toISOString().replace(/\.\d{3}Z$/, 'Z'),
    date_to: to.toISOString().replace(/\.\d{3}Z$/, 'Z'),
  }
}
