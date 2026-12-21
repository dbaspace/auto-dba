import { publicationSQL, summarize } from './ddlRelease'
import { useEffect, useState } from 'react'
import { Alert, Button, Input, Modal, Select, Space, Table, Tabs } from 'antd'
import api, { getAuthEpoch } from '../../api/request'

type Candidate = {
  score: number
  matched: number
  production: number
  basis: string
  published?: boolean
  reason?: string
  mine: boolean
  id: string
  no: string
  user: string
  db: string
  at: string
  parts: { sql: string; used: boolean; ord: number }[]
}
export type Analysis = {
  Minimum: number
  Hints: string[] | null
  Tests: number
  Production: number
  Matched: number
  TestSQL: number
  ProdSQL: number
  Extra: string[] | null
  Remaining: string[] | null
  Warnings: string[] | null
  Hits: Record<string, { Test: number; Prod: number }[]>
}
function pct(matched: number, total: number) {
  return total ? Number(((100 * matched) / total).toFixed(2)) + '%' : '—'
}

function MatchSummary({ a }: { a: Analysis }) {
  return (
    <strong>
      历史关联度 {pct(a.Matched, a.Tests)}（最低 {a.Minimum}%） · 生产 SQL 覆盖率 {pct(a.Matched, a.Production)}（{a.Matched}/{a.Production} 项）
    </strong>
  )
}

export function PublicationReport({ a }: { a: Analysis }) {
  return (
    <Space direction="vertical" style={{ width: '100%' }}>
      <MatchSummary a={a} />
      <div>
        测试 {a.TestSQL} 条 / {a.Tests} 项，生产 {a.ProdSQL} 条 / {a.Production} 项，匹配 {a.Matched} 项
      </div>
      {a.Matched * 5 < a.Tests * 4 && <Alert type="warning" message="关联度低于 80%，请核对发布范围" />}
      {!!a.Extra?.length && (
        <Alert
          type={a.Matched * 2 < a.Production ? 'error' : 'warning'}
          message={'生产有 ' + a.Extra.length + ' 项未匹配，请核对执行风险'}
        />
      )}
      {a.Hints?.map((v) => (
        <Alert key={v} type="info" message={v} />
      ))}
      {a.Warnings?.map((v, i) => (
        <Alert key={i} type="warning" message={v} />
      ))}
      {(
        [
          ['未匹配的生产 SQL', a.Extra, true],
          ['测试未发布', a.Remaining, false],
        ] as const
      ).map(([title, lines, expanded]) =>
        lines?.length ? (
          <details key={title} open={expanded}>
            <summary>
              {title} · {lines.length} 项
            </summary>
            <pre style={{ maxHeight: 260, overflow: 'auto', whiteSpace: 'pre-wrap', overflowWrap: 'anywhere' }}>
              {lines.join('\n')}
            </pre>
          </details>
        ) : null,
      )}
    </Space>
  )
}
type Result = {
  analysis?: Analysis
  confirmation?: string
  suggestion?: string
  excluded?: Candidate[]
  items: Candidate[] | null
  valid: boolean
  message: string
}

export function historyRows(items: Candidate[], excluded: Candidate[], query: string) {
  const matches = (t: Candidate) =>
    !query ||
    [t.no, t.db, t.user].some((value) => value.toLowerCase().includes(query)) ||
    t.parts?.some((p) => p.sql.toLowerCase().includes(query))
  const visible = items.filter(matches).sort(
    (a, b) => Number(b.mine) - Number(a.mine) || b.score - a.score || b.matched - a.matched || b.at.localeCompare(a.at),
  )
  const unavailable = excluded.filter((t) => !t.published && matches(t))
  const released = excluded.filter((t) => t.published && matches(t))
  const matching = visible.filter((t) => (t.matched ?? t.score) > 0)
  return { visible, unavailable, released, matching }
}

