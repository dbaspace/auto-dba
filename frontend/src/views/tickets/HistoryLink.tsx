import React, { useEffect, useState } from 'react'
import { Alert, Button, DatePicker, Input, Modal, Space, Table, Tag, message } from 'antd'
import api, { getAuthEpoch } from '../../api/request'
import type { Release } from './ddlRelease'

type Item = {
  id: string
  no: string
  submitter: string
  created: string
  executed?: string
  version: number
  status: string
  service: string
  current_service?: string
  comparison?: string
  text_same?: boolean
  notes?: string[]
  targets: string[]
  landed?: string[]
  sql?: string
  same: boolean
}
type Page = { test?: Item; items: Item[] | null; total: number; message?: string }
type Preview = {
  test: Item
  items: Item[]
  basis: string
  completeness: string
  state: string
  done: number
  total: number
  reasons?: string[]
}
type Props = { row: Release; reload: () => Promise<void> }

export function previewLabel(p: Preview) {
  return [p.completeness, p.state, p.state === '历史已执行' ? '历史记录' : '生产覆盖 ' + p.done + '/' + p.total].join(' · ')
}

export function historyTime(raw: string) {
  const date = new Date(raw)
  return Number.isNaN(date.getTime()) ? raw : date.toLocaleString('zh-CN', { timeZone: 'Asia/Shanghai', hour12: false })
}

function ticketInfo(t: Item, compare?: Item) {
  const lines = compare?.sql?.replace(/\r\n/g, '\n').split('\n')
  return (
    <section style={{ minWidth: 0, lineHeight: 1.8, overflowWrap: 'anywhere' }}>
      <strong>{t.no} · {t.status} · {t.submitter}</strong>
      <div>提交时间　{historyTime(t.created)}　执行结束　{t.executed ? historyTime(t.executed) : '无执行时间'}</div>
      <div>提交时服务　{t.service || '未记录'}　当前有效服务　{(t.current_service ?? t.service) || '未绑定'}</div>
      {t.notes?.map(n => <div key={n}>{n}</div>)}
      {t.comparison && <div>{t.text_same ? '原文一致' : '原文有差异'} · {t.comparison}</div>}
      <div>SQL 版本　{t.version || '无版本号'}</div>
      <div>目标　{t.targets.join('、')}</div>
      <div>逐库证据　{t.landed?.join('、') || '未找到成功记录'}</div>
      {compare && <Tag color={t.same ? 'green' : 'orange'}>{t.same ? 'SQL 与分库规则一致' : 'SQL 或分库规则有差异，请核实'}</Tag>}
      <pre style={{ maxHeight: 250, overflow: 'auto', background: '#f6f7fa', padding: 10, whiteSpace: 'pre-wrap' }}>
        {t.sql?.replace(/\r\n/g, '\n').split('\n').map((line, i) => (
          <div key={i} style={{ background: lines && lines[i] !== line ? '#fff1b8' : undefined }}>{line || ' '}</div>
        ))}
      </pre>
    </section>
  )
}

