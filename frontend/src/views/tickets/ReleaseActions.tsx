import React, { useState } from 'react'
import { Button, Input, Modal, Select, Space, message } from 'antd'
import api from '../../api/request'
import { ProductionDB, Release } from './ddlRelease'

const names = {
  intent: '设置发布意图',
  version: '关联发布版本',
  map: '设置生产库映射',
  link: '关联生产工单',
  unlink: '解除关联',
}
type Kind = keyof typeof names

export default function ReleaseActions({
  row,
  manage,
  targets,
  reload,
}: {
  row: Release
  manage: boolean
  targets: ProductionDB[]
  reload: () => Promise<void>
}) {
  const [kind, choose] = useState<Kind>()
  const [value, setValue] = useState('')
  const [prod, setProd] = useState('')
  const [test, setTest] = useState(row.test_ticket_id)
  const [ids, setIds] = useState<string[]>([])
  const [reason, setReason] = useState('')
  const [saving, setSaving] = useState(false)
  function open(k: Kind) {
    setValue(k === 'intent' ? row.intent || '' : row.release_version || '')
    setProd('')
    setReason('')
    setIds(row.mapping || [])
    setTest(row.test_ticket_id)
    choose(k)
  }
  async function save() {
    setSaving(true)
    try {
      await api.post(
        '/tickets/ddl-release-events',
        { kind, test, prod, targets: ids, reason, value },
        { silent: true },
      )
      choose(undefined)
      message.success('已保存，正在重新核对变更')
      await reload()
    } catch (e: any) {
      message.error(e.response?.data?.message || '保存失败')
    } finally {
      setSaving(false)
    }
  }
  return (
    <>
      {manage && (
        <Space wrap>
          {(Object.keys(names) as Kind[]).map((k) => (
            <Button key={k} onClick={() => open(k)}>
              {names[k]}
            </Button>
          ))}
        </Space>
      )}
      {kind && (
        <Modal
          title={names[kind]}
          open
          onCancel={() => choose(undefined)}
          onOk={save}
          confirmLoading={saving}
          okButtonProps={{ disabled: !reason.trim() || (['link', 'unlink'].includes(kind) && !prod.trim()) }}
        >
          <Space direction="vertical" style={{ width: '100%' }}>
            <Select
              value={test}
              style={{ width: '100%' }}
              onChange={setTest}
              options={row.test_tickets.map((t) => ({ value: t.ticket_id, label: t.ticket_no }))}
            />
            {kind === 'intent' ? (
              <Select
                style={{ width: '100%' }}
                value={value}
                onChange={setValue}
                options={['', '仅测试', '暂缓', '已废弃', '已替代'].map((v) => ({
                  value: v,
                  label: v || '恢复正常',
                }))}
              />
            ) : kind === 'version' ? (
              <Input
                placeholder="应用发布版本，清空解除"
                maxLength={30}
                value={value}
                onChange={(e) => setValue(e.target.value)}
              />
            ) : kind === 'map' ? (
              <>
                <div>适用于当前租户该测试实例的 {row.test_db} 库下所有变更。清空后恢复自动匹配。</div>
                <Select
                  mode="multiple"
                  style={{ width: '100%' }}
                  placeholder="选择生产实例和库"
                  optionFilterProp="label"
                  value={ids}
                  onChange={setIds}
                  options={targets
                    .filter((t) => t.engine === row.engine)
                    .map((t) => ({ value: t.id, label: t.name + ' / ' + t.db }))}
                />
              </>
            ) : (
              <Input placeholder="生产 DDL 工单号" value={prod} onChange={(e) => setProd(e.target.value)} />
            )}
            <Input.TextArea
              placeholder="操作原因（必填）"
              maxLength={250}
              value={reason}
              onChange={(e) => setReason(e.target.value)}
            />
            <div>仅调整版本对照，不会执行 SQL 或改变发布门禁。</div>
          </Space>
        </Modal>
      )}
      {!!row.events?.length && (
        <details>
          <summary>操作记录（{row.events.length}）</summary>
          {row.events.map((e, i) => (
            <p key={i}>
              {e.at} · {e.actor} ·{' '}
              {names[e.kind] || { create: '创建生产工单', services: '提交时关联服务' }[e.kind] || e.kind}{' '}
              {Object.values(e.services || {}).join('、')}{' '}
              {e.targets?.map((id) => targets.find((t) => t.id === id)?.db || id).join('、')} {e.value} {e.reason}
            </p>
          ))}
        </details>
      )}
    </>
  )
}
