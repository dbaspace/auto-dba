import React, { useEffect, useRef, useState } from 'react'
import { Alert, Button, Checkbox, Input, Modal, Space, message } from 'antd'
import api, { getAuthEpoch } from '../../api/request'
import { coverage, Release, summarize } from './ddlRelease'

const names = {
  verify: '核实库划转',
  undo: '撤销划转处理',
  remove: '移出版本管理',
  restore: '恢复到版本管理',
}
type Action = keyof typeof names
export type CaseView = {
  basis: string
  working: string
  executed?: string
  owners: string
  resources?: string[]
  actions?: (Action | 'close')[] | null
  notice: string
}
type Props = {
  mode: 'transfer' | 'isolate'
  row: Release
  reload: () => Promise<void>
  view?: CaseView
}

const path = (row: Release) => '/tickets/' + encodeURIComponent(row.test_ticket_id) + '/ddl-history-link'
const params = (row: Release) => ({ kind: 'handling', tenant_id: row.tenant_id })

export function useDDLCase(row?: Release) {
  const [data, set] = useState<{ row: Release; view: CaseView; epoch: number }>()
  const epoch = getAuthEpoch()
  useEffect(() => {
    set(undefined)
    if (!row?.inspect_handling || row.restricted || !row.tenant_id) return
    const ctrl = new AbortController()
    const accept = (view: CaseView) => {
      if (!ctrl.signal.aborted && epoch === getAuthEpoch()) set({ row, view, epoch })
    }
    api.get(path(row), { params: params(row), signal: ctrl.signal, silent: true })
      .then(({ data }) => { if (data?.basis) accept(data) })
      .catch(() => accept({ basis: '', notice: '无法核实原执行目标和归属，请刷新匹配结果。', working: '', owners: '' }))
    return () => ctrl.abort()
  }, [row, epoch])
  return data && data.row === row && data.epoch === epoch ? data.view : undefined
}

export function CaseActions({ mode, row, reload, view }: Props) {
  const [action, open] = useState<Action>()
  if (!view || !row.inspect_handling || row.restricted) return null
  const actions: Action[] = mode === 'transfer' ? ['verify', 'undo'] : ['remove', 'restore']
  const allowed = actions.filter(k => view.basis && view.actions?.includes(k))
  return <>
    {mode === 'transfer' && <div>
      {view.working && <div>工单原租户　{row.tenant}　登记库现属租户　{view.owners || '待核实'}　工作租户　{view.working}</div>}
      {view.notice && <div style={{ color: '#666' }}>{view.notice}</div>}
      {!!view.resources?.length && <details><summary>原执行目标和生产映射（{view.resources.length}）</summary>
        {view.resources.map(s => <div key={s}>{s}</div>)}
      </details>}
    </div>}
    {!!allowed.length && <Space wrap>
      {allowed.map(k => <Button danger={k === 'remove'} key={k} onClick={() => open(k)}>{names[k]}</Button>)}
    </Space>}
    {action && allowed.includes(action) && <CaseModal key={view.basis} row={row} view={view} action={action}
      close={() => open(undefined)} reload={reload} />}
  </>
}

function CaseModal({ row, action, view, close, reload }: Omit<Props, 'view' | 'mode'> & {
  action: Action; view: CaseView; close: () => void
}) {
  const [end, setEnd] = useState(false)
  const [confirm, setConfirm] = useState(false)
  const [all, setAll] = useState(false)
  const [reason, setReason] = useState('')
  const [handoff, setHandoff] = useState('')
  const [difference, setDifference] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const [epoch] = useState(getAuthEpoch)
  const [request] = useState(() => Array.from(crypto.getRandomValues(new Uint8Array(16)), v => v.toString(16).padStart(2, '0')).join(''))
  const active = useRef(true)
  useEffect(() => {
    active.current = true
    return () => { active.current = false }
  }, [])
  const valid = reason.trim() && confirm && all && (!end || (handoff.trim() && difference.trim()))
  const save = async () => {
    if (!valid || busy || epoch !== getAuthEpoch()) return
    setBusy(true)
    try {
      await api.post(path(row), {
        action: end ? 'close' : action, basis: view.basis, request_id: request,
        reason: reason.trim(), confirmed: confirm, all_targets: all, end_confirmed: end,
        handoff: end ? handoff.trim() : '', difference: end ? difference.trim() : '',
      }, { params: params(row), silent: true })
      if (!active.current || epoch !== getAuthEpoch()) return
      message.success(action === 'remove' ? '已移出。重置筛选后，可在原租户输入完整工单号找回。' : '已保存，正在刷新版本管理')
      close()
      await reload()
    } catch (e: any) {
      if (!active.current || epoch !== getAuthEpoch()) return
      setBusy(false)
      setError(e.response?.data?.message || '保存结果未确认，请刷新核实')
    }
  }
  return <Modal open title={names[action]} onCancel={close} closable={!busy} maskClosable={false}
    keyboard={!busy} cancelButtonProps={{ disabled: busy }} confirmLoading={busy}
    okButtonProps={{ disabled: !valid, danger: action === 'remove' || end }} onOk={save}
    okText={end ? '确认结束原租户待办' : '确认' + names[action]}>
    <Space direction="vertical" style={{ width: '100%' }}>
      <div>{row.test_tickets[0]?.ticket_no} · {row.test_submitter} · {row.tenant} · {row.test_db} · {summarize(row.sql_snippet).object}</div>
      <div>提交时间　{row.test_created_at}　执行结束　{view.executed || '未记录'}　生产覆盖　{coverage(row)}</div>
      <div>工作租户　{view.working}　现属租户　{view.owners}</div>
      <div style={{ maxHeight: 160, overflow: 'auto' }}>{view.resources?.map(s => <div key={s}>{s}</div>)}</div>
      {[row.history_hint, ...(row.history_matches || []), ...(row.reasons || [])].filter(Boolean).map(s => <div key={s}>{s}</div>)}
      <Checkbox checked={all} onChange={e => setAll(e.target.checked)}>{action === 'remove'
        ? '已核实全部实际执行库均属误操作，不能仅因部分分库出错而移出整单'
        : '已逐库核对执行目标、版本和归属'}</Checkbox>
      {action === 'verify' && view.actions?.includes('close') && <Checkbox checked={end}
        onChange={e => { setEnd(e.target.checked); setConfirm(false) }}>结束原租户待办</Checkbox>}
      {end && <>
        <Input.TextArea maxLength={250} value={handoff} onChange={e => setHandoff(e.target.value)} placeholder="交接依据（必填）" />
        <Input.TextArea maxLength={250} value={difference} onChange={e => setDifference(e.target.value)} placeholder="差异核对结论（必填）" />
      </>}
      <Input.TextArea maxLength={250} value={reason} onChange={e => setReason(e.target.value)} placeholder="操作原因（必填）" />
      <Checkbox checked={confirm} onChange={e => setConfirm(e.target.checked)}>
        {action === 'remove' ? '只移出版本管理并停止新引用，原工单、执行记录和已创建的表仍保留'
          : end ? '确认已交接且差异均已解释，只结束原租户跟踪，保留真实覆盖和原判断'
          : '确认按当前证据处理，不迁移工单、不执行 SQL、不改变审批与授权'}
      </Checkbox>
      {error && <Alert type="error" message={error} />}
    </Space>
  </Modal>
}
