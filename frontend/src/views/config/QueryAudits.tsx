import React, { useEffect, useRef, useState } from 'react'
import { Button, DatePicker, Input, Modal, Pagination, Select, Tag, Typography, message } from 'antd'
import dayjs from 'dayjs'
import ResponsiveTable from '../../components/ResponsiveTable'
import api from '../../api/request'
import { auditTimeParams, type AuditRange, type AuditTimeParams } from './queryAuditTime'
import './LoginLogs.css'

interface AuditRow {
  id?: string
  created_at?: string
  username?: string
  display_name?: string
  kind?: string
  instance_name?: string
  db_type?: string
  target?: string
  statement?: string
  success?: boolean
  message?: string
  row_count?: number
  elapsed_ms?: number
  ip?: string
  client_type?: string
  token_id?: string
}

const PAGE_SIZE = 10
const STATEMENT_PREVIEW_LEN = 80
const RANGE_TIME = { defaultOpenValue: [dayjs().startOf('day'), dayjs().endOf('day').millisecond(0)] }

function isLongStatement(s?: string) {
  const v = (s || '').trim()
  if (!v) return false
  return v.length > STATEMENT_PREVIEW_LEN || /[\r\n]/.test(v)
}

function previewStatement(s?: string) {
  const v = (s || '').replace(/\s+/g, ' ').trim()
  if (v.length <= STATEMENT_PREVIEW_LEN) return v
  return `${v.slice(0, STATEMENT_PREVIEW_LEN)}…`
}

const KIND_LABEL: Record<string, string> = {
  db: '数据库',
  kafka: 'Kafka',
  redis: 'Redis',
  notify: '通知',
  schema_compare: '表结构比较',
}

function fmtTime(v?: string) {
  if (!v) return '-'
  const d = new Date(v)
  if (Number.isNaN(d.getTime())) return v
  const p = (n: number) => String(n).padStart(2, '0')
  return `${d.getFullYear()}-${p(d.getMonth() + 1)}-${p(d.getDate())} ${p(d.getHours())}:${p(d.getMinutes())}:${p(d.getSeconds())}`
}

