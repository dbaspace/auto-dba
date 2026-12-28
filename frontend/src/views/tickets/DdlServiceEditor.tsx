import React, { useEffect, useRef, useState } from 'react'
import { Alert, Button, Input, Modal, Select, Space, Spin, message } from 'antd'
import api, { getAuthEpoch } from '../../api/request'
import type { TicketRef } from './ddlRelease'

type Summary = {
  ticket_no: string
  tenant: string
  owner?: string
  owner_hint?: string
  empty_reason?: string
  working: string
  environment: string
  original: string[]
  current: string[] | null
  current_names: Record<string, string>
  services: { id: string; name: string; code: string }[]
  preview?: string
  saved?: boolean
}

const endpoint = '/tickets/ddl-service-maintenance'

export function editableNumbers(refs: TicketRef[]) {
  return [...new Set(refs.filter((r) => r.can_edit_service && r.ticket_no).map((r) => r.ticket_no))]
}

export function serviceDiff(current: string[], selected: string[], allowed: string[]) {
  const added = selected.filter((id) => !current.includes(id))
  const removed = current.filter((id) => !selected.includes(id))
  const valid = !!selected.length && !!(added.length || removed.length) && selected.every((id) => allowed.includes(id))
  return { added, removed, valid }
}

function lookup(no: string, signal: AbortSignal) {
  return api.get<{data: Summary}>(endpoint, { silent: true, signal, params: { ticket_no: no } })
    .then((res) => res.data.data)
}

function currentText(data: Summary) {
  return data.current?.map((id) => data.current_names[id]).join('、') || '未绑定'
}

type Reload = () => void

// The exact-number projection is deliberately independent of the board row.
// It contains no links to the ticket, its group or its SQL.
export function ServiceSummary({ no, reload }: { no: string; reload: Reload }) {
  const [data, setData] = useState<Summary>()
  const [error, setError] = useState('')
  useEffect(() => {
    const ctrl = new AbortController()
    const epoch = getAuthEpoch()
    lookup(no, ctrl.signal).then((result) => {
      if (!ctrl.signal.aborted && epoch === getAuthEpoch()) setData(result)
    }).catch((e) => {
      if (!ctrl.signal.aborted && epoch === getAuthEpoch()) {
        setError(e.response?.data?.message || '查询未完成，请刷新后重试')
      }
    })
    return () => ctrl.abort()
  }, [no])
  if (!data) return error ? <span>{error}</span> : <Spin size="small" />
  return <div>
    <strong>DDL 变更详情 · {data.ticket_no}</strong>　{data.tenant} · {data.environment} · 执行成功
    <div>关联服务　{currentText(data)} <DdlServiceEditor tickets={[data.ticket_no]} reload={reload} /></div>
  </div>
}

export function DdlServiceEditor({ tickets, reload, peers = [] }: {
  tickets: string[]
  reload: Reload
  peers?: TicketRef[]
}) {
  const [open, setOpen] = useState(false)
  if (!tickets.length) return null
  return <>
    <Button type="link" size="small" onClick={() => setOpen(true)}>维护服务</Button>
    {open && <EditorModal tickets={tickets} peers={peers} close={() => setOpen(false)} reload={reload} />}
  </>
}

