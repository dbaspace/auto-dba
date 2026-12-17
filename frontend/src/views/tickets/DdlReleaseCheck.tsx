import { EyeOutlined } from '@ant-design/icons'
import type { TableProps } from 'antd'
import React, { useMemo, useState } from 'react'
import { useLocation, useNavigate } from 'react-router-dom'
import { Alert, Button, Drawer, Input, Modal, Popover, Select, Space, Table, Tag, Typography } from 'antd'
import api from '../../api/request'

import ReleaseVersions from './ReleaseVersions'
import { useAppSelector } from '../../store'
import { collectPaths, pathAllowed } from '../../constants/routes'
import ReleaseActions, { StatusCorrection } from './ReleaseActions'
import {
  canPrepare,
  ProductionDB,
  previewField,
  correctionHint,
  targetProgress,
  coverage,
  labels,
  Release,
  statusOf,
  summarize,
  TicketRef,
} from './ddlRelease'
import './DdlReleaseCheck.css'

function ScrollableList({ children }: React.PropsWithChildren) {
  const host = React.useRef<HTMLDivElement>(null)
  const [scroll, setScroll] = useState({ left: 0, max: 0 })
  const viewport = () => host.current?.querySelector<HTMLElement>('.ant-table-content')
  React.useLayoutEffect(() => {
    const el = viewport()
    if (!el) return
    const sync = () => {
      const left = Math.round(el.scrollLeft)
      const max = Math.max(0, el.scrollWidth - el.clientWidth)
      setScroll((prev) => (prev.left === left && prev.max === max ? prev : { left, max }))
    }
    const observer = new ResizeObserver(sync)
    observer.observe(el)
    const table = el.querySelector('table')
    if (table) observer.observe(table)
    el.addEventListener('scroll', sync)
    sync()
    return () => {
      observer.disconnect()
      el.removeEventListener('scroll', sync)
    }
  }, [])
  const move = (direction: number) => {
    const el = viewport()
    if (el) el.scrollLeft += direction * Math.round(el.clientWidth * 0.65)
  }
  return (
    <div className="ddl-grid" ref={host}>
      {scroll.max > 0 && (
        <div className="ddl-scroll">
          <Button size="small" aria-label="向左滚动" disabled={scroll.left <= 0} onClick={() => move(-1)}>
            ←
          </Button>
          <input
            type="range"
            aria-label="左右滚动变更列表"
            min={0}
            max={scroll.max}
            value={scroll.left}
            onChange={(e) => {
              const el = viewport()
              if (el) el.scrollLeft = e.currentTarget.valueAsNumber
            }}
          />
          <Button size="small" aria-label="向右滚动" disabled={scroll.left >= scroll.max} onClick={() => move(1)}>
            →
          </Button>
        </div>
      )}
      {children}
    </div>
  )
}

const tone = (s: string) =>
  ({
    已上线: 'green',
    生产已执行: 'cyan',
    执行失败: 'red',
    部分执行: 'orange',
    待核实: 'orange',
    执行中: 'blue',
    待执行: 'gold',
    待审批: 'blue',
  })[s] || 'default'

function Tickets({ items, full = false }: { items?: TicketRef[]; full?: boolean }) {
  const navigate = useNavigate()
  if (!items?.length) return <>—</>
  return (
    <Space wrap size={4}>
      {(full ? items : items.slice(0, 1)).map((t) => (
        <Button
          disabled={t.restricted}
          key={t.ticket_id}
          type="link"
          size="small"
          style={{
            padding: 0,
            ...(full ? { whiteSpace: 'normal', height: 'auto', textAlign: 'left', overflowWrap: 'anywhere' } : {}),
          }}
          onClick={() => navigate('/ops/tickets/' + t.ticket_id)}
        >
          {t.ticket_no}
          {full && ' · ' + [t.env, t.submitter, t.created].filter(Boolean).join(' · ')}
          {full && t.status ? ' · ' + (labels[t.status] || t.status) : ''}
        </Button>
      ))}
      {!full && items.length > 1 && <Tag title="在详情中查看全部">+{items.length - 1}</Tag>}
    </Space>
  )
}

type Response = {
  total: number
  page: number
  counts: Record<string, number>
  tenants: Record<string, string>
  envs?: string[]
  services?: string[]

  global: boolean
  view: string
  manage: boolean
  correct: boolean
  targets?: ProductionDB[]
  user: string
  data: Release[]
  limit: number
  scanned: number
  audit: boolean
}
const blank = {
  view: '',
  tenant: '',
  env: '',
  link: '',
  version: '',
  ticket: '',
  db: '',
  text: '',
  creator: '',
  service: '',
  status: '',
  start: '',
  end: '',
}

