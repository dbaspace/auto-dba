import React, { useState } from 'react'
import { Button, Input, Modal, Select, Space, message } from 'antd'
import api from '../../api/request'
import type { Release } from './ddlRelease'

export default function ChangeActions({
  row,
  reload,
  admin,
}: {
  row: Release
  admin: boolean
  reload: () => Promise<void>
}) {
  const group = row.change
  const [action, setAction] = useState('')
  const [tests, setTests] = useState(row.test_tickets.map((t) => t.ticket_no).join('\n'))
  const [prods, setProds] = useState(row.prod_tickets?.map((t) => t.ticket_no).join('\n') || '')
  const [name, setName] = useState('')
  const [reason, setReason] = useState('')
  const [dispositions, setDispositions] = useState<Record<string, string>>(group?.dispositions || {})
  const [preview, setPreview] = useState<{
    basis: string
    preview: { ticket: string; sql: string; db: string; status: string }[]
  }>()
  const [busy, setBusy] = useState(false)
  function open(value: string) {
    setPreview(undefined)
    setReason('')
    setAction(value)
  }
  async function submit() {
    setBusy(true)
    try {
      const split = (s: string) => s.split(/[，,\s]+/).filter(Boolean)
      const { data } = await api.post('/tickets/ddl-changes', {
        action,
        name,
        reason,
        tests: split(tests),
        prods: split(prods),
        id: group?.id,
        revision: group?.revision,
        dispositions,
        basis: preview?.basis,
      })
      if (data.preview) {
        setPreview(data)
        return
      }
      open('')
      message.success('变更组已更新')
      await reload()
    } finally {
      setBusy(false)
    }
  }
  return (
    <Space wrap>
      {!group ? (
        <Button onClick={() => open('merge')}>合并历史工单</Button>
      ) : (
        <>
          {!group.prods?.length && <Button onClick={() => open('ready')}>确认测试完成</Button>}
          {admin && !group.prods?.length && <Button onClick={() => open('attach')}>关联已有生产单</Button>}
          {admin && (
            <Button danger onClick={() => open('remove')}>
              解除变更组
            </Button>
          )}
        </>
      )}
      <Modal
        open={!!action}
        width={700}
        title={action === 'remove' ? '解除变更组' : preview ? '核对测试与生产 SQL' : '维护变更组'}
        onCancel={() => open('')}
        onOk={submit}
        confirmLoading={busy}
        okButtonProps={{ disabled: !reason.trim() }}
        okText={action === 'remove' ? '确认解除' : preview ? '确认关联' : '预览'}
      >
        <Space direction="vertical" style={{ width: '100%' }}>
          {preview ? (
            <>
              请核对执行顺序、依赖和最终结构。确认关联不会执行 SQL 或修改工单结果。
              {preview.preview.map((t) => (
                <div key={t.ticket}>
                  <b>
                    {t.ticket} · {t.db} · {t.status}
                  </b>
                  <pre
                    style={{ whiteSpace: 'pre-wrap', overflowWrap: 'anywhere', maxHeight: 230, overflow: 'auto' }}
                  >
                    {t.sql}
                  </pre>
                </div>
              ))}
              <Button onClick={() => setPreview(undefined)}>返回修改</Button>
            </>
          ) : (
            <>
              {action === 'merge' && (
                <>
                  <Input placeholder="变更名称" value={name} onChange={(e) => setName(e.target.value)} />
                  按执行顺序输入测试工单号，每行一张
                  <Input.TextArea value={tests} onChange={(e) => setTests(e.target.value)} />
                  关联生产工单号（可选，仅填写包含本组最终结果的工单）
                  <Input.TextArea value={prods} onChange={(e) => setProds(e.target.value)} />
                </>
              )}
              {action === 'attach' && (
                <Input.TextArea
                  placeholder="输入包含本组变更的生产工单号，每行一张"
                  value={prods}
                  onChange={(e) => setProds(e.target.value)}
                />
              )}
              {action === 'ready' &&
                row.test_tickets.map((t) => (
                  <Space key={t.ticket_id}>
                    {t.ticket_no}
                    <Select
                      value={dispositions[t.ticket_id] || ''}
                      style={{ width: 145 }}
                      options={['', '已替代', '已抵消', '仅测试'].map((value) => ({
                        value,
                        label: value || '纳入发布',
                      }))}
                      onChange={(v) => setDispositions({ ...dispositions, [t.ticket_id]: v })}
                    />
                  </Space>
                ))}
              {action === 'remove' && '解除后恢复原有自动匹配，已提交的工单、审批和执行记录保留。'}
              <Input.TextArea
                value={reason}
                onChange={(e) => setReason(e.target.value)}
                placeholder="操作原因及核对依据"
              />
            </>
          )}
        </Space>
      </Modal>
    </Space>
  )
}