export default function QueryAudits() {
  const [rows, setRows] = useState<AuditRow[]>([])
  const [total, setTotal] = useState(0)
  const [loading, setLoading] = useState(false)
  const [username, setUsername] = useState('')
  const [selects, setSelects] = useState({ kind: '', success: '', clientType: '' })
  const [q, setQ] = useState('')
  const [range, setRange] = useState<AuditRange>(null)
  const [appliedTime, setAppliedTime] = useState<AuditTimeParams>({})
  const latestRequest = useRef(0)
  const [page, setPage] = useState(1)
  const [detail, setDetail] = useState<AuditRow | null>(null)

  async function load(nextPage: number, time: AuditTimeParams, selected = selects) {
    const request = ++latestRequest.current
    setLoading(true)
    try {
      const { data } = await api.get('/query-audits', {
        params: {
          username: username.trim() || undefined,
          kind: selected.kind || undefined,
          success: selected.success || undefined,
          client_type: selected.clientType || undefined,
          q: q.trim() || undefined,
          ...time,
          page: nextPage,
          page_size: PAGE_SIZE,
        },
      })
      if (request !== latestRequest.current) return
      setPage(nextPage)
      setAppliedTime(time)
      setRows(data.data || [])
      setTotal(data.total || 0)
      setDetail(null)
    } catch {
      // 请求拦截器已提示错误，保留上次成功的结果和页码。
    } finally {
      if (request === latestRequest.current) setLoading(false)
    }
  }

  function reload(selected = selects) {
    const time = auditTimeParams(range)
    if ('error' in time) {
      message.warning(time.error)
      return
    }
    void load(1, time, selected)
  }

  function changeSelect(key: keyof typeof selects, value?: string) {
    const next = { ...selects, [key]: value || '' }
    setSelects(next)
    reload(next)
  }

  useEffect(() => {
    void load(1, {})
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [])

  return (
    <div className="ops-page">
      <p className="hint">记录数据库查询、Kafka 拉消息、Redis 命令、表结构比较，以及工单待审批通知的发送结果。仅管理员可查看。</p>
      <div className="toolbar">
        <Input
          allowClear
          placeholder="用户名"
          style={{ width: 140 }}
          value={username}
          onChange={(e) => setUsername(e.target.value)}
          onPressEnter={() => reload()}
        />
        <Select
          allowClear
          placeholder="类型"
          style={{ width: 120 }}
          value={selects.kind || undefined}
          onChange={(v) => changeSelect('kind', v)}
          options={[
            { value: 'db', label: '数据库' },
            { value: 'kafka', label: 'Kafka' },
            { value: 'redis', label: 'Redis' },
            { value: 'notify', label: '通知' },
            { value: 'schema_compare', label: '表结构比较' },
          ]}
        />
        <Select
          allowClear
          placeholder="结果"
          style={{ width: 120 }}
          value={selects.success || undefined}
          onChange={(v) => changeSelect('success', v)}
          options={[
            { value: 'true', label: '成功' },
            { value: 'false', label: '失败' },
          ]}
        />
        <Select
          allowClear
          placeholder="客户端"
          style={{ width: 130 }}
          value={selects.clientType || undefined}
          onChange={(v) => changeSelect('clientType', v)}
          options={[
            { value: 'browser', label: 'browser' },
            { value: 'mcp', label: 'mcp' },
            { value: 'cli', label: 'cli' },
            { value: 'local_ai', label: 'local_ai' },
            { value: 'machine', label: 'machine' },
            { value: 'notify', label: '通知' },
          ]}
        />
        <Input
          allowClear
          placeholder="语句关键字"
          style={{ width: 220 }}
          value={q}
          onChange={(e) => setQ(e.target.value)}
          onPressEnter={() => reload()}
        />
        <div style={{ display: 'flex', flexWrap: 'wrap', gap: 8, maxWidth: '100%' }}>
          <DatePicker.RangePicker
            allowClear
            showTime={RANGE_TIME}
            format="YYYY-MM-DD HH:mm:ss"
            placeholder={['开始时间', '结束时间']}
            style={{ width: 380, maxWidth: '100%' }}
            order={false}
            value={range}
            onCalendarChange={setRange}
          />
          <Button type="primary" onClick={() => reload()}>
            查询
          </Button>
        </div>
      </div>
      <div className="ops-table">
        <ResponsiveTable
          rowKey={(r) => r.id || `${r.created_at}-${r.username}-${r.statement}`}
          dataSource={rows}
          loading={loading}
          bordered
          pagination={false}
          scroll={{ y: '100%', x: 1640 }}
          style={{ height: '100%' }}
          columns={[
            { title: '时间', dataIndex: 'created_at', width: 180, render: (v) => fmtTime(v) },
            {
              title: '用户',
              width: 140,
              render: (_, row) => row.display_name || row.username || '-',
            },
            {
              title: '类型',
              dataIndex: 'kind',
              width: 90,
              render: (v: string) => KIND_LABEL[v] || v || '-',
            },
            {
              title: '客户端',
              dataIndex: 'client_type',
              width: 90,
              render: (v: string) => (v === 'notify' ? '通知' : v || 'browser'),
            },
            {
              title: '令牌',
              dataIndex: 'token_id',
              width: 140,
              ellipsis: true,
              render: (v: string) => v || '—',
            },
            { title: '实例', dataIndex: 'instance_name', width: 140, ellipsis: true },
            { title: '目标', dataIndex: 'target', width: 140, ellipsis: true },
            {
              title: '说明',
              dataIndex: 'message',
              width: 220,
              ellipsis: true,
              render: (v: string) => v || '-',
            },
            {
              title: '语句',
              dataIndex: 'statement',
              ellipsis: true,
              render: (v: string, row) => {
                if (!v) return '-'
                if (!isLongStatement(v)) return v
                return (
                  <Typography.Link onClick={() => setDetail(row)}>{previewStatement(v)}</Typography.Link>
                )
              },
            },
            {
              title: '结果',
              width: 80,
              render: (_, row) => (
                <Tag color={row.success ? 'success' : 'error'}>{row.success ? '成功' : '失败'}</Tag>
              ),
            },
            { title: '行数', dataIndex: 'row_count', width: 70 },
            {
              title: '耗时',
              dataIndex: 'elapsed_ms',
              width: 80,
              render: (v: number) => (v != null ? `${v} ms` : '-'),
            },
            { title: 'IP', dataIndex: 'ip', width: 130 },
          ]}
        />
      </div>
      <div className="pager">
        <Pagination
          current={page}
          pageSize={PAGE_SIZE}
          total={total}
          showSizeChanger={false}
          showTotal={(t) => `共 ${t} 条`}
          onChange={(p) => void load(p, appliedTime)}
        />
      </div>
      <Modal
        title="查询语句"
        open={!!detail}
        onCancel={() => setDetail(null)}
        footer={null}
        width={720}
      >
        {detail ? (
          <div>
            {detail.message ? <p className="hint">{detail.message}</p> : null}
            <pre style={{ whiteSpace: 'pre-wrap', wordBreak: 'break-word', margin: 0 }}>
              {detail.statement || '-'}
            </pre>
          </div>
        ) : null}
      </Modal>
    </div>
  )
}
