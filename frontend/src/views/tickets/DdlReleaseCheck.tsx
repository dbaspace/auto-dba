import React, { useEffect, useMemo, useState } from 'react'
import { useNavigate } from 'react-router-dom'
import { Button, Input, Modal, Select, Table, Tag } from 'antd'
import { EyeOutlined } from '@ant-design/icons'
import api from '../../api/request'

type DBRow = { instance_name: string; db_name: string; landed: boolean; historical?: boolean }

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
  history_note?: string
}

const STATUSES = ['未提交', '已提交未执行', '部分执行', '已执行', '历史已执行']

const color: Record<string, string> = {
  未提交: 'red',
  已提交未执行: 'orange',
  部分执行: 'gold',
  已执行: 'green',
  历史已执行: 'default',
}

const PREVIEW_LEN = 10

function previewChars(text: string) {
  const chars = Array.from(text)
  return { shown: chars.slice(0, PREVIEW_LEN).join(''), more: chars.length > PREVIEW_LEN }
}

function CellPreview(props: { text: string; title: string; children: React.ReactNode }) {
  const [open, setOpen] = useState(false)
  const text = props.text || ''
  if (!text.trim()) return <>—</>
  const { shown, more } = previewChars(text)
  return (
    <div style={{ display: 'flex', alignItems: 'center', gap: 4, minWidth: 0, height: 22 }}>
      <span style={{ whiteSpace: 'nowrap', overflow: 'hidden', lineHeight: '22px' }}>{shown}</span>
      {more ? (
        <Button
          type="text"
          size="small"
          aria-label="查看全部"
          icon={<EyeOutlined />}
          onClick={() => setOpen(true)}
          style={{ width: 22, height: 22, padding: 0, flex: 'none' }}
        />
      ) : null}
      <Modal
        open={open}
        title={props.title}
        footer={null}
        onCancel={() => setOpen(false)}
        destroyOnClose
        styles={{ body: { maxHeight: '70vh', overflow: 'auto' } }}
      >
        {props.children}
      </Modal>
    </div>
  )
}

function OverflowList(props: { items: string[]; title: string; note?: string }) {
  const items = props.items.filter((it) => it.trim() !== '')
  const note = (props.note || '').trim()
  return (
    <CellPreview text={items.join('、')} title={props.title}>
      {items.map((it, i) => (
        <div key={i} style={{ wordBreak: 'break-all', padding: '4px 0' }}>{it}</div>
      ))}
      {note ? <div style={{ color: '#8c8c8c', marginTop: 8 }}>{note}</div> : null}
    </CellPreview>
  )
}

function OverflowText(props: { text: string; title: string }) {
  const text = props.text || ''
  return (
    <CellPreview text={text} title={props.title}>
      <div style={{ whiteSpace: 'pre-wrap', wordBreak: 'break-all' }}>{text}</div>
    </CellPreview>
  )
}

function ticketLink(text: string, onClick: () => void) {
  return (
    <Button
      type="link"
      onClick={onClick}
      style={{ padding: 0, height: 'auto', whiteSpace: 'normal', wordBreak: 'break-all', textAlign: 'left' }}
    >
      {text}
    </Button>
  )
}

