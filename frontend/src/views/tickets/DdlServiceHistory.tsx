import React, { useEffect, useState } from 'react'
import { Alert, Button, Input, Modal, Space } from 'antd'
import api, { getAuthEpoch } from '../../api/request'
import { resolveService, splitServiceIds, type ServiceView } from './ddlService'

type Ticket = { id: string; no: string; db: string; at: string; service_id: string; service_name: string }
type Lookup = { message?: string; ticket?: Ticket }
type Props = {
  request: { instance_id: string; database_id: string; sql_content: string; db_name: string; need_rollback: string }
  view: ServiceView
  selection: string
  selectedTickets: string[]
  apply: (ids: string[], ticket?: string) => void
}

// The parent unmounts the lookup while resolving a new target or SQL policy.
export default function DdlServiceHistory({ request, view, selection, selectedTickets, apply }: Props) {
  const [open, setOpen] = useState(false)
  const [input, setInput] = useState('')
  const [search, setSearch] = useState('')
  const [attempt, setAttempt] = useState(0)
  const [result, setResult] = useState<Lookup>()
  const recommend = !open && !selection && !!request.sql_content && view.suggested?.length !== 1
  const epoch = getAuthEpoch()
  useEffect(() => {
    setResult(undefined)
    if (!recommend && !search) return
    const ctrl = new AbortController()
    const timer = window.setTimeout(async () => {
      try {
        const { data } = await api.post<{ data: Lookup }>('/tickets/ddl-service', request, {
          params: search ? { ticket_no: search } : { recommend: '1' },
          silent: true, signal: ctrl.signal,
        })
        if (ctrl.signal.aborted || getAuthEpoch() !== epoch) return
        const found = data.data.ticket
        if (found && (!found.service_id || resolveService(view, splitServiceIds(found.service_id)).id !== found.service_id)) {
          setResult({ message: '服务配置已变更，请重新选择数据库' })
        } else setResult(data.data)
      } catch {
        if (!ctrl.signal.aborted && getAuthEpoch() === epoch) setResult({ message: '查询失败，请重试' })
      }
    }, recommend ? 350 : 0)
    return () => { ctrl.abort(); window.clearTimeout(timer) }
  }, [recommend, search, attempt, epoch])

  function toggle(next: boolean) {
    setResult(undefined)
    setSearch('')
    setInput('')
    setOpen(next)
  }
  const hint = recommend ? result?.ticket : undefined
  const ticket = search && open ? result?.ticket : undefined
  const linkTicket = view.require_test_ticket !== false
  const replacing = linkTicket && selection !== ticket?.service_id && selectedTickets.some((id) => id !== ticket?.id)
  return (
    <>
      {hint && <Alert type="info" message={`测试工单 ${hint.no} 的 SQL 有匹配，建议选择「${hint.service_name}」`}
        action={<Button size="small" onClick={() => apply(splitServiceIds(hint.service_id))}>使用推荐服务</Button>} />}
      <Button type="link" style={{ padding: 0 }} onClick={() => toggle(true)}>按测试工单号查找服务</Button>
      <Modal open={open} title="按测试工单号查找服务" onCancel={() => toggle(false)}
        okText={linkTicket ? '使用该服务并关联工单' : '使用该服务'} cancelText="取消" okButtonProps={{ disabled: !ticket }}
        onOk={() => {
          if (!ticket || getAuthEpoch() !== epoch) return
          apply(splitServiceIds(ticket.service_id), linkTicket ? ticket.id : undefined)
          toggle(false)
        }}>
        <Space direction="vertical" style={{ width: '100%' }}>
          <Input.Search placeholder="输入完整测试工单号" value={input} allowClear
            loading={!!search && !result}
            onChange={(e) => { setInput(e.target.value); setSearch(''); setResult(undefined) }}
            onSearch={(value) => { setSearch(value.trim()); setAttempt((n) => n + 1) }} />
          {search && result?.message && <Alert type="warning" message={result.message} />}
          {ticket && (
            <div>
              <div>{ticket.no} · {ticket.db}</div>
              <div>已成功执行 · {ticket.at}</div>
              <div>服务 · {ticket.service_name}</div>
              {replacing && <Alert type="warning" message="将替换已选服务和测试工单，保留生产 SQL" />}
              {linkTicket && <div>关联后将重新校验生产 SQL，仍需满足提交条件。</div>}
            </div>
          )}
        </Space>
      </Modal>
    </>
  )
}
