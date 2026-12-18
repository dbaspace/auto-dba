import React, { useEffect, useState } from 'react'
import { Alert, Button, Checkbox, Input, Modal, Select, Space, message } from 'antd'
import api, { getAuthEpoch } from '../../api/request'
import { automaticCandidate, compareLines } from './ddlRelease'

type Candidate = {
  id: string
  no: string
  user: string
  db: string
  version: number
  at: string
  targets?: string[]
  grade: string
  why: string
  statements: { sql: string; action?: string; table?: string; object?: string }[]
}
type Preview = { basis: string; policy: string; items?: Candidate[] }
function Evidence({ item }: { item: Candidate }) {
  return (
    <details>
      <summary>
        {item.no} · {item.db} · {item.user} · v{item.version} · {item.at || '无逐库执行时间'} · {item.grade} 级
      </summary>
      <div>{item.why}</div>
      {item.statements?.map((s, i) => (
        <pre style={{ whiteSpace: 'pre-wrap', overflowWrap: 'anywhere' }} key={i}>
          {i + 1}. {s.sql}
        </pre>
      ))}
    </details>
  )
}
export function useDdlMatch(input: object | undefined, sql: string) {
  const key = JSON.stringify([input, getAuthEpoch()])
  const [result, setResult] = useState<Preview & { key: string }>()
  const [error, fail] = useState(false)
  const [ids, select] = useState<string[]>([])
  const [reason, setReason] = useState('')
  const [manual, setManual] = useState(false)
  const [refresh, retry] = useState(0)
  const [open, show] = useState(false)
  const [search, filter] = useState('')
  useEffect(() => {
    show(false)
    fail(false)
    select([])
    setReason('')
    setManual(false)
    filter('')
    setResult(undefined)
    if (!input) return
    const controller = new AbortController()
    const timer = setTimeout(() => {
      api
        .post<Preview>('/tickets/ddl-match', input, { signal: controller.signal, silent: true })
        .then(({ data }) => {
          if (controller.signal.aborted) return
          setResult({ ...data, key })
          const id = automaticCandidate(data.policy, data.items)
          if (id) select([id])
        })
        .catch(() => {
          if (!controller.signal.aborted) fail(true)
        })
    }, 800)
    return () => {
      clearTimeout(timer)
      controller.abort()
    }
  }, [key, refresh])
  const active = input && result?.key === key ? result : undefined
  const items = active?.items || []
  const chosen = items.filter((i) => ids.includes(i.id))
  const automatic =
    !manual && chosen.length === 1 && chosen[0].id === automaticCandidate(active?.policy || '', items)
  const decision = chosen.length
    ? { mode: automatic ? 'auto' : 'manual', ids, basis: active?.basis, reason }
    : { mode: 'skip' }
  const invalid = !!chosen.length && !automatic && !reason.trim()
  const combined = chosen.flatMap((c) => c.statements.map((s) => s.sql)).join(';\n')
  const panel = !input ? null : error ? (
    <Space>
      未能核对候选，可独立提交
      <Button type="link" onClick={() => retry((n) => n + 1)}>
        重试
      </Button>
    </Space>
  ) : !active ? (
    <span>正在核对测试记录，此时提交将不关联</span>
  ) : !items.length ? null : (
    <>
      <Space wrap>
        <Button type="link" style={{ padding: 0 }} onClick={() => show(true)}>
          {automatic
            ? '将自动关联 ' + chosen[0].no
            : chosen.length
              ? '已选 ' + chosen.length + ' 张测试单'
              : '查看 ' + items.length + ' 张相关测试单'}
        </Button>
        {chosen.length > 0 && (
          <Button
            type="link"
            onClick={() => {
              select([])
              setManual(true)
            }}
          >
            取消关联
          </Button>
        )}
      </Space>
      <Button type="link" size="small" onClick={() => retry((n) => n + 1)}>
        重新核对
      </Button>
      {automatic && <div>{chosen[0].why}</div>}
      {invalid && <Alert type="warning" message="请填写关联依据或取消关联" />}
      <Modal
        title="核对测试工单"
        open={open}
        width={820}
        onCancel={() => show(false)}
        footer={<Button onClick={() => show(false)}>关闭</Button>}
      >
        <Space direction="vertical" style={{ width: '100%' }}>
          <Alert
            message={
              active.policy === 'simulate'
                ? '只读模拟，不建立关联'
                : '勾选后随工单提交。原文对比无法证明结构等价，多次迭代请核对执行顺序。'
            }
          />
          <Input
            allowClear
            placeholder="搜索工单号、提交人、对象或 SQL"
            value={search}
            onChange={(e) => filter(e.target.value)}
          />
          {items
            .filter((x) => JSON.stringify(x).toLowerCase().includes(search.trim().toLowerCase()))
            .map((x) => (
              <div key={x.id} style={{ display: 'flex', gap: 10 }}>
                <Checkbox
                  aria-label={'关联 ' + x.no}
                  disabled={active.policy === 'simulate'}
                  checked={ids.includes(x.id)}
                  onChange={(e) => {
                    setManual(true)
                    select(e.target.checked ? [...ids, x.id] : ids.filter((id) => id !== x.id))
                  }}
                />
                <div style={{ minWidth: 0 }}>
                  <Evidence item={x} />
                  <small>
                    {x.why}
                    {x.targets?.length ? ' · 计划覆盖 ' + x.targets.length + ' 个库，本单只执行当前库' : ''}
                  </small>
                </div>
              </div>
            ))}
          {chosen.length > 0 && (
            <>
              <strong>语句对比（− 测试，+ 本次）</strong>
              <pre style={{ whiteSpace: 'pre-wrap', maxHeight: 250, overflow: 'auto' }}>
                {compareLines(combined, sql)}
              </pre>
              {!automatic && (
                <Input.TextArea
                  placeholder="填写关联依据、SQL 差异或剩余待发布内容"
                  maxLength={160}
                  value={reason}
                  onChange={(e) => setReason(e.target.value)}
                />
              )}
            </>
          )}
        </Space>
      </Modal>
    </>
  )
  return { panel, decision, invalid }
}