export default function DdlReleaseCheck() {
  const navigate = useNavigate()
  const [rows, setRows] = useState<Row[]>([])
  const [loading, setLoading] = useState(false)
  const [ticketQ, setTicketQ] = useState('')
  const [statusQ, setStatusQ] = useState<string | undefined>(undefined)
  const [page, setPage] = useState(1)

  const shown = useMemo(() => {
    const q = ticketQ.trim().toLowerCase()
    return rows.filter((r) => {
      if (statusQ && r.conclusion !== statusQ) return false
      if (!q) return true
      return (r.test_ticket_no || '').toLowerCase().includes(q) || (r.prod_ticket_no || '').toLowerCase().includes(q)
    })
  }, [rows, ticketQ, statusQ])

  function load() {
    setLoading(true)
    api.get('/tickets/ddl-release-check', { silent: true })
      .then(({ data }) => setRows(data?.data || []))
      .catch(() => setRows([]))
      .finally(() => setLoading(false))
  }

  useEffect(() => { load() }, [])

  return (
    <div className="ops-page ddl-release-check" style={{ overflowX: 'hidden' }}>
      <style>{`
        .ddl-release-check .ant-table-wrapper,
        .ddl-release-check .ant-table-content,
        .ddl-release-check .ant-table-body {
          overflow-x: hidden !important;
        }
        .ddl-release-check table {
          table-layout: fixed;
          width: 100%;
        }
        .ddl-release-check .ant-table-cell {
          white-space: normal;
          text-overflow: clip;
          vertical-align: middle;
        }
      `}</style>
      <div style={{ display: 'flex', alignItems: 'center', marginBottom: 12, gap: 8, flexWrap: 'wrap' }}>
        <Input
          allowClear
          placeholder="工单号"
          style={{ width: 180 }}
          value={ticketQ}
          onChange={(e) => {
            setTicketQ(e.target.value)
            setPage(1)
          }}
        />
        <Select
          allowClear
          placeholder="状态"
          style={{ width: 160 }}
          value={statusQ}
          onChange={(v) => {
            setStatusQ(v)
            setPage(1)
          }}
          options={STATUSES.map((s) => ({ value: s, label: s }))}
        />
        <Button onClick={load}>刷新</Button>
        <div style={{ marginLeft: 'auto', color: '#646a73', fontSize: 13 }}>
          测试已执行的结构变更，对照生产是未提交、未执行还是已执行。这里不拦截发布。
        </div>
      </div>
      <Table
        tableLayout="fixed"
        rowKey="logical_sha"
        loading={loading}
        dataSource={shown}
        pagination={{ current: page, pageSize: 20, onChange: (p) => setPage(p) }}
        columns={[
          { title: '状态', dataIndex: 'conclusion', width: '11%', render: (v: string) => <Tag color={color[v] || 'blue'}>{v}</Tag> },
          {
            title: '测试工单', dataIndex: 'test_ticket_no', width: '13%',
            render: (v: string, r: Row) => ticketLink(v, () => navigate('/ops/tickets/' + r.test_ticket_id)),
          },
          {
            title: '生产工单', dataIndex: 'prod_ticket_no', width: '13%',
            render: (v: string, r: Row) => v ? ticketLink(v, () => navigate('/ops/tickets/' + r.prod_ticket_id)) : '未提交',
          },
          {
            title: '生产实例', width: '16%',
            render: (_: unknown, r: Row) => <OverflowList title="生产实例" items={r.prod_instances || []} />,
          },
          {
            title: '已落地/范围', width: '10%',
            render: (_: unknown, r: Row) => (r.conclusion === '历史已执行' ? '历史' : `${r.prod_done}/${r.prod_scope}`),
          },
          {
            title: '生产库', width: '16%',
            render: (_: unknown, r: Row) => {
              const historical = r.conclusion === '历史已执行'
              const items = (r.databases || []).map((db) => {
                const name = db.instance_name || ''
                const base = `${name}/${db.db_name}`
                if (historical || db.historical || db.landed) return base
                return `${base} 未落地`
              })
              return (
                <OverflowList
                  title="生产库"
                  items={items}
                  note={historical ? (r.history_note || '无逐库落地记录') : ''}
                />
              )
            },
          },
          {
            title: '逻辑 SHA', dataIndex: 'logical_sha', width: '10%',
            render: (v: string) => <OverflowText title="逻辑 SHA" text={v || ''} />,
          },
          {
            title: '语句', dataIndex: 'sql_snippet', width: '11%',
            render: (v: string) => <OverflowText title="语句" text={v || ''} />,
          },
        ]}
      />
    </div>
  )
}
