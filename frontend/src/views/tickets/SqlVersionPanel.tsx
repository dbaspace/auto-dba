import React, { useEffect, useState } from 'react'
import { Button, Input, Tag, message } from 'antd'
import api from '../../api/request'

type Version = {
  version_no: number
  sql_content: string
  logical_sha?: string
  review_status: string
  land_status: string
  virtual?: boolean
  current?: boolean
  diff_from_prev?: string
}

type Props = {
  issueId: string
  issueType: string
  status: string
  submitter: string
  me: string
  sql: string
  onRevised: () => void
}

const reviewText: Record<string, string> = { unreviewed: '未审', approved: '已审' }

function landLabel(issueType: string, status: string) {
  if (status !== 'done') return '未执行'
  return issueType === 'dql' ? '已导出' : '已执行'
}

export default function SqlVersionPanel({ issueId, issueType, status, submitter, me, sql, onRevised }: Props) {
  const [rows, setRows] = useState<Version[]>([])
  const [draft, setDraft] = useState(sql)
  const [saving, setSaving] = useState(false)
  const shown = issueType === 'ddl' || issueType === 'dml' || issueType === 'dql'
  const canRevise = shown && status === 'rejected' && submitter.trim().toLowerCase() === me.trim().toLowerCase()

  useEffect(() => {
    setDraft(sql)
  }, [sql])

  useEffect(() => {
    if (!shown || !issueId) return
    api.get('/tickets/' + issueId + '/sql-versions', { silent: true }).then(({ data }) => {
      setRows(data?.data || [])
    }).catch(() => undefined)
  }, [issueId, shown, status])

  if (!shown) return null

  async function revise() {
    setSaving(true)
    try {
      const { data } = await api.put('/tickets/' + issueId + '/revise', { sql_content: draft }, { silent: true })
      message.success(data?.message || '已提交')
      onRevised()
    } catch (e: any) {
      message.error(e?.response?.data?.message || '提交失败')
    } finally {
      setSaving(false)
    }
  }

  return (
    <div className="meta-block" style={{ marginTop: 12 }}>
      <div className="meta-label">SQL 版本</div>
      {rows.map((row) => (
        <div key={row.version_no} style={{ marginBottom: 8 }}>
          <div>
            v{row.version_no}
            {row.current ? ' 当前' : ''}
            {row.virtual ? ' （历史，未入库）' : ''}
            <Tag style={{ marginLeft: 8 }}>{reviewText[row.review_status] || row.review_status}</Tag>
            <Tag>{landLabel(issueType, row.land_status)}</Tag>
            {row.logical_sha ? <span style={{ marginLeft: 8, color: '#646a73' }}>{row.logical_sha.slice(0, 12)}</span> : null}
          </div>
          {row.diff_from_prev ? (
            <pre style={{ whiteSpace: 'pre-wrap', fontSize: 12, background: '#f7f8fa', padding: 8 }}>{row.diff_from_prev}</pre>
          ) : null}
        </div>
      ))}
      {canRevise ? (
        <div>
          <Input.TextArea rows={6} value={draft} onChange={(e) => setDraft(e.target.value)} />
          <Button type="primary" size="small" style={{ marginTop: 8 }} loading={saving} onClick={revise}>
            生成新版本并重新提交
          </Button>
        </div>
      ) : null}
    </div>
  )
}
