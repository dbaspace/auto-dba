import { DdlServiceEditor, editableNumbers, ServiceSummary } from './DdlServiceEditor'
import { PublicationPolicy, PublicationReport } from './DdlMatch'
import { ScopeReport } from './DdlScope'
import { EyeOutlined } from '@ant-design/icons'
import type { TableProps } from 'antd'
import React, { useMemo, useState } from 'react'
import { useLocation, useNavigate } from 'react-router-dom'
import { Alert, Button, Drawer, Input, Modal, Pagination, Popover, Select, Space, Table, Tag, Typography, message } from 'antd'
import { DdlPageCache } from './ddlPageCache'
import { ddlPageSizeKey, ddlPageSizes, ddlStatusOptions, readDdlPageSize, saveDdlPageSize } from './ddlListDisplay'
import api, { getAuthEpoch } from '../../api/request'

import ReleaseVersions from './ReleaseVersions'
import { useAppSelector } from '../../store'
import { collectPaths, pathAllowed } from '../../constants/routes'
import { CaseActions, useDDLCase } from './DdlHandling'
import { ForceActions, ForceResult, ordinaryCorrection, reviewableRows } from './DdlForceStatus'
import ReleaseActions, { StatusCorrection } from './ReleaseActions'
import {
  canPrepare,
  completenessOptions,
  ProductionDB,
  previewField,
  correctionHint,
  targetProgress,
  coverage,
  planCoverage,
  statementProgress,
  labels,
  Release,
  statusOf,
  summarize,
  TicketRef,
} from './ddlRelease'
import './DdlReleaseCheck.css'

const tone = (s: string) =>
  ({
    已上线: 'green',
    测试已完成: 'green',
    待提交生产单: 'orange',
    完整: 'green',
    不完整: 'orange',
    生产已执行: 'cyan',
    执行失败: 'red',
    部分执行: 'orange',
    待核实: 'orange',
    执行中: 'blue',
    待执行: 'gold',
    待审批: 'blue',
  })[s] || 'default'

function CompletenessTag({ row }: { row: Release }) {
  if (!row.completeness) return <>—</>
  return (
    <Tag color={tone(row.completeness)} title={row.completeness_reason}>
      {row.completeness}
    </Tag>
  )
}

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
  completeness_counts: Record<string, number>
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
  completeness: '',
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
  const user = useAppSelector((s) => s.auth.user)
  const identity = [getAuthEpoch(), user.id, user.username, user.role, user.tenant_id, user.current_tenant]
  return <ReleaseBoard key={JSON.stringify([...identity, location.search])} preferenceKey={ddlPageSizeKey(user)} />
}

