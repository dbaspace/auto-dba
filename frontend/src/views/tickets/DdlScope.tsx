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
