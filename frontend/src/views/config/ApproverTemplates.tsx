import { useEffect, useState } from 'react'
import { Button, Input, Modal, Select, Space, Tag, message } from 'antd'
import type { ColumnsType } from 'antd/es/table'
import ResponsiveTable from '../../components/ResponsiveTable'
import api from '../../api/request'
import { useAppSelector } from '../../store'
import { TemplateScopeField, templatePolicy, type TemplateScope, type ScopedTemplate } from './ApproverTemplateScope'
import { APPROVER_TEMPLATE_TYPES, TENANT_ONLY_TEMPLATE_TYPES, approverTemplateTypeLabel } from '../../utils/approvalFlow'

interface Stage {
  title: string
  approvers: string[]
}

interface TemplateRow extends ScopedTemplate {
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
  const user = useAppSelector((s) => s.auth.user) as { id?: string; impersonating?: boolean; current_tenant?: { id?: string; name?: string } } | null
  const tenant = user?.current_tenant
  return <TenantTemplates key={JSON.stringify([user?.id, tenant?.id, user?.impersonating])} tenantName={String(tenant?.name || '').trim()} />
}

function TenantTemplates({ tenantName }: { tenantName: string }) {
  const [canManageGlobal, setCanManageGlobal] = useState(false)
  const [canConfigureClient, setCanConfigureClient] = useState(false)
  const [scope, setScope] = useState<TemplateScope>('tenant')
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

  const policy = templatePolicy(canManageGlobal, editing, canConfigureClient)
  const clientApply = issueType === 'client_access_apply'
  const tenantOnly = TENANT_ONLY_TEMPLATE_TYPES.includes(issueType)
  async function load() {
    setLoading(true)
    try {
      const { data } = await api.get('/approver-templates', { params: { include_global: 1 } })
      setCanManageGlobal(data.can_manage_global === true)
      setCanConfigureClient(data.can_configure_client_apply === true)
      setRows(data.data || [])
    } catch {
      setCanManageGlobal(false)
      setCanConfigureClient(false)
      setRows([])
      message.error('审核人模版加载失败')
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
    setScope('tenant')
    setName('')
    setDescription('')
    setIssueType('dql')
    setStages([])
    setOpen(true)
  }

  function beginEdit(row: TemplateRow) {
    const next = templatePolicy(canManageGlobal, row, canConfigureClient)
    if (next.readOnly) return
    setScope(next.scope)
    setEditing(row)
    setName(row.name)
    setDescription(row.description || '')
    setIssueType(row.issue_type || '')
    setStages((row.stages || []).map((stage) => ({ title: stage.title, approvers: [...(stage.approvers || [])] })))
    setOpen(true)
  }

  async function save() {
    if (scope === 'global' && !canManageGlobal) {
      message.warning('仅平台管理员可维护全局模版')
      return
    }
    if (!name.trim()) {
      message.warning('请填写模版名称')
      return
    }
    if (!issueType) {
      message.warning('请选择适用工单')
      return
    }
    if (policy.readOnly || (clientApply && scope === 'tenant' && !canConfigureClient)) {
      message.warning('无权配置本租户的客户端访问申请模版')
      return
    }
    if (tenantOnly && stages.length === 0) {
      message.warning(`${approverTemplateTypeLabel(issueType)}至少要有一级审核`)
      return
    }
    if (editing && scope === 'tenant' && (editing.issue_type || '') !== issueType) {
      const confirmed = await new Promise<boolean>((resolve) => {
        Modal.confirm({
          title: '修改适用工单',
          content: editing.issue_type === 'client_access_apply' && editing.tenant_using
            ? '变更后将解除本租户的客户端访问申请绑定，新申请改用全局模版。已提交工单仍按原流程审批。'
            : `设成「${approverTemplateTypeLabel(issueType)}」后，这个模版不再用于其它工单类型。已有绑定会被清掉，需要重新绑定。`,
          okText: '继续保存',
          onOk: () => resolve(true),
          onCancel: () => resolve(false),
        })
      })
      if (!confirmed) return
    }
    setSaving(true)
    try {
      const body = {
        name: name.trim(), description: description.trim(), issue_type: issueType, stages,
        ...(editing ? {} : { scope }),
      }
      if (editing) await api.put(`/approver-templates/${editing.id}`, body)
      else await api.post('/approver-templates', body)
      message.success('已保存')
      setOpen(false)
      await load()
    } catch (e: any) {
      message.error(e.response?.data?.message || '保存失败')
      if ([403, 409].includes(e.response?.status)) {
        setOpen(false)
        await load()
      }
    } finally {
      setSaving(false)
    }
  }

  function remove(row: TemplateRow) {
    const { readOnly, locked } = templatePolicy(canManageGlobal, row, canConfigureClient)
    if (readOnly || locked) return
    const tenantText = row.tenant_using ? '本租户正在使用这份模版。' : '本租户没有使用这份模版。'
    Modal.confirm({
      title: `删除模版「${row.name}」`,
      content: row.scope === 'global' && row.issue_type === 'client_access_apply'
        ? '删除后，未绑定租户模版的租户将暂停受理新的客户端访问申请。已提交工单仍按原流程审批。'
        : row.issue_type === 'client_access_apply' && row.tenant_using
        ? '删除后本租户的新申请将使用全局模版。若无全局模版，新申请将暂停受理。已提交工单仍按原流程审批。'
        : row.scope === 'global'
        ? '删除后各租户将无法再选用这份全局模版，已提交工单仍按原流程审批。'
        : `将解除 ${row.database_count || 0} 个库、${row.instance_count || 0} 个实例上的绑定。${tenantText}库和实例上的审核人名单还在，已提交工单仍按原流程审批。`,
      okText: '删除',
      okButtonProps: { danger: true },
      onOk: async () => {
        try {
          await api.delete(`/approver-templates/${row.id}`)
          message.success('已删除')
        } catch (e: any) {
          message.error(e.response?.data?.message || '删除失败')
        }
        await load()
      },
    })
  }

  const columns: ColumnsType<TemplateRow> = [
    {
      title: '名称',
      width: 225,
      render: (_, row) => (
        <span>
          {row.scope === 'global' ? <Tag color="purple">全局</Tag> : <Tag>租户</Tag>}
          {row.name}
        </span>
      ),
    },
    {
      title: '适用工单',
      width: 140,
      render: (_, row) => approverTemplateTypeLabel(row.issue_type),
    },
    {
      title: '自定义级别',
      render: (_, row) =>
        (row.stages || []).length
          ? (row.stages || []).map((stage) => <Tag key={stage.title}>{stage.title}</Tag>)
          : TENANT_ONLY_TEMPLATE_TYPES.includes(row.issue_type || '') ? '未配置审核级别' : '只有库审批',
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
      render: (_, row) => {
        const { readOnly, locked } = templatePolicy(canManageGlobal, row, canConfigureClient)
        if (readOnly) return <span style={{ color: '#6b7280' }}>只读</span>
        return (
          <Space size={0}>
            <Button type="link" onClick={() => beginEdit(row)}>编辑</Button>
            <Button type="link" danger disabled={locked} title={locked ? '全局模版须全部解绑后才能删除' : undefined} onClick={() => remove(row)}>
              删除
            </Button>
          </Space>
        )
      },
    },
  ]

  return (
    <div style={{ padding: 16 }}>
      <div style={{ display: 'flex', justifyContent: 'space-between', marginBottom: 12 }}>
        <div>
          <div style={{ fontSize: 16, fontWeight: 600 }}>审核人模版</div>
          <div style={{ color: '#6b7280', fontSize: 12, marginTop: 4 }}>
            {`这里展示当前租户${tenantName ? `「${tenantName}」` : ''}的模版和可选用的全局模版。客户端访问申请未绑定时使用全局模版。绑定统计仅显示当前租户的直接引用。`}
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
        <TemplateScopeField
          tenantName={tenantName}
          canManageGlobal={canManageGlobal}
          editing={editing}
          scope={scope}
          clientApply={clientApply}
          onChange={(value) => {
            if (value === 'tenant' && clientApply && !canConfigureClient) setIssueType('')
            setScope(value)
          }}
        />
        <div style={{ marginBottom: 12 }}>
          <div style={{ marginBottom: 4 }}>适用工单</div>
          <Select
            style={{ width: '100%' }}
            placeholder="请选择适用工单"
            disabled={policy.locked}
            value={issueType || undefined}
            options={APPROVER_TEMPLATE_TYPES.filter((t) => scope === 'global' || canConfigureClient || t.value !== 'client_access_apply')}
            onChange={(value) => setIssueType(value)}
          />
        </div>
        <div style={{ marginBottom: 12 }}>
          <div style={{ marginBottom: 4 }}>说明</div>
          <Input value={description} onChange={(e) => setDescription(e.target.value)} />
        </div>
        <div style={{ marginBottom: 8, padding: 8, background: '#f8fafc', borderRadius: 6 }}>
          {clientApply
            ? scope === 'global'
              ? '未绑定租户模版的客户端访问申请使用此全局模版。请从第一级开始配置审核人，修改只影响新申请。'
              : '请从第一级开始配置审核人。在「租户管理」中绑定后，优先使用本模版。修改只影响本租户的新申请。'
            : editing?.issue_type === 'client_access_apply' && scope === 'global'
            ? '更改适用工单后，未绑定租户模版的租户将暂停受理新的客户端访问申请。已提交工单仍按原流程审批。'
            : tenantOnly
            ? `${approverTemplateTypeLabel(issueType)}只绑定在租户上，不走库审批。请至少配置一级审核。`
            : '第一级固定为库审批，人选在已登记库上配置。自定义级别可选择本租户以外的平台用户。'}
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