function HistoryModal({ row, reload, undo, close }: Props & { undo: boolean; close: () => void }) {
  const path = '/tickets/' + encodeURIComponent(row.test_ticket_id) + '/ddl-history-link'
  const epoch = getAuthEpoch()
  const kind = undo ? 'unlink' : 'link'
  const [filter, setFilter] = useState({ no: '', user: '', db: '', start: '', end: '', page: 1 })
  const [page, setPage] = useState<Page>()
  const [ids, setIds] = useState<string[]>(undo ? row.history_undo?.slice(0, 1) || [] : [])
  const [preview, setPreview] = useState<Preview>()
  const [reason, setReason] = useState('')
  const [error, setError] = useState('')
  const [searchError, setSearchError] = useState('')
  const [saving, setSaving] = useState(false)
  const changeFilter = (values: Partial<typeof filter>) => {
    setFilter({ ...filter, page: 1, ...values })
    setPage(undefined)
  }

  useEffect(() => {
    if (undo) return
    const ctrl = new AbortController()
    setSearchError('')
    const timer = setTimeout(async () => {
      try {
        const { data } = await api.get<Page>(path, { params: filter, signal: ctrl.signal, silent: true })
        if (!ctrl.signal.aborted && epoch === getAuthEpoch()) setPage(data)
      } catch (e: any) {
        if (!ctrl.signal.aborted && epoch === getAuthEpoch()) setSearchError(e.response?.data?.message || '查询失败，请重新核对')
      }
    }, 250)
    return () => { clearTimeout(timer); ctrl.abort() }
  }, [path, epoch, filter, undo])

  useEffect(() => {
    if (!ids.length) return
    const ctrl = new AbortController()
    const params = new URLSearchParams({ kind })
    ids.forEach(id => params.append('id', id))
    api.get<Preview>(path, { params, signal: ctrl.signal, silent: true }).then(({ data }) => {
      if (!ctrl.signal.aborted && epoch === getAuthEpoch()) setPreview(data)
    }).catch((e) => {
      if (!ctrl.signal.aborted && epoch === getAuthEpoch()) setError(e.response?.data?.message || '预览失败，请重新选择')
    })
    return () => ctrl.abort()
  }, [path, epoch, kind, ids])

  function choose(next: string[]) {
    setPreview(undefined)
    setError('')
    setReason('')
    setIds(next)
  }
  async function save() {
    if (!preview || saving || !reason.trim() || epoch !== getAuthEpoch()) return
    setSaving(true)
    try {
      await api.post(path, { kind, ids, basis: preview.basis, reason: reason.trim() }, { silent: true })
    } catch (e: any) {
      if (epoch === getAuthEpoch()) {
        setSaving(false)
        setError(e.response?.data?.message || '未收到保存结果，可重试同一次操作')
        if (e.response?.status === 409 || e.response?.status === 403) setPreview(undefined)
      }
      return
    }
    if (epoch !== getAuthEpoch()) return
    close()
    message.success([preview.test.no, undo ? '已解除关联' : '已关联', preview.items.map(p => p.no).join('、'), previewLabel(preview), reason].join(' · '), 6)
    await reload()
  }

  return (
    <Modal open title={(undo ? '解除关联' : '关联生产工单') + ' · ' + row.test_tickets[0]?.ticket_no}
      width={1120} onCancel={close} maskClosable={!saving} closable={!saving} keyboard={!saving}
      okText={undo ? '确认解除' : '确认关联'} confirmLoading={saving} cancelButtonProps={{ disabled: saving }}
      okButtonProps={{ disabled: !preview || !reason.trim() || saving }} onOk={save}>
      <Space direction="vertical" size="middle" style={{ width: '100%' }}>
        <div>测试单与生产单所属租户　<strong>{row.tenant}</strong>　仅调整关联记录，不建单、不执行 SQL。</div>
        {undo ? (
          <Space wrap>
            {row.prod_tickets?.filter(t => row.history_undo?.includes(t.ticket_id)).map(t =>
              <Button key={t.ticket_id} disabled={saving} type={ids[0] === t.ticket_id ? 'primary' : 'default'}
                onClick={() => choose([t.ticket_id])}>{t.ticket_no}</Button>)}
          </Space>
        ) : (
          <>
            <Space wrap>
              <Input allowClear placeholder="完整生产单号（忽略其他筛选）" style={{ width: 240 }} onChange={e => changeFilter({ no: e.target.value.trim() })} />
              <DatePicker.RangePicker disabled={!!filter.no} placeholder={['提交起日', '提交止日']} onChange={(_, [start, end]) => changeFilter({ start, end })} />
              <span>UTC+8</span>
              <Input disabled={!!filter.no} allowClear placeholder="生产库名" style={{ width: 140 }} onChange={e => changeFilter({ db: e.target.value })} />
              <Input disabled={!!filter.no} allowClear placeholder="历史提交账号" style={{ width: 140 }} onChange={e => changeFilter({ user: e.target.value })} />
            </Space>
            {searchError && <Alert type="warning" message={searchError} />}
            {page?.test && !!page.items?.length && <div>测试单提交时服务　{page.test.service || '未绑定'}　当前有效服务　{page.test.current_service || '未绑定'}</div>}
            {(page?.total ?? 0) > 1 && <Alert type="info" message="存在多张候选，请核对执行目标、服务与版本后逐单选择。" />}
            <Table<Item> size="small" scroll={{ x: 1080 }} rowKey="id" loading={!page && !searchError} dataSource={page?.items || []}
              locale={{ emptyText: page?.message || '未找到可用的生产工单' }}
              pagination={{ current: filter.page, pageSize: 10, showSizeChanger: false, total: page?.total, onChange: page => changeFilter({ page }) }}
              rowSelection={{ preserveSelectedRowKeys: true, selectedRowKeys: ids, onChange: keys => choose(keys.map(String)), getCheckboxProps: () => ({ disabled: saving }) }}
              columns={[
                { title: '生产单', dataIndex: 'no' },
                { title: '提交时间', dataIndex: 'created', render: historyTime },
                { title: '提交人', dataIndex: 'submitter' },
                { title: '目标', render: (_, t) => t.targets.join('、'), ellipsis: true },
                { title: '提交时服务 / 当前有效服务', width: 180, render: (_, t) => [t.service || '未绑定', t.current_service ?? t.service].map(v => v || '未绑定').join(' / ') },
                { title: '状态', render: (_, t) => <>{t.status}{!!t.landed?.length && <div>有逐库证据</div>}</> },
                { title: '匹配依据', render: (_, t) => [t.same ? '目标和 SQL 一致' : '目标匹配，需核实差异', t.comparison, ...(t.notes || [])].filter(Boolean).join(' · ') },
              ]} />
            {!!ids.length && <div>已选 {ids.length} 张　{ids.map(id => <Tag key={id} closable={!saving} onClose={() => choose(ids.filter(v => v !== id))}>
              {preview?.items.find(p => p.id === id)?.no || page?.items?.find(p => p.id === id)?.no || '已选生产单'}
            </Tag>)}</div>}
          </>
        )}
        {error && <Alert type="warning" message={error} />}
        {!!ids.length && !preview && !error && <div>正在核对版本与生产覆盖…</div>}
        {preview && <>
          <Alert type={preview.state === '待核实' ? 'warning' : 'info'} showIcon
            message={'预计结果　' + previewLabel(preview)} description={preview.reasons?.join('，')} />
          {preview.items.map(p => <div key={p.id} style={{ display: 'grid', gridTemplateColumns: '1fr 1fr', gap: 16 }}>
            {ticketInfo(preview.test)}
            {ticketInfo(p, preview.test)}
          </div>)}
          <Input.TextArea disabled={saving} value={reason} onChange={e => setReason(e.target.value)} maxLength={250}
            placeholder={undo ? '填写解除原因（必填）' : '填写关联原因。如有差异，请说明属于同一变更的依据（必填）'} />
        </>}
      </Space>
    </Modal>
  )
}

export default function HistoryLink(props: Props) {
  const [open, setOpen] = useState(false)
  const undo = !props.row.history_link
  return (<Space direction="vertical">
    {!undo && <Alert type="info" showIcon message="尚未找到关联的生产工单。如果此前已提过生产单，请先核对历史记录，避免重复提交。" />}
    <Button onClick={() => setOpen(true)}>{undo ? '解除关联' : '关联生产工单'}</Button>
    {open && <HistoryModal {...props} undo={undo} close={() => setOpen(false)} />}
  </Space>)
}
