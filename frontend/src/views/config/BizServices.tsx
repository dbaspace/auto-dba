import { useAppSelector } from '../../store'
import { usePermission } from '../../hooks/usePermission'
import LogicalDatabases from './LogicalDatabases'
import React, { useEffect, useState } from 'react'
import { Button, Drawer, Form, Input, Modal, Popover, Select, Space, Tag, Upload, message } from 'antd'
import type { ColumnsType } from 'antd/es/table'
import ResponsiveTable from '../../components/ResponsiveTable'
import api from '../../api/request'

type Runtime = {
  id?: string
  env_id?: string
  cluster_id?: string
  namespace?: string
  workload_kind?: string
  workload_name?: string
  missing?: boolean
  last_synced_at?: string
}

type ServiceRow = {
  id: string
  name: string
  code: string
  owner: string
  description: string
  status: string
  last_synced_at?: string
  tenant_name?: string
  grant_targets?: Tenant[]
  runtimes: Runtime[]
  created_at?: string
  updated_at?: string
}

type Opt = { id: string; name: string }

type Tenant = Opt & { code: string }
type Filters = { q: string; status?: string; grant: '' | 'granted' | 'ungranted'; ids: string[] }
const emptyFilters: Filters = { q: '', grant: '', ids: [] }

const kindOptions = [
  { value: 'deployments', label: 'Deployment' },
  { value: 'services', label: 'Service' },
]

function kindLabel(kind?: string) {
  return kindOptions.find((it) => it.value === kind)?.label || kind || '—'
}

function runtimeText(rt: Runtime) {
  const name = rt.workload_name || '—'
  const where = [rt.namespace, kindLabel(rt.workload_kind)].filter(Boolean).join('/')
  return where ? `${where}/${name}` : name
}

export default function BizServices() {
  const session = useAppSelector(s => s.auth.user)
  return <ServiceList key={JSON.stringify([session.id, session.current_tenant, session.impersonating])} />
}

