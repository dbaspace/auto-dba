import React, { useEffect, useLayoutEffect, useMemo, useRef, useState } from 'react'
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
  test_tickets?: { ticket_no: string; ticket_id: string }[]
  prod_ticket_no?: string
  prod_ticket_id?: string
  prod_tickets?: { ticket_no: string; ticket_id: string }[]
  test_submitter?: string
  test_created_at?: string
  sql_snippet: string
  prod_instances: string[]
  prod_scope: number
  prod_done: number
  databases?: DBRow[]
  history_note?: string
  service_names?: string[]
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

function ProdTickets(props: { tickets: { ticket_no: string; ticket_id: string }[]; title: string; onOpen: (id: string) => void }) {
  const box = useRef<HTMLDivElement>(null)
  const [overflow, setOverflow] = useState(false)
  const [open, setOpen] = useState(false)
  const tickets = props.tickets.filter((t) => (t.ticket_no || '').trim() !== '')
  const key = tickets.map((t) => t.ticket_id || t.ticket_no).join('|')

  useLayoutEffect(() => {
    const el = box.current
    if (!el) return
    const measure = () => setOverflow(el.scrollWidth > el.clientWidth + 1)
    measure()
    if (typeof ResizeObserver === 'undefined') return
    const ro = new ResizeObserver(measure)
    ro.observe(el)
    return () => ro.disconnect()
  }, [key])

  if (!tickets.length) return <>未提交</>
  const link = (t: { ticket_no: string; ticket_id: string }) => (
    <Button
      type="link"
      onClick={() => t.ticket_id && props.onOpen(t.ticket_id)}
      style={{ padding: 0, height: 22, lineHeight: '22px', whiteSpace: 'nowrap' }}
    >
      {t.ticket_no}
    </Button>
  )
  return (
    <div style={{ display: 'flex', alignItems: 'center', gap: 4, minWidth: 0 }}>
      <div ref={box} style={{ flex: 1, minWidth: 0, overflow: 'hidden', whiteSpace: 'nowrap', height: 22 }}>
        {tickets.map((t, i) => (
          <span key={t.ticket_id || t.ticket_no}>
            {i ? '、' : ''}
            {link(t)}
          </span>
        ))}
      </div>
      {overflow ? (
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
      >
        {tickets.map((t) => (
          <div key={t.ticket_id || t.ticket_no} style={{ padding: '4px 0' }}>{link(t)}</div>
        ))}
      </Modal>
    </div>
  )
}

export default function DdlReleaseCheck() {
  const navigate = useNavigate()
  const [rows, setRows] = useState<Row[]>([])
  const [loading, setLoading] = useState(false)
  const [ticketQ, setTicketQ] = useState('')
  const [statusQ, setStatusQ] = useState<string | undefined>(undefined)
  const [creatorQ, setCreatorQ] = useState('')
  const [page, setPage] = useState(1)

  const shown = useMemo(() => {
    const q = ticketQ.trim().toLowerCase()
    const creator = creatorQ.trim().toLowerCase()
    return rows.filter((r) => {
      if (statusQ && r.conclusion !== statusQ) return false
      if (creator && !(r.test_submitter || '').toLowerCase().includes(creator)) return false
      if (!q) return true
      const tickets = [
        r.test_ticket_no || '',
        r.prod_ticket_no || '',
        ...(r.test_tickets || []).map((t) => t.ticket_no || ''),
        ...(r.prod_tickets || []).map((t) => t.ticket_no || ''),
      ]
      return tickets.some((no) => no.toLowerCase().includes(q))
    })
  }, [rows, ticketQ, statusQ, creatorQ])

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
        <Input
          allowClear
          placeholder="创建者"
          style={{ width: 160 }}
          value={creatorQ}
          onChange={(e) => {
            setCreatorQ(e.target.value)
            setPage(1)
          }}
        />
        <Button onClick={load}>刷新</Button>
        <div style={{ marginLeft: 'auto', color: '#646a73', fontSize: 13 }}>
          测试已执行的结构变更，对照生产是未提交、未执行还是已执行。这里不拦截发布。
        </div>
      </div>
      <Table
        tableLayout="fixed"
        rowKey={(r) => `${r.logical_sha}|${(r.test_tickets && r.test_tickets.length ? r.test_tickets : [{ ticket_id: r.test_ticket_id }]).map((t) => t.ticket_id).join(',')}`}
        loading={loading}
        dataSource={shown}
        pagination={{ current: page, pageSize: 20, onChange: (p) => setPage(p) }}
        columns={[
          { title: '状态', dataIndex: 'conclusion', width: '11%', render: (v: string) => <Tag color={color[v] || 'blue'}>{v}</Tag> },
          {
            title: '测试工单', width: '13%',
            render: (_: unknown, r: Row) => {
              const tickets = (r.test_tickets && r.test_tickets.length)
                ? r.test_tickets
                : (r.test_ticket_no ? [{ ticket_no: r.test_ticket_no, ticket_id: r.test_ticket_id || '' }] : [])
              return <ProdTickets title="测试工单" tickets={tickets} onOpen={(id) => navigate('/ops/tickets/' + id)} />
            },
          },
          {
            title: '生产工单', width: '12%',
            render: (_: unknown, r: Row) => {
              const tickets = (r.prod_tickets && r.prod_tickets.length)
                ? r.prod_tickets
                : (r.prod_ticket_no ? [{ ticket_no: r.prod_ticket_no, ticket_id: r.prod_ticket_id || '' }] : [])
              return <ProdTickets title="生产工单" tickets={tickets} onOpen={(id) => navigate('/ops/tickets/' + id)} />
            },
          },
          {
            title: '服务', width: '8%',
            render: (_: unknown, r: Row) => <OverflowText title="服务" text={(r.service_names || []).join('、')} />,
          },
          {
            title: '生产实例', width: '14%',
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
            title: '语句', dataIndex: 'sql_snippet', width: '9%',
            render: (v: string) => <OverflowText title="语句" text={v || ''} />,
          },
          {
            title: '创建者', dataIndex: 'test_submitter', width: '8%',
            render: (v: string) => v || '—',
          },
          {
            title: '创建时间', dataIndex: 'test_created_at', width: '11%',
            render: (v: string) => v || '—',
          },
        ]}
      />
    </div>
  )
}
