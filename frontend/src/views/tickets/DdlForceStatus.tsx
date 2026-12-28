import React, { useEffect, useRef, useState } from 'react'
import { Alert, Button, Checkbox, Input, Modal, Select, Space } from 'antd'
import api, { getAuthEpoch } from '../../api/request'
import { coverage, labels, Release, statusOf } from './ddlRelease'

export const correctionLimit = 20

export function CorrectionLimitNotice({ count }: { count: number }) {
  return count >= correctionLimit
    ? <Alert type="info" showIcon message={`每次最多勾选 ${correctionLimit} 条，已达上限，请取消部分勾选后再选。`} />
    : null
}

const restore = '恢复自动判定'
const choices = ['已上线', '部分执行', '未上线', '待核实']

export function ordinaryCorrection(row: Release) {
  return !row.removed && !row.tracking_closed && !row.intent_status && !!row.writable && !row.force_status_protected && !row.restricted &&
    (row.kind !== 'prod' || row.prod_tickets?.[0]?.status === 'executed')
}

function allowed(row: Release, reset = false) {
  return !!(!row.removed && !row.tracking_closed && row.force_status_protected && row.basis && row.tenant_id && !row.restricted &&
    row.test_tickets?.[0]?.ticket_id === row.test_ticket_id && !row.test_tickets[0].restricted &&
    (reset ? row.can_reset_force_status && row.reset_auto_status : row.can_force_status))
}

export function reviewableRows(rows: Release[], correct: boolean) {
  return rows.filter(row => !row.override && (row.force_status_protected
    ? allowed(row) && ['待提交生产单', '待核实'].includes(statusOf(row))
    : correct && ordinaryCorrection(row) && ['待核实', '生产已执行', '历史已执行'].includes(statusOf(row))))
}

export function ForceActions({ row, open }: { row: Release; open: (initial: string) => void }) {
  return <>
    {allowed(row) && <Button onClick={() => open('')}>强制修正状态</Button>}
    {allowed(row, true) && <Button onClick={() => open(restore)}>{restore}</Button>}
  </>
}

export function CorrectionRow({ row }: { row: Release }) {
  return <>
    <strong>
      {row.test_db} · {row.test_tickets.length
        ? '测试 ' + row.test_tickets.map(t => t.ticket_no + ' ' + (labels[t.status || ''] || '')).join('、')
        : '未关联测试'}
    </strong>
    {row.force_status_protected && <div>
      {row.tenant} · {row.test_submitter} · {row.test_created_at} · 工单完整性 {row.completeness}
    </div>}
    <div>生产 {row.prod_tickets?.map(t => t.ticket_no + ' ' + (labels[t.status || ''] || '')).join('、') || '未关联'} · 覆盖 {coverage(row)}</div>
    <div>当前 {statusOf(row)} · 系统判定 {row.auto_status}</div>
    {!!row.reasons?.length && <div style={{ color: '#ad6800' }}>{row.reasons.join('；')}</div>}
    <details>
      <summary>核查 SQL 和目标库</summary>
      <pre style={{ whiteSpace: 'pre-wrap', overflowWrap: 'anywhere' }}>{row.sql_snippet}</pre>
      {row.databases?.map(db => <div key={db.instance_id + db.db_name}>
        {db.env} / {db.instance_name} / {db.db_name} · {db.landed ? '成功' : db.blocked || '未确认'}
      </div>)}
    </details>
  </>
}

type Evidence = { evidence?: string; completed?: string }
type Draft = { batch: boolean; value: string; reason: string; proof: Record<string, Evidence>; confirmed: boolean }
export type ForceResult = { no: string; status: '成功' | '冲突' | '失败' | '未处理'; reason?: string }

export function canForce(rows: Release[], draft: Draft) {
  const { batch, value, reason, proof, confirmed } = draft
  if (!rows.length || rows.length > correctionLimit || !reason.trim() || !confirmed || (!batch && rows.length !== 1)) return false
  if (value === restore) return !batch && allowed(rows[0], true)
  return choices.includes(value) && rows.every(row => {
    const item = proof[row.test_ticket_id]
    return allowed(row) && row.tenant_id === rows[0].tenant_id && statusOf(row) !== value &&
      (!batch || (!row.override && ['待提交生产单', '待核实'].includes(statusOf(row)))) &&
      (!['已上线', '部分执行'].includes(value) || !!item?.evidence?.trim()) &&
      (value !== '部分执行' || !!item?.completed?.trim())
  })
}

function requestID() {
  return Array.from(crypto.getRandomValues(new Uint8Array(16)), byte => byte.toString(16).padStart(2, '0')).join('')
}

export async function submitForced(rows: Release[], draft: Draft, current: () => boolean, newID = requestID) {
  if (!canForce(rows, draft)) return []
  const results: ForceResult[] = []
  const reset = draft.value === restore
  let stop = ''
  for (const row of rows) {
    const no = row.test_tickets[0].ticket_no
    if (!current()) stop = '会话或租户已切换'
    if (stop) {
      results.push({ no, status: '未处理', reason: stop })
      continue
    }
    const proof = draft.proof[row.test_ticket_id]
    try {
      await api.post('/tickets/ddl-release-events', {
        test: row.test_ticket_id, tenant_id: row.tenant_id, basis: row.basis, request_id: newID(),
        kind: reset ? 'force_status_reset' : 'force_status', value: reset ? '' : draft.value,
        batch: draft.batch, confirmed: true, reason: draft.reason.trim(),
        evidence: reset ? undefined : proof?.evidence?.trim(),
        completed: draft.value === '部分执行' ? proof?.completed?.trim() : undefined,
      }, { silent: true })
      results.push({ no, status: '成功' })
    } catch (err: any) {
      const code = err.response?.status
      if (code === 401 || code === 403) stop = '登录或权限已失效'
      results.push({ no, status: code === 409 ? '冲突' : '失败',
        reason: err.response?.data?.message || stop || '保存结果未确认，请刷新核对' })
    }
  }
  return results
}