export default function DdlReleaseCheck() {
  const location = useLocation()
  const navigate = useNavigate()
  const ddlAllowed = pathAllowed('/ops/ddl', collectPaths(useAppSelector((s) => s.auth.menus)))
  const [query, set] = useState({ ...blank, ticket: new URLSearchParams(location.search).get('ticket') || '' })
  const [result, setResult] = useState<Response>()
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState(false)
  const [batch, setBatch] = useState<Release[]>()
  const [editing, edit] = useState<{ row: Release; initial: string }>()
  const [selected, select] = useState('')
  const [page, setPage] = useState(1)
  const request = React.useRef(0)
  async function load() {
    const id = ++request.current
    setBusy(true)
    try {
      const res = await api.get('/tickets/ddl-release-check', {
        silent: true,
        params: { ...query, page },
      })
      if (id !== request.current) return
      setResult(res.data)
      const deepLink = new URLSearchParams(location.search).get('ticket')
      if (deepLink && query.ticket === deepLink && openTicket.current === deepLink && res.data.data?.length === 1) {
        select(res.data.data[0].test_ticket_id)
        openTicket.current = ''
      }
      setError(false)
    } catch {
      if (id === request.current) {
        setResult(undefined)
        setError(true)
        select('')
        edit(undefined)
        setBatch(undefined)
      }
    } finally {
      if (id === request.current) setBusy(false)
    }
  }
  const active = useAppSelector((s) => s.tabs.activeKey)
  const openTicket = React.useRef('')
  React.useEffect(() => {
    const ticket = new URLSearchParams(location.search).get('ticket') || ''
    openTicket.current = ticket
    set({ ...blank, ticket, view: ticket ? 'all' : '' })
    setPage(1)
    select('')
  }, [location.search])
  React.useEffect(() => {
    if (active.split('?')[0] !== '/ops/ddl-release') return
    setBusy(true)
    const timer = window.setTimeout(() => void load(), 220)
    return () => {
      window.clearTimeout(timer)
      request.current++
    }
  }, [active, query, page])
  const rows = useMemo(
    () =>
      (result?.data || []).map((row) => ({
        ...row,
        ...(row.restricted ? { summary: '仅摘要可见', object: '—' } : summarize(row.sql_snippet)),
        state: statusOf(row),
      })),
    [result],
  )
  const canCorrect = result?.correct && !error && !busy
  const detail = rows.find((r) => r.test_ticket_id === selected)
  const hint =
    detail && result && !error && detail.state === '待核实' ? correctionHint(detail, result.correct, result.audit) : ''
  const services = result?.global || !!result?.services?.length || !!query.service
  const change = (key: keyof typeof blank, value?: string) => {
    set((prev) => ({ ...prev, [key]: value || '' }))
    setPage(1)
  }
  const [field, setField] = useState<{ title: string; value: string }>()
  React.useEffect(() => setField(undefined), [result, active])
  const textColumn = (title: string, getValue: (row: (typeof rows)[number]) => string | undefined) => ({
    title,
    width: 156,
    render: (_: unknown, row: (typeof rows)[number]) => {
      const value = getValue(row)
      if (!value) return '—'
      const preview = previewField(value)
      if (preview === value) return value
      return (
        <span className="ddl-preview">
          <span>{preview}</span>
          <Button
            type="link"
            size="small"
            icon={<EyeOutlined />}
            aria-label={'查看完整' + title}
            title={'查看完整' + title}
            onClick={() => setField({ title, value })}
          />
        </span>
      )
    },
  })
  const shown = rows
  const columns: NonNullable<TableProps<(typeof rows)[number]>['columns']> = [
    {
      title: '上线状态 / 操作',
      width: 155,
      fixed: 'left',
      render: (_, r) => (
        <div className="ddl-state">
          <Tag title={r.reasons?.join('；')} color={tone(r.state)}>
            {r.state}
            {r.override ? ' · 人工' : ''}
          </Tag>
          <Space size={0}>
            <Button size="small" type="link" onClick={() => select(r.test_ticket_id)}>
              详情
            </Button>
            {canCorrect && r.writable && (r.kind !== 'prod' || r.prod_tickets?.[0]?.status === 'executed') && (
              <Button size="small" type="link" onClick={() => edit({ row: r, initial: '' })}>
                修正状态
              </Button>
            )}
          </Space>
        </div>
      ),
    },
    { title: '测试 / 来源工单', width: 184, render: (_, r) => <Tickets items={r.test_tickets} /> },
    { title: '生产工单', width: 184, render: (_, r) => <Tickets items={r.prod_tickets} /> },
    {
      title: '当前生产覆盖',
      width: 202,
      render: (_, r) => (
        <Button type="link" style={{ padding: 0 }} onClick={() => select(r.test_ticket_id)}>
          {coverage(r)}
          {r.new_targets?.length ? <Tag color="orange">新增 {r.new_targets.length}</Tag> : null}
        </Button>
      ),
    },
    textColumn('数据库', (r) => r.test_db),
    textColumn('首条变更对象', (r) => r.object),
    textColumn('变更摘要', (r) => (r.restricted ? '仅摘要' : r.summary)),
    ...(result?.global ? [textColumn('租户', (r) => r.tenant)] : []),
    ...(services ? [textColumn('关联服务', (r) => r.service_names?.join('、'))] : []),
    textColumn('发布版本', (r) => r.release_version),
    { title: '关联情况', width: 122, dataIndex: 'link_state' },
    textColumn('提交人', (r) =>
      [...new Set([...r.test_tickets, ...(r.prod_tickets || [])].map((t) => t.submitter).filter(Boolean))].join('、'),
    ),
    textColumn('最近提交时间', (r) =>
      [...r.test_tickets, ...(r.prod_tickets || [])]
        .map((t) => t.created || '')
        .sort()
        .at(-1),
    ),
  ]
  const pending = shown.filter(
    (r) =>
      r.writable &&
      (r.kind !== 'prod' || r.prod_tickets?.[0]?.status === 'executed') &&
      !r.override &&
      ['待核实', '生产已执行', '历史已执行'].includes(r.state),
  )
  const counts = new Map(Object.entries(result?.counts || {}))
  const extraCount = [
    query.tenant,
    query.env,
    query.link,
    query.version,
    query.creator,
    query.service,
    query.start || query.end,
  ].filter(Boolean).length
  const searchInput = (key: 'ticket' | 'db' | 'text' | 'creator' | 'version', label: string) => (
    <Input
      allowClear
      aria-label={label}
      placeholder={label}
      value={query[key]}
      onChange={(e) => change(key, e.target.value)}
    />
  )
  return (
    <div className="ops-page ddl-board">
      <div className="ddl-filters">
        <Space size={4}>
          {[
            ['mine', '我的提交'],
            ['all', '全部变更'],
          ].map(([v, title]) => (
            <Button
              key={v}
              type={(query.view || result?.view) === v ? 'primary' : 'default'}
              onClick={() => {
                change('view', v)
                select('')
              }}
            >
              {title}
            </Button>
          ))}
        </Space>
        {searchInput('ticket', '测试 / 生产工单号')}
        {searchInput('db', '数据库')}
        {searchInput('text', '表名 / SQL')}
        <Popover
          trigger="click"
          placement="bottomRight"
          title="更多筛选"
          content={
            <div className="ddl-extra">
              {result?.global && (
                <Select
                  allowClear
                  showSearch
                  optionFilterProp="label"
                  style={{ width: '100%' }}
                  placeholder="全部租户"
                  value={query.tenant || undefined}
                  onChange={(v) => change('tenant', v)}
                  options={Object.entries(result.tenants || {}).map(([value, label]) => ({
                    value,
                    label,
                  }))}
                />
              )}
              <Select
                allowClear
                showSearch
                style={{ width: '100%' }}
                placeholder="全部环境"
                value={query.env || undefined}
                onChange={(v) => change('env', v)}
                options={(result?.envs || []).map((value) => ({ value }))}
              />
              <Select
                allowClear
                style={{ width: '100%' }}
                placeholder="关联情况"
                value={query.link || undefined}
                onChange={(v) => change('link', v)}
                options={['已关联', '关联待确认', '未关联生产', '未关联测试', '环境未识别'].map((value) => ({ value }))}
              />
              {searchInput('version', '发布版本')}
              {searchInput('creator', '提交人')}
              {services && (
                <Select
                  allowClear
                  showSearch
                  placeholder="关联服务"
                  style={{ width: '100%' }}
                  value={query.service || undefined}
                  onChange={(v) => change('service', v)}
                  options={(result?.services || []).map((value) => ({ value }))}
                />
              )}
              <div className="ddl-dates">
                <span>提交日期</span>
                {(['start', 'end'] as const).map((k) => (
                  <Input
                    key={k}
                    type="date"
                    aria-label={k === 'start' ? '开始日期' : '结束日期'}
                    value={query[k]}
                    onChange={(e) => change(k, e.target.value)}
                  />
                ))}
              </div>
            </div>
          }
        >
          <Button type={extraCount ? 'primary' : 'default'}>更多筛选{extraCount ? ' · ' + extraCount : ''}</Button>
        </Popover>
        <Button
          onClick={() => {
            set({ ...blank, view: query.view })
            setPage(1)
          }}
        >
          重置
        </Button>
        <Button onClick={load} loading={busy}>
          刷新
        </Button>
      </div>
      {batch && result?.correct && !error && (
        <StatusCorrection rows={batch} initial="" close={() => setBatch(undefined)} reload={load} />
      )}
      {error && <Alert type="error" showIcon message={result ? '刷新失败，当前显示上次结果' : '加载失败，请重试'} />}
      <div className="ddl-counts">
        {' '}
        {canCorrect && pending.length > 0 && (
          <Button onClick={() => setBatch(pending)}>本页核查 · {pending.length}</Button>
        )}
        {[['', result?.scanned || 0] as const, ...counts].map(([state, n]) => (
          <Button
            key={state}
            type={query.status === state ? 'primary' : 'default'}
            onClick={() => change('status', state)}
          >
            {state || '全部状态'} · {n}
          </Button>
        ))}
        {query.status && !counts.has(query.status) && (
          <Button onClick={() => change('status')}>{query.status} · 0 ×</Button>
        )}
      </div>
      <Typography.Text type="secondary">
        同一变更关联的工单合并展示。只反映执行记录，不校验实时库结构，不改变发布门禁。
      </Typography.Text>
      {field && (
        <Modal open title={field.title} onCancel={() => setField(undefined)} width={720} footer={null}>
          <Typography.Paragraph className="ddl-full-field" copyable={{ text: field.value }}>
            {field.value}
          </Typography.Paragraph>
        </Modal>
      )}
      <ScrollableList>
        <Table
          size="middle"
          rowKey="test_ticket_id"
          loading={busy}
          dataSource={shown}
          scroll={{ x: columns.reduce((sum, column) => sum + Number(column.width), 0) }}
          tableLayout="fixed"
          locale={{ emptyText: error ? '数据不可用' : '当前范围没有匹配的工单' }}
          pagination={{
            current: result?.page || page,
            total: result?.total || 0,
            showTotal: (n) => n + ' 条变更',
            pageSize: 20,
            showSizeChanger: false,
            onChange: setPage,
          }}
          columns={columns}
        />
      </ScrollableList>{' '}
      {editing && result?.correct && !error && (
        <StatusCorrection rows={[editing.row]} initial={editing.initial} close={() => edit(undefined)} reload={load} />
      )}
      <Drawer title="DDL 变更详情" width={760} open={!!detail} onClose={() => select('')}>
        {detail && (
          <div className="ddl-info">
            <div>
              <Tag color={tone(detail.state)}>{detail.state}</Tag>
              {detail.engine} · {detail.test_db} · {detail.object}
            </div>
            <div>
              {detail.tenant} · {detail.link_state}　发布意图　{detail.intent || '正常'}　发布版本　
              {detail.release_version || '未关联'}
            </div>
            <div>
              匹配方式　{detail.method} ·{' '}
              {detail.mapping?.length
                ? '按已配置的生产库映射'
                : detail.prefix
                  ? '分库前缀 ' + detail.prefix
                  : detail.prod_tickets?.length
                    ? '按同名库及生产工单目标估算'
                    : '按同名库估算'}
            </div>
            {detail.override && (
              <Alert
                type="info"
                message={'人工确认 · ' + detail.override + '（系统判定 ' + detail.auto_status + '）'}
                description={detail.events
                  ?.filter((e) => e.test_id === detail.test_ticket_id && e.kind === 'status_override')
                  .slice(-1)
                  .map((e) => [e.actor, e.at, e.reason].join(' · '))
                  .join('')}
              />
            )}
            {detail.reasons?.map((reason) => (
              <Alert key={reason} type={detail.override ? 'info' : 'warning'} message={reason} />
            ))}
            {hint && !detail.restricted && <Alert type="info" showIcon message={hint} />}
            {detail.link_state === '关联待确认' && !detail.override && !hint && (
              <Typography.Text type="secondary">
                刷新只会重算匹配结果。核对测试和生产工单后，可确认关联，或仅修正当前变更的上线状态。
              </Typography.Text>
            )}
            <Space wrap>
              <Button loading={busy} onClick={load}>
                刷新匹配结果
              </Button>
              {canCorrect &&
                detail.writable &&
                (detail.kind !== 'prod' || detail.prod_tickets?.[0]?.status === 'executed') && (
                  <>
                    <Button onClick={() => edit({ row: detail, initial: '' })}>修正状态</Button>
                    {detail.override ? (
                      <Button onClick={() => edit({ row: detail, initial: '恢复自动判定' })}>恢复自动判定</Button>
                    ) : (
                      detail.state !== '已上线' && (
                        <Button type="primary" onClick={() => edit({ row: detail, initial: '已上线' })}>
                          确认已上线
                        </Button>
                      )
                    )}
                  </>
                )}
            </Space>
            <div>关联服务　{detail.service_names?.join('、') || '—'}</div>
            <div>
              {detail.kind === 'other' ? '来源工单' : '测试工单'}　
              <Tickets full items={detail.test_tickets} />
            </div>
            <div>
              生产工单　
              <Tickets full items={detail.prod_tickets} />
            </div>
            {result && !error && (
              <ReleaseActions
                key={detail.test_ticket_id}
                row={detail}
                manage={result.manage && !!detail.writable}
                targets={result.targets || []}
                reload={load}
              />
            )}
            <strong>当前生产覆盖　{coverage(detail)}</strong>
            {detail.snapshot && (
              <div>
                发布时覆盖　{detail.snapshot.done || 0}/{detail.snapshot.scope?.length} · {detail.snapshot.at}
              </div>
            )}
            {!!detail.new_targets?.length && (
              <Alert
                type="warning"
                message="发布后新增目标，请核实是否需要补充变更"
                description={detail.new_targets.join('、')}
              />
            )}
            {!!detail.other?.length && (
              <details>
                <summary>测试及其他非生产环境 · {detail.other.length} 个库（不计入生产覆盖）</summary>
                {detail.other.map((t) => (
                  <div key={t.id}>
                    {t.env || '环境未配置'} / {t.name} / {t.db}
                    {detail.test_tickets
                      .filter((ref) => ref.target_id === t.id)
                      .map((ref) => (
                        <div key={ref.ticket_id}>
                          工单 {ref.ticket_no} · {labels[ref.status || ''] || ref.status}（工单结果）
                        </div>
                      ))}
                  </div>
                ))}
              </details>
            )}
            {detail.conclusion === '历史已执行' && (
              <Alert message="生产工单已执行，缺少逐库明细，无法确认每个库的执行结果。" />
            )}
            {Array.from(new Set(detail.databases?.map((db) => db.env || '环境未配置'))).map((env) => {
              const all = detail.databases!.filter((db) => (db.env || '环境未配置') === env)
              return Array.from(new Set(all.map((db) => db.instance_id))).map((instance) => {
                const targets = all.filter((db) => db.instance_id === instance)
                return (
                  <details open key={env + instance}>
                    <summary>
                      {env} / {targets[0].instance_name} · {targetProgress(targets)}
                    </summary>
                    <Table
                      size="small"
                      rowKey={(r) => r.instance_id + '/' + r.db_name}
                      dataSource={targets}
                      pagination={{ pageSize: 8 }}
                      columns={[
                        { title: '生产实例', dataIndex: 'instance_name' },
                        { title: '生产库', dataIndex: 'db_name' },
                        { title: '生产工单', render: (_, db) => <Tickets full items={db.tickets} /> },
                        {
                          title: '执行记录',
                          render: (_, r) =>
                            r.landed ? '成功' : r.historical ? '缺少逐库明细' : r.blocked || '未确认成功',
                        },
                        {
                          title: '操作',
                          render: (_, db) =>
                            ddlAllowed && !error && canPrepare(detail, db) ? (
                              <Button
                                type="link"
                                onClick={() =>
                                  navigate(
                                    '/ops/ddl?' +
                                      new URLSearchParams({
                                        source: detail.test_ticket_id,
                                        instance: db.instance_id,
                                        db: db.db_name,
                                      }),
                                  )
                                }
                              >
                                {detail.prod_tickets?.length ? '补充工单' : '创建生产工单'}
                              </Button>
                            ) : (
                              '—'
                            ),
                        },
                      ]}
                    />
                  </details>
                )
              })
            })}
            {detail.restricted ? (
              <Alert message="当前仅可查看工单摘要" />
            ) : (
              <>
                <Typography.Text copyable={{ text: detail.logical_sha }}>
                  逻辑 SHA　{detail.logical_sha}
                </Typography.Text>
                <strong>{detail.kind === 'prod' ? '生产' : detail.kind === 'other' ? '工单' : '测试'} SQL</strong>
                <pre>{detail.sql_snippet}</pre>
                <ReleaseVersions key={detail.test_ticket_id} row={detail} />
              </>
            )}
          </div>
        )}
      </Drawer>
    </div>
  )
}
