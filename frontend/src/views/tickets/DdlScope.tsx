import React from 'react'
import { Alert } from 'antd'
import type { DomainSource } from '../../utils/instanceSource'

type ScopeItem = { env: string; name: string; instance: string; db: string }
type Bucket = { count: number; envs: number; items?: ScopeItem[] }
export type ScopeSummary = {
  test_no: string
  prod_id?: string
  actor?: string
  at?: string
  decision: 'confirmed_subset' | 'all_selected'
  matched: number
  envs: number
  previous: Bucket
  selected: Bucket
  excluded: Bucket
}

export type ScopePreview = { required: boolean; basis: string; tests: ScopeSummary[] }

function ScopeList({ title, bucket, addresses }: {
  title: string
  bucket: Bucket
  addresses?: DomainSource[]
}) {
  if (!bucket.count) return null
  const groups = new Map<string, string[]>()
  for (const item of bucket.items || []) {
    const domains = addresses?.filter((s) => s.instance_id === item.instance).map((s) => s.domain) || []
    const label = [item.name, item.db, domains.join('、')].filter(Boolean).join(' / ')
    const lines = groups.get(item.env) || []
    lines.push(label)
    groups.set(item.env, lines)
  }
  const hidden = bucket.count - (bucket.items?.length || 0)
  return (
    <div style={{ marginTop: 8 }}>
      <strong>{title} · {bucket.envs} 个环境，{bucket.count} 个库</strong>
      {Array.from(groups, ([env, labels]) => (
        <div key={env}>{env}　{labels.join('、')}</div>
      ))}
      {hidden > 0 && <div>其中 {hidden} 个库仅显示数量</div>}
    </div>
  )
}

export function ScopeReport({ scope, addresses, selected, preview = false }: {
  scope: ScopeSummary
  addresses?: DomainSource[]
  selected?: DomainSource[]
  preview?: boolean
}) {
  const subset = scope.decision === 'confirmed_subset'
  const heading = preview ? '匹配' : '提交时匹配'
  return (
    <div style={{ marginBlock: 12, overflowWrap: 'anywhere' }}>
      <Alert
        type={preview && subset ? 'warning' : 'info'}
        showIcon
        message={scope.test_no + ' · ' + heading + ' ' + scope.envs + ' 个生产环境，' + scope.matched + ' 个库'}
        description={
          <>
            {!preview && <div>
              {subset ? '已确认仅发布所选范围 · 确认人 ' : '已全部纳入 · 提交人 '}
              {scope.actor} · {scope.at ? new Date(scope.at).toLocaleString('zh-CN', { hour12: false }) : ''}
            </div>}
            <ScopeList bucket={scope.previous} title="此前已纳入（本单不重复提交）" addresses={addresses} />
            <ScopeList bucket={scope.selected} title="本次提交" addresses={selected} />
            <ScopeList bucket={scope.excluded} title={preview ? '未选择' : '已确认本次不发'} addresses={addresses} />
          </>
        }
      />
    </div>
  )
}

type TicketMatch = {
  id: string
  tests: number
  targets: number
  reason?: string
  changed?: boolean
  remaining?: string
  release_scopes?: ScopeSummary[]
}

function scopeCount(group: Bucket) {
  return group.envs + ' 环境 / ' + group.count + ' 库'
}

export function TicketPublicationScope({ match }: { match: TicketMatch }) {
  const { tests, targets, id, reason, changed, remaining, release_scopes: scopes } = match
  const heading = id + ' · ' + tests + ' 张测试单 · ' + targets + ' 个计划库'
  const warning = changed ? '工单版本或目标已变化，请重新核对关联版本' : ''
  const description = [reason, remaining].filter(Boolean).join(' · ')
  if (!scopes?.length) {
    return <Alert type={changed || remaining ? 'warning' : 'info'} message={warning || heading} description={description} />
  }
  const one = tests === 1 && scopes.length === 1 ? scopes[0] : undefined
  const external = id.includes('跨租户')
  return (
    <>
      {(changed || remaining) && <Alert type="warning" message={warning || heading} description={description} />}
      <details className="ticket-publication-scope">
        <summary>
          <span>{external ? '已引用跨租户测试单' : '关联测试单'} {tests} 张</span>
          {changed && <strong>提交时范围，需重新核对</strong>}
          {one ? <>
            <span>提交时匹配 {one.envs} 环境 / {one.matched} 库</span>
            {one.previous.count > 0 && <span>此前已纳入 {scopeCount(one.previous)}</span>}
            <strong>本次提交 {scopeCount(one.selected)}</strong>
            {one.excluded.count > 0 ? <span>已确认本次不发 {scopeCount(one.excluded)}</span>
              : one.decision === 'all_selected' && <span>已全部纳入</span>}
          </> : <>
            <span>可核对 {scopes.length} 条范围记录</span>
            {scopes.some((s) => s.excluded.count > 0) && <span>含本次不发范围</span>}
          </>}
          {external && !changed && !remaining && <span>{reason}</span>}
          <span className="scope-expand">展开明细 ▾</span>
          <span className="scope-collapse">收起明细 ▴</span>
        </summary>
        <div>{heading}{!external && !changed && !remaining && reason && ' · ' + reason}</div>
        {scopes.map((scope, i) => <ScopeReport key={i} scope={scope} />)}
      </details>
    </>
  )
}
