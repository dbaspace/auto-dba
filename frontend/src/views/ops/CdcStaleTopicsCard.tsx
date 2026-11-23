import React, { useState } from 'react'
import { Alert, Button, Card, Modal, Space, message } from 'antd'
import ResponsiveTable from '../../components/ResponsiveTable'
import api from '../../api/request'

interface StaleTopic {
  name: string
  routed_to: string
  partitions: number
  messages: number
}

/** 多余分表 Topic：会被分表路由改写、Connect 不会写入且 0 条消息的物理表 topic，按需检查、人工确认后删除 */
export default function CdcStaleTopicsCard({ taskId }: { taskId: string }) {
  const [loading, setLoading] = useState(false)
  const [deleting, setDeleting] = useState(false)
  const [checked, setChecked] = useState(false)
  const [rows, setRows] = useState<StaleTopic[]>([])
  const [selected, setSelected] = useState<string[]>([])
  const [error, setError] = useState('')

  async function load() {
    setLoading(true)
    setError('')
    try {
      const { data } = await api.get(`/cdc-sync/tasks/${taskId}/kafka/stale-topics`, { timeout: 60000 })
      if (data.ok === false) {
        setError(data.message || '检查失败')
        setRows([])
      } else {
        setRows(data.data || [])
      }
      setSelected([])
      setChecked(true)
    } catch (e: any) {
      setError(e?.response?.data?.message || '检查失败')
    } finally {
      setLoading(false)
    }
  }

  function confirmDelete() {
    if (!selected.length) return
    Modal.confirm({
      title: `删除 ${selected.length} 个多余 Topic？`,
      width: 560,
      content: (
        <div>
          <p>删除前会重新核对：只删除仍会被分表路由改写、且没有消息的 topic。删除不可恢复。</p>
          <div style={{ maxHeight: 200, overflow: 'auto' }}>
            {selected.map((n) => (
              <div key={n} className="muted">
                {n}
              </div>
            ))}
          </div>
        </div>
      ),
      okText: '删除',
      okButtonProps: { danger: true },
      onOk: async () => {
        setDeleting(true)
        try {
          const { data } = await api.post(
            `/cdc-sync/tasks/${taskId}/kafka/stale-topics/delete`,
            { topics: selected },
            { timeout: 90000 },
          )
          if (data.ok === false) {
            message.error(data.message || '删除失败')
          } else {
            const rejected: string[] = data.data?.rejected || []
            message.success(
              `已删除 ${(data.data?.deleted || []).length} 个` + (rejected.length ? `，${rejected.length} 个未通过核对已跳过` : ''),
            )
          }
          await load()
        } catch (e: any) {
          message.error(e?.response?.data?.message || '删除失败')
        } finally {
          setDeleting(false)
        }
      },
    })
  }

  return (
    <Card
      size="small"
      className="cdc-card small"
      style={{ marginTop: 12 }}
      title={<span className="card-title">多余分表 Topic</span>}
      extra={
        <Space>
          <Button size="small" loading={loading} onClick={load}>
            {checked ? '重新检查' : '检查'}
          </Button>
          {checked && rows.length > 0 && (
            <Button size="small" danger disabled={!selected.length} loading={deleting} onClick={confirmDelete}>
              删除所选（{selected.length}）
            </Button>
          )}
        </Space>
      }
    >
      {!checked && !error && (
        <div className="muted">列出会被分表路由改写到逻辑 topic、且没有消息的物理表 topic（如 tbl_x_0、tbl_x_1）。</div>
      )}
      {error && <Alert type="warning" showIcon message={error} />}
      {checked && !error && (
        <ResponsiveTable
          rowKey="name"
          size="small"
          dataSource={rows}
          pagination={rows.length > 20 ? { pageSize: 20 } : false}
          locale={{ emptyText: '没有多余 Topic' }}
          rowSelection={{ selectedRowKeys: selected, onChange: (keys: React.Key[]) => setSelected(keys as string[]) }}
          columns={[
            { title: 'Topic', dataIndex: 'name', ellipsis: true },
            { title: '路由到', dataIndex: 'routed_to', ellipsis: true },
            { title: '分区', dataIndex: 'partitions', width: 70 },
            { title: '消息数', dataIndex: 'messages', width: 80 },
          ]}
        />
      )}
    </Card>
  )
}
