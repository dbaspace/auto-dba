import { publicationSQL, summarize } from './ddlRelease'
import { watchIntentChanges } from './ddlIntent'
import { ScopeReport, type ScopePreview } from './DdlScope'
import type { DomainSource } from '../../utils/instanceSource'
import { useEffect, useRef, useState } from 'react'
import { Alert, Button, Input, Modal, Select, Space, Table, Tabs, message } from 'antd'
import api, { getAuthEpoch } from '../../api/request'

const tableRule = 'table-family-v1'

type Candidate = {
  keep_production?: boolean
  reference?: boolean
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
  summary_only?: boolean
  content_matched?: number
  target_count?: number
  prior_batch?: boolean
  available?: number
  total?: number
  parts: { sql: string; used: boolean; ord: number }[] | null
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
type Reference = { ref: string; no: string; user: string; at: string; count: number }
export function referenceCandidate(t: Reference): Candidate {
  return { id: t.ref, no: t.no, user: t.user, at: t.at, reference: true, summary_only: true, parts: null,
    mine: false, db: '—', basis: t.user ? '跨租户 · 已执行成功 · 完整匹配' : '跨租户测试单 · 匿名 · 完整匹配', score: 100, matched: t.count, production: t.count, available: t.count, total: t.count }
}

export function publicationSelection(ids: string[]) {
  const ref = ids.find((id) => id.startsWith('ref.'))
  return { test_ticket_ids: ref ? [] : ids, ddl_test_ref: ref }
}

type Result = {
  comparison?: 'empty' | 'invalid' | 'ready'
  comparison_reason?: string
  local_diagnostic?: { no: string; reason: string }
  table_rule?: string
  reference_incomplete?: boolean
  matched_statuses?: { no: string; state: 'pending' | 'published' | 'mixed'; total: number }[]
  referenced?: boolean
  references?: Reference[]
  release_scope?: ScopePreview
  analysis?: Analysis
  confirmation?: string
  suggestion?: string
  excluded?: Candidate[]
  items: Candidate[] | null
  valid: boolean
  message: string
}

type Approval = { ddl_table_match?: string; ddl_scope?: { basis: string; confirmed: boolean }; ddl_confirmation?: string }

export async function confirmPublication(result: Result, addresses: DomainSource[], selected: DomainSource[], single: boolean, onReturn: () => void): Promise<Approval | false> {
  const scope = result.release_scope
  const restricted = scope?.required
  const difference = !!result.confirmation
  const approval = (): Approval => ({
    ddl_scope: scope ? { basis: scope.basis, confirmed: scope.required } : undefined,
    ddl_confirmation: result.confirmation,
    ...(result.table_rule === tableRule ? { ddl_table_match: tableRule } : {}),
  })
  if (!restricted && !difference) return approval()
  return new Promise<Approval | false>((resolve) => {
    let confirmed = false
    Modal.confirm({
      title: result.referenced ? '确认跨租户测试引用和生产范围' : restricted
        ? difference ? '确认生产发布范围、SQL 差异及执行风险' : '确认生产发布范围'
        : '确认生产 DDL 差异及执行风险',
      width: 700,
      content: (
        <div style={{ maxHeight: '60vh', overflowY: 'auto' }}>
          {result.referenced && <p>引用其他租户已执行的测试工单。此次仅向当前租户所选生产库提交，不会在测试库执行操作。</p>}
          {restricted && <>
            {scope.tests.map((s) => <ScopeReport key={s.test_no} scope={s} addresses={addresses} selected={selected} preview />)}
            <p>系统会保存本次选择。DDL 版本管理按此前已纳入和本次提交的库判断是否上线，未选择的库本次无需补单。</p>
            {single && <p>当前来源仅支持单库提交，其他目标请从版本管理分别申请。</p>}
          </>}
          {difference && result.analysis && <PublicationReport a={result.analysis} />}
        </div>
      ),
      okText: restricted ? '确认仅提交已选范围' : '确认提交',
      cancelText: restricted && !single ? '返回补充' : '返回修改',
      autoFocusButton: restricted ? 'cancel' : 'ok',
      onOk: () => { confirmed = true; resolve(approval()) },
      onCancel: () => resolve(false),
      afterClose: () => {
        if (!confirmed) {
          resolve(false)
          if (restricted) onReturn()
        }
      },
    })
  })
}

// 完成扫描后接口会返回 excluded（可能为 null）。此前的校验提示适用于全部分类和筛选条件。
export function scanWarning(result?: Result) {
  if (!result?.message || result.valid || result.excluded !== undefined || result.items?.length) return null
  return <Alert type="warning" showIcon message={result.message}
    style={{ textAlign: 'left', whiteSpace: 'pre-line', overflowWrap: 'anywhere' }} />
}

// Old servers may include other users' unfiltered exclusions. Only the
// dedicated status and exact-number projections have passed disclosure checks.
export function statusRows(result: Pick<Result, 'items' | 'excluded' | 'matched_statuses' | 'comparison' | 'local_diagnostic'>, lookup = '') {
  const rows = (result.excluded || []).filter(t => t.mine)
  const diagnostic = result.local_diagnostic
  if (diagnostic && /^t[0-9a-f]{12}$/.test(lookup) && diagnostic.no.toLowerCase() === lookup &&
    ![...rows, ...(result.items || [])].some(t => t.no === diagnostic.no) &&
    !result.matched_statuses?.some(t => t.no === diagnostic.no)) {
    rows.push({ id: 'diagnostic:' + diagnostic.no, no: diagnostic.no, db: '', user: '', at: '', parts: null,
      mine: false, summary_only: true, score: 0, matched: 0, production: 0, basis: '管理员核查', reason: diagnostic.reason })
  }
  if (result.comparison !== 'ready') return rows
  const seen = new Set([...(result.items || []), ...rows].map(t => t.no))
  for (const { no, state, total } of result.matched_statuses || []) {
    if (!no || seen.has(no) || !Number.isInteger(total) || total < 1) continue
    const progress = state === 'published' ? '当前库已发布 ' + total + '/' + total + ' · 可发布 0/' + total
      : state === 'pending' ? '当前生产库已有工单处理中'
      : state === 'mixed' ? '部分目标已发布，请分开选择生产库' : ''
    if (!progress) continue
    seen.add(no)
    rows.push({ no, id: 'status:' + no, db: '', user: '', at: '', parts: null, summary_only: true,
      mine: false, published: state === 'published', score: 100, matched: total, production: total,
      basis: '内容匹配 ' + total + '/' + total, reason: progress })
  }
  return rows
}

export function matchHint(result: Pick<Result, 'comparison' | 'reference_incomplete' | 'comparison_reason' | 'suggestion'>) {
  if (result.comparison === 'invalid') return result.comparison_reason || '无法比对生产 SQL，请检查语句边界、引号和注释'
  if (result.comparison === 'empty') return '请填写生产 SQL 以匹配其他人提交的测试工单'
  if (result.reference_incomplete) return '跨租户匹配暂未完成，本租户结果仍可用，请稍后重试'
  if (result.suggestion) return '当前按表名逐条匹配。若这些表属于同一组分表，请返回表单确认分表前缀 ' + result.suggestion
  return ''
}

export function batchAvailability(t: Pick<Candidate, 'available' | 'total' | 'parts' | 'target_count' | 'prior_batch' | 'summary_only'>) {
  const n = t.available ?? t.parts?.filter(p => !p.used).length ?? 0
  const total = t.total ?? t.parts?.length ?? 0
  const count = t.target_count
  if (!count) return n < total ? '仅剩 ' + n + '/' + total + '，请核对待发 SQL' : n + '/' + total
  const label = count === 1 ? '可发' : n < total ? '共同可发' : '均可发'
  const progress = label + ' ' + n + '/' + total + ' 条' + (n < total ? '，请核对待发 SQL' : '')
  return (t.prior_batch && !t.summary_only ? '此前已关联 · ' : '') + '本次 ' + count + ' 库' + progress
}

export function historyRows(items: Candidate[], excluded: Candidate[], query: string, author = 'all') {
  const names = [...new Set([...items, ...excluded].map((t) => t.user).filter(Boolean))].sort()
  const authors = [
    { value: 'all', label: '全部提交人' },
    { value: 'mine', label: '仅看本人' },
    ...names.map((name) => ({ value: 'user:' + name, label: name })),
  ]
  const matches = (t: Candidate) => {
    if (author !== 'all' && (author === 'mine' ? !t.mine : author !== 'user:' + t.user)) return false
    return !query || (t.reference && /^t[0-9a-f]{12}$/.test(query) && t.no.toLowerCase().endsWith(query.slice(-4))) ||
      [t.no, t.db, t.user].some((value) => value.toLowerCase().includes(query)) ||
      (!t.summary_only && t.parts?.some((p) => p.sql.toLowerCase().includes(query)))
  }
  const order = (a: Candidate, b: Candidate) =>
    b.score - a.score || b.matched - a.matched || Number(b.mine) - Number(a.mine) || b.at.localeCompare(a.at)
  const visible = items.filter(matches).sort(order)
  const unavailable = excluded.filter((t) => !t.published && matches(t)).sort(order)
  const released = excluded.filter((t) => t.published && matches(t)).sort(order)
  const matching = visible.filter((t) => !t.reference && (t.matched ?? t.score) > 0)
  return { visible, unavailable, released, matching, authors }
}

type MatchTarget = {
  database_id: string
  instance_id: string
  db_name: string
  need_rollback: string
  domain: string
  biz_service_id: string
}

// A service or SQL edit can preserve a local selection, but never its
// preview. A change of production targets invalidates the selection too.
export function publicationScopes(prod: boolean, target: MatchTarget, source: string, epoch: ReturnType<typeof getAuthEpoch>, sql: string) {
  const { biz_service_id: service, ...database } = target
  const scope = JSON.stringify([prod, database, source, epoch])
  const serviceScope = JSON.stringify([scope, service])
  return { scope, serviceScope, inputScope: JSON.stringify([serviceScope, sql]) }
}

export function useDdlMatch(
  prod: boolean,
  target: MatchTarget,
  serviceBlock: string,
  sql: string,
  source: string,
  fill: (value: string) => void,
  applyPrefix: (name: string) => void,
) {
  const epoch = getAuthEpoch()
  const { scope, serviceScope, inputScope } = publicationScopes(prod, target, source, epoch, sql)
  const verified = useRef<string>()
  const [ids, setIds] = useState<string[]>([])
  const [tab, setTab] = useState('available')
  const [author, setAuthor] = useState('all')
  const [search, setSearch] = useState('')
  const [open, setOpen] = useState(false)
  const [revision, setRevision] = useState(0)
  useEffect(() => watchIntentChanges(() => {
    if (!prod || epoch !== getAuthEpoch()) return
    setResult(undefined)
    setRevision(n => n + 1)
  }), [prod, epoch])
  const [result, setResult] = useState<Result & { scope: string; key: string }>()
  const query = search.trim().toLowerCase()
  const lookup = /^t[0-9a-f]{12}$/.test(query) ? query : ''
  const selection = publicationSelection(ids)
  const key = JSON.stringify([inputScope, ids, lookup, revision])
  const latestKey = useRef(key)
  useEffect(() => {
    latestKey.current = serviceBlock ? '' : key
    return () => { latestKey.current = '' }
  }, [key, serviceBlock])
  const ready = prod && !!target.database_id && !serviceBlock
  useEffect(() => { setAuthor('all') }, [serviceScope])
  // A cross-tenant choice is bound to the exact form. Discard it before
  // requesting another preview, even if the old request was interrupted.
  useEffect(() => {
    setIds(prev => publicationSelection(prev).ddl_test_ref ? [] : prev)
  }, [serviceScope, sql])
  useEffect(() => {
    verified.current = undefined
    setIds(prod && target.database_id && source ? [source] : [])
    setTab('available')
    setSearch('')
    setOpen(false)
    setResult(undefined)
  }, [scope])
  useEffect(() => {
    if (!ready) {
      setResult(undefined)
      return
    }
    const ctrl = new AbortController()
    const timer = setTimeout(async () => {
      try {
        const { data } = await api.post<Result>(
          '/tickets/ddl-match',
          { ...target, ...selection, ddl_table_match: tableRule, include_ddl_test_references: !source, sql_content: sql.trim() },
          { signal: ctrl.signal, silent: true, params: lookup ? { ticket_no: lookup } : undefined },
        )
        if (ctrl.signal.aborted || getAuthEpoch() !== epoch) return
        // Only the server can turn an opaque reference back into a matching summary.
        const refs = source ? [] : (data.references || []).map(referenceCandidate)
        data.items = [...(data.items || []).filter(t => t.mine || (sql.trim() && t.matched > 0)), ...refs]
        if (selection.ddl_test_ref && !refs.some(t => t.id === selection.ddl_test_ref)) {
          setIds([])
          message.warning('测试工单已不匹配或不可用，请重新选择')
          return
        }
        // Only a complete candidate scan can invalidate a previous selection.
        if (data.excluded !== undefined) {
          if (verified.current && !source) {
            const keep = ids.filter((id) => data.items?.some((t) => t.id === id))
            if (keep.length < ids.length) {
              setIds(keep)
              message.warning(verified.current !== serviceScope ? '服务已变更，已移除 ' + (ids.length - keep.length) + ' 张不再可关联的测试工单' : '测试工单已不匹配或不可用，请重新选择')
            }
          }
          verified.current = serviceScope
        }
        setResult({ ...data, scope: inputScope, key })
      } catch {
        if (!ctrl.signal.aborted && getAuthEpoch() === epoch)
          setResult({ scope: inputScope, key, items: [], message: '测试工单加载失败，请重新选择数据库', valid: false })
      }
    }, 250)
    return () => {
      clearTimeout(timer)
      ctrl.abort()
    }
  }, [key, ready])
  const pending = !ready || result?.key !== key
  const items = result?.scope === inputScope ? (result.items || []).filter(t => !pending || t.mine) : []
  const warning = pending ? null : scanWarning(result)
  const selected = items.filter((t) => ids.includes(t.id))
  const summaryOnly = selected.some((t) => t.summary_only)
  const keepProduction = !!sql.trim() && selected.some(t => t.keep_production)
  const text = publicationSQL(items, ids)
  const excluded = !pending && result?.scope === inputScope ? statusRows(result, lookup) : []
  const hint = !pending && result ? matchHint(result) : ''
  const { visible, unavailable, released, matching, authors } = historyRows(items, excluded, query, author)
  useEffect(() => {
    if (!lookup || pending || !result) return
    const found = statusRows(result, lookup).find((t) => t.no.toLowerCase() === lookup)
    setTab(found ? (found.published ? 'published' : 'blocked') : 'available')
  }, [lookup, pending, result])
  const available = tab === 'available'
  const filtered = available ? visible : tab === 'blocked' ? unavailable : released
  function emptyMessage() {
    if (warning) return warning
    if (pending) return '正在核对…'
    if (hint && available && !items.length && !excluded.length) return hint
    if (author !== 'all') return '当前提交人筛选下无匹配工单，可切换为全部提交人'
    if (query) {
      if (visible.length || unavailable.length || released.length) return '当前分类无搜索结果，请查看其他分类'
      if (result?.message?.includes('加载失败')) return result.message
      return lookup ? '当前租户未找到可见的测试工单，请核对工单号、环境及权限' : '未找到匹配的工单'
    }
    if (!available) return '暂无记录'
    if (excluded.length) return '暂无可关联工单，请查看不可关联或已发布工单'
    return result?.comparison || result?.message?.includes('必须选择')
      ? '暂无可引用的测试单。请核对库名与分库前缀、服务、生产 SQL 和测试执行结果。分批发布时请只选择本次待发的库。'
      : result?.message || '暂无可关联工单'
  }
  const apply = () => {
    fill(text)
    setOpen(false)
  }
  const panel = !target.database_id ? (
    '请先选择生产数据库'
  ) : serviceBlock ? (
    <Space direction="vertical" style={{ width: '100%' }}>
      <Select disabled placeholder={serviceBlock} />
      <Button disabled>选择测试工单（可多选）</Button>
    </Space>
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
        value={pending ? selected.map(t => t.id) : ids}
        onChange={setIds}
        options={items.map((t) => ({ value: t.id, label: t.no }))}
      />
      <Button onClick={() => setOpen(true)}>选择测试工单（可多选）</Button>
      {summaryOnly && <div>已选工单包含仅可查看摘要的记录，请自行填写生产 SQL。</div>}
      {!pending && result?.suggestion && (
        <Button type="link" onClick={() => applyPrefix(result.suggestion!)}>
          应用分表前缀 {result.suggestion}
        </Button>
      )}
      {!pending && result?.analysis && <PublicationReport a={result.analysis} />}
      {pending ? (
        '正在核对…'
      ) : result?.valid ? (
        <>
          <Alert type="success" message={result.referenced ? '跨租户测试已完整匹配，提交时需确认引用' : result.confirmation ? '关联校验通过，提交时需确认差异' : '关联校验通过'} />
          {result.release_scope?.required && <Alert type="warning" message="有未选择的生产库，提交时需确认发布范围" />}
          {!result.release_scope && <Alert type="warning" message="当前服务端未提供范围确认，版本管理仍按全部匹配生产库统计。" />}
        </>
      ) : (
        warning || <Alert type="warning" message={result?.message} />
      )}
      <Modal
        title="关联测试工单"
        open={open}
        width={1220}
        onCancel={() => setOpen(false)}
        footer={
          <Space>
            <Button
              disabled={summaryOnly || keepProduction || !text || pending || selected.length !== ids.length}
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
            <Select
              aria-label="筛选提交人"
              showSearch
              optionFilterProp="label"
              style={{ width: 168 }}
              options={authors}
              value={author}
              onChange={setAuthor}
            />
            <Input.Search
              allowClear
              style={{ width: 360, maxWidth: '100%' }}
              placeholder={available ? '搜索工单号、提交人、库名或可见 SQL' : '搜索工单号、提交人或库名'}
              value={search}
              onChange={(e) => setSearch(e.target.value)}
            />
            {available && (
              <Button
                disabled={pending || !!selection.ddl_test_ref || !matching.length}
                onClick={() => setIds([...new Set([...ids, ...matching.map((t) => t.id)])])}
              >
                选择有匹配的工单
              </Button>
            )}
          </Space>
          <div>{sql.trim() ? '本租户可组合多张测试单。跨租户仅可单选完整匹配的摘要，批量选择只包含本租户工单。' : '填写生产 SQL 后可查看其他人提交的匹配测试单。'}</div>
          {hint && (items.length > 0 || excluded.length > 0) && <Alert type="info" message={hint} />}
          {keepProduction && !summaryOnly && <Alert type="info" message="测试与生产的表清单不同。请保留生产 SQL，完成选择后核对差异。" />}
          {summaryOnly && (
            <Alert type="info" message="所选工单包含仅可查看摘要的记录，可正常关联和比对。为避免遗漏，整组不自动填入 SQL。" />
          )}
          {available && (
            <div>
              同一测试单可分批引用，可发布和已发布仅针对本次所选库。关联度按测试单计算，覆盖率按生产 SQL 计算。分库匹配请核对业务归属。
            </div>
          )}
          {!pending && result?.analysis && <div>已选工单合计 · <MatchSummary a={result.analysis} /></div>}
        </Space>
        {!pending && !warning && ids.length > 0 && !result?.valid && result?.message && (
          <Alert type="warning" message={result.message} />
        )}
        <Table<Candidate>
          size="small"
          key={JSON.stringify([tab, query, author])}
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
                  hideSelectAll: visible.some(t => t.reference),
                  getCheckboxProps: (t) => ({ disabled: pending || (ids.length > 0 && !ids.includes(t.id) && (!!selection.ddl_test_ref || !!t.reference)) }),
                  onChange: (keys) => {
                    const next = keys.map(String)
                    if (next.length > 1 && publicationSelection(next).ddl_test_ref) return
                    setIds(next)
                  },
                }
          }
          expandable={
            !available
              ? undefined
              : {
                  rowExpandable: (t) => !t.summary_only && !!t.parts?.length,
                  expandedRowRender: (t) =>
                    t.summary_only ? null : t.parts?.map((p) => (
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
                const first = !t.summary_only && t.parts?.find((p) => !p.used)
                const change = first && summarize(first.sql)
                return (
                  <>
                    {t.no}{t.mine ? '（本人）' : ''}
                    {t.summary_only && <div style={{ color: '#666' }}>仅可查看摘要</div>}
                    {change && change.object !== '—' && (
                      <div style={{ color: '#666', maxWidth: 200, overflowWrap: 'anywhere' }}>
                        {change.summary.slice(0, 12)} · {change.object}
                      </div>
                    )}
                  </>
                )
              },
            },
            { title: '匹配依据', render: (_, t) => <>
              {t.basis || '—'}
              {!!t.content_matched && <div>内容匹配 {t.content_matched}/{t.total}</div>}
            </> },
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
            { title: '提交人', dataIndex: 'user', render: (_, t) => t.user || '—' },
            { title: '执行时间', dataIndex: 'at' },
            {
              title: '可发布',
              hidden: !available,
              render: (_, t) => batchAvailability(t),
            },
          ]}
        />
      </Modal>
    </Space>
  )
  const confirm = async (addresses: DomainSource[], selected: DomainSource[], onReturn: () => void) => {
    if (!prod) return {}
    if (pending || !result?.valid || latestKey.current !== key) return false
    const approval = await confirmPublication(result, addresses, selected, !!source, onReturn)
    if (!approval) return false
    if (latestKey.current !== key) {
      message.warning('生产范围或关联内容已变化，请重新核对')
      return false
    }
    return approval
  }
  return {
    ids: selection.test_ticket_ids,
    reference: selection.ddl_test_ref,
    selectHistory(id: string, replace: boolean) {
      setIds((prev) => replace || !!selection.ddl_test_ref ? [id] : [...new Set([...prev, id])])
      setAuthor('all')
      setSearch('')
      setTab('available')
      setOpen(false)
    },
    panel,
    confirm,
    refresh: () => setRevision((n) => n + 1),
    confirmation: pending ? undefined : result?.confirmation,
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