function ReleaseBoard({ preferenceKey }: { preferenceKey?: string }) {
  const location = useLocation()
  const navigate = useNavigate()
  const ddlAllowed = pathAllowed('/ops/ddl', collectPaths(useAppSelector((s) => s.auth.menus)))
  const ticket = new URLSearchParams(location.search).get('ticket') || ''
  const [query, set] = useState({ ...blank, ticket, view: ticket ? 'all' : '' })
  const [result, setResult] = useState<Response>()
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState(false)
  const [report, setReport] = useState<ForceResult[]>()
  const [batch, setBatch] = useState<Release[]>()
  const [editing, edit] = useState<{ row: Release; initial: string }>()
  const [selected, select] = useState('')
  const [page, setPage] = useState(1)
  const [pageSize, setPageSize] = useState(() => readDdlPageSize(preferenceKey))
  const legacyPaging = result?.limit === 20
  function changePage(nextPage: number, size: number) {
    select('')
    if (!legacyPaging && size !== pageSize && ddlPageSizes.includes(size)) {
      saveDdlPageSize(preferenceKey, size)
      setPageSize(size)
      setPage(1)
      return
    }
    setPage(nextPage)
  }
  const request = React.useRef(0)
  const controller = React.useRef<AbortController>()
  const cache = React.useRef(new DdlPageCache<Response>())
  const typing = React.useRef(false)
  const timer = React.useRef<number>()
  const load = () => {
    window.clearTimeout(timer.current)
    return fetchPage(true)
  }
  async function fetchPage(force = false) {
    controller.current?.abort()
    controller.current = new AbortController()
    const { signal } = controller.current
    if (force) cache.current.clear()
    const epoch = getAuthEpoch()
    const key = JSON.stringify([epoch, query, page, pageSize])
    const prior = cache.current.get(key)
    const id = ++request.current
    setBusy(true)
    try {
      const res = await api.get('/tickets/ddl-release-check', {
        silent: true,
        signal,
        params: { ...query, page, page_size: pageSize, refresh: force ? 1 : undefined },
        headers: prior ? { 'If-None-Match': prior.etag } : {},
        validateStatus: (status) => status === 200 || (status === 304 && !!prior),
      })
      if (id !== request.current || epoch !== getAuthEpoch()) return
      const data: Response = res.status === 304 ? prior!.data : res.data
      if (res.status === 200) cache.current.put(key, res.headers.etag, data, data.data?.length || 0)
      setResult(data)
      if (data.page && data.page !== page) setPage(data.page)
      const deepLink = new URLSearchParams(location.search).get('ticket')
      if (deepLink && query.ticket === deepLink && openTicket.current === deepLink && data.data?.length === 1) {
        select(data.data[0].test_ticket_id)
        openTicket.current = ''
      }
      setError(false)
    } catch {
      if (id === request.current && epoch === getAuthEpoch()) {
        cache.current.clear()
        setResult(undefined)
        setError(true)
        if (force) message.warning('刷新看板失败，请刷新后核对最新状态')
        select('')
        edit(undefined)
        setBatch(undefined)
      }
    } finally {
      if (id === request.current) setBusy(false)
    }
  }
  const active = useAppSelector((s) => s.tabs.activeKey)
  const openTicket = React.useRef(ticket)
  React.useEffect(() => setReport(undefined), [active, query])
  React.useEffect(() => {
    setBatch(undefined)
    edit(undefined)
  }, [active, query, page, pageSize])
  React.useEffect(() => {
    if (active.split('?')[0] !== '/ops/ddl-release') return
    setBusy(true)
    const delay = typing.current ? 220 : 0
    typing.current = false
    timer.current = window.setTimeout(() => void fetchPage(), delay)
    return () => {
      window.clearTimeout(timer.current)
      controller.current?.abort()
      request.current++
    }
  }, [active, query, page, pageSize])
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
  const handling = useDDLCase(!busy && !error ? detail : undefined)
  const peers = [...(detail?.test_tickets || []), ...(detail?.prod_tickets || [])]
  const editable = editableNumbers(peers)
  const exact = !busy && !error && result?.view === 'all' && !rows.length && active.split('?')[0] === '/ops/ddl-release'
    && /^T[0-9a-f]{12}$/i.test(query.ticket.trim()) ? query.ticket.trim() : ''
  const hint =
    detail && result && !error && (detail.state === '待核实' || detail.force_status_protected) ? correctionHint(detail, result.correct, result.audit) : ''
  const services = result?.global || !!result?.services?.length || !!query.service
  const change = (key: keyof typeof blank, value?: string, debounce = false) => {
    if (key === 'status' && query.status === (value || '')) return
    typing.current = debounce
    select('')
    set((prev) => ({ ...prev, [key]: value || '' }))
    setPage(1)
  }
  const [field, setField] = useState<{ title: string; value: string }>()
  React.useEffect(() => setField(undefined), [result, active])
  const textColumn = (title: string, getValue: (row: (typeof rows)[number]) => string | undefined) => ({
    title,
    width: 150,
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
      title: '状态',
      width: 130,
      fixed: 'left',
      render: (_, r) => (
        <Tag title={r.reasons?.join('；')} color={tone(r.state)}>
          {r.state}
          {r.override ? ' · 人工' : ''}
        </Tag>
      ),
    },
    { title: '工单完整性', width: 122, render: (_, row) => <CompletenessTag row={row} /> },
    { title:'语句进度 / 历史组', width:175, render:(_,r)=>statementProgress(r) || (r.change ? <Button type="link" size="small" onClick={()=>select(r.test_ticket_id)}>{r.change.id}</Button> : '—') },
    { title: '测试工单', width: 165, render: (_, r) => r.referenced ? <Tag color="purple">已引用跨租户测试单</Tag> : <Tickets items={r.test_tickets} /> },
    { title: '生产工单', width: 180, render: (_, r) => <Tickets items={r.prod_tickets} /> },
    {
      title: '生产覆盖',
      width: 225,
      render: (_, r) => (
        <Button type="link" style={{ padding: 0, height: 'auto', textAlign: 'left' }} onClick={() => select(r.test_ticket_id)}>
          <span>
            {r.release_plan && <>{planCoverage(r)}<br />全部 </>}
            {r.change?.targets?.length ? '本次 '+r.planned_done+'/'+r.change.targets.length+' · ' : ''}{coverage(r)}
            {!!(r.release_plan?.added || r.new_targets?.length) && <Tag color="orange">新增 {r.release_plan?.added || r.new_targets?.length}</Tag>}
          </span>
        </Button>
      ),
    },
    textColumn('数据库', (r) => r.test_db),
    textColumn('变更对象', (r) => r.object),
    textColumn('变更摘要', (r) => (r.restricted ? '仅摘要' : r.summary)),
    ...(result?.global ? [textColumn('租户', (r) => r.tenant)] : []),
    ...(services ? [textColumn('关联服务', (r) => r.service_names?.join('、'))] : []),
    textColumn('发布版本', (r) => r.release_version),
    textColumn('提交人', (r) =>
      [...new Set([...r.test_tickets, ...(r.prod_tickets || [])].map((t) => t.submitter).filter(Boolean))].join('、'),
    ),
    textColumn('最近提交时间', (r) =>
      [...r.test_tickets, ...(r.prod_tickets || [])]
        .map((t) => t.created || '')
        .sort()
        .at(-1),
    ),
    {
      title: '操作',
      width: 150,
      fixed: 'right',
      render: (_, r) => (
        <Space className="ddl-actions" size={10}>
          <Button size="small" type="link" onClick={() => select(r.test_ticket_id)}>
            详情
          </Button>
          {canCorrect && ordinaryCorrection(r) && (
            <Button size="small" type="link" onClick={() => edit({ row: r, initial: '' })}>
              修正状态
            </Button>
          )}
        </Space>
      ),
    },
  ]
  const pending = error || busy ? [] : reviewableRows(shown, !!canCorrect)
  const counts = result?.counts || {}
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
      onChange={(e) => change(key, e.target.value, true)}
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
        <Space size={6}>
          <span>工单完整性</span>
          <Select
            aria-label="工单完整性"
            style={{ width: 152 }}
            value={query.completeness}
            options={completenessOptions(result?.completeness_counts)}
            onChange={(v) => change('completeness', v)}
          />
        </Space>
        {searchInput('ticket', '工单号 / 变更组')}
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
                options={['已关联', '已引用跨租户测试单', '关联待确认', '无需关联生产', '未关联生产', '未关联测试', '环境未识别'].map((value) => ({ value }))}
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
        {result?.manage && <PublicationPolicy/>}
        <Button onClick={load} loading={busy}>
          刷新
        </Button>
      </div>
      {report && (
        <Modal open title={'状态修正 · 成功 ' + report.filter(r => r.status === '成功').length + ' / ' + report.length}
          onCancel={() => setReport(undefined)} onOk={() => setReport(undefined)} okText="关闭"
          cancelButtonProps={{ style: { display: 'none' } }}>
          {report.map(r => <div key={r.no}>{r.no} · {r.status} {r.reason}</div>)}
        </Modal>
      )}
      {batch && result && !error && (
        <StatusCorrection report={setReport} batch rows={batch} initial="" close={() => setBatch(undefined)} reload={load} />
      )}
      {error && <Alert type="error" showIcon message={result ? '刷新失败，当前显示上次结果' : '加载失败，请重试'} />}
      <div className="ddl-counts">
        {pending.length > 0 && (
          <div className="ddl-review">
            <Button onClick={() => setBatch(pending)}>本页核查 · {pending.length}</Button>
          </div>
        )}
        <div className="ddl-status-list" role="group" aria-label="变更状态">
          {ddlStatusOptions(counts, query.status).map(state => {
            const selected = query.status === state
            const count = state ? counts[state] || 0 : result?.scanned || 0
            const clear = !!state && selected && !count
            return (
              <button
                key={state}
                type="button"
                className="ddl-status"
                aria-pressed={selected}
                aria-label={clear ? '清除筛选 ' + state + ' 0' : undefined}
                onClick={() => change('status', clear ? '' : state)}
              >
                {state || '全部状态'}
                <span className="ddl-status-count">{count}</span>
                {clear && <span aria-hidden>×</span>}
              </button>
            )
          })}
        </div>
      </div>
      {field && (
        <Modal open title={field.title} onCancel={() => setField(undefined)} width={720} footer={null}>
          <Typography.Paragraph className="ddl-full-field" copyable={{ text: field.value }}>
            {field.value}
          </Typography.Paragraph>
        </Modal>
      )}
      <div className="ddl-grid" aria-busy={busy} {...(busy ? { inert: '' } : {})}>
        <Table
          size="middle"
          rowKey="test_ticket_id"
          loading={busy && !result}
          dataSource={shown}
          scroll={{ x: columns.reduce((sum, column) => sum + Number(column.width), 0) }}
          tableLayout="fixed"
          locale={{ emptyText: error ? '数据不可用' : exact
            ? <ServiceSummary key={JSON.stringify([getAuthEpoch(), exact])} no={exact} reload={load} />
            : '当前范围没有匹配的工单' }}
          pagination={false}
          columns={columns}
        />
      </div>
      <Pagination
        className="ddl-pagination"
        current={page}
        total={result?.total || 0}
        showTotal={n => '共 ' + n + ' 条变更'}
        pageSize={legacyPaging ? 20 : pageSize}
        pageSizeOptions={ddlPageSizes}
        showSizeChanger={{ 'aria-label': '每页条数', showSearch: false, disabled: legacyPaging }}
        hideOnSinglePage={false}
        onChange={changePage}
      />
      {editing && result && !error && (
        <StatusCorrection report={setReport} rows={[editing.row]} initial={editing.initial} close={() => edit(undefined)} reload={load} />
      )}
      <Drawer title="DDL 变更详情" width={760} open={!!detail} onClose={() => select('')}>
        {detail && (
          <div className="ddl-info">
            <div>
              <Tag color={tone(detail.state)}>{detail.state}{detail.override ? ' · 人工' : ''}</Tag>
              {detail.engine} · {detail.test_db} · {detail.object}
            </div>
            {detail.completeness && (
              <div>
                工单完整性　<CompletenessTag row={detail} />
                {detail.completeness_reason}
              </div>
            )}
            <div>
              {detail.tenant} · {detail.link_state}　发布意图　{detail.intent || '正常'}　发布版本　
              {detail.release_version || '未关联'}
            </div>
            <div>
              匹配方式　{detail.method} ·{' '}
              {detail.mapping?.length
                ? '按已配置的生产库映射'
                : detail.method?.includes('逻辑库映射') ? '按逻辑库已绑定的生产库统计' : detail.prefix
                  ? '分库前缀 ' + detail.prefix
                  : detail.prod_tickets?.length
                    ? '按同名库及生产工单目标估算'
                    : '按同名库估算'}
            </div>
            {(detail.tracking || detail.intent_status) && (
              <Alert type="info" message={[detail.tracking, detail.intent_status && '历史发布意图 · ' + detail.intent, '原判断 ' + detail.auto_status].filter(Boolean).join(' · ')} />
            )}
            {detail.history_hint && <Alert type="info" message={detail.history_hint} description={detail.history_matches?.map((s) => <div key={s}>{s}</div>)} />}
            <CaseActions mode="transfer" row={detail} view={handling} reload={load} />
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
              {!busy && !error && <ForceActions row={detail} open={(initial) => edit({ row: detail, initial })} />}
              {canCorrect && ordinaryCorrection(detail) && (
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
            {detail.change && <div>
              <strong>{detail.change.id} · {detail.change.name}</strong>
              {detail.change.match_rule&&<div>关联依据　{detail.change.match_rule} · {detail.change.match_reason}</div>}
              {detail.test_tickets.map(t=>detail.change?.counts?.[t.ticket_id]?<div key={t.ticket_id}>{t.ticket_no} · 语句原文匹配 {detail.change?.covered?.[t.ticket_id]?.length||0}/{detail.change.counts[t.ticket_id]} · 序号 {detail.change?.covered?.[t.ticket_id]?.join('、')||'无'}</div>:null)}
              {detail.change.remaining && <Alert type="warning" message={"剩余待发布　"+detail.change.remaining}/>}
              {detail.change.previous && <div>上一批次　{detail.change.previous}</div>}
              {!!detail.change.targets?.length && <div>本次发布覆盖　{detail.planned_done}/{detail.change.targets.length}</div>}
              {detail.test_tickets.map(t=><div key={t.ticket_id}>{t.ticket_no} · {detail.change?.dispositions?.[t.ticket_id] || '纳入发布'}</div>)}
            </div>}
            <div>
              关联服务　{detail.service_names?.join('、') || '—'}
              {!busy && !error && <DdlServiceEditor
                key={JSON.stringify([getAuthEpoch(), selected, editable])}
                tickets={editable} peers={peers} reload={load} />}
            </div>
            <div>
              {detail.kind === 'other' ? '来源工单' : '测试工单'}　
              {detail.referenced ? '已引用跨租户测试单（仅摘要）' : <Tickets full items={detail.test_tickets} />}
            </div>
            <div>
              生产工单　
              <Tickets full items={detail.prod_tickets} />
            </div>
            {result && !error && (
              <ReleaseActions
                key={JSON.stringify([getAuthEpoch(),detail.tenant_id,detail.test_ticket_id,detail.basis])}
                row={detail}
                manage={result.manage && !!detail.writable}
                targets={result.targets || []}
                handling={<CaseActions mode="isolate" row={detail} view={handling} reload={load} />}
                reload={load}
              />
            )}
            {!detail.restricted && (!!detail.statement_total || !!detail.release_scopes?.length) && <details>
              <summary>变更时间线与发布确认</summary>
              {[...detail.test_tickets,...(detail.prod_tickets||[])].sort((a,b)=>(a.created||'').localeCompare(b.created||'')).map(t=>{
                const event=detail.events?.find(e=>e.kind==='publish_statements'&&e.prod_id===t.ticket_id)
                const pub=event?.publication
                const scope=detail.release_scopes?.find(s=>s.prod_id===t.ticket_id)
                return <div key={t.ticket_id} style={{marginBlock:12}}>
                  <Tickets full items={[t]}/>
                  {scope && <ScopeReport scope={scope} />}
                  {pub && <div>匹配测试语句 {new Set(pub.Ordinals).size} 条 · 对应生产语句 {new Set(pub.Production).size} 条 {pub.confirmation && ' · 差异确认人 '+event?.actor}</div>}
                  {pub?.analysis && <PublicationReport a={pub.analysis}/>}
                </div>
              })}
            </details>}
            {detail.release_plan && <strong>{planCoverage(detail)}　计划语句进度 {statementProgress(detail)}</strong>}
            <strong>{detail.release_plan ? '当前全部生产覆盖' : '当前生产覆盖'}　{coverage(detail)}</strong>
            {!!detail.release_plan?.added && !detail.new_targets?.length && (
              <Alert type="info" message={'提交后新增 ' + detail.release_plan.added + ' 个匹配库，未计入已确认计划'} />
            )}
            {detail.snapshot && (
              <div>
                {detail.release_plan ? '发布时全部覆盖' : '发布时覆盖'}　{detail.snapshot.done || 0}/{detail.snapshot.scope?.length} · {detail.snapshot.at}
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
            {!!detail.history_matches?.length && detail.can_create && <Alert type="warning" message="同一变更已有生产线索，创建生产工单前请核对逐库执行记录，避免重复提交。" />}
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
                            r.outside_plan ? '本次未选' : r.statement_total ? (r.statement_done || 0) + '/' + r.statement_total + ' 条' : r.landed ? '成功' : r.historical ? '缺少逐库明细' : r.blocked || '未确认成功',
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