export function useDdlMatch(
  prod: boolean,
  target: {
    database_id: string
    instance_id: string
    db_name: string
    need_rollback: string
    domain: string
    biz_service_id: string
  },
  sql: string,
  source: string,
  fill: (value: string) => void,
  applyPrefix: (name: string) => void,
) {
  const scope = JSON.stringify([prod, target, source, getAuthEpoch()])
  const [ids, setIds] = useState<string[]>([])
  const [tab, setTab] = useState('available')
  const [search, setSearch] = useState('')
  const [open, setOpen] = useState(false)
  const [result, setResult] = useState<Result & { scope: string; key: string }>()
  const query = search.trim().toLowerCase()
  const lookup = /^t[0-9a-f]{12}$/.test(query) ? query : ''
  const key = JSON.stringify([scope, sql, ids, lookup])
  const ready = prod && !!target.database_id
  useEffect(() => {
    setIds(ready && source ? [source] : [])
    setTab('available')
    setSearch('')
    setOpen(false)
    setResult(undefined)
  }, [scope])
  useEffect(() => {
    if (!ready) return
    const ctrl = new AbortController()
    const timer = setTimeout(async () => {
      try {
        const { data } = await api.post<Result>(
          '/tickets/ddl-match',
          { ...target, test_ticket_ids: ids, sql_content: sql.trim() },
          { signal: ctrl.signal, silent: true, params: lookup ? { ticket_no: lookup } : undefined },
        )
        if (!ctrl.signal.aborted) setResult({ ...data, scope, key })
      } catch {
        if (!ctrl.signal.aborted)
          setResult({ scope, key, items: [], message: '测试工单加载失败，请重新选择数据库', valid: false })
      }
    }, 250)
    return () => {
      clearTimeout(timer)
      ctrl.abort()
    }
  }, [key, ready])
  const items = result?.scope === scope ? result.items || [] : []
  const pending = result?.key !== key
  const selected = items.filter((t) => ids.includes(t.id))
  const text = publicationSQL(items, ids)
  const excluded = result?.scope === scope ? result.excluded || [] : []
  const { visible, unavailable, released, matching } = historyRows(items, excluded, query)
  useEffect(() => {
    if (!lookup || pending) return
    const found = result?.excluded?.find((t) => t.no.toLowerCase() === lookup)
    setTab(found ? (found.published ? 'published' : 'blocked') : 'available')
  }, [lookup, pending, result])
  const available = tab === 'available'
  const filtered = available ? visible : tab === 'blocked' ? unavailable : released
  function emptyMessage() {
    if (query) {
      if (visible.length || unavailable.length || released.length) return '当前分类无搜索结果，请查看其他分类'
      if (result?.message?.includes('加载失败')) return result.message
      return lookup ? '当前租户未找到可见的测试工单，请核对工单号、环境及权限' : '未找到匹配的工单'
    }
    if (!available) return '暂无记录'
    if (excluded.length) return '暂无可关联工单，请查看不可关联或已发布工单'
    return result?.message?.includes('必须选择')
      ? '当前租户未找到可见的测试工单，请核对测试环境和登记库'
      : result?.message || '暂无可关联工单'
  }
  const apply = () => {
    fill(text)
    setOpen(false)
  }
  const panel = !ready ? (
    '请先选择生产数据库'
  ) : (
    <Space direction="vertical" style={{ width: '100%' }}>
      <Select
        mode="multiple"
        open={false}
        onClick={(e) => {
          if (!(e.target as HTMLElement).closest('.ant-select-selection-item-remove')) setOpen(true)
        }}
        showSearch={false}
        placeholder="选择已执行成功的测试工单"
        value={ids}
        onChange={setIds}
        options={items.map((t) => ({ value: t.id, label: t.no }))}
      />
      <Button onClick={() => setOpen(true)}>选择测试工单（可多选）</Button>
      {!pending && result?.suggestion && (
        <Button type="link" onClick={() => applyPrefix(result.suggestion!)}>
          应用分表前缀 {result.suggestion}
        </Button>
      )}
      {!pending && result?.analysis && <PublicationReport a={result.analysis} />}
      {pending ? (
        '正在核对…'
      ) : result?.valid ? (
        <Alert type="success" message={result.confirmation ? '关联校验通过，提交时需确认差异' : '关联校验通过'} />
      ) : (
        <Alert type="warning" message={result?.message} />
      )}
      <Modal
        title="关联测试工单"
        open={open}
        width={1220}
        onCancel={() => setOpen(false)}
        footer={
          <Space>
            <Button
              disabled={!text || pending || selected.length !== ids.length}
              onClick={() =>
                sql.trim() ? Modal.confirm({ title: '用所选测试 SQL 覆盖编辑器内容？', onOk: apply }) : apply()
              }
            >
              按执行顺序填入可发布 SQL
            </Button>
            <Button type="primary" onClick={() => setOpen(false)}>
              完成选择（{ids.length}）
            </Button>
          </Space>
        }
      >
        <Tabs
          activeKey={tab}
          onChange={setTab}
          items={[
            { key: 'available', label: '可关联工单 · ' + visible.length },
            { key: 'blocked', label: '不可关联工单 · ' + unavailable.length },
            { key: 'published', label: '已发布工单 · ' + released.length },
          ]}
        />
        <Space direction="vertical" style={{ width: '100%', marginBottom: 12 }}>
          <Space wrap>
            <Input.Search
              allowClear
              style={{ width: 360, maxWidth: '100%' }}
              placeholder={available ? '搜索工单号、提交人、库名或 SQL' : '搜索工单号、提交人或库名'}
              value={search}
              onChange={(e) => setSearch(e.target.value)}
            />
            {available && (
              <Button
                disabled={pending || !matching.length}
                onClick={() => setIds([...new Set([...ids, ...matching.map((t) => t.id)])])}
              >
                选择有匹配的工单
              </Button>
            )}
          </Space>
          {available && (
            <div>
              关联度按单张测试工单计算，覆盖率按生产 SQL 计算。同前缀分库需核对业务归属，关联不会扩大生产执行范围。
            </div>
          )}
          {!pending && result?.analysis && <div>已选工单合计 · <MatchSummary a={result.analysis} /></div>}
        </Space>
        {!pending && ids.length > 0 && !result?.valid && result?.message && (
          <Alert type="warning" message={result.message} />
        )}
        <Table<Candidate>
          size="small"
          key={tab + query}
          scroll={{ x: 1080 }}
          rowKey="id"
          loading={pending}
          dataSource={filtered}
          pagination={{ pageSize: 8, showSizeChanger: false }}
          locale={{ emptyText: emptyMessage() }}
          rowSelection={
            !available
              ? undefined
              : {
                  preserveSelectedRowKeys: true,
                  selectedRowKeys: ids,
                  onChange: (keys) => setIds(keys.map(String)),
                }
          }
          expandable={
            !available
              ? undefined
              : {
                  expandedRowRender: (t) =>
                    t.parts.map((p) => (
                      <pre key={p.ord} style={{ whiteSpace: 'pre-wrap', overflowWrap: 'anywhere' }}>
                        {p.used ? '[已占用] ' : ''}
                        {p.sql}
                      </pre>
                    )),
                }
          }
          columns={[
            {
              title: '测试工单',
              render: (_, t) => {
                const first = t.parts?.find((p) => !p.used)
                const change = first && summarize(first.sql)
                return (
                  <>
                    {t.no}{t.mine ? '（本人）' : ''}
                    {change && change.object !== '—' && (
                      <div style={{ color: '#666', maxWidth: 200, overflowWrap: 'anywhere' }}>
                        {change.summary.slice(0, 12)} · {change.object}
                      </div>
                    )}
                  </>
                )
              },
            },
            { title: '匹配依据', render: (_, t) => t.basis || '—' },
            {
              title: available ? '关联度' : '原因',
              render: (_, t) => (available ? (sql.trim() && t.production !== 0 ? t.score + '%' : '—') : t.reason),
            },
            {
              title: '生产覆盖率',
              hidden: !available,
              render: (_, t) => t.production ? pct(t.matched, t.production) + '（' + t.matched + '/' + t.production + '）' : '—',
            },
            { title: '数据库', dataIndex: 'db' },
            { title: '提交人', dataIndex: 'user' },
            { title: '执行时间', dataIndex: 'at' },
            {
              title: '可发布',
              hidden: !available,
              render: (_, t) => (!available ? '—' : t.parts.filter((p) => !p.used).length + '/' + t.parts.length),
            },
          ]}
        />
      </Modal>
    </Space>
  )
  const confirm = () =>
    !prod || !result?.confirmation
      ? Promise.resolve(true)
      : new Promise<boolean>((resolve) =>
          Modal.confirm({
            title: '确认生产 DDL 差异及执行风险',
            width: 700,
            content: result.analysis && <PublicationReport a={result.analysis} />,
            okText: '确认提交',
            cancelText: '返回修改',
            onOk: () => resolve(true),
            onCancel: () => resolve(false),
          }),
        )
  return {
    ids,
    panel,
    confirm,
    confirmation: result?.confirmation,
    invalid: prod && (!ready || pending || !result?.valid),
  }
}

