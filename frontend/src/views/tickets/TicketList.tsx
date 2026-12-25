import React, { useEffect, useRef, useState } from 'react'
import { useLocation, useNavigate, useSearchParams } from 'react-router-dom'
import { useAppSelector } from '../../store'
import { useTicketRefresh } from './useTicketRefresh'
import { formatTicketTime } from './ticketTime'
import { Button, Input, Pagination, Progress, Select, Space, Tag } from 'antd'
import ResponsiveTable from '../../components/ResponsiveTable'
import api from '../../api/request'
import { navigateToWorkOrderCreate } from '../../utils/workOrderDraft'
import { ddlProgressView } from './execProgress'

const TYPES = [
  { value: 'ddl', label: 'DDL' },
  { value: 'dml', label: '数据库操作' },
  { value: 'dql', label: '数据导出' },
  { value: 'dcl', label: '账号权限' },
  { value: 'client_access_apply', label: '客户端访问申请' },
  { value: 'resource_apply', label: '平台资源申请' },
  { value: 'kafka', label: 'Kafka' },
  { value: 'cdc_sync', label: 'CDC' },
  { value: 'archive', label: '数据归档' },
  { value: 'flashback', label: '闪回' },
  { value: 'migration', label: '数据迁移' },
  { value: 'mullang', label: '多语模版' },
  { value: 'createdb', label: '新增数据库' },
  { value: 'ha', label: '高可用变更' },
  { value: 'sr_cluster', label: 'StarRocks 集群变更' },
  { value: 'db_deploy', label: '数据库集群部署' },
  { value: 'dns_change', label: 'DNS 变更' },
]
const STATUSES = [
  { value: 'pending', label: '待审批' },
  { value: 'approved', label: '已通过' },
  { value: 'running', label: '执行中' },
  { value: 'rejected', label: '已驳回' },
  { value: 'canceled', label: '已撤销' },
  { value: 'executed', label: '已执行/已下载/已开通' },
  { value: 'failed', label: '执行失败' },
  { value: 'stopped', label: '已终止' },
]

function typeText(t: string) {
  return (
    {
      ddl: 'DDL',
      dml: 'DML',
      dql: '数据导出',
      dcl: '权限申请',
      kafka: 'Kafka',
      cdc_sync: 'CDC',
      archive: '数据归档',
      flashback: '闪回',
      migration: '数据迁移',
      mullang: '多语模版',
      createdb: '新增数据库',
      ha: '高可用变更',
      redis: 'Redis',
      sr_cluster: 'StarRocks 集群变更',
      db_deploy: '数据库集群部署',
      client_access_apply: '客户端访问申请',
      resource_apply: '平台资源申请',
      dns_change: 'DNS 变更',
      cloud_pg: '云 PostgreSQL 变更',
      cloud_mysql: '云 MySQL 变更',
      cloud_redis: '云 Redis 变更',
      cloud_kafka: '云 Kafka 变更',
      cloud_host: '云主机变更',
    }[t] ||
    t ||
    '-'
  )
}
function statusText(s: string, issueType?: string) {
  if (s === 'executed' && issueType === 'client_access_apply') return '已开通'
  if (s === 'executed' && issueType === 'dql') return '已下载'
  return (
    {
      pending: '待审批',
      approved: '已通过',
      running: '执行中',
      rejected: '已驳回',
      canceled: '已撤销',
      executed: '已执行',
      failed: '执行失败',
      stopped: '已终止',
    }[s] ||
    s ||
    '-'
  )
}
function statusColor(s: string) {
  if (s === 'approved' || s === 'executed') return 'success'
  if (s === 'rejected' || s === 'failed' || s === 'stopped') return 'error'
  if (s === 'pending') return 'warning'
  return 'default'
}