export function MatchPolicy() {
  const [open, show] = useState(false)
  const [tenantId, setTenantId] = useState('')
  const [required, setRequired] = useState(false)
  const [tenant, setTenant] = useState('')
  const [mode, setMode] = useState('recommend')
  const [reason, setReason] = useState('')
  const [ticket, setTicket] = useState('')
  const [replay, setReplay] = useState<{ ticket: string; data: Preview }>()
  const path = '/tickets/ddl-match-policy'
  return (
    <>
      <Button
        onClick={async () => {
          const { data } = await api.get(path)
          setTenant(data.tenant)
          setTenantId(data.id)
          setRequired(data.required)
          setMode(data.mode)
          setReason('')
          setReplay(undefined)
          setTicket('')
          show(true)
        }}
      >
        关联策略
      </Button>
      <Modal
        open={open}
        title={'DDL 关联策略 · ' + tenant}
        okText="保存策略"
        okButtonProps={{ disabled: !reason.trim() }}
        onCancel={() => show(false)}
        onOk={async () => {
          await api.post(path, { mode, reason, tenant: tenantId, required })
          message.success('已保存当前租户策略')
          show(false)
        }}
      >
        <Space direction="vertical" style={{ width: '100%' }}>
          <Select
            style={{ width: '100%' }}
            value={mode}
            onChange={(v) => {
              setMode(v)
              if (v === 'simulate') setRequired(false)
            }}
            options={[
              { label: '模拟 · 不建立新关联', value: 'simulate' },
              { label: '仅推荐 · 手动确认', value: 'recommend' },
              { label: '自动关联 · 仅 A 级', value: 'auto' },
            ]}
          />
          <Checkbox
            disabled={mode === 'simulate'}
            checked={required}
            onChange={(e) => setRequired(e.target.checked)}
          >
            生产 DDL 必须关联测试工单
          </Checkbox>
          {required && (
            <Alert type="warning" message="将阻止无来源的生产 DDL 提交，分库请从变更组按目标逐库创建。" />
          )}
          {mode === 'auto' && (
            <Alert type="warning" message="仅在已核对历史样本后开启。该设置只影响当前工作租户的新工单。" />
          )}
          <Input value={reason} onChange={(e) => setReason(e.target.value)} placeholder="策略调整依据（必填）" />
          <strong>历史生产单模拟</strong>
          <span>按当前映射和生产提交时间核对独立测试记录，不执行 SQL，不写入关联。</span>
          <Input.Search
            placeholder="本租户生产工单号"
            value={ticket}
            onChange={(e) => {
              setTicket(e.target.value)
              setReplay(undefined)
            }}
            enterButton="模拟"
            onSearch={async (value) => {
              setReplay(undefined)
              const { data } = await api.get('/tickets/ddl-match-replay', { params: { ticket: value.trim() } })
              setReplay({ ticket: value, data })
            }}
          />
          {replay &&
            replay.ticket === ticket &&
            (replay.data.items?.length
              ? replay.data.items.map((x) => <Evidence key={x.id} item={x} />)
              : '没有可用的独立候选')}
        </Space>
      </Modal>
    </>
  )
}
