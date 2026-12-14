import React, { useEffect, useState } from 'react'
import { useNavigate } from 'react-router-dom'
import { Button, Tag } from 'antd'
import ResponsiveTable from '../../components/ResponsiveTable'
import api from '../../api/request'

type DBRow = { instance_name: string; db_name: string; landed: boolean }

type Row = {
  logical_sha: string
  conclusion: string
  test_ticket_no: string
  test_ticket_id: string
  prod_ticket_no?: string
  prod_ticket_id?: string
  sql_snippet: string
  prod_instances: string[]
  prod_scope: number
  prod_done: number
  databases?: DBRow[]
}

const color: Record<string, string> = {
  未提交: 'red',
  已提交未执行: 'orange',
  部分执行: 'gold',
  已执行: 'green',
  历史已执行: 'default',
}

export default function DdlReleaseCheck() {
  const navigate = useNavigate()
  const [rows, setRows] = useState<Row[]>([])
  const [loading, setLoading] = useState(false)

  function load() {
    setLoading(true)
    api.get('/tickets/ddl-release-check', { silent: true })
      .then(({ data }) => setRows(data?.data || []))
      .catch(() => setRows([]))
      .finally(() => setLoading(false))
  }

  useEffect(() => { load() }, [])

  return (
    <div className="ops-page" style={{ overflow: 'auto' }}>
      <div style={{ display: 'flex', justifyContent: 'space-between', marginBottom: 12 }}>
        <div>
          <div style={{ fontWeight: 650 }}>DDL 上线对照</div>
          <div style={{ color: '#646a73', fontSize: 13 }}>测试已执行的结构变更，对照生产是未提交、未执行还是已执行。这里不拦截发布。</div>
        </div>
        <Button onClick={load}>刷新</Button>
      </div>
      <ResponsiveTable
        rowKey="logical_sha"
        loading={loading}
        dataSource={rows}
        pagination={{ pageSize: 20 }}
        columns={[
          { title: '结论', dataIndex: 'conclusion', width: 140, render: (v: string) => <Tag color={color[v] || 'blue'}>{v}</Tag> },
          {
            title: '测试工单', dataIndex: 'test_ticket_no', width: 160,
            render: (v: string, r: Row) => <Button type="link" onClick={() => navigate('/ops/tickets/' + r.test_ticket_id)}>{v}</Button>,
          },
          {
            title: '生产工单', dataIndex: 'prod_ticket_no', width: 160,
            render: (v: string, r: Row) => v ? <Button type="link" onClick={() => navigate('/ops/tickets/' + r.prod_ticket_id)}>{v}</Button> : '未提交',
          },
          { title: '生产实例', width: 180, render: (_: unknown, r: Row) => (r.prod_instances || []).join('、') || '—' },
          { title: '已落地/范围', width: 120, render: (_: unknown, r: Row) => `${r.prod_done}/${r.prod_scope}` },
          {
            title: '生产库', width: 220,
            render: (_: unknown, r: Row) => (r.databases || []).slice(0, 6).map((db) => `${db.instance_name}/${db.db_name}${db.landed ? '' : ' 未落地'}`).join('、') || '—',
          },
          { title: '逻辑 SHA', dataIndex: 'logical_sha', width: 140, ellipsis: true },
          { title: '语句', dataIndex: 'sql_snippet', ellipsis: true },
        ]}
      />
    </div>
  )
}
