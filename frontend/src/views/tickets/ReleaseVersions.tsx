import React, { useState } from 'react'
import { Button, Alert, Spin } from 'antd'
import api from '../../api/request'
import { compareLines, Release, TicketRef } from './ddlRelease'

type Revision = {
  version_no: number
  current: boolean
  virtual: boolean
  sql_content: string
  created_at?: string
  submitter: string
  diff_from_prev?: string
  review_status: string
  land_status: string
}

function History({ ticket, compare }: { ticket: TicketRef; compare?: string }) {
  const [versions, setVersions] = useState<Revision[]>()
  const [failed, fail] = useState(false)
  const [loading, setLoading] = useState(false)
  async function load() {
    setLoading(true)
    fail(false)
    try {
      const { data } = await api.get('/tickets/' + ticket.ticket_id + '/sql-versions', { silent: true })
      setVersions(data.data || [])
    } catch {
      fail(true)
    } finally {
      setLoading(false)
    }
  }
  const current = versions?.find((v) => v.current)
  const diff = current && compare !== undefined ? compareLines(compare, current.sql_content) : ''
  return (
    <details
      onToggle={(e) => {
        if (e.currentTarget.open && !versions && !loading) void load()
      }}
    >
      <summary>
        {ticket.ticket_no} · {compare === undefined ? 'SQL 版本历史' : '生产 SQL 对比及历史'}
      </summary>
      {loading && <Spin />}
      {failed && <Button onClick={load}>读取失败，重试</Button>}
      {compare !== undefined && current && (
        <>
          <Alert
            type={diff ? 'warning' : 'success'}
            message={diff ? 'SQL 文本有差异（− 测试，+ 生产，按行号对照）' : 'SQL 文本一致'}
          />
          {diff && <pre>{diff}</pre>}
        </>
      )}
      {versions
        ?.slice()
        .reverse()
        .map((v) => (
          <details key={v.version_no}>
            <summary>
              V{v.version_no} {v.current ? '当前版本' : ''} {v.virtual ? '历史记录' : ''} · {v.submitter} {v.created_at}{' '}
              · {v.review_status} / {v.land_status}
            </summary>
            <pre>{v.sql_content}</pre>
            {v.diff_from_prev && (
              <>
                <strong>与上一版差异</strong>
                <pre>{v.diff_from_prev}</pre>
              </>
            )}
          </details>
        ))}
    </details>
  )
}

export default function ReleaseVersions({ row }: { row: Release }) {
  return (
    <>
      <strong>版本历史与 SQL 对比</strong>
      {row.test_tickets.map((t) => (
        <History key={t.ticket_id} ticket={t} />
      ))}
      {row.prod_tickets?.map((t) => (
        <History key={t.ticket_id} ticket={t} compare={row.kind === 'prod' ? undefined : row.sql_snippet} />
      ))}
    </>
  )
}