function EditorModal({ tickets, close, reload, peers }: {
  tickets: string[]; close: () => void; reload: Reload; peers: TicketRef[]
}) {
  const [no, select] = useState(tickets.length === 1 ? tickets[0] : '')
  const [data, setData] = useState<Summary>()
  const [ids, setIDs] = useState<string[]>([])
  const [reason, setReason] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const request = useRef('')
  const epoch = useRef(getAuthEpoch()).current
  const active = useRef(false)
  useEffect(() => {
    active.current = true
    const ctrl = new AbortController()
    if (no) {
      setBusy(true)
      lookup(no, ctrl.signal).then((result) => {
        if (ctrl.signal.aborted || epoch !== getAuthEpoch()) return
        setData(result)
        setIDs(result.current || [])
      }).catch((e) => {
        if (!ctrl.signal.aborted && epoch === getAuthEpoch()) setError(e.response?.data?.message || '读取服务失败，请重新打开')
      }).finally(() => { if (!ctrl.signal.aborted) setBusy(false) })
    }
    return () => { active.current = false; ctrl.abort() }
  }, [no, epoch])

  const options = (data?.services || []).map((s) => ({ value: s.id, label: s.name + (s.code ? '（' + s.code + '）' : '') }))
  const current = data?.current || []
  const { added, removed, valid } = serviceDiff(current, ids, options.map((o) => o.value))
  const labels = (values: string[]) => values.map((id) => options.find((s) => s.value === id)?.label || data?.current_names[id]).join('、')
  const preview = data?.preview
  const differs = peers.some((p) => p.ticket_no !== no && p.service_ids &&
    (p.service_ids.length !== ids.length || p.service_ids.some((id) => !ids.includes(id))))
  async function submit() {
    if (busy || !data || !valid || (preview && !reason.trim()) || epoch !== getAuthEpoch()) return
    setBusy(true)
    setError('')
    try {
      if (!preview) request.current = Array.from(crypto.getRandomValues(new Uint8Array(16)), (v) => v.toString(16).padStart(2, '0')).join('')
      const res = await api.post<{data: Summary}>(endpoint, {
        ticket_no: no, service_ids: ids, request_id: request.current, preview, reason: preview ? reason.trim() : undefined,
      }, { silent: true })
      if (!active.current || epoch !== getAuthEpoch()) return
      const result = res.data.data
      if (result.saved) {
        message.success(no + ' 的服务已更新，可按工单号查回')
        close()
        reload()
      } else if (result.preview) {
        setData(result)
      } else {
        setError('未获得有效预览，请重新打开')
      }
    } catch (e: any) {
      if (!active.current || epoch !== getAuthEpoch()) return
      if ([400, 403, 404, 409].includes(e.response?.status)) {
        setData(undefined)
        setIDs([])
        setReason('')
      }
      setError(e.response?.data?.message || '请求未完成，请重试或刷新核对')
    } finally {
      if (active.current) setBusy(false)
    }
  }
  return <Modal open title="维护服务" onCancel={close} maskClosable={false} closable={!busy || !data} keyboard={!busy || !data} cancelButtonProps={{ disabled: busy && !!data }}
    onOk={submit} okText={preview ? '确认保存' : '预览差异'} confirmLoading={busy}
    okButtonProps={{ disabled: busy || !data || !valid || (!!preview && !reason.trim()) }}>
    <Space direction="vertical" size="middle" style={{ width: '100%' }}>
      <Select style={{ width: '100%' }} aria-label="选择工单" placeholder="请选择一张已执行工单" value={no || undefined}
        disabled={busy || tickets.length === 1} options={tickets.map((value) => ({ value, label: value }))}
        onChange={(value) => { select(value); setData(undefined); setReason(''); setIDs([]); setError('') }} />
      {error && <Alert type="warning" message={error} />}
      {data && <>
        <div>工单原租户　{data.tenant}　·　{data.environment}　·　执行成功
          {data.owner && <><br />登记库现属租户　{data.owner}</>}<br />工作租户　{data.working}</div>
        {data.owner_hint && <Alert type="info" message={data.owner_hint} />}
        <div>提交时服务　{data.original?.join('、') || '未绑定'}<br />当前服务　{currentText(data)}</div>
        <Select mode="multiple" style={{ width: '100%' }} placeholder="按服务名称或编码搜索"
          aria-label="调整后服务" optionFilterProp="label" disabled={busy}
          value={ids} onChange={(values) => { setIDs(values); setData({ ...data, preview: undefined }); setError('') }}
          options={options.concat(current.filter((id) => ids.includes(id) && !options.some((o) => o.value === id))
            .map((id) => ({ value: id, label: data.current_names[id] })))} />
        {!options.length && <Alert type="warning" message={data.empty_reason || "没有全部执行目标共同授权的可用服务，请核对服务授权及逻辑库绑定"} />}
        {ids.some((id) => !options.some((o) => o.value === id)) && <span>请移除不可用的旧服务并选择有效服务。</span>}
        {preview && <>
          <div>调整后服务　{labels(ids)}<br />新增　{labels(added) || '无'}<br />移除　{labels(removed) || '无'}</div>
          {differs && <Alert type="warning" message="调整后与同组其他工单的服务仍有差异" />}
          <Input.TextArea rows={3} maxLength={500} showCount value={reason} disabled={busy}
            onChange={(e) => setReason(e.target.value)} placeholder="请填写调整原因（必填）" />
        </>}
        <Alert type="info" message="仅更新所选工单的服务归属，后续提单按新服务匹配。同组其他工单、已有审批和执行记录保持原样，不会执行 SQL。" />
      </>}
    </Space>
  </Modal>
}
