import React from 'react'
import { DatePicker, Form } from 'antd'
import { selectedSchedule, ticketSchedule } from './ticketTime'

export default function TicketScheduleField({ value, onChange, hideEmptyHint }: {
  value: string
  onChange: (value: string) => void
  hideEmptyHint?: boolean
}) {
  const schedule = ticketSchedule(value)
  return (
    <Form.Item
      label="定时执行"
      extra={hideEmptyHint && !schedule.value ? undefined : schedule.hint}
      validateStatus={schedule.error ? 'error' : undefined}
      help={schedule.error || undefined}
    >
      <DatePicker
        showTime={{ format: 'HH:mm' }}
        format="YYYY-MM-DD HH:mm"
        placeholder="年/月/日 --:--"
        style={{ width: '100%' }}
        value={schedule.value}
        onChange={(date) => onChange(selectedSchedule(date))}
      />
    </Form.Item>
  )
}
