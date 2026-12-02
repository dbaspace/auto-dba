import { useEffect, useMemo, useRef, useState } from 'react'
import { Alert, Button } from 'antd'
import ResponsiveTable from '../../components/ResponsiveTable'
import api from '../../api/request'

type Props = { ticketId: string }

export default function DqlDataPreview({ ticketId }: Props) {
  const [loading, setLoading] = useState(false)
  const [loaded, setLoaded] = useState(false)
  const [error, setError] = useState('')
  const [columns, setColumns] = useState<string[]>([])
  const [row, setRow] = useState<string[] | null>(null)
  const abortRef = useRef<AbortController | null>(null)

  useEffect(() => () => abortRef.current?.abort(), [])

  const tableColumns = useMemo(
    () => columns.map((title, index) => ({
      title,
      dataIndex: String(index),
      key: `${index}-${title}`,
      onCell: () => ({ className: 'dql-preview-cell' }),
      onHeaderCell: () => ({ className: 'dql-preview-cell' }),
    })),
    [columns],
  )
  const dataSource = row
    ? [Object.fromEntries(row.map((value, index) => [String(index), value]))]
    : []

  async function run() {
    abortRef.current?.abort()
    const ac = new AbortController()
    abortRef.current = ac
    setLoading(true)
    setError('')
    try {
      const { data } = await api.post(`/tickets/${ticketId}/preview`, {}, { silent: true, timeout: 60000, signal: ac.signal })
      const cols = Array.isArray(data?.columns) ? data.columns.map((name: unknown) => String(name ?? '')) : []
      const first = Array.isArray(data?.rows) ? data.rows[0] : null
      setColumns(cols)
      setRow(Array.isArray(first) ? first.map((value: unknown) => (value == null ? '' : String(value))) : null)
      setLoaded(true)
    } catch (err: any) {
      if (err?.code === 'ERR_CANCELED' || err?.name === 'CanceledError') return
      setColumns([])
      setRow(null)
      setLoaded(true)
      setError(err?.response?.data?.message || err?.message || '预览失败')
    } finally {
      if (abortRef.current === ac) setLoading(false)
    }
  }

  return (
    <div className="dql-preview">
      <div className="dql-preview-head">
        <div className="sec-title">数据预览</div>
        <Button size="small" loading={loading} onClick={run}>预览 1 行</Button>
      </div>
      <div className="user-sub dql-preview-hint">只返回工单 SQL 的 1 行，不生成导出文件。</div>
      {error ? <Alert type="error" showIcon style={{ marginBottom: 8 }} message={error} /> : null}
      {loaded && !error ? (
        <div className="dql-preview-table">
          <ResponsiveTable
            size="small"
            bordered
            pagination={false}
            rowKey={() => 'preview-row'}
            columns={tableColumns}
            dataSource={dataSource}
            locale={{ emptyText: '无数据' }}
            scroll={{ x: 'max-content' }}
          />
        </div>
      ) : null}
    </div>
  )
}