export function PublicationPolicy() {
  const [policy, setPolicy] = useState<{ tenant: string; minimum: number }>()
  const [error, fail] = useState('')
  const path = '/tickets/ddl-publication-policy'
  async function load() {
    try {
      const { data } = await api.get(path)
      setPolicy(data)
      fail('')
    } catch {
      fail('无法读取当前租户策略')
    }
  }
  async function save() {
    if (!policy) return
    try {
      await api.post(path, policy)
      setPolicy(undefined)
      fail('')
    } catch {
      fail('请核对权限、工作租户及关联度范围')
    }
  }
  return (
    <>
      <Button onClick={load}>发布策略</Button>
      {error && !policy && <span>{error}</span>}
      <Modal
        title="当前租户 · 生产 DDL 发布策略"
        open={!!policy}
        onCancel={() => {
          setPolicy(undefined)
          fail('')
        }}
        onOk={save}
      >
        {policy && (
          <>
            <p>最低关联度（50–100%），对新提交的工单生效。未匹配的生产 SQL 仍须确认。</p>
            <Input
              type="number"
              min={50}
              max={100}
              value={policy.minimum}
              onChange={(e) => setPolicy({ ...policy, minimum: Number(e.target.value) })}
            />
            {error && <Alert message={error} type="error" />}
          </>
        )}
      </Modal>
    </>
  )
}
