import React, { useEffect, useState } from 'react'
import { Alert, AutoComplete, Button, Input, Modal, Space, Tabs, Tag, message } from 'antd'
import api from '../../api/request'
import { rlSourceTagColor, rlSourceText } from './cdc'

interface RLJob {
  name: string
  table: string
  state: string
  reason?: string
  topics?: string[]
}

interface RenamePlan {
  old_name: string
  new_name: string
  state: string
  create_sql: string
  partitions: string[]
  offsets: string[]
  steps: string[]
}

/** 修改 Routine Load 名字：只改平台绑定，或在 StarRocks 里按新名字重建并接上消费位点 */
export default function CdcRoutineLoadRenameModal({
  taskId,
  target,
  onClose,
  onDone,
}: {
  taskId: string
  target: { table: string; name: string } | null
  onClose: () => void
  onDone: () => void
}) {
  const open = !!target
  const table = target?.table || ''
  const [tab, setTab] = useState('bind')
  const [loading, setLoading] = useState(false)
  const [error, setError] = useState('')
  const [jobs, setJobs] = useState<RLJob[]>([])
  const [current, setCurrent] = useState<any>(null)
  const [bindName, setBindName] = useState('')
  const [saving, setSaving] = useState(false)
  const [newName, setNewName] = useState('')
  const [plan, setPlan] = useState<RenamePlan | null>(null)
  const [planning, setPlanning] = useState(false)
  const [renaming, setRenaming] = useState(false)

  useEffect(() => {
    if (!open) return
    setTab('bind')
    setError('')
    setPlan(null)
    setNewName('')
    setBindName(target?.name || '')
    void loadCandidates()
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [open, table])

  async function loadCandidates() {
    setLoading(true)
    try {
      const { data } = await api.get(`/cdc-sync/tasks/${taskId}/routine-loads/candidates`, {
        params: { table },
        silent: true,
        timeout: 30000,
      })
      const d = data?.data || {}
      setJobs(d.items || [])
      setCurrent(d.current || null)
      if (d.current?.name) setBindName(d.current.bound || d.current.name)
    } catch (e: any) {
      setError(e?.response?.data?.message || e?.message || '读取作业列表失败')
      setJobs([])
    } finally {
      setLoading(false)
    }
  }

  async function submitBind(name: string, confirm = false) {
    setSaving(true)
    try {
      const { data } = await api.put(
        `/cdc-sync/tasks/${taskId}/routine-loads/bind`,
        { target_table: table, name, confirm },
        { silent: true },
      )
      if (data?.need_confirm) {
        Modal.confirm({
          title: '确认绑定？',
          content: data.warning,
          okText: '仍然绑定',
          onOk: () => submitBind(name, true),
        })
        return
      }
      message.success(name ? `已绑定为 ${name}` : '已解除绑定')
      onDone()
    } catch (e: any) {
      message.error(e?.response?.data?.message || e?.message || '保存失败')
    } finally {
      setSaving(false)
    }
  }

  async function previewRename() {
    const name = newName.trim()
    if (!name) {
      message.warning('请填写新名字')
      return
    }
    setPlanning(true)
    setPlan(null)
    try {
      const { data } = await api.post(
        `/cdc-sync/tasks/${taskId}/routine-loads/rename/preview`,
        { target_table: table, new_name: name },
        { silent: true, timeout: 30000 },
      )
      setPlan(data?.data || null)
    } catch (e: any) {
      message.error(e?.response?.data?.message || e?.message || '预览失败')
    } finally {
      setPlanning(false)
    }
  }

  function confirmRename() {
    if (!plan) return
    Modal.confirm({
      title: `将 ${plan.old_name} 重建为 ${plan.new_name}？`,
      width: 560,
      content: '会先暂停旧作业，按暂停后的位点创建新作业，成功后停止旧作业。新作业创建失败时会恢复旧作业。',
      okText: '执行',
      onOk: async () => {
        setRenaming(true)
        try {
          const { data } = await api.post(
            `/cdc-sync/tasks/${taskId}/routine-loads/rename`,
            { target_table: table, new_name: plan.new_name },
            { silent: true, timeout: 120000 },
          )
          if (data?.warning) message.warning(`${data.message}：${data.warning}`)
          else message.success(String(data?.message || '已重建'))
          onDone()
        } catch (e: any) {
          message.error(e?.response?.data?.message || e?.message || '重建失败')
        } finally {
          setRenaming(false)
        }
      },
    })
  }

  const options = jobs.map((j) => ({
    value: j.name,
    label: (
      <Space size={4}>
        <span>{j.name}</span>
        <Tag>{j.state}</Tag>
        {j.table && j.table.toLowerCase() !== table.toLowerCase() ? <span style={{ color: '#8c8c8c' }}>→ {j.table}</span> : null}
      </Space>
    ),
  }))

  return (
    <Modal title={`修改 Routine Load · ${table}`} open={open} width={760} onCancel={onClose} footer={null} destroyOnClose>
      {current ? (
        <p>
          当前：<code>{current.name}</code> <Tag>{current.state}</Tag>
          {current.source ? <Tag color={rlSourceTagColor(current.source)}>{rlSourceText(current.source)}</Tag> : null}
          {current.reason ? <span style={{ color: '#8c8c8c' }}>{current.reason}</span> : null}
        </p>
      ) : null}
      {error ? <Alert type="warning" showIcon message={error} style={{ marginBottom: 12 }} /> : null}
      <Tabs
        activeKey={tab}
        onChange={setTab}
        items={[
          {
            key: 'bind',
            label: '绑定已有作业',
            children: (
              <div>
                <p style={{ color: '#8c8c8c', fontSize: 12 }}>
                  只改平台记录的名字，不动 StarRocks 里的作业。绑定后状态查询、暂停/恢复、加列修改映射都用这个名字。
                </p>
                <AutoComplete
                  style={{ width: '100%' }}
                  value={bindName}
                  options={options}
                  onChange={(v) => setBindName(v)}
                  filterOption={(input, option) => String(option?.value || '').toLowerCase().includes(String(input || '').toLowerCase())}
                  placeholder={loading ? '读取中…' : '选择或填写作业名'}
                />
                <Space style={{ marginTop: 12 }}>
                  <Button type="primary" loading={saving} disabled={!bindName.trim()} onClick={() => void submitBind(bindName.trim())}>
                    保存绑定
                  </Button>
                  {current?.bound ? (
                    <Button loading={saving} onClick={() => void submitBind('')}>
                      解除绑定
                    </Button>
                  ) : null}
                </Space>
              </div>
            ),
          },
          {
            key: 'rename',
            label: '重建为新名字',
            children: (
              <div>
                <p style={{ color: '#8c8c8c', fontSize: 12 }}>
                  在 StarRocks 里按新名字重建当前作业：暂停旧作业，从各分区已消费位点的下一条开始创建新作业，成功后停止旧作业并绑定新名字。
                </p>
                <Space.Compact style={{ width: '100%' }}>
                  <Input value={newName} onChange={(e) => setNewName(e.target.value)} placeholder="新作业名，只能用字母、数字、下划线" />
                  <Button loading={planning} onClick={() => void previewRename()}>
                    预览
                  </Button>
                </Space.Compact>
                {plan ? (
                  <div style={{ marginTop: 12 }}>
                    <div style={{ marginBottom: 6 }}>
                      当前位点（预览时读取，执行时会在暂停后重新读取）：
                      {plan.partitions.map((p, i) => (
                        <Tag key={p}>
                          分区 {p} → {plan.offsets[i]}
                        </Tag>
                      ))}
                    </div>
                    <Input.TextArea readOnly value={plan.steps.join('\n\n')} autoSize={{ minRows: 6, maxRows: 16 }} style={{ fontFamily: 'monospace', fontSize: 12 }} />
                    <Button type="primary" danger style={{ marginTop: 12 }} loading={renaming} onClick={confirmRename}>
                      执行重建
                    </Button>
                  </div>
                ) : null}
              </div>
            ),
          },
        ]}
      />
    </Modal>
  )
}
