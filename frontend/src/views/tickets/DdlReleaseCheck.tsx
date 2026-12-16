import React, { useMemo, useState } from 'react'
import { useLocation, useNavigate } from 'react-router-dom'
import { Alert, Button, Drawer, Input, Select, Space, Table, Tag, Typography } from 'antd'
import api from '../../api/request'
import { useReloadOnTabActive } from '../../hooks/useReloadOnTabActive'
import ReleaseVersions from './ReleaseVersions'
import { useAppSelector } from '../../store'
import { collectPaths, pathAllowed } from '../../constants/routes'
import ReleaseActions, { StatusCorrection } from './ReleaseActions'
import { canPrepare, ProductionDB, coverage, labels, Release, statusOf, summarize, TicketRef } from './ddlRelease'
import './DdlReleaseCheck.css'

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
          key={t.ticket_id}
          type="link"
          size="small"
          style={{ padding: 0 }}
          onClick={() => navigate('/ops/tickets/' + t.ticket_id)}
        >
          {t.ticket_no}
          {full && t.status ? ' · ' + (labels[t.status] || t.status) : ''}
        </Button>
      ))}
      {!full && items.length > 1 && <Tag title="在详情中查看全部">+{items.length - 1}</Tag>}
    </Space>
  )
}

type Response = {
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
      const res = await api.get('/tickets/ddl-release-check', { silent: true })
      if (id !== request.current) return
      setResult(res.data)
      setError(false)
    } catch {
      if (id === request.current) setError(true)
    } finally {
      if (id === request.current) setBusy(false)
    }
  }
  useReloadOnTabActive('/ops/ddl-release' + location.search, load)
  const rows = useMemo(
    () =>
      (result?.data || []).map((row) => ({
        ...row,
        ...summarize(row.sql_snippet),
        state: statusOf(row),
      })),
    [result],
  )
  const canCorrect = result?.correct && !error && !busy
  const detail = rows.find((r) => r.test_ticket_id === selected)
  const services = result?.audit || rows.some((r) => r.require_service)
  const change = (key: keyof typeof blank, value?: string) => {
    set((prev) => ({ ...prev, [key]: value || '' }))
    setPage(1)
  }
  const contains = (s: string | undefined, q: string) => (s || '').toLowerCase().includes(q.trim().toLowerCase())
  const base = rows.filter((r) => {
    const date = (r.test_created_at || '').slice(0, 10)
    return (
      [...r.test_tickets, ...(r.prod_tickets || [])].some((t) => contains(t.ticket_no, query.ticket)) &&
      contains(r.release_version, query.version) &&
      contains(r.test_submitter, query.creator) &&
      contains([r.test_db, ...(r.databases || []).map((t) => t.db_name)].join(' '), query.db) &&
      contains(r.sql_snippet, query.text) &&
      (!services || !query.service || r.service_names?.includes(query.service)) &&
      (!query.start || date >= query.start) &&
      (!query.end || date <= query.end)
    )
  })
  const shown = base.filter((r) => !query.status || r.state === query.status)
  const pending = shown.filter((r) => !r.override && ['待核实', '生产已执行', '历史已执行'].includes(r.state))
  const counts = new Map<string, number>()
  for (const r of base) counts.set(r.state, (counts.get(r.state) || 0) + 1)
  const filters = {
    version: '发布版本',
    ticket: '测试 / 生产工单号',
    db: '数据库',
    text: '表名 / SQL',
    creator: '测试提交人',
  }
  return (
    <div className="ops-page ddl-board">
      <Space wrap>
        {Object.entries(filters).map(([key, title]) => (
          <Input
            key={key}
            allowClear
            placeholder={title}
            value={query[key]}
            onChange={(e) => change(key as keyof typeof blank, e.target.value)}
          />
        ))}
        {services && (
          <Select
            allowClear
            showSearch
            placeholder="关联服务"
            style={{ width: 175 }}
            value={query.service || undefined}
            onChange={(v) => change('service', v)}
            options={[...new Set(rows.flatMap((r) => r.service_names || []))].sort().map((value) => ({ value }))}
          />
        )}
        <span>测试提交日期</span>
        {(['start', 'end'] as const).map((k) => (
          <Input
            key={k}
            type="date"
            aria-label={k === 'start' ? '开始日期' : '结束日期'}
            value={query[k]}
            onChange={(e) => change(k, e.target.value)}
          />
        ))}
        <Button
          onClick={() => {
            set(blank)
            setPage(1)
          }}
        >
          重置
        </Button>
        <Button onClick={load} loading={busy}>
          刷新
        </Button>
        {canCorrect && pending.length > 0 && (
          <Button onClick={() => setBatch(pending)}>批量核查 · {pending.length}</Button>
        )}
      </Space>
      {batch && result?.correct && !error && (
        <StatusCorrection rows={batch} initial="" close={() => setBatch(undefined)} reload={load} />
      )}
      {error && <Alert type="error" showIcon message={result ? '刷新失败，当前显示上次结果' : '加载失败，请重试'} />}
      <div className="ddl-counts">
        {[['', base.length] as const, ...counts].map(([state, n]) => (
          <Button
            key={state}
            type={query.status === state ? 'primary' : 'default'}
            onClick={() => change('status', state)}
          >
            {state || '全部变更'} · {n}
          </Button>
        ))}
        {query.status && !counts.has(query.status) && (
          <Button onClick={() => change('status')}>{query.status} · 0 ×</Button>
        )}
      </div>
      <Typography.Text type="secondary">
        从最近 {result?.scanned ?? '—'} 张 DDL 工单（上限 {result?.limit || 1000}
        ）对照测试已执行变更，同组计一次。只反映执行记录，不校验实时库结构，不改变发布门禁。
      </Typography.Text>
      <Table
        size="middle"
        rowKey="test_ticket_id"
        loading={busy}
        dataSource={shown}
        scroll={{ x: 1460 }}
        tableLayout="fixed"
        locale={{ emptyText: error ? '数据不可用' : '当前范围没有匹配的测试变更' }}
        pagination={{
          current: Math.min(page, Math.max(1, Math.ceil(shown.length / 20))),
          pageSize: 20,
          showSizeChanger: false,
          onChange: setPage,
        }}
        columns={[
          {
            title: '上线状态',
            width: 155,
            fixed: 'left',
            render: (_, r) => (
              <Tag title={r.reasons?.join('；')} color={tone(r.state)}>
                {r.state}
                {r.override ? ' · 人工' : ''}
              </Tag>
            ),
          },
          ...(result?.audit ? [{ title: '租户', dataIndex: 'tenant', width: 130, ellipsis: true }] : []),
          ...(services
            ? [
                {
                  title: '关联服务',
                  width: 150,
                  ellipsis: true,
                  render: (_, r: Release) => r.service_names?.join('、') || '—',
                },
              ]
            : []),
          { title: '发布版本', width: 130, ellipsis: true, render: (_, r) => r.release_version || '—' },
          { title: '测试库', dataIndex: 'test_db', width: 150, ellipsis: true },
          { title: '首条变更对象', dataIndex: 'object', width: 170, ellipsis: true },
          { title: '变更摘要', dataIndex: 'summary', ellipsis: true, width: 220 },
          { title: '测试工单', width: 184, render: (_, r) => <Tickets items={r.test_tickets} /> },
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
          { title: '测试提交人', dataIndex: 'test_submitter', width: 120, ellipsis: true },
          { title: '测试提交时间', dataIndex: 'test_created_at', width: 190, ellipsis: true },
          {
            title: '操作',
            width: canCorrect ? 152 : 82,
            fixed: 'right',
            render: (_, r) => (
              <Space size={0}>
                <Button size="small" type="link" onClick={() => select(r.test_ticket_id)}>
                  详情
                </Button>
                {canCorrect && (
                  <Button size="small" type="link" onClick={() => edit({ row: r, initial: '' })}>
                    修正状态
                  </Button>
                )}
              </Space>
            ),
          },
        ]}
      />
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
              发布意图　{detail.intent || '正常'}　发布版本　{detail.release_version || '未关联'}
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
            <Space wrap>
              <Button loading={busy} onClick={load}>
                重新匹配
              </Button>
              {canCorrect && (
                <>
                  <Button onClick={() => edit({ row: detail, initial: '' })}>修正状态</Button>
                  {detail.override ? (
                    <Button onClick={() => edit({ row: detail, initial: '恢复自动判定' })}>恢复自动判定</Button>
                  ) : (
                    detail.state !== '已上线' && (
                      <Button onClick={() => edit({ row: detail, initial: '已上线' })}>确认已上线</Button>
                    )
                  )}
                </>
              )}
            </Space>
            <div>关联服务　{detail.service_names?.join('、') || '—'}</div>
            <div>
              测试工单　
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
                manage={result.manage}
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
                  </div>
                ))}
              </details>
            )}
            {detail.conclusion === '历史已执行' && <Alert message="历史工单已执行，缺少逐库记录。" />}
            {Array.from(new Set(detail.databases?.map((db) => db.env || '环境未配置'))).map((env) => {
              const all = detail.databases!.filter((db) => (db.env || '环境未配置') === env)
              return Array.from(new Set(all.map((db) => db.instance_id))).map((instance) => {
                const targets = all.filter((db) => db.instance_id === instance)
                return (
                  <details open key={env + instance}>
                    <summary>
                      {env} / {targets[0].instance_name} · {targets.filter((db) => db.landed).length}/{targets.length}{' '}
                      个库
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
                          render: (_, r) => (r.historical ? '历史记录' : r.landed ? '成功' : r.blocked || '未确认成功'),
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
            <Typography.Text copyable={{ text: detail.logical_sha }}>逻辑 SHA　{detail.logical_sha}</Typography.Text>
            <strong>测试 SQL</strong>
            <pre>{detail.sql_snippet}</pre>
            <ReleaseVersions key={detail.test_ticket_id} row={detail} />
          </div>
        )}
      </Drawer>
    </div>
  )
}
