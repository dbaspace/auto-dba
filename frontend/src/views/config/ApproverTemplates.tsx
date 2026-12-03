import { useEffect, useState } from 'react'
import { Button, Input, Modal, Select, Space, Tag, message } from 'antd'
import type { ColumnsType } from 'antd/es/table'
import ResponsiveTable from '../../components/ResponsiveTable'
import api from '../../api/request'
import { useAppSelector } from '../../store'
import { APPROVER_TEMPLATE_TYPES, approverTemplateTypeLabel } from '../../utils/approvalFlow'

interface Stage {
  title: string
  approvers: string[]
}

interface TemplateRow {
  id: string
  name: string
  issue_type?: string
  description?: string
  stages?: Stage[]
  database_count?: number
  instance_count?: number
  tenant_using?: boolean
}

interface PlatformUser {
  username: string
  display_name?: string
}

const emptyStage = (): Stage => ({ title: '', approvers: [] })

export default function ApproverTemplates() {
  const user = useAppSelector((s) => s.auth.user) as { current_tenant?: { name?: string } } | null
  const tenantName = String(user?.current_tenant?.name || '').trim()
  const [rows, setRows] = useState<TemplateRow[]>([])
  const [users, setUsers] = useState<PlatformUser[]>([])
  const [loading, setLoading] = useState(false)
  const [open, setOpen] = useState(false)
  const [saving, setSaving] = useState(false)
  const [editing, setEditing] = useState<TemplateRow | null>(null)
  const [name, setName] = useState('')
  const [description, setDescription] = useState('')
  const [issueType, setIssueType] = useState('dql')
  const [typeFilter, setTypeFilter] = useState('')
  const [stages, setStages] = useState<Stage[]>([])

  async function load() {
    setLoading(true)
    try {
      const { data } = await api.get('/approver-templates')
      setRows(data.data || [])
    } finally {
      setLoading(false)
    }
  }

  useEffect(() => {
    void load()
    void api.get('/approver-templates/platform-users').then(({ data }) => setUsers(data.data || [])).catch(() => setUsers([]))
  }, [])

  function beginCreate() {
    setEditing(null)
    setName('')
    setDescription('')
    setIssueType('dql')
    setStages([])
    setOpen(true)
  }

  function beginEdit(row: TemplateRow) {
    setEditing(row)
    setName(row.name)
    setDescription(row.description || '')
    setIssueType(row.issue_type || '')
    setStages((row.stages || []).map((stage) => ({ title: stage.title, approvers: [...(stage.approvers || [])] })))
    setOpen(true)
  }

  async function save() {
    if (!name.trim()) {
      message.warning('请填写模版名称')
      return
    }
    if (!issueType) {
      message.warning('请选择适用工单')
      return
    }
    if (issueType === 'cloud_apply' && stages.length === 0) {
      message.warning('云资产申请至少要有一级审核')
      return
    }
    if (editing && (editing.issue_type || '') !== issueType) {
      const confirmed = await new Promise<boolean>((resolve) => {
        Modal.confirm({
          title: '修改适用工单',
          content: `设成「${approverTemplateTypeLabel(issueType)}」后，这个模版不再用于其它工单类型。已有绑定会被清掉，需要重新绑定。`,
          okText: '继续保存',
          onOk: () => resolve(true),
          onCancel: () => resolve(false),
        })
      })
      if (!confirmed) return
    }
    setSaving(true)
    try {
      const body = { name: name.trim(), description: description.trim(), issue_type: issueType, stages }
      if (editing) await api.put(`/approver-templates/${editing.id}`, body)
      else await api.post('/approver-templates', body)
      message.success('已保存')
      setOpen(false)
      await load()
    } catch (e: any) {
      message.error(e.response?.data?.message || '保存失败')
    } finally {
      setSaving(false)
    }
  }

  function remove(row: TemplateRow) {
    const tenantText = row.tenant_using ? '本租户正在使用这份模版。' : '本租户没有使用这份模版。'
    Modal.confirm({
      title: `删除模版「${row.name}」`,
      content: `将解除 ${row.database_count || 0} 个库、${row.instance_count || 0} 个实例上的绑定。${tenantText}库和实例上的审核人名单还在，已提交工单仍按原流程审批。`,
      okText: '删除',
      okButtonProps: { danger: true },
      onOk: async () => {
        await api.delete(`/approver-templates/${row.id}`)
        message.success('已删除')
        await load()
      },
    })
  }

  const columns: ColumnsType<TemplateRow> = [
    { title: '名称', dataIndex: 'name', width: 180 },
    {
      title: '适用工单',
      width: 110,
      render: (_, row) => approverTemplateTypeLabel(row.issue_type),
    },
    {
      title: '自定义级别',
      render: (_, row) =>
        (row.stages || []).length
          ? (row.stages || []).map((stage) => <Tag key={stage.title}>{stage.title}</Tag>)
          : '只有库审批',
    },
    { title: '绑定库', dataIndex: 'database_count', width: 90 },
    { title: '绑定实例', dataIndex: 'instance_count', width: 100 },
    {
      title: '租户使用',
      width: 100,
      render: (_, row) => (row.tenant_using ? '是' : '否'),
    },
    {
      title: '操作',
      width: 140,
      render: (_, row) => (
        <Space size={0}>
          <Button type="link" onClick={() => beginEdit(row)}>
            编辑
          </Button>
          <Button type="link" danger onClick={() => remove(row)}>
            删除
          </Button>
        </Space>
      ),
    },
  ]

  return (
    <div style={{ padding: 16 }}>
      <div style={{ display: 'flex', justifyContent: 'space-between', marginBottom: 12 }}>
        <div>
          <div style={{ fontSize: 16, fontWeight: 600 }}>审核人模版</div>
          <div style={{ color: '#6b7280', fontSize: 12, marginTop: 4 }}>
            {`以下模版属于当前登录租户${tenantName ? `「${tenantName}」` : ''}。第一级固定为库审批，使用已登记库上的审核人。下面的级别可自定义，审核人可以不是本租户成员。`}
          </div>
        </div>
        <Button type="primary" onClick={beginCreate}>
          新建模版
        </Button>
      </div>
      <div style={{ marginBottom: 12, width: 220 }}>
        <Select
          allowClear
          placeholder="全部适用工单"
          style={{ width: '100%' }}
          value={typeFilter || undefined}
          options={APPROVER_TEMPLATE_TYPES}
          onChange={(value) => setTypeFilter(value || '')}
        />
      </div>
      <ResponsiveTable
        rowKey="id"
        loading={loading}
        columns={columns}
        dataSource={typeFilter ? rows.filter((row) => (row.issue_type || '') === typeFilter) : rows}
        pagination={false}
      />
      <Modal
        title={editing ? '编辑审核人模版' : '新建审核人模版'}
        open={open}
        onOk={() => void save()}
        onCancel={() => setOpen(false)}
        confirmLoading={saving}
        width={640}
        destroyOnClose
      >
        <div style={{ marginBottom: 12 }}>
          <div style={{ marginBottom: 4 }}>名称</div>
          <Input value={name} onChange={(e) => setName(e.target.value)} />
        </div>
        <div style={{ marginBottom: 12 }}>
          <div style={{ marginBottom: 4 }}>适用工单</div>
          <Select
            style={{ width: '100%' }}
            placeholder="请选择适用工单"
            value={issueType || undefined}
            options={APPROVER_TEMPLATE_TYPES}
            onChange={(value) => setIssueType(value)}
          />
        </div>
        <div style={{ marginBottom: 12 }}>
          <div style={{ marginBottom: 4 }}>说明</div>
          <Input value={description} onChange={(e) => setDescription(e.target.value)} />
        </div>
        <div style={{ marginBottom: 8, padding: 8, background: '#f8fafc', borderRadius: 6 }}>
          1. 库审批（固定，不能删除、不能调整顺序，人选在已登记库上配置）
        </div>
        {stages.map((stage, index) => (
          <div key={index} style={{ display: 'flex', gap: 8, marginBottom: 8 }}>
            <Input
              style={{ width: 160 }}
              placeholder="级别名称"
              value={stage.title}
              onChange={(e) =>
                setStages((list) => list.map((item, i) => (i === index ? { ...item, title: e.target.value } : item)))
              }
            />
            <Select
              mode="multiple"
              style={{ flex: 1 }}
              showSearch
              optionFilterProp="label"
              placeholder="平台用户，不限本租户"
              value={stage.approvers}
              options={users.map((user) => ({
                value: user.username,
                label: user.display_name ? `${user.username}（${user.display_name}）` : user.username,
              }))}
              onChange={(value) =>
                setStages((list) => list.map((item, i) => (i === index ? { ...item, approvers: value } : item)))
              }
            />
            <Button disabled={index === 0} onClick={() => setStages((list) => move(list, index, -1))}>
              上移
            </Button>
            <Button disabled={index === stages.length - 1} onClick={() => setStages((list) => move(list, index, 1))}>
              下移
            </Button>
            <Button danger onClick={() => setStages((list) => list.filter((_, i) => i !== index))}>
              删除
            </Button>
          </div>
        ))}
        <Button onClick={() => setStages((list) => [...list, emptyStage()])}>增加级别</Button>
      </Modal>
    </div>
  )
}

function move(list: Stage[], index: number, delta: number): Stage[] {
  const next = index + delta
  if (next < 0 || next >= list.length) return list
  const copy = [...list]
  const [item] = copy.splice(index, 1)
  copy.splice(next, 0, item)
  return copy
}