export type CorrectionProps = {
  rows: Release[]
  initial: string
  close: () => void
  reload: () => Promise<void>
  batch?: boolean
  mode?: React.ReactNode
  report: (results: ForceResult[]) => void
}

export function ForceCorrection({ rows, initial, batch = false, close, reload, mode, report }: CorrectionProps) {
  const [ids, select] = useState(() => batch ? [] : [rows[0].test_ticket_id])
  const [value, setValue] = useState(initial)
  const [reason, setReason] = useState('')
  const [proof, setProof] = useState<Record<string, Evidence>>({})
  const [confirmed, confirm] = useState(false)
  const [saving, setSaving] = useState(false)
  const running = useRef(false)
  const mounted = useRef(true)
  const epoch = useRef(getAuthEpoch())
  useEffect(() => {
    mounted.current = true
    return () => { mounted.current = false }
  }, [])
  const current = () => mounted.current && epoch.current === getAuthEpoch()
  const selected = rows.filter(r => ids.includes(r.test_ticket_id))
  const draft = { batch, value, reason, proof, confirmed }
  const reset = initial === restore
  const title = reset ? restore : '强制修正状态'
  const valid = canForce(selected, draft)
  const update = (id: string, patch: Evidence) => {
    confirm(false)
    setProof(prev => ({ ...prev, [id]: { ...prev[id], ...patch } }))
  }
  async function save() {
    if (!valid || running.current || !current()) return
    running.current = true
    setSaving(true)
    const summary = await submitForced(selected, draft, current)
    if (!mounted.current) return
    if (!current()) {
      close()
      return
    }
    report(summary)
    close()
    await reload()
  }
  return (
    <Modal open width={760} title={title + (batch ? ' · 已选 ' + selected.length + ' / ' + rows.length : '')}
      onCancel={() => { if (!saving) close() }} onOk={save} okText={reset ? '确认恢复' : '确认修正'}
      confirmLoading={saving} okButtonProps={{ disabled: !valid || saving }} cancelButtonProps={{ disabled: saving }}>
      <Space direction="vertical" style={{ width: '100%' }}>
        {!saving && mode}
        {!reset && <Select aria-label="修正状态" style={{ width: '100%' }} placeholder="请选择修正状态"
          value={value || undefined} disabled={saving}
          options={choices.map(v => ({ value: v, disabled: selected.some(r => statusOf(r) === v) }))}
          onChange={v => { setValue(v); confirm(false) }} />}
        {batch && <CorrectionLimitNotice count={selected.length} />}
        <div style={{ maxHeight: '44vh', overflowY: 'auto' }}>
          {rows.map(row => {
            const id = row.test_ticket_id
            const checked = ids.includes(id)
            const same = !reset && value === statusOf(row)
            return <div key={id} style={{ paddingBlock: 10, borderBottom: '1px solid #eee' }}>
              {batch && <Checkbox disabled={saving || same || (!checked && selected.length >= correctionLimit)} checked={checked} onChange={e => {
                confirm(false)
                select(e.target.checked ? [...ids, id] : ids.filter(key => key !== id))
              }}>{same ? '已是目标状态' : '已核对'}</Checkbox>}
              <CorrectionRow row={row} />
              {checked && value && <strong>{statusOf(row)} → {reset ? row.reset_auto_status + '（自动）' : value + '（人工）'}</strong>}
              {checked && !reset && <Input aria-label={row.test_tickets[0].ticket_no + ' 核查依据'} disabled={saving} maxLength={220} value={proof[id]?.evidence}
                placeholder={['已上线', '部分执行'].includes(value) ? '发布依据（必填）' : '核查依据（可选）'}
                onChange={e => update(id, { evidence: e.target.value })} />}
              {checked && value === '部分执行' && <Input aria-label={row.test_tickets[0].ticket_no + ' 已完成范围'} disabled={saving} maxLength={220} value={proof[id]?.completed}
                placeholder="已完成的环境或库（必填）" onChange={e => update(id, { completed: e.target.value })} />}
            </div>
          })}
        </div>
        <Input.TextArea aria-label="操作原因" maxLength={220} placeholder="请填写操作原因（必填）" disabled={saving}
          value={reason} onChange={e => { setReason(e.target.value); confirm(false) }} />
        {!reset && <Alert type="warning" message="人工修正期间暂停从本条变更补单。若已找到生产单，请先恢复自动判定再补关联。" />}
        <Checkbox checked={confirmed} disabled={saving || !canForce(selected, { ...draft, confirmed: true })}
          onChange={e => confirm(e.target.checked)}>
          我已逐项核实。只修改版本看板状态，不创建生产工单，不执行 SQL，不增加生产覆盖。
        </Checkbox>
      </Space>
    </Modal>
  )
}