export default function TicketList() {
  const navigate = useNavigate()
  const location = useLocation()
  const reviewOnly = useAppSelector((s) => !!s.auth.user.impersonating && !s.auth.user.platform_admin)
  const tabActive = useAppSelector((s) => s.tabs.activeKey === location.pathname + location.search)
  const [searchParams] = useSearchParams()
  const [filters, setFilters] = useState({
    type: reviewOnly ? 'client_access_apply' : String(searchParams.get('type') || ''),
    status: '',
    q: '',
  })
  const [rows, setRows] = useState<any[]>([])
  const [loading, setLoading] = useState(false)
  const [page, setPage] = useState(1)
  const [pageSize, setPageSize] = useState(20)
  const [total, setTotal] = useState(0)
  const [serverPaged, setServerPaged] = useState(false)
  const requestId = useRef(0)

  async function load(next = filters, pageNo = 1, size = pageSize) {
    const id = ++requestId.current
    setLoading(true)
    try {
      const { data } = await api.get('/tickets', { params: { ...next, page: pageNo, page_size: size } })
      if (id !== requestId.current) return
      const list = data.data || []
      const paged = Boolean(data.paged)
      setRows(list)
      setServerPaged(paged)
      setTotal(paged ? Number(data.total || 0) : list.length)
      setPage(paged ? pageNo : 1)
      setPageSize(size)
    } catch (err: any) {
      if (id === requestId.current && [401, 403, 404].includes(err.response?.status)) {
        setRows([])
        setTotal(0)
      }
    } finally {
      if (id === requestId.current) setLoading(false)
    }
  }

  function reset() {
    const next = { type: reviewOnly ? 'client_access_apply' : '', status: '', q: '' }
    setFilters(next)
    load(next)
  }

  useTicketRefresh(tabActive, (firstPage) => {
    void load(filters, firstPage ? 1 : page, pageSize)
  })
  useEffect(() => () => { requestId.current++ }, [tabActive])

  const hasRunning = rows.some((r) => r.status === 'running')
  useEffect(() => {
    if (!tabActive || !hasRunning || loading) return
    let active = true
    const timer = window.setInterval(() => {
      const id = requestId.current
      const params = serverPaged ? { ...filters, page, page_size: pageSize } : filters
      api
        .get('/tickets', { params, silent: true })
        .then(({ data }) => {
          if (!active || id !== requestId.current) return
          const list = data.data || []
          setRows(list)
          if (data.paged) setTotal(Number(data.total || 0))
        })
        .catch(() => undefined)
    }, 3000)
    return () => {
      active = false
      window.clearInterval(timer)
    }
  }, [tabActive, hasRunning, loading, filters, serverPaged, page, pageSize])

  return (
    <div className="ops-page" style={{ overflow: 'auto' }}>
      <div style={{ display: 'flex', flexWrap: 'wrap', gap: 12, alignItems: 'center', marginBottom: 12 }}>
        {!reviewOnly && <Button onClick={() => navigate('/ops/ddl-release')}>DDL 版本管理</Button>}
        <span>工单类型：</span>
        <Select
          disabled={reviewOnly}
          allowClear
          placeholder="全部"
          style={{ width: 140 }}
          value={filters.type || undefined}
          onChange={(v) => setFilters((f) => ({ ...f, type: v || '' }))}
          options={TYPES}
        />
        <span>状态：</span>
        <Select
          allowClear
          placeholder="请选择状态"
          style={{ width: 140 }}
          value={filters.status || undefined}
          onChange={(v) => setFilters((f) => ({ ...f, status: v || '' }))}
          options={STATUSES}
        />
        <span>关键词：</span>
        <Input
          placeholder={reviewOnly ? '工单号' : '单号/库名/SQL 内容'}
          style={{ width: 180 }}
          value={filters.q}
          onChange={(e) => setFilters((f) => ({ ...f, q: e.target.value }))}
          onPressEnter={() => load()}
        />
        <Space>
          <Button type="primary" onClick={() => load()}>
            查询
          </Button>
          <Button onClick={reset}>重置</Button>
          {!reviewOnly && <>
            <Button onClick={() => navigateToWorkOrderCreate(navigate, 'ddl')}>DDL 提单</Button>
            <Button onClick={() => navigateToWorkOrderCreate(navigate, 'dml')}>DML 提单</Button>
            <Button onClick={() => navigate('/ops/dql')}>DQL 导出</Button>
          </>}
        </Space>
      </div>
      <p style={{ margin: '0 0 10px', color: '#b45309', fontSize: 13 }}>已提交工单超过 8 小时仍未审核完成，系统将自动取消。</p>
      <ResponsiveTable
        rowKey="id"
        loading={loading}
        dataSource={rows}
        size="small"
        bordered
        scroll={{ x: 1100 }}
        pagination={serverPaged ? false : {
          current: page,
          pageSize,
          total: rows.length,
          showSizeChanger: true,
          pageSizeOptions: ['10', '20', '50', '100'],
          showTotal: (t) => `共 ${t} 条`,
          onChange: (p, ps) => {
            setPage(p)
            setPageSize(ps)
          },
        }}
        columns={[
          { title: '单号', dataIndex: 'ticket_no', width: 160 },
          {
            title: '申请原因',
            dataIndex: 'description',
            width: 220,
            ellipsis: true,
            render: (_, r) => r.description || '-',
          },
          {
            title: '环境',
            dataIndex: 'env',
            width: 120,
            ellipsis: true,
            render: (_, r) => r.env || '-',
          },
          {
            title: '数据库类型',
            dataIndex: 'db_type',
            width: 120,
            ellipsis: true,
            render: (_, r) => r.db_type || '-',
          },
          { title: '类型', width: 110, render: (_, r) => typeText(r.issue_type) },
          {
            title: '租户',
            width: 120,
            ellipsis: true,
            render: (_, r) => r.tenant_name || r.tenant_id || '-',
          },
          { title: '库', dataIndex: 'db_name', ellipsis: true },
          {
            title: '状态',
            width: 160,
            render: (_, r) => {
              const view = r.issue_type === 'ddl' && r.status === 'running' ? ddlProgressView(r.exec_progress) : null
              return (
                <div>
                  <Tag color={statusColor(r.status)}>{statusText(r.status, r.issue_type)}</Tag>
                  {view ? (
                    <div style={{ marginTop: 4 }}>
                      <div style={{ fontSize: 12, color: '#4b5563' }}>{view.title}</div>
                      <Progress
                        percent={view.indeterminate ? 0 : view.percent}
                        showInfo={false}
                        status="active"
                        strokeColor={view.indeterminate ? undefined : undefined}
                        size="small"
                      />
                    </div>
                  ) : null}
                </div>
              )
            },
          },
          { title: '提交人', dataIndex: 'submitter_name', width: 120 },
          { title: '审批人', dataIndex: 'assigned_to', width: 120 },
          {
            title: '创建时间', dataIndex: 'created_at', width: 260,
            onCell: () => ({ style: { whiteSpace: 'nowrap' } }),
            render: (v: string) => formatTicketTime(v),
          },
          {
            title: '操作',
            width: 90,
            fixed: 'right',
            render: (_, r) => (
              <Button type="link" onClick={() => navigate('/ops/tickets/' + r.id)}>
                详情
              </Button>
            ),
          },
        ]}
      />
      {serverPaged ? (
        <Pagination
          style={{ marginTop: 12, textAlign: 'right' }}
          current={page}
          pageSize={pageSize}
          total={total}
          showSizeChanger
          pageSizeOptions={['10', '20', '50', '100']}
          showTotal={(t) => `共 ${t} 条`}
          onChange={(p, ps) => {
            void load(filters, p, ps)
          }}
        />
      ) : null}
    </div>
  )
}
