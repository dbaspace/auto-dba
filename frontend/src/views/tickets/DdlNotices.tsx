import React from 'react'
import { Alert, Space } from 'antd'
import './DdlNotices.css'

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
export function pct(matched: number, total: number) {
  return total ? Number(((100 * matched) / total).toFixed(2)) + '%' : '—'
}

export function MatchSummary({ a }: { a: Analysis }) {
  return (
    <strong>
      历史关联度 {pct(a.Matched, a.Tests)}（最低 {a.Minimum}%） · 生产 SQL 覆盖率 {pct(a.Matched, a.Production)}（{a.Matched}/{a.Production} 项）
    </strong>
  )
}

type Notice = { level: 'error' | 'warning' | 'info'; text: string; short?: string }

function notices(a: Analysis) {
  const rows: Notice[] = []
  if (a.Matched * 5 < a.Tests * 4) rows.push({
    level: 'warning', short: '关联度低于 80%', text: '关联度低于 80%，请核对发布范围',
  })
  if (a.Extra?.length) rows.push({
    level: a.Matched * 2 < a.Production ? 'error' : 'warning',
    short: '生产 ' + a.Extra.length + ' 项未匹配', text: '生产有 ' + a.Extra.length + ' 项未匹配，请核对执行风险',
  })
  a.Hints?.forEach(text => rows.push({ level: 'info', text }))
  a.Warnings?.forEach(text => rows.push({ level: 'warning', text }))
  const checks = rows.filter(n => n.level !== 'info')
  const hints = rows.filter(n => n.level === 'info')
  const risk = checks.map(n => n.short).filter(Boolean).join(' · ')
  const level = checks.some(n => n.level === 'error') ? 'error' : checks.length ? 'warning' : 'info'
  return { rows, checks, hints, risk, level }
}

function Statistics({ a }: { a: Analysis }) {
  return <>
    <MatchSummary a={a} />
    <div>测试 {a.TestSQL} 条 / {a.Tests} 项，生产 {a.ProdSQL} 条 / {a.Production} 项，匹配 {a.Matched} 项</div>
  </>
}

function sqlDetails(a: Analysis) {
  return ([
    ['未匹配的生产 SQL', a.Extra, true],
    ['测试未发布', a.Remaining, false],
  ] as const).map(([title, lines, expanded]) =>
    lines?.length ? (
      <details key={title} open={expanded}>
        <summary>{title} · {lines.length} 项</summary>
        <pre style={{ maxHeight: 260, overflow: 'auto', whiteSpace: 'pre-wrap', overflowWrap: 'anywhere' }}>
          {lines.join('\n')}
        </pre>
      </details>
    ) : null,
  )
}

function NoticeGroup({ title, rows }: { title: string; rows: Notice[] }) {
  if (!rows.length) return null
  return <>
    <strong>{title}（{rows.length} 条）</strong>
    <ul>{rows.map(({ level, text }, i) => <li key={i} data-level={level}>{level === 'error' && '错误 · '}{text}</li>)}</ul>
  </>
}

function NoticeBox({ data, title, level, children }: {
  data: ReturnType<typeof notices>
  title: React.ReactNode
  level: string
  children?: React.ReactNode
}) {
  return (
    <details className="ddl-notices" data-level={level}>
      <summary>
        <span className="ddl-notices-toggle"><span>展开提示 ▾</span><span>收起提示 ▴</span></span>
        {title}
      </summary>
      <div className="ddl-notices-body">
        {children}
        <NoticeGroup title="需核对" rows={data.checks} />
        <NoticeGroup title="匹配说明" rows={data.hints} />
      </div>
    </details>
  )
}

export function PublicationReport({ a, collapsible = false }: { a: Analysis; collapsible?: boolean }) {
  const data = notices(a)
  const { checks, rows, level, risk } = data
  const prefix = level === 'error' ? '错误 · ' : level === 'warning' ? '⚠ ' : ''
  const label = risk || (checks.length ? '有 ' + checks.length + ' 条需核对' : '匹配说明')
  return (
    <Space direction="vertical" style={{ width: '100%' }}>
      <MatchSummary a={a} />
      <div>测试 {a.TestSQL} 条 / {a.Tests} 项，生产 {a.ProdSQL} 条 / {a.Production} 项，匹配 {a.Matched} 项</div>
      {collapsible ? rows.length > 0 && (
        <NoticeBox level={level} data={data} title={prefix + label + ' · 共 ' + rows.length + ' 条提示'} />
      ) : rows.map((n, i) => <Alert key={i} type={n.level} message={n.text} />)}
      {sqlDetails(a)}
    </Space>
  )
}

type Preview = {
  analysis?: Analysis
  valid: boolean
  message: string
  confirmation?: string
  referenced?: boolean
  release_scope?: { required: boolean }
}

export function SubmissionReport({ result }: { result: Preview }) {
  const { analysis: a, valid, message, confirmation, referenced, release_scope: scope } = result
  const tasks = [referenced && '引用', confirmation && '差异', scope?.required && '发布范围'].filter(Boolean)
  const success = referenced ? '跨租户测试已完整匹配，提交时需确认引用' : confirmation ? '关联校验通过，提交时需确认差异' : '关联校验通过'
  const range = scope?.required && '有未选择的生产库，提交时需确认发布范围'
  const compatibility = valid && !scope && <Alert type="warning" message="当前服务端未提供范围确认，版本管理仍按全部匹配生产库统计。" />
  if (!a) return valid ? <>
    <Alert type="success" message={success} />
    {range && <Alert type="warning" message={range} />}
    {compatibility}
  </> : <Alert type="warning" showIcon message={message} />
  const data = notices(a)
  const { checks, hints, risk, level } = data
  const count = checks.length ? ' · ' + checks.length + (level === 'error' ? ' 条需核对（含错误）' : ' 条警告')
    : hints.length ? ' · ' + hints.length + ' 条说明' : ''
  const title = <>
    <strong>{valid ? '校验通过' : '无法提交'}{count}</strong>
    <span className="ddl-notices-line">关联度 {pct(a.Matched, a.Tests)} · 生产覆盖率 {pct(a.Matched, a.Production)}</span>
    {!valid && <strong className="ddl-notices-line">{message}</strong>}
    {risk && <span className="ddl-notices-line">{risk}</span>}
    {valid && tasks.length > 0 && <span className="ddl-notices-line">⚠ 提交时需确认{tasks.join('和')}</span>}
  </>
  return <>
    <NoticeBox data={data} title={title} level={!valid ? 'error' : level === 'info' && tasks.length ? 'warning' : level}>
      <Statistics a={a} />
      {valid && <div>{success}</div>}
      {valid && range && <div>{range}</div>}
    </NoticeBox>
    {compatibility}
    {sqlDetails(a)}
  </>
}