function ServiceList() {
  const { hasUrn } = usePermission()
  const canGrant = hasUrn('um.action.biz-services.grant')
  const [received, setReceived] = useState<Pick<ServiceRow, 'id' | 'name' | 'tenant_name' | 'code'>[] | null>(null)
  const [receiving, setReceiving] = useState(false)
  async function showReceived() {
    setReceiving(true)
    try {
      const { data } = await api.get('/config/services', { params: { scope: 'received' } })
      setReceived(data.data || [])
    } catch {
      setReceived(null)
    } finally {
      setReceiving(false)
    }
  }
  const [rows, setRows] = useState<ServiceRow[]>([])
  const [total, setTotal] = useState(0)
  const [page, setPage] = useState(1)
  const [pageSize, setPageSize] = useState(20)
  const [search, setSearch] = useState('')
  const [filters, setFilters] = useState(emptyFilters)
  const [revision, setRevision] = useState(0)
  const optionsRevision = React.useRef(-1)
  const [options, setOptions] = useState<Tenant[]>([])
  const [loading, setLoading] = useState(false)
  const [editing, setEditing] = useState<ServiceRow | null>(null)
  const [open, setOpen] = useState(false)
  const [viewing, setViewing] = useState<ServiceRow | null>(null)
  const [syncOpen, setSyncOpen] = useState(false)
  const [importOpen, setImportOpen] = useState(false)
  const [clusters, setClusters] = useState<Opt[]>([])
  const [envs, setEnvs] = useState<Opt[]>([])
  const [form] = Form.useForm()
  const [syncForm] = Form.useForm()
  const [batchForm] = Form.useForm()
  const [selectedKeys, setSelectedKeys] = useState<string[]>([])
  const [tenants, setTenants] = useState<Tenant[]>([])
  const [grantOpen, setGrantOpen] = useState(false)
  const [revokeOpen, setRevokeOpen] = useState(false)
  const [batchEditOpen, setBatchEditOpen] = useState(false)

  function load() {
    setSelectedKeys([])
    setRevision(n => n + 1)
  }

  function apply(next: Filters) {
    setSelectedKeys([])
    setPage(1)
    setFilters(next)
  }

  useEffect(() => {
    const controller = new AbortController()
    setLoading(true)
    api.get('/config/services', {
      signal: controller.signal, silent: true,
      params: {
        page, page_size: pageSize, q: filters.q || undefined, status: filters.status,
        grant_status: filters.grant || undefined, grant_tenant_ids: filters.ids.join(',') || undefined,
        include_grant_options: optionsRevision.current === revision ? undefined : 1,
      },
    }).then(({ data }) => {
      if (controller.signal.aborted) return
      const last = Math.max(1, Math.ceil(data.total / pageSize))
      if (page > last) {
        setPage(last)
        return
      }
      setRows(data.data || [])
      setTotal(data.total || 0)
      if (data.grant_options) {
        setOptions(data.grant_options)
        optionsRevision.current = revision
      }
    }).catch(error => {
      if (controller.signal.aborted) return
      message.error(error.response?.data?.message || '加载服务列表及授权信息失败')
      setRows([])
      setTotal(0)
    }).finally(() => {
      if (!controller.signal.aborted) setLoading(false)
    })
    return () => controller.abort()
  }, [page, pageSize, filters, revision])

  useEffect(() => {
    if (canGrant) loadTenants().catch(() => {})
  }, [canGrant, revision])

  useEffect(() => {
    api.get('/k8s/clusters').then(({ data }) => {
      setClusters((data.data || []).map((it: { id: string; name: string }) => ({ id: it.id, name: it.name })))
    }).catch(() => {})
    api.get('/environments').then(({ data }) => {
      setEnvs((data.data || []).map((it: { id: string; name: string }) => ({ id: it.id, name: it.name })))
    }).catch(() => {})
  }, [])

  function clusterName(id?: string) {
    if (!id) return ''
    return clusters.find((it) => it.id === id)?.name || id
  }

  function envName(id?: string) {
    if (!id) return ''
    return envs.find((it) => it.id === id)?.name || id
  }

  function openEdit(row?: ServiceRow) {
    setEditing(row || null)
    form.setFieldsValue({
      name: row?.name || '',
      code: row?.code || '',
      owner: row?.owner || '',
      description: row?.description || '',
      status: row?.status || 'active',
      runtimes: (row?.runtimes || []).map((rt) => ({ ...rt })),
    })
    setOpen(true)
  }

  async function save() {
    const values = await form.validateFields()
    const body = {
      name: values.name,
      code: values.code || '',
      owner: values.owner || '',
      description: values.description || '',
      status: values.status,
      runtimes: editing ? (editing.runtimes || []) : [],
    }
    if (editing) {
      await api.put(`/config/services/${editing.id}`, body)
      message.success('已保存。名称只写在服务管理，不会改 Kubernetes')
    } else {
      await api.post('/config/services', body)
      message.success('已新建')
    }
    setOpen(false)
    load()
  }

  function needSelection() {
    if (selectedKeys.length) return true
    message.warning('请先选择服务')
    return false
  }

  async function loadTenants() {
    const { data } = await api.get('/config/services/grant-tenants')
    setTenants((data.data || []).map((it: { id: string; name: string; code: string }) => ({
      id: it.id,
      code: it.code,
      name: it.name || it.code,
    })))
  }

  async function batchGrant() {
    const values = await batchForm.validateFields()
    const { data } = await api.post('/config/services/batch/grant', {
      ids: selectedKeys,
      to_tenant_id: values.to_tenant_id,
    })
    const failed = (data.failed || []).length
    message.success(`已授权 ${data.created || 0}，跳过 ${data.skipped || 0}${failed ? `，失败 ${failed}` : ''}`)
    setGrantOpen(false)
    setSelectedKeys([])
    load()
  }

  async function batchRevoke() {
    const values = await batchForm.validateFields()
    const { data } = await api.post('/config/services/batch/revoke', {
      ids: selectedKeys,
      to_tenant_id: values.to_tenant_id,
    })
    message.success(`已撤销 ${data.deleted || 0} 条授权`)
    setRevokeOpen(false)
    setSelectedKeys([])
    load()
  }

  function batchRemove() {
    if (!needSelection()) return
    Modal.confirm({
      title: `删除已选 ${selectedKeys.length} 个服务`,
      content: '同时删除运行位置。不会改 Kubernetes 上的对象。',
      onOk: async () => {
        const { data } = await api.post('/config/services/batch/delete', { ids: selectedKeys })
        message.success(`已删除 ${data.deleted || 0}`)
        setSelectedKeys([])
        load()
      },
    })
  }

  async function batchEdit() {
    const values = await batchForm.validateFields()
    const { data } = await api.post('/config/services/batch/edit', {
      ids: selectedKeys,
      owner: values.owner || '',
      description: values.description || '',
      status: values.status || '',
    })
    message.success(`已更新 ${data.updated || 0}`)
    setBatchEditOpen(false)
    setSelectedKeys([])
    load()
  }

  async function sync() {
    const values = await syncForm.validateFields()
    const { data } = await api.post('/config/services/sync', {
      cluster_id: values.cluster_id,
      namespace: values.namespace || '',
    }, { timeout: 180000 })
    const res = data.data || {}
    message.success(`新增 ${res.created || 0}，并入 ${res.merged || 0}，已存在 ${res.existing || 0}，缺失 ${res.missing || 0}，跳过 ${res.skipped || 0}`)
    setSyncOpen(false)
    load()
  }

  async function downloadTemplate(format: 'csv' | 'json') {
    const res = await api.get('/config/services/import-template', { params: { format }, responseType: 'blob' })
    const url = URL.createObjectURL(res.data)
    const a = document.createElement('a')
    a.href = url
    a.download = format === 'json' ? 'services-template.json' : 'services-template.csv'
    a.click()
    URL.revokeObjectURL(url)
  }

  async function importFile(file: File) {
    const text = await file.text()
    const { data } = await api.post('/config/services/import', { filename: file.name, text })
    const res = data.data || {}
    const failed = res.failed || []
    const reason = failed.slice(0, 3).map((it: { row?: number; message?: string }) => `${it.row ? `第 ${it.row} 行` : ''}${it.message || ''}`).filter(Boolean).join('；')
    const summary = `新建 ${res.created || 0}，跳过 ${res.skipped || 0}${failed.length ? `，失败 ${failed.length}` : ''}`
    if (failed.length) message.warning(reason ? `${summary}：${reason}` : summary)
    else message.success(summary)
    setImportOpen(false)
    load()
    return false
  }

  const targets = new Map([...(canGrant ? tenants : []), ...options].map(t => [t.id, t]))
  const tenantOptions = [...targets.values()].map(t => ({
    value: t.id, label: t.name && t.name !== t.code ? `${t.name} (${t.code})` : t.code,
  }))

  function tenantTag(t: Tenant) {
    return (
      <Tag color="blue" key={t.id} style={{ margin: 0, padding: 0 }}>
        <button type="button" title={t.code}
          style={{ background: 'none', color: 'inherit', border: 0, padding: '0 7px', cursor: 'pointer' }}
          onClick={() => apply({ ...filters, grant: 'granted', ids: [t.id] })}>
          {t.name || t.code}
        </button>
      </Tag>
    )
  }

  const columns: ColumnsType<ServiceRow> = [
    { title: '名称', dataIndex: 'name' },
    { title: '所属租户', dataIndex: 'tenant_name', render: (v) => v || '—' },
    {
      title: '已授权租户', dataIndex: 'grant_targets',
      render: (items: Tenant[] = []) => items.length ? (
        <Space size={4} wrap>
          {items.slice(0, 2).map(tenantTag)}
          {items.length > 2 && (
            <Popover trigger={['hover', 'click']} content={
              <Space wrap size={4} style={{ maxWidth: 360 }}>{items.map(tenantTag)}</Space>
            }>
              <Tag style={{ cursor: 'pointer' }}>+{items.length - 2}</Tag>
            </Popover>
          )}
        </Space>
      ) : <Tag>未授权</Tag>,
    },
    { title: '标识', dataIndex: 'code', render: (v) => v || '—' },
    { title: '负责人', dataIndex: 'owner', render: (v) => v || '—' },
    {
      title: '状态',
      dataIndex: 'status',
      width: 90,
      render: (v) => (v === 'retired' ? <Tag>已下线</Tag> : <Tag color="green">在用</Tag>),
    },
    { title: '最近同步', dataIndex: 'last_synced_at', render: (v) => v || '—' },
    {
      title: '操作',
      width: 180,
      render: (_, row) => (
        <Space size="small">
          <Button size="small" onClick={() => setViewing(row)}>查看</Button>
          {hasUrn('um.action.biz-services.edit') && <Button size="small" onClick={() => openEdit(row)}>编辑</Button>}
        </Space>
      ),
    },
  ]

  return (
    <div>
      <Space style={{ display: 'flex', marginBottom: 12 }} wrap>
        <Select
          allowClear placeholder="状态" style={{ width: 120 }} value={filters.status}
          options={[{ value: 'active', label: '在用' }, { value: 'retired', label: '已下线' }]}
          onChange={status => apply({ ...filters, status })}
        />
        <Select<Filters['grant']>
          aria-label="授权状态" style={{ width: 160 }} value={filters.grant}
          options={[
            { value: '', label: '授权状态：全部' },
            { value: 'granted', label: '已授权' },
            { value: 'ungranted', label: '未授权' },
          ]}
          onChange={grant => apply({ ...filters, grant, ids: grant ? filters.ids : [] })}
        />
        <Select<string[]>
          mode="multiple" allowClear showSearch optionFilterProp="label" maxTagCount="responsive"
          placeholder="已授权租户（名称或编码）" style={{ width: 280 }}
          options={tenantOptions} value={filters.ids}
          onChange={ids => apply({ ...filters, ids, grant: filters.grant || (ids.length ? 'granted' : '') })}
        />
        <Input.Search
          allowClear placeholder="服务名称" style={{ width: 220 }} value={search}
          onChange={e => setSearch(e.target.value)}
          onSearch={q => apply({ ...filters, q })}
        />
        <Button onClick={() => { setSearch(''); apply({ ...emptyFilters }) }}>重置</Button>
        {filters.ids.length > 0 && (
          <span style={{ color: '#666' }}>
            {filters.grant === 'ungranted' ? '未授权给任何所选租户' : '已授权给至少一个所选租户'}
          </span>
        )}
      </Space>
      <Space style={{ marginBottom: 12 }} wrap>
        <LogicalDatabases service selected={selectedKeys} />
        <Button onClick={() => load()}>刷新</Button>
        <Button loading={receiving} onClick={showReceived}>本租户收到的授权</Button>
        {hasUrn('um.action.biz-services.create') && <Button type="primary" onClick={() => openEdit()}>新建</Button>}
        {hasUrn('um.action.biz-services.sync') && <Button onClick={() => { syncForm.resetFields(); setSyncOpen(true) }}>同步</Button>}
        {hasUrn('um.action.biz-services.create') && <Button onClick={() => setImportOpen(true)}>导入</Button>}
        {canGrant && <Button disabled={!selectedKeys.length} onClick={() => { if (!needSelection()) return; batchForm.resetFields(); setGrantOpen(true); loadTenants().catch(() => message.error('加载租户失败')) }}>租户授权</Button>}
        {canGrant && <Button disabled={!selectedKeys.length} onClick={() => { if (!needSelection()) return; batchForm.resetFields(); setRevokeOpen(true); loadTenants().catch(() => message.error('加载租户失败')) }}>撤销</Button>}
        {hasUrn('um.action.biz-services.edit') && <Button disabled={!selectedKeys.length} onClick={() => { if (!needSelection()) return; batchForm.resetFields(); setBatchEditOpen(true) }}>编辑</Button>}
        {hasUrn('um.action.biz-services.delete') && <Button danger disabled={!selectedKeys.length} onClick={batchRemove}>删除</Button>}
      </Space>
      <Modal title="本租户收到的业务服务授权（只读）" width={720} open={received !== null} footer={null} onCancel={() => setReceived(null)}>
        <ResponsiveTable rowKey="id" dataSource={received || []} columns={[
          { title: '服务名称', dataIndex: 'name' },
          { title: '标识', dataIndex: 'code' },
          { title: '所属租户', dataIndex: 'tenant_name' },
        ]} />
      </Modal>
      <ResponsiveTable
        rowKey="id"
        loading={loading}
        columns={columns}
        dataSource={rows}
        rowSelection={{
          selectedRowKeys: selectedKeys,
          onChange: (keys) => setSelectedKeys(keys.map(String)),
        }}
        pagination={{
          current: page,
          pageSize,
          total,
          showTotal: (n) => `共 ${n} 条`,
          showSizeChanger: true,
          pageSizeOptions: [20, 50, 100],
          onChange: (p, size) => {
            setPage(p)
            setPageSize(size)
            setSelectedKeys([])
          },
        }}
      />
      <Modal
        title={editing ? '编辑服务' : '新建服务'}
        open={open}
        onCancel={() => setOpen(false)}
        onOk={save}
        width={760}
        destroyOnClose
        afterOpenChange={(visible) => {
          if (!visible) return
          form.setFieldsValue({
            name: editing?.name || '',
            code: editing?.code || '',
            owner: editing?.owner || '',
            description: editing?.description || '',
            status: editing?.status || 'active',
            runtimes: (editing?.runtimes || []).map((rt) => ({ ...rt })),
          })
        }}
      >
        <Form form={form} layout="vertical">
          <Form.Item name="name" label="名称" rules={[{ required: true, message: '请填写服务名称' }]} extra="改名称只保存在这里，不会改 Kubernetes 上的对象名">
            <Input />
          </Form.Item>
          <Form.Item name="code" label="标识">
            <Input />
          </Form.Item>
          <Form.Item name="owner" label="负责人">
            <Input />
          </Form.Item>
          <Form.Item name="description" label="说明">
            <Input.TextArea rows={2} />
          </Form.Item>
          <Form.Item name="status" label="状态">
            <Select options={[{ value: 'active', label: '在用' }, { value: 'retired', label: '已下线' }]} />
          </Form.Item>
          <Form.Item label="运行位置">
            <Button size="small" disabled>添加</Button>
          </Form.Item>
        </Form>
      </Modal>
      <Modal title="租户授权" open={grantOpen} onCancel={() => setGrantOpen(false)} onOk={batchGrant} destroyOnClose>
        <Form form={batchForm} layout="vertical">
          <Form.Item name="to_tenant_id" label="目标租户" rules={[{ required: true, message: '请选择租户' }]}>
            <Select showSearch optionFilterProp="label" options={tenants.map((it) => ({ value: it.id, label: it.name }))} />
          </Form.Item>
        </Form>
      </Modal>
      <Modal title="撤销授权" open={revokeOpen} onCancel={() => setRevokeOpen(false)} onOk={batchRevoke} destroyOnClose>
        <Form form={batchForm} layout="vertical">
          <Form.Item name="to_tenant_id" label="租户" rules={[{ required: true, message: '请选择租户' }]} extra="只去掉所选服务对该租户的授权，服务本身还在。">
            <Select showSearch optionFilterProp="label" options={tenants.map((it) => ({ value: it.id, label: it.name }))} />
          </Form.Item>
        </Form>
      </Modal>
      <Modal title="批量编辑" open={batchEditOpen} onCancel={() => setBatchEditOpen(false)} onOk={batchEdit} destroyOnClose>
        <Form form={batchForm} layout="vertical">
          <Form.Item name="owner" label="负责人" extra="留空则不改">
            <Input />
          </Form.Item>
          <Form.Item name="description" label="说明" extra="留空则不改">
            <Input.TextArea rows={2} />
          </Form.Item>
          <Form.Item name="status" label="状态" extra="不选则不改">
            <Select allowClear options={[{ value: 'active', label: '在用' }, { value: 'retired', label: '已下线' }]} />
          </Form.Item>
        </Form>
      </Modal>
      <Modal title="导入服务" open={importOpen} onCancel={() => setImportOpen(false)} footer={null} destroyOnClose>
        <Space direction="vertical" style={{ width: '100%' }}>
          <Space>
            <Button onClick={() => downloadTemplate('csv')}>下载 CSV 模版</Button>
            <Button onClick={() => downloadTemplate('json')}>下载 JSON 模版</Button>
          </Space>
          <Upload accept=".csv,.json,text/csv,application/json" showUploadList={false} beforeUpload={importFile}>
            <Button type="primary">选择文件</Button>
          </Upload>
          <div style={{ color: '#646a73' }}>名称必填。同名已存在则跳过，不改原来的负责人、说明和状态，也不访问 Kubernetes。</div>
        </Space>
      </Modal>
      <Modal title="从集群同步" open={syncOpen} onCancel={() => setSyncOpen(false)} onOk={sync} destroyOnClose>
        <Form form={syncForm} layout="vertical">
          <Form.Item name="cluster_id" label="集群" rules={[{ required: true, message: '请选择集群' }]}>
            <Select options={clusters.map((it) => ({ value: it.id, label: it.name }))} />
          </Form.Item>
          <Form.Item name="namespace" label="命名空间" extra="不填则同步该集群里除 kube-system、kube-public、kube-node-lease 以外的 Deployment 和 Service。正在读取时请稍候，未填命名空间可能要一两分钟。">
            <Input placeholder="可选" />
          </Form.Item>
        </Form>
      </Modal>
      <Drawer title={viewing?.name || '服务'} open={!!viewing} onClose={() => setViewing(null)} width={520}>
        {viewing && (
          <div>
            <p>标识：{viewing.code || '—'}</p>
            <p>负责人：{viewing.owner || '—'}</p>
            <p>状态：{viewing.status === 'retired' ? '已下线' : '在用'}</p>
            <p>说明：{viewing.description || '—'}</p>
            <p>最近同步：{viewing.last_synced_at || '—'}</p>
            <p>运行位置</p>
            {(viewing.runtimes || []).length === 0 && <p>—</p>}
            {(viewing.runtimes || []).map((rt) => (
              <p key={rt.id || runtimeText(rt)}>
                {clusterName(rt.cluster_id) ? `${clusterName(rt.cluster_id)} / ` : ''}
                {envName(rt.env_id) ? `${envName(rt.env_id)} / ` : ''}
                {runtimeText(rt)}
                {rt.missing ? '（缺失）' : ''}
                {rt.last_synced_at ? `，同步于 ${rt.last_synced_at}` : ''}
              </p>
            ))}
          </div>
        )}
      </Drawer>
    </div>
  )
}
