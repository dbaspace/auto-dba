import React, { useState, useEffect, useRef } from 'react'
import { Alert, Button, Drawer, Input, Modal, Popconfirm, Select, Space, Switch, Table, message } from 'antd'
import { useAppSelector } from '../../store'
import api, { getAuthEpoch } from '../../api/request'

import { draftSelection, serviceEdits, type Logical, type Target } from './logicalSelection'
type Scope = { tenant: string; global: boolean; write: boolean }
type Props = {
  service?: boolean
  selected: string[]
  tenantForSelection?: () => string[] | undefined
  onAccess?: (allowed: boolean) => void
}
type Catalog = {
  scope: Scope
  tenants?: { label: string; value: string }[]
  data: Logical[]
  targets: Target[]
  services: { id: string; name: string }[]
  strict: boolean
}
const path = '/tickets/logical-databases'
export default function LogicalDatabases(props: Props) {
  const user = useAppSelector((s) => s.auth.user)
  const tenant = user.current_tenant as { id?: string; name?: string } | undefined
  return (
    <Manager
      key={[user.id, tenant?.id, user.impersonating, getAuthEpoch()].join('/')}
      {...props}
      tenantName={tenant?.name}
    />
  )
}
function Manager({ service, selected, tenantForSelection, onAccess, tenantName }: Props & { tenantName?: string }) {
  const [access, setAccess] = useState<Scope>()
  const [linked, setLinked] = useState<string[]>([])
  const [picked, setPicked] = useState<string[]>([])
  const [loading, setLoading] = useState(false)
  const request = useRef(0)
  useEffect(() => {
    let active = true
    api
      .get<Scope>(path, { params: { access: 1 }, silent: true })
      .then(({ data }) => {
        if (active) {
          setAccess(data)
          onAccess?.(true)
        }
      })
      .catch(() => {
        if (active) onAccess?.(false)
      })
    return () => {
      active = false
      request.current++
      onAccess?.(false)
    }
  }, [onAccess])
  const [catalog, setCatalog] = useState<Catalog>()
  const [draft, edit] = useState<Logical>()
  const [busy, setBusy] = useState(false)
  const [prefix, setPrefix] = useState('')
  const [filter, setFilter] = useState<string>()
  const serviceID = service ? picked[0] : undefined
  function close() {
    request.current++
    setCatalog(undefined)
    edit(undefined)
    setFilter(undefined)
    setLoading(false)
    setPicked([])
  }
  async function load(tenant?: string, ids = picked, initial = false) {
    const seq = ++request.current
    setLoading(true)
    const sid = service ? ids[0] : undefined
    try {
      const { data } = await api.get<Catalog>(path, { params: { tenant, service: sid } })
      if (seq !== request.current) return
      const groups = data.data || []
      if (initial && !service && ids.length) {
        const value = draftSelection(data.targets, groups, ids)
        if (typeof value === 'string') return message.warning(value)
        if (data.scope.write) edit(value)
      }
      setPrefix('')
      setFilter(undefined)
      setPicked(ids)
      setLinked(groups.filter((g) => sid && g.services.includes(sid)).map((g) => g.id!))
      setCatalog(data)
    } catch {
      /* API 拦截器展示错误 */
    } finally {
      if (seq === request.current) setLoading(false)
    }
  }
  function open() {
    if (service && selected.length > 1) return message.warning('请一次选择一个服务')
    if (!service && selected.length) {
      const tenants = tenantForSelection?.()
      if (!tenants) return
      if (new Set(tenants).size !== 1) return message.warning('请选择同一租户的登记库')
      return load(tenants[0], selected, true)
    }
    return load(undefined, selected, true)
  }
  async function save(action: string, row?: Logical, strict?: boolean) {
    if (!catalog?.scope.write || busy || loading) return
    const tenant = catalog.scope.tenant
    const seq = request.current
    setBusy(true)
    try {
      await api.post(
        path,
        { ...row, action, strict, tenant, edits: action === 'service' ? edits : undefined },
        { params: { tenant, service: serviceID } },
      )
      if (seq !== request.current) return
      edit(undefined)
      message.success('已保存')
      await load(tenant, service ? picked : [])
    } catch {
      /* API 拦截器展示错误 */
    } finally {
      setBusy(false)
    }
  }
  if (!access) return null
  const writable = !!catalog?.scope.write
  const targets = catalog?.targets || []
  const rows = catalog?.data || []
  const edits = serviceEdits(rows, serviceID, linked)
  const choosing = !service && picked.length > 0 && !rows.some((g) => g.members.some((id) => picked.includes(id)))
  const services = (catalog?.services || []).map((s) => ({ label: s.name, value: s.id }))
  const label = (t: Target) => [t.env, t.name, t.db].filter(Boolean).join(' / ')
  const available = targets.filter(
    (t) => t.engine === draft?.engine && !rows.some((l) => l.id !== draft?.id && l.members.includes(t.id)),
  )
  const chosen = available.filter((t) => draft?.members.includes(t.id))
  const sameName = available.filter(
    (t) => !draft?.members.includes(t.id) && chosen.some((c) => c.db === t.db && c.env !== t.env),
  )
  const matches = available.filter((t) => prefix && t.db.startsWith(prefix) && /^\d+$/.test(t.db.slice(prefix.length)))
  return (
    <>
      <Button loading={loading && !catalog} onClick={open}>
        {service ? '关联数据库' : '逻辑库管理'}
      </Button>
      <Drawer
        open={!!catalog}
        onClose={close}
        title={
          (catalog?.tenants?.find((t) => t.value === catalog.scope.tenant)?.label ||
            tenantName ||
            catalog?.scope.tenant) +
          ' · 逻辑库与服务' +
          (writable ? '' : '（只读）')
        }
        width={860}
      >
        <Space direction="vertical" style={{ width: '100%' }} size="middle">
          {catalog?.scope.global && (
            <Space>
              目标租户
              <Select
                showSearch
                optionFilterProp="label"
                style={{ width: 240 }}
                value={catalog.scope.tenant}
                options={catalog.tenants || []}
                disabled={busy || loading || !!edits.length}
                onChange={(tid) => load(tid, service ? picked : [])}
              />
            </Space>
          )}
          {serviceID && (
            <Space>
              服务 {services.find((s) => s.value === serviceID)?.label} · 已选 {linked.length} 个逻辑库
              {writable && (
                <Button
                  type="primary"
                  loading={busy}
                  disabled={loading || !edits.length}
                  onClick={() => save('service')}
                >
                  保存关联
                </Button>
              )}
            </Space>
          )}
          <Alert message="仅维护当前租户已登记库和已授权服务的对应关系，不授予数据库权限。一个登记库只能属于一个逻辑库。" />
          <Space wrap>
            <Button
              type="primary"
              disabled={!writable || busy || loading || !!edits.length}
              onClick={() => {
                setPrefix('')
                if (!service) setPicked([])
                edit({ name: '', engine: '', members: [], services: serviceID ? [serviceID] : [] })
              }}
            >
              新建逻辑库
            </Button>
            {!serviceID && (
              <Select
                showSearch
                allowClear
                style={{ width: 210 }}
                value={filter}
                options={services.map((s) => ({ ...s, disabled: s.value === serviceID }))}
                optionFilterProp="label"
                onChange={setFilter}
                placeholder="按服务筛选"
              />
            )}
            <Popconfirm
              disabled={!writable || loading || busy || !!edits.length}
              title="修改当前租户的服务匹配策略？"
              description="仅对要求选择服务的租户生效。严格模式下，未绑定的库将无法提交 DDL。"
              onConfirm={() => save('policy', undefined, !catalog?.strict)}
            >
              <Switch disabled={!writable || loading || !!edits.length} checked={catalog?.strict} loading={busy} />
            </Popconfirm>
            严格匹配服务
          </Space>
          <Table<Logical>
            size="small"
            rowKey="id"
            loading={loading}
            rowSelection={
              serviceID && writable
                ? {
                    selectedRowKeys: linked,
                    onChange: (keys) => setLinked(keys.map(String)),
                    getCheckboxProps: () => ({ disabled: busy || loading }),
                  }
                : undefined
            }
            dataSource={rows.filter((l) => !filter || l.services.includes(filter))}
            expandable={{
              expandedRowRender: (l) => (
                <>
                  {l.members.map((id) => (
                    <div key={id}>
                      {targets.find((t) => t.id === id) ? label(targets.find((t) => t.id === id)!) : '已失效的登记库'}
                    </div>
                  ))}
                </>
              ),
            }}
            columns={[
              { title: '逻辑库', dataIndex: 'name' },
              { title: '类型', dataIndex: 'engine' },
              { title: '登记库', render: (_, l) => l.members.length },
              {
                title: '关联服务',
                render: (_, l) =>
                  l.services.map((id) => services.find((s) => s.value === id)?.label || '已失效').join('、') ||
                  '未配置',
              },
              {
                title: '操作',
                render: (_, l) =>
                  writable && !serviceID ? (
                    <Space>
                      <Button
                        type="link"
                        onClick={() => {
                          setPrefix('')
                          setPicked([])
                          edit(l)
                        }}
                      >
                        编辑
                      </Button>
                      <Popconfirm title="解除全部关联并删除逻辑库？" onConfirm={() => save('delete', l)}>
                        <Button type="link" danger>
                          删除
                        </Button>
                      </Popconfirm>
                    </Space>
                  ) : (
                    '—'
                  ),
              },
            ]}
          />
        </Space>
      </Drawer>
      {draft && (
        <Modal
          title="维护逻辑库"
          open
          width={680}
          onCancel={() => edit(undefined)}
          confirmLoading={busy}
          okButtonProps={{ disabled: !draft.name.trim() || !draft.members.length }}
          onOk={() => save('save', draft)}
        >
          <Space direction="vertical" style={{ width: '100%' }}>
            {choosing && (
              <Select
                style={{ width: '100%' }}
                value={draft.id || ''}
                options={[
                  { value: '', label: '新建逻辑库' },
                  ...rows
                    .filter((g) => g.engine === draft.engine)
                    .map((g) => ({ value: g.id!, label: '加入 ' + g.name })),
                ]}
                onChange={(id) => {
                  const base = rows.find((g) => g.id === id) || {
                    engine: draft.engine,
                    name: targets.find((t) => picked.includes(t.id))?.db || '',
                    services: [],
                    members: [],
                  }
                  edit({ ...base, members: [...new Set([...base.members, ...picked])] })
                }}
              />
            )}
            逻辑库名称
            <Input value={draft.name} onChange={(e) => edit({ ...draft, name: e.target.value })} />
            数据库类型
            <Select
              style={{ width: '100%' }}
              disabled={!!draft.id || choosing}
              value={draft.engine || undefined}
              options={[...new Set(targets.map((t) => t.engine))].map((value) => ({ value }))}
              onChange={(engine) => edit({ ...draft, engine, members: [] })}
            />
            已登记库（可勾选多个环境）
            <Select
              style={{ width: '100%' }}
              mode="multiple"
              optionFilterProp="label"
              value={draft.members}
              options={available.map((t) => ({ label: label(t), value: t.id }))}
              onChange={(members) => edit({ ...draft, members })}
            />
            <div>
              已选择 {chosen.length} 个数据库，覆盖 {new Set(chosen.map((t) => t.env)).size} 个环境，关联{' '}
              {draft.services.length} 个服务
            </div>
            {sameName.length > 0 && (
              <Button onClick={() => edit({ ...draft, members: [...draft.members, ...sameName.map((t) => t.id)] })}>
                选中其他环境同名库（{sameName.length}）
              </Button>
            )}
            <details>
              <summary style={{ cursor: 'pointer' }}>批量选择分库</summary>
              <Input.Search
                placeholder="输入分库前缀，例如 db_member_，匹配数字后缀"
                value={prefix}
                onChange={(e) => setPrefix(e.target.value)}
                enterButton={prefix ? '匹配 ' + matches.length + ' 个分库' : '批量选择分库'}
                onSearch={() =>
                  matches.length > 0 &&
                  edit({ ...draft, members: [...new Set([...draft.members, ...matches.map((t) => t.id)])] })
                }
              />
            </details>
            已授权的在用服务
            <Select
              style={{ width: '100%' }}
              mode="multiple"
              value={draft.services}
              options={services.map((s) => ({ ...s, disabled: s.value === serviceID }))}
              optionFilterProp="label"
              onChange={(services) => edit({ ...draft, services })}
            />
          </Space>
        </Modal>
      )}
    </>
  )
}
