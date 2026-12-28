import { grantResourceName, type GrantLabels } from './grantLabels'
import React, { useEffect, useMemo, useRef, useState } from 'react'
import {
  AutoComplete,
  Button,
  Checkbox,
  Dropdown,
  Form,
  Input,
  Modal,
  Select,
  Space,
  Switch,
  Table,
  Tag,
  Tooltip,
  message,
  type MenuProps,
} from 'antd'
import type { InputRef } from 'antd/es/input'
import api, { abortAuthReissue, beginAuthReissue, finishAuthReissue, getAuthEpoch } from '../../api/request'
import Auth from '../../components/Auth'
import { ApproverTemplateFields, tenantBindingPayload, tenantTemplateOptions, type ApproverTemplateOption } from './ApproverTemplateBinds'
import { Perm, usePermission } from '../../hooks/usePermission'
import { useAppDispatch, useAppSelector } from '../../store'
import { setUser } from '../../store/authSlice'

const RESOURCE_LABELS: Record<string, string> = {
  tbl_instances: '实例',
  tbl_databases: '已登记库',
  tbl_db_accounts: '数据库账号',
  tbl_issues: '工单',
  tbl_todos: '待办',
  tbl_cdc_tasks: 'CDC 任务',
  tbl_sr_clusters: 'SR 集群',
  tbl_db_deploy_clusters: '部署集群',
  tbl_proxy_services: '接入层代理',
  tbl_migration_tasks: '迁移任务',
  tbl_flashback_tasks: '闪回任务',
  tbl_archive_tasks: '归档任务',
  tbl_backup_policies: '备份策略',
  tbl_ha_clusters: 'HA 集群',
  tbl_alert_rules: '告警规则',
  tbl_alerts: '告警',
}

function formatResourceSummary(resources?: Record<string, number>) {
  if (!resources) return ''
  return Object.entries(resources)
    .filter(([, n]) => n > 0)
    .map(([k, n]) => `${RESOURCE_LABELS[k] || k} ${n}`)
    .join('、')
}

type Tenant = {
  id: string
  code: string
  name: string
  status: string
  plan?: string
  description?: string
  admin_names?: string[]
  admin_user_ids?: string[]
  approver_template_id?: string
  approver_template_by_type?: Record<string, string>
  ddl_require_service?: number
  ddl_require_test_ticket?: number
}

function TestTicketSwitch() {
  return (
    <Form.Item
      name="ddl_require_test_ticket"
      label="生产 DDL 须关联测试工单"
      getValueFromEvent={(checked: boolean) => checked ? 1 : 0}
      getValueProps={(value) => ({ checked: value !== 0 })}
      extra="关闭后，普通生产 DDL 不显示「关联测试工单」。已提交的工单不受影响。"
    >
      <Switch />
    </Form.Item>
  )
}

export function tenantEditFields(t: Tenant) {
  return {
    name: t.name,
    status: t.status,
    plan: t.plan || 'standard',
    description: t.description,
    admin_user_ids: t.admin_user_ids || [],
    ddl_require_service: t.ddl_require_service ? 1 : 0,
    ddl_require_test_ticket: t.ddl_require_test_ticket === 0 ? 0 : 1,
  }
}

export function tenantChanges(current: Tenant, values: Record<string, any>) {
  const original = tenantEditFields(current)
  const changed = Object.entries(original).some(([key, value]) => JSON.stringify(values[key]) !== JSON.stringify(value))
  const fields = { ...values }
  for (const key of ['admin_user_ids', 'ddl_require_service', 'ddl_require_test_ticket'] as const) {
    if (JSON.stringify(fields[key]) === JSON.stringify(original[key])) delete fields[key]
  }
  return { changed, fields }
}

function isSystemTenant(t: Tenant) {
  const code = String(t.code || '').toLowerCase()
  return t.id === 'tenant-default' || code === 'default' || code === 'dba'
}

type Member = {
  tenant_id: string
  user_id: string
  username?: string
  display_name?: string
  role_ids: string[]
  status: string
}

type GrantResourceOpt = { id: string; label: string; disabled?: boolean }
const GRANT_TYPES = [
  { value: 'instance', label: '实例' },
  { value: 'biz_service', label: '业务服务' },
  { value: 'database', label: '已登记库' },
  { value: 'domain', label: '域名' },
  { value: 'sr_cluster', label: 'SR集群' },
	{ value: 'db_deploy_cluster', label: '部署集群' },
	{ value: 'connector', label: '连接器' },
]

export default function Tenants() {
  const user = useAppSelector(s => s.auth.user)
  const tenantId = (user.current_tenant as Tenant | undefined)?.id
  return <TenantPanel key={JSON.stringify([user.id, tenantId, user.impersonating])} />
}

function TenantPanel() {
  const { hasUrn } = usePermission()
  const dispatch = useAppDispatch()
  const [list, setList] = useState<Tenant[]>([])
  const [listQ, setListQ] = useState('')
  const [loading, setLoading] = useState(false)
  const [grantSelectedKeys, setGrantSelectedKeys] = useState<React.Key[]>([])
  const [createOpen, setCreateOpen] = useState(false)
  const [editOpen, setEditOpen] = useState(false)
  const [tenantTemplateId, setTenantTemplateId] = useState('')
  const [tenantTemplateByType, setTenantTemplateByType] = useState<Record<string, string>>({})
  const templateRequest = useRef(0)
  const [canConfigureClient, setCanConfigureClient] = useState(false)
  const [savingEdit, setSavingEdit] = useState(false)
  const [tenantTemplates, setTenantTemplates] = useState<ApproverTemplateOption[]>([])
  const [memberOpen, setMemberOpen] = useState(false)
  const [grantOpen, setGrantOpen] = useState(false)
  const [auditOpen, setAuditOpen] = useState(false)
  const [current, setCurrent] = useState<Tenant | null>(null)
  const [grants, setGrants] = useState<any[]>([])
  const [audits, setAudits] = useState<any[]>([])
  const [grantResources, setGrantResources] = useState<GrantResourceOpt[]>([])
  const [grantLabelMap, setGrantLabelMap] = useState<GrantLabels>({})
  const grantSession = useRef(0)
  const resourceRequest = useRef(0)
  const [grantResError, setGrantResError] = useState('')
  const [serviceCounts, setServiceCounts] = useState<Record<string, number>>()
  const [retiredCount, setRetiredCount] = useState(0)
  const [grantResLoading, setGrantResLoading] = useState(false)
  const [grantResSearch, setGrantResSearch] = useState('')
  const [grantListQ, setGrantListQ] = useState('')
  const [grantPage, setGrantPage] = useState(1)
  const grantFilterInputRef = useRef<InputRef>(null)
  const [editForm] = Form.useForm()
  const [grantForm] = Form.useForm()
  const [members, setMembers] = useState<Member[]>([])
  const [roles, setRoles] = useState<{ id: string; name: string; code: string }[]>([])
  const [users, setUsers] = useState<{ id: string; username: string; display_name?: string; status?: string }[]>([])
  const [planOptions, setPlanOptions] = useState<{ value: string; label: string }[]>([
    { value: 'free', label: '免费' },
    { value: 'standard', label: '标准' },
    { value: 'enterprise', label: '企业' },
  ])
  const [form] = Form.useForm()
  const [memberForm] = Form.useForm()
  const memberOptsLoaded = useRef(false)
  const targetId = Form.useWatch('to_tenant_id', grantForm)
  const grantedServiceIds = useMemo(() => new Set(grants.filter(g =>
    targetId && g.resource_type === 'biz_service' && g.to_tenant_id === targetId &&
    (!g.expires_at || Date.parse(g.expires_at) > Date.now())
  ).map(g => g.resource_id)), [grants, targetId])
  const isService = Form.useWatch('resource_type', grantForm) === 'biz_service'
  const serviceOwners = useMemo(
    () => serviceCounts ? list.filter(t => t.id !== current?.id && serviceCounts[t.id] > 0) : [],
    [list, current?.id, serviceCounts],
  )
  const grantTargetMode = Form.useWatch('grant_target_mode', grantForm)
  const grantSelectedIds = Form.useWatch('resource_ids', grantForm) as string[] | undefined

  const matchedGrantResources = useMemo(() => {
    const q = grantResSearch.trim().toLowerCase()
    if (!q) return grantResources
    return grantResources.filter(
      (r) => r.label.toLowerCase().includes(q) || String(r.id || '').toLowerCase().includes(q),
    )
  }, [grantResources, grantResSearch])

  const selectedGrantKeys = useMemo(
    () => new Set(Array.isArray(grantSelectedIds) ? grantSelectedIds.map(String) : []),
    [grantSelectedIds],
  )

  const targetTenantOptions = useMemo(
    () =>
      list
        .filter((t) => t.id !== current?.id && t.status !== 'disabled')
        .map((t) => ({ value: t.id, label: `${t.name || t.code}（${t.code}）` })),
    [list, current?.id],
  )

  const targetUserOptions = useMemo(
    () =>
      users
        .filter((u) => String(u.status || 'active').toLowerCase() !== 'disabled')
        .map((u) => ({
          value: u.id,
          label: u.display_name ? `${u.display_name}（${u.username}）` : u.username || u.id,
        })),
    [users],
  )

  const userLabelById = useMemo(() => {
    const m: Record<string, string> = {}
    for (const u of users) {
      m[u.id] = u.display_name ? `${u.display_name}（${u.username}）` : u.username || u.id
    }
    return m
  }, [users])

  const filteredGrants = useMemo(() => {
    const kw = grantListQ.trim().toLowerCase()
    if (!kw) return grants
    return grants.filter((row) => {
      const typeLabel = (GRANT_TYPES.find((t) => t.value === row.resource_type)?.label || row.resource_type || '').toLowerCase()
      const resource = grantResourceName(grantLabelMap, row.resource_type, row.resource_id).toLowerCase()
      let target = ''
      if (row.to_user_id) {
        target = userLabelById[row.to_user_id] || row.to_user_id
      } else if (row.to_tenant_id) {
        const t = list.find((x) => x.id === row.to_tenant_id)
        target = t ? t.name || t.code : row.to_tenant_id
      }
      return typeLabel.includes(kw) || resource.includes(kw) || String(target || '').toLowerCase().includes(kw)
    })
  }, [grants, grantListQ, grantLabelMap, userLabelById, list])

  const filteredList = useMemo(() => {
    const kw = listQ.trim().toLowerCase()
    if (!kw) return list
    return list.filter((t) => {
      const code = String(t.code || '').toLowerCase()
      const name = String(t.name || '').toLowerCase()
      const desc = String(t.description || '').toLowerCase()
      return code.includes(kw) || name.includes(kw) || desc.includes(kw)
    })
  }, [list, listQ])

  const planLabel = (v?: string) => planOptions.find((p) => p.value === v)?.label || v || '-'

  async function load() {
    setLoading(true)
    try {
      const { data } = await api.get('/tenants')
      setList(data.data || [])
      return (data.data || []) as Tenant[]
    } finally {
      setLoading(false)
    }
  }

  useEffect(() => {
    load()
    api.get('/tenants/plan-options', { silent: true }).then((r) => {
      if (Array.isArray(r.data?.data) && r.data.data.length) setPlanOptions(r.data.data)
    }).catch(() => {})
  }, [])

  async function ensureUsersAndRoles() {
    if (memberOptsLoaded.current) return
    const [u, r] = await Promise.all([
      api.get('/users', { silent: true }),
      api.get('/roles', { silent: true }),
    ])
    setUsers(u.data?.data || [])
    setRoles(r.data?.data || [])
    memberOptsLoaded.current = true
  }

  async function onCreate() {
    const v = await form.validateFields()
    const { data } = await api.post('/tenants', v)
    setCreateOpen(false)
    form.resetFields()
    const saved = (await load()).find(t => t.id === data.data?.id)
    if (v.ddl_require_test_ticket === 0 && saved?.ddl_require_test_ticket !== 0) {
      message.warning('租户已创建，未确认关闭测试工单关联要求，请刷新核对。')
      return
    }
    message.success('已创建')
  }

  async function openMembers(t: Tenant) {
    setCurrent(t)
    setMemberOpen(true)
    const [, membersRes] = await Promise.all([
      ensureUsersAndRoles(),
      api.get(`/tenants/${t.id}/members`),
    ])
    setMembers(membersRes.data.data || [])
  }

  async function saveMember() {
    if (!current) return
    const v = await memberForm.validateFields()
    await api.put(`/tenants/${current.id}/members`, v)
    message.success('已保存成员；对方若已登录请刷新页面（或重新登录）以切换到本租户')
    memberForm.resetFields()
    const { data } = await api.get(`/tenants/${current.id}/members`)
    setMembers(data.data || [])
  }

  async function removeMember(userId: string) {
    if (!current) return
    await api.delete(`/tenants/${current.id}/members/${userId}`)
    message.success('已移除')
    const { data } = await api.get(`/tenants/${current.id}/members`)
    setMembers(data.data || [])
  }

  async function openEdit(t: Tenant) {
    const request = ++templateRequest.current
    setCanConfigureClient(false)
    setTenantTemplates([])
    setCurrent(t)
    void ensureUsersAndRoles()
    editForm.setFieldsValue(tenantEditFields(t))
    setTenantTemplateId(t.approver_template_id || '')
    setTenantTemplateByType(t.approver_template_by_type || {})
    setEditOpen(true)
    try {
      const { data } = await api.get('/approver-templates', { params: { tenant_id: t.id, include_global: 1 }, silent: true })
      if (request !== templateRequest.current) return
      const allowed = data?.can_configure_client_apply === true
      setCanConfigureClient(allowed)
      setTenantTemplates(tenantTemplateOptions(data?.data, t.id, allowed))
    } catch {
      if (request === templateRequest.current) setTenantTemplates([])
    }
  }

  function closeEdit() {
    if (savingEdit) return
    templateRequest.current++
    setEditOpen(false)
  }

  async function onEdit() {
    if (!current || savingEdit) return
    const request = templateRequest.current
    const epoch = getAuthEpoch()
    const values = await editForm.validateFields()
    if (request !== templateRequest.current || epoch !== getAuthEpoch()) return
    // 只改模版时不要回写旧资料，尤其不能恢复已被撤销的管理员角色。
    const { changed: profileChanged, fields: v } = tenantChanges(current, values)
    const policyChanged = v.ddl_require_test_ticket !== undefined
    const previous = current.approver_template_by_type || {}
    const bindingChanged = tenantTemplateId !== (current.approver_template_id || '') ||
      [...Object.keys(previous), ...Object.keys(tenantTemplateByType)].some(key => previous[key] !== tenantTemplateByType[key])
    const binding = tenantBindingPayload(tenantTemplateId, tenantTemplateByType, current.approver_template_by_type, canConfigureClient)
    setSavingEdit(true)
    try {
      if (profileChanged) await api.put(`/tenants/${current.id}`, v)
      if (request !== templateRequest.current || epoch !== getAuthEpoch()) return
      if (bindingChanged) {
        try {
          await api.put(`/tenants/${current.id}/approver-template`, binding, { silent: true })
        } catch (e: any) {
          message.error(`${profileChanged ? '租户资料已保存，' : ''}审核人模版未保存。${e.response?.data?.message || '请刷新后重试。'}`)
          if (request === templateRequest.current && (policyChanged || [403, 409].includes(e.response?.status))) setEditOpen(false)
          void load()
          return
        }
      }
      if (request === templateRequest.current) setEditOpen(false)
      const saved = (await load()).find(t => t.id === current.id)
      if (policyChanged && saved?.ddl_require_test_ticket !== v.ddl_require_test_ticket) {
        message.warning('测试工单关联要求与提交值不一致，请刷新核对。')
        return
      }
      message.success('已更新')
    } catch {
      // The request interceptor shows the error. A profile save may already
      // have committed before a later admin update or refresh failed.
      if (policyChanged && request === templateRequest.current && epoch === getAuthEpoch()) {
        setEditOpen(false)
        void load()
      }
    } finally {
      setSavingEdit(false)
    }
  }

  async function loadGrantResources(tenantId: string, type: string, background = false) {
    const session = grantSession.current
    if (!background) {
      resourceRequest.current++
      setGrantResources([])
      setGrantResError('')
      setServiceCounts(undefined)
      setRetiredCount(0)
      setGrantResLoading(true)
    }
    const request = resourceRequest.current
    try {
      const { data } = await api.get(`/tenants/${tenantId}/grant-resources`, { params: { type }, silent: true })
      if (session !== grantSession.current) return
      const opts: GrantResourceOpt[] = data.data || []
      const labels = new Map(opts.map(r => [r.id, r.label]))
      setGrantLabelMap(prev => ({ ...prev, [type]: labels }))
      if (!background && request === resourceRequest.current) {
        if (type === 'biz_service') setServiceCounts(data.service_counts)
        const available = opts.filter(r => !r.disabled)
        setGrantResources(available)
        setRetiredCount(opts.length - available.length)
      }
    } catch (e: any) {
      if (session !== grantSession.current) return
      setGrantLabelMap(prev => ({ ...prev, [type]: prev[type] ?? null }))
      if (!background && request === resourceRequest.current) setGrantResError(e?.response?.data?.message || '加载可授权资源失败')
    } finally {
      if (!background && session === grantSession.current && request === resourceRequest.current) setGrantResLoading(false)
    }
  }

  async function warmGrantLabels(tenantId: string, rows: { resource_type: string }[], loaded: string) {
    const types = GRANT_TYPES.filter(t => t.value !== loaded && rows.some(row => row.resource_type === t.value))
    await Promise.all(types.map(t => loadGrantResources(tenantId, t.value, true)))
  }

  async function openGrants(t: Tenant, type = 'instance') {
    setGrantResSearch('')
    const session = ++grantSession.current
    setGrants([])
    setGrantResources([])
    setCurrent(t)
    setGrantOpen(true)
    setGrantLabelMap({})
    setGrantSelectedKeys([])
    setGrantListQ('')
    setGrantPage(1)
    grantForm.setFieldsValue({
      grant_target_mode: 'tenant',
      resource_type: type,
      resource_ids: [],
      to_tenant_id: undefined,
      to_user_id: undefined,
      permission: 'read',
    })
    void loadGrantResources(t.id, type)
    void api.get('/tenants/grant-users', { silent: true }).then(({ data }) => {
      if (session === grantSession.current) setUsers(data.data || [])
    }).catch(() => {
      if (session === grantSession.current) message.warning('用户列表加载失败，仍可授权给租户')
    })
    const grantsRes = await api.get(`/tenants/${t.id}/grants`).catch(() => null)
    if (!grantsRes) return
    if (session !== grantSession.current) return
    const rows = grantsRes.data.data || []
    setGrants(rows)
    await warmGrantLabels(t.id, rows, type)
  }

  async function saveGrant() {
    if (!current) return
    const session = grantSession.current
    const v = await grantForm.validateFields()
    const ids = (Array.isArray(v.resource_ids) ? v.resource_ids : []).map((x: string) => String(x || '').trim()).filter(Boolean)
    if (!ids.length) {
      message.warning('请选择资源')
      return
    }
    const typ = v.resource_type || 'instance'
    const mode = v.grant_target_mode === 'user' ? 'user' : 'tenant'
    const payload: Record<string, unknown> = {
      resource_type: typ,
      resource_ids: ids,
      permission: v.permission || 'read',
    }
    if (mode === 'user') {
      payload.to_user_id = v.to_user_id
    } else {
      payload.to_tenant_id = v.to_tenant_id
    }
    try {
      const { data } = await api.post(`/tenants/${current.id}/grants/batch`, payload)
      if (session !== grantSession.current) return
      const created = Number(data.created || 0)
      const skipped = Number(data.skipped || 0)
      const failed = Array.isArray(data.failed) ? data.failed : []
      if (failed.length) {
        message.warning(`成功 ${created}，跳过 ${skipped}，失败 ${failed.length}，${failed[0]?.message || '请重试'}`)
      } else if (created === 0 && skipped > 0) {
        message.info(
          mode === 'user'
            ? `所选资源对该用户均已覆盖（已有用户授权或所属租户已授权，跳过 ${skipped}）`
            : `所选资源均已授权（跳过 ${skipped}）`,
        )
      } else {
        message.success(`已授权 ${created} 项${skipped ? `，跳过已覆盖 ${skipped}` : ''}`)
      }
      grantForm.setFieldsValue({
        grant_target_mode: mode,
        resource_type: typ,
        resource_ids: [],
        to_tenant_id: mode === 'tenant' ? undefined : v.to_tenant_id,
        to_user_id: mode === 'user' ? undefined : v.to_user_id,
        permission: 'read',
      })
      const listRes = await api.get(`/tenants/${current.id}/grants`)
      if (session !== grantSession.current) return
      setGrants(listRes.data.data || [])
      await warmGrantLabels(current.id, listRes.data.data || [], typ)
    } catch (e: any) {
      message.error(e?.response?.data?.message || '批量授权失败')
    }
  }

  async function revokeSelectedGrants() {
    if (!current || !grantSelectedKeys.length) return
    const session = grantSession.current
    const ids = grantSelectedKeys.map(String)
    Modal.confirm({
      title: '撤销授权',
      content: `确认撤销已选 ${ids.length} 条授权？`,
      okText: '撤销',
      okButtonProps: { danger: true },
      async onOk() {
        const { data } = await api.post(`/tenants/${current.id}/grants/batch-delete`, { ids })
        const deleted = Number(data.deleted || 0)
        const failed = Array.isArray(data.failed) ? data.failed : []
        if (failed.length) {
          message.warning(`已撤销 ${deleted}，失败 ${failed.length}，${failed[0]?.message || '请重试'}`)
        } else {
          message.success(`已撤销 ${deleted} 条`)
        }
        if (session !== grantSession.current) return
        setGrantSelectedKeys([])
        const listRes = await api.get(`/tenants/${current.id}/grants`)
        if (session === grantSession.current) setGrants(listRes.data.data || [])
      },
    })
  }

  async function openAudit(t: Tenant) {
    setCurrent(t)
    setAuditOpen(true)
    const { data } = await api.get(`/tenants/${t.id}/audit-logs`)
    setAudits(data.data || [])
  }

  async function impersonate(t: Tenant) {
    const epoch = beginAuthReissue()
    try {
      const { data } = await api.post(`/tenants/${t.id}/impersonate`)
      if (epoch !== getAuthEpoch()) {
        abortAuthReissue()
        return
      }
      localStorage.setItem('token', data.token)
      localStorage.setItem('user', JSON.stringify(data.user))
      if (!finishAuthReissue(epoch)) return
      message.success(`已进入租户模式：${t.name}（下次可直接用顶栏「进入租户模式」）`)
      location.hash = '#/'
      location.reload()
    } catch (e: any) {
      abortAuthReissue()
      const biz = typeof e?.response?.data?.message === 'string' ? e.response.data.message.trim() : ''
      const hinted = typeof e?.message === 'string' ? e.message.trim() : ''
      if (!biz && !hinted) message.error('进入租户模式失败')
    }
  }

  function currentSessionTenantId() {
    try {
      const u = JSON.parse(localStorage.getItem('user') || '{}')
      return String(u?.current_tenant?.id || u?.tenant_id || '')
    } catch {
      return ''
    }
  }

  /** 删除后同步顶栏租户列表；若当前会话租户被删则自动切到仍可用的租户（优先默认） */
  async function refreshAuthAfterTenantChange(removedId?: string) {
    try {
      const { data } = await api.get('/auth/me', { silent: true })
      const u = data?.data || data?.user || {}
      if (!u || typeof u !== 'object') return
      let tenants: Tenant[] = Array.isArray(u.tenants) ? [...u.tenants] : []
      if (removedId) {
        tenants = tenants.filter((t) => t?.id !== removedId)
        u.tenants = tenants
      }
      const curId = String(u.current_tenant?.id || u.tenant_id || '')
      const currentGone = Boolean(removedId) && (curId === removedId || !u.current_tenant)
      if (currentGone) {
        const next =
          tenants.find((t) => t.id === 'tenant-default' || t.code === 'default') || tenants[0]
        if (next?.id) {
          const epoch = beginAuthReissue()
          try {
            const sw = await api.post('/tenants/switch', { tenant_id: next.id })
            if (epoch !== getAuthEpoch()) {
              abortAuthReissue()
              return
            }
            localStorage.setItem('token', sw.data.token)
            localStorage.setItem('user', JSON.stringify(sw.data.user))
            if (!finishAuthReissue(epoch)) return
            dispatch(setUser(sw.data.user))
            message.success(`已切换到 ${sw.data.user?.current_tenant?.name || next.name}`)
            location.hash = '#/'
            location.reload()
          } catch (e: any) {
            abortAuthReissue()
            throw e
          }
          return
        }
        localStorage.removeItem('token')
        localStorage.setItem('user', JSON.stringify({ ...u, current_tenant: undefined }))
        location.hash = '#/select-tenant'
        location.reload()
        return
      }
      localStorage.setItem('user', JSON.stringify(u))
      dispatch(setUser(u))
    } catch {
      /* ignore */
    }
  }

  function confirmDelete(t: Tenant) {
    Modal.confirm({
      title: `删除租户「${t.name}」？`,
      content: '仅当该租户无成员且未绑定业务资源时可删除。有资源时请先划拨释放。',
      okText: '删除',
      okType: 'danger',
      cancelText: '取消',
      onOk: async () => {
        try {
          await api.delete(`/tenants/${t.id}`, { silent: true })
          message.success('已删除')
          if (currentSessionTenantId() === t.id) {
            await refreshAuthAfterTenantChange(t.id)
            return
          }
          await load()
          await refreshAuthAfterTenantChange(t.id)
        } catch (err: any) {
          const data = err?.response?.data || {}
          const msg = String(data.message || '删除失败')
          const summary = formatResourceSummary(data.resources)
          if (summary) {
            message.error(`${msg}：${summary}`)
          } else if (data.members) {
            message.error(`${msg}（当前 ${data.members} 人）`)
          } else {
            message.error(msg)
          }
          throw err
        }
      },
    })
  }

  function moreMenu(r: Tenant): MenuProps {
    const items: MenuProps['items'] = [
      {
        key: 'audit',
        label: '审计',
        onClick: ({ domEvent }) => {
          domEvent.stopPropagation()
          openAudit(r)
        },
      },
    ]
    if (hasUrn(Perm.tenants.impersonate)) {
      items.push({
        key: 'impersonate',
        label: '进入租户模式',
        title: '也可在顶栏点「进入租户模式」快捷进入',
        onClick: ({ domEvent }) => {
          domEvent.stopPropagation()
          impersonate(r)
        },
      })
    }
    if (hasUrn(Perm.tenants.delete) && !isSystemTenant(r)) {
      items.push({ type: 'divider' })
      items.push({
        key: 'delete',
        danger: true,
        label: '删除',
        onClick: ({ domEvent }) => {
          domEvent.stopPropagation()
          confirmDelete(r)
        },
      })
    }
    return { items }
  }

  return (
    <div style={{ padding: 16, width: '100%', maxWidth: '100%', overflow: 'hidden' }}>
      <Space style={{ marginBottom: 16 }} wrap>
        <Auth urn={Perm.tenants.create}>
          <Button type="primary" onClick={() => { void ensureUsersAndRoles(); setCreateOpen(true) }}>
            新建租户
          </Button>
        </Auth>
        <Button onClick={load}>刷新</Button>
        <Input.Search
          allowClear
          placeholder="搜索编码/名称"
          style={{ width: 240 }}
          value={listQ}
          onChange={(e) => setListQ(e.target.value)}
        />
      </Space>
      <Table
        rowKey="id"
        loading={loading}
        dataSource={filteredList}
        tableLayout="fixed"
        style={{ width: '100%' }}
        pagination={{ pageSize: 10, showSizeChanger: true }}
        columns={[
          { title: '编码', dataIndex: 'code', width: 120, ellipsis: true },
          { title: '名称', dataIndex: 'name', width: 140, ellipsis: true },
          {
            title: '状态',
            dataIndex: 'status',
            width: 90,
            render: (s: string) => (
              <Tag color={s === 'active' ? 'green' : 'default'}>{s}</Tag>
            ),
          },
          {
            title: '套餐',
            dataIndex: 'plan',
            width: 90,
            ellipsis: true,
            render: (v: string) => planLabel(v),
          },
          {
            title: '说明',
            dataIndex: 'description',
            ellipsis: { showTitle: false },
            render: (v: string) =>
              v ? (
                <Tooltip title={v} placement="topLeft">
                  <span>{v}</span>
                </Tooltip>
              ) : (
                '-'
              ),
          },
          {
            title: '租户管理员',
            dataIndex: 'admin_names',
            width: 180,
            ellipsis: { showTitle: false },
            render: (names: string[] | undefined) => {
              const text = (names || []).filter(Boolean).join('、')
              if (!text) return '-'
              return (
                <Tooltip title={text} placement="topLeft">
                  <span>{text}</span>
                </Tooltip>
              )
            },
          },
          {
            title: '操作',
            width: 240,
            render: (_: unknown, r: Tenant) => (
              <Space size={4} wrap={false}>
                <Auth urn={Perm.tenants.edit}>
                  <Button type="link" size="small" style={{ paddingInline: 4 }} onClick={() => openEdit(r)}>
                    编辑
                  </Button>
                </Auth>
                <Auth urn={Perm.tenants.members}>
                  <Button type="link" size="small" style={{ paddingInline: 4 }} onClick={() => openMembers(r)}>
                    成员
                  </Button>
                </Auth>
                <Auth urn={Perm.tenants.grants}>
                  <Button type="link" size="small" style={{ paddingInline: 4 }} onClick={() => openGrants(r)}>
                    授权
                  </Button>
                </Auth>
                <Dropdown menu={moreMenu(r)} trigger={['click']}>
                  <Button type="link" size="small" style={{ paddingInline: 4 }}>
                    更多
                  </Button>
                </Dropdown>
              </Space>
            ),
          },
        ]}
      />

      <Modal title="新建租户" open={createOpen} onOk={onCreate} onCancel={() => { form.resetFields(); setCreateOpen(false) }} destroyOnClose>
        <Form form={form} layout="vertical" initialValues={{ ddl_require_test_ticket: 1 }}>
          <Form.Item name="code" label="编码" rules={[{ required: true }]}>
            <Input placeholder="如 bu-a" />
          </Form.Item>
          <Form.Item name="name" label="名称" rules={[{ required: true }]}>
            <Input />
          </Form.Item>
          <Form.Item
            name="plan"
            label="套餐"
            initialValue="standard"
            rules={[
              { required: true, message: '请选择或填写套餐' },
              {
                pattern: /^[a-z0-9._-]{1,64}$/,
                message: '小写字母/数字/.-_，最长 64',
              },
            ]}
            extra="可选：免费 / 标准 / 企业，也可自定义如 bu-finance"
          >
            <AutoComplete
              options={planOptions.map((p) => ({ value: p.value, label: `${p.label}（${p.value}）` }))}
              placeholder="选择或输入自定义套餐"
              filterOption={(input, option) =>
                String(option?.value || '')
                  .toLowerCase()
                  .includes(input.toLowerCase()) ||
                String(option?.label || '')
                  .toLowerCase()
                  .includes(input.toLowerCase())
              }
            />
          </Form.Item>
          <Form.Item name="description" label="说明">
            <Input.TextArea rows={2} />
          </Form.Item>
          <Form.Item
            name="ddl_require_service"
            label="提交 DDL 须选择服务"
            valuePropName="checked"
            getValueFromEvent={(checked: boolean) => (checked ? 1 : 0)}
            getValueProps={(value) => ({ checked: value === 1 })}
            extra="打开后，这个租户名下的库在新提交 DDL 时要选择已授权的在用服务。默认关闭。"
          >
            <Switch />
          </Form.Item>
          <TestTicketSwitch />
          <Form.Item
            name="admin_user_id"
            label="首位租户管理员"
            extra="不选则由创建者担任。选了其他人时，创建者仍是该租户管理员。"
          >
            <Select
              allowClear
              showSearch
              optionFilterProp="label"
              placeholder="不选则由创建者担任"
              options={users.map((u) => ({
                value: u.id,
                label: u.display_name ? `${u.username}（${u.display_name}）` : u.username,
              }))}
            />
          </Form.Item>
        </Form>
      </Modal>

      <Modal
        title={`成员 · ${current?.name || ''}`}
        open={memberOpen}
        onCancel={() => setMemberOpen(false)}
        footer={null}
        width={720}
        destroyOnClose
      >
        <Auth urn={Perm.tenants.members}>
          <Form form={memberForm} layout="inline" style={{ marginBottom: 12 }} onFinish={saveMember}>
            <Form.Item name="user_id" rules={[{ required: true, message: '选择用户' }]}>
              <Select
                style={{ width: 200 }}
                placeholder="用户"
                options={users.map((u) => ({ value: u.id, label: u.username }))}
                showSearch
                optionFilterProp="label"
              />
            </Form.Item>
            <Form.Item name="role_ids" rules={[{ required: true, message: '选择角色' }]}>
              <Select
                mode="multiple"
                style={{ width: 260 }}
                placeholder="角色"
                options={roles.map((r) => ({ value: r.id, label: `${r.name}(${r.code})` }))}
              />
            </Form.Item>
            <Button type="primary" htmlType="submit">
              添加/更新
            </Button>
          </Form>
        </Auth>
        <Table
          rowKey="user_id"
          size="small"
          dataSource={members}
          columns={[
            { title: '用户', dataIndex: 'username', width: 120 },
            { title: '显示名', dataIndex: 'display_name', width: 120 },
            {
              title: '角色',
              render: (_: unknown, m: Member) => {
                const ids = Array.isArray(m.role_ids) ? m.role_ids.filter(Boolean) : []
                if (!ids.length) return '-'
                const nameOf = (id: string) => {
                  const r = roles.find((x) => x.id === id)
                  return r?.name || r?.code || id
                }
                return (
                  <Space size={[4, 4]} wrap>
                    {ids.map((id) => (
                      <Tag key={id}>{nameOf(id)}</Tag>
                    ))}
                  </Space>
                )
              },
            },
            { title: '状态', dataIndex: 'status', width: 90 },
            {
              title: '操作',
              width: 80,
              render: (_: unknown, m: Member) => (
                <Button type="link" danger onClick={() => removeMember(m.user_id)}>
                  移除
                </Button>
              ),
            },
          ]}
        />
      </Modal>

      <Modal title={`编辑 · ${current?.name || ''}`} open={editOpen} confirmLoading={savingEdit} onOk={onEdit} onCancel={closeEdit} destroyOnClose>
        <Form form={editForm} layout="vertical">
          <Form.Item name="name" label="名称" rules={[{ required: true }]}>
            <Input />
          </Form.Item>
          <Form.Item name="status" label="状态" rules={[{ required: true }]}>
            <Select options={[{ value: 'active', label: 'active' }, { value: 'disabled', label: 'disabled' }]} />
          </Form.Item>
          <Form.Item name="plan" label="套餐" rules={[{ required: true }]}>
            <AutoComplete options={planOptions.map((p) => ({ value: p.value, label: `${p.label}（${p.value}）` }))} />
          </Form.Item>
          <Form.Item name="description" label="说明">
            <Input.TextArea rows={2} />
          </Form.Item>
          <Form.Item
            name="ddl_require_service"
            label="提交 DDL 须选择服务"
            valuePropName="checked"
            getValueFromEvent={(checked: boolean) => (checked ? 1 : 0)}
            getValueProps={(value) => ({ checked: value === 1 })}
            extra="只影响之后新提交的 DDL。已经提交的工单不回写。"
          >
            <Switch />
          </Form.Item>
          <TestTicketSwitch />
          <Form.Item
            name="admin_user_ids"
            label="租户管理员"
            extra="可多选。这里保存的人会成为本租户管理员；清空后列表显示为 -。"
          >
            <Select
              mode="multiple"
              allowClear
              showSearch
              optionFilterProp="label"
              placeholder="选择租户管理员"
              options={users.map((u) => ({
                value: u.id,
                label: u.display_name ? `${u.username}（${u.display_name}）` : u.username,
              }))}
            />
          </Form.Item>
          <Form.Item label="审核人模版">
            <ApproverTemplateFields
              templates={tenantTemplates}
              excludeTypes={canConfigureClient ? [] : ['client_access_apply']}
              legacyId={tenantTemplateId}
              byType={tenantTemplateByType}
              onChange={({ legacyId, byType }) => {
                setTenantTemplateId(legacyId)
                setTenantTemplateByType(byType)
              }}
              resourceTenantId={current?.id}
              hint="未单独绑某一类模版的库，这一类工单仍先由该库审核人审，再走实例或租户上这一类或未分类模版。云资产申请只看租户绑定。客户端访问申请优先使用本租户绑定的模版，未绑定时使用全局模版。变更仅影响新申请。"
            />
          </Form.Item>
        </Form>
      </Modal>

      <Modal
        title={`跨租户授权 · ${current?.name || ''}`}
        open={grantOpen}
        onCancel={() => {
          grantSession.current++
          setGrantOpen(false)
          setGrantResources([])
          setGrantLabelMap({})
          setGrantSelectedKeys([])
          setGrantResSearch('')
          setGrantListQ('')
          setGrantPage(1)
        }}
        footer={null}
        width={1120}
        destroyOnClose
      >
        <Space style={{ marginBottom: 12 }}>
          资源所属租户
          <Select aria-label="资源所属租户" showSearch optionFilterProp="label" style={{ width: 280 }}
            value={current?.id}
            options={list.map(t => ({
              value: t.id,
              label: `${t.name}（${t.code}）` + (isService && serviceCounts ? ` · 在用 ${serviceCounts[t.id] || 0}` : ''),
            }))}
            onChange={id => {
              const source = list.find(t => t.id === id)
              if (source) void openGrants(source, grantForm.getFieldValue('resource_type'))
            }}
          />
          {grantResError ? <span role="alert" style={{ color: '#cf1322' }}>{grantResError}
            <Button type="link" onClick={() => current && loadGrantResources(current.id, grantForm.getFieldValue('resource_type'))}>重试</Button>
          </span> : !!retiredCount && `已隐藏 ${retiredCount} 个停用服务`}
        </Space>
        {isService && !grantResLoading && !grantResError && !grantResources.length && current && (
          <p role="status">
            「{current.name}」名下没有在用服务。收到的授权不能转授。
            {serviceOwners.length === 1 ? (
              <Button type="link" size="small" onClick={() => openGrants(serviceOwners[0], 'biz_service')}>
                查看「{serviceOwners[0].name}」的 {serviceCounts?.[serviceOwners[0].id]} 个在用服务
              </Button>
            ) : serviceOwners.length > 1
              ? `上方有 ${serviceOwners.length} 个租户拥有在用服务，请选择资源所属租户。`
              : '请在服务管理中核对所属租户和服务状态。'}
          </p>
        )}
        <p style={{ marginBottom: 12, color: '#6b7280', fontSize: 13 }}>
          从「{current?.name || '资源方租户'}」选出资源，授权给目标租户或指定用户只读使用（授权仅控制可见与使用，不授予工单审批权；审批人须为资源所属租户成员）。若用户所属租户已有该资源授权，再授权给该用户会自动跳过。业务服务仅支持授权给租户。下方表格为已创建的授权记录。
        </p>
        <Form
          form={grantForm}
          layout="inline"
          style={{
            marginBottom: 12,
            display: 'flex',
            flexWrap: 'nowrap',
            alignItems: 'center',
            gap: 8,
            overflowX: 'auto',
          }}
          onFinish={saveGrant}
        >
          <Form.Item name="grant_target_mode" initialValue="tenant" style={{ marginInlineEnd: 0 }}>
            <Select
              style={{ width: 120 }}
              options={[
                { value: 'tenant', label: '目标租户' },
                { value: 'user', label: '指定用户', disabled: isService },
              ]}
              onChange={(mode) => {
                grantForm.setFieldsValue({
                  to_tenant_id: undefined,
                  to_user_id: undefined,
                  grant_target_mode: mode,
                })
              }}
            />
          </Form.Item>
          <Form.Item name="resource_type" rules={[{ required: true }]} initialValue="instance" style={{ marginInlineEnd: 0 }}>
            <Select
              style={{ width: 120 }}
              options={GRANT_TYPES}
              onChange={(typ) => {
                grantForm.setFieldsValue({
                  resource_ids: [],
                  ...(typ === 'biz_service' ? { grant_target_mode: 'tenant', to_user_id: undefined, permission: 'read' } : {}),
                })
                setGrantResSearch('')
                if (current) void loadGrantResources(current.id, typ)
              }}
            />
          </Form.Item>
          <Form.Item
            name="resource_ids"
            rules={[{ required: true, type: 'array', min: 1, message: '请选择资源' }]}
            style={{ marginInlineEnd: 0 }}
          >
            <Select
              mode="multiple"
              style={{ width: 260 }}
              showSearch={false}
              maxTagCount="responsive"
              loading={grantResLoading}
              placeholder={grantResLoading ? '加载中…' : grantResError ? '资源加载失败' : grantResources.length ? '选择资源（可多选）' : retiredCount ? '业务服务均已停用' : '当前租户下暂无此类资源'}
              options={matchedGrantResources.map(r => ({
                value: r.id,
                label: isService && grantedServiceIds.has(r.id) ? r.label + ' · 已授权' : r.label,
              }))}
              notFoundContent={grantResLoading ? '加载中…' : grantResError || (grantResSearch.trim() ? '无匹配资源' : '暂无可选资源')}
              menuItemSelectedIcon={null}
              optionRender={(opt) => {
                const value = String(opt.value ?? '')
                return (
                  <div style={{ display: 'flex', alignItems: 'center', gap: 8, width: '100%' }}>
                    <Checkbox style={{ pointerEvents: 'none', flexShrink: 0 }} checked={selectedGrantKeys.has(value)} />
                    <span style={{ flex: 1, minWidth: 0, overflow: 'hidden', textOverflow: 'ellipsis' }}>
                      {(opt.data as { label?: string })?.label ?? opt.label}
                    </span>
                  </div>
                )
              }}
              onDropdownVisibleChange={(open) => {
                if (!open) setGrantResSearch('')
              }}
              dropdownRender={(menu) => (
                <div>
                  <div
                    style={{ padding: '8px 12px 4px' }}
                    onMouseDown={(e) => {
                      e.preventDefault()
                      e.stopPropagation()
                      queueMicrotask(() => grantFilterInputRef.current?.focus({ preventScroll: true }))
                    }}
                  >
                    <Input
                      ref={grantFilterInputRef}
                      allowClear
                      value={grantResSearch}
                      placeholder="输入关键字过滤资源"
                      onChange={(e) => setGrantResSearch(e.target.value)}
                      onMouseDown={(e) => e.stopPropagation()}
                      onClick={(e) => e.stopPropagation()}
                    />
                  </div>
                  <div
                    style={{
                      padding: '4px 8px',
                      display: 'flex',
                      gap: 4,
                      borderBottom: '1px solid #f0f0f0',
                    }}
                    onMouseDown={(e) => e.preventDefault()}
                  >
                    <Button
                      type="link"
                      size="small"
                      disabled={!matchedGrantResources.length}
                      onClick={() => {
                        const keys = matchedGrantResources.map((r) => r.id)
                        const cur = Array.isArray(grantSelectedIds) ? grantSelectedIds : []
                        grantForm.setFieldsValue({ resource_ids: [...new Set([...cur, ...keys])] })
                      }}
                    >
                      全选
                    </Button>
                    <Button type="link" size="small" onClick={() => grantForm.setFieldsValue({ resource_ids: [] })}>
                      清空
                    </Button>
                  </div>
                  {menu}
                </div>
              )}
            />
          </Form.Item>
          {grantTargetMode === 'user' ? (
            <Form.Item name="to_user_id" rules={[{ required: true, message: '请选择目标用户' }]} style={{ marginInlineEnd: 0 }}>
              <Select
                style={{ width: 220 }}
                showSearch
                optionFilterProp="label"
                placeholder="目标用户"
                options={targetUserOptions}
              />
            </Form.Item>
          ) : (
            <Form.Item name="to_tenant_id" rules={[{ required: true, message: '请选择目标租户' }]} style={{ marginInlineEnd: 0 }}>
              <Select
                style={{ width: 200 }}
                showSearch
                optionFilterProp="label"
                placeholder="目标租户"
                options={targetTenantOptions}
              />
            </Form.Item>
          )}
          <Form.Item name="permission" initialValue="read" style={{ marginInlineEnd: 0 }}>
            <Select style={{ width: 90 }} options={[{ value: 'read', label: 'read' }]} />
          </Form.Item>
          <Button type="primary" htmlType="submit">
            授权
          </Button>
          <Button htmlType="button" danger disabled={!grantSelectedKeys.length} onClick={() => void revokeSelectedGrants()}>
            {grantSelectedKeys.length ? `撤销（${grantSelectedKeys.length}）` : '撤销'}
          </Button>
        </Form>
        <div style={{ marginBottom: 8 }}>
          <Input
            allowClear
            value={grantListQ}
            placeholder="搜索类型、资源或授权对象"
            onChange={(e) => {
              setGrantListQ(e.target.value)
              setGrantPage(1)
            }}
          />
        </div>
        <Table
          rowKey="id"
          size="small"
          dataSource={filteredGrants}
          pagination={{
            current: grantPage,
            onChange: (page) => setGrantPage(page),
            showTotal: (n) => `共 ${n} 条`,
          }}
          locale={{
            emptyText: grantListQ.trim()
              ? '没有匹配的授权记录'
              : '暂无授权记录，请选择资源与目标后点击授权',
          }}
          rowSelection={{
            selectedRowKeys: grantSelectedKeys,
            onChange: (keys) => setGrantSelectedKeys(keys),
          }}
          columns={[
            {
              title: '类型',
              dataIndex: 'resource_type',
              width: 120,
              render: (v: string) => GRANT_TYPES.find((t) => t.value === v)?.label || v,
            },
            {
              title: '资源',
              dataIndex: 'resource_id',
              ellipsis: true,
              render: (id: string, row) => grantResourceName(grantLabelMap, row.resource_type, id),
            },
            {
              title: '授权对象',
              key: 'grant_target',
              ellipsis: true,
              render: (_: unknown, row: { to_tenant_id?: string; to_user_id?: string }) => {
                if (row.to_user_id) {
                  return `用户 · ${userLabelById[row.to_user_id] || row.to_user_id}`
                }
                const tid = row.to_tenant_id || ''
                const t = list.find((x) => x.id === tid)
                return `租户 · ${t ? t.name || t.code : tid || '—'}`
              },
            },
            { title: '权限', dataIndex: 'permission', width: 80 },
          ]}
        />
      </Modal>

      <Modal title={`审计 · ${current?.name || ''}`} open={auditOpen} onCancel={() => setAuditOpen(false)} footer={null} width={800} destroyOnClose>
        <Table
          rowKey="id"
          size="small"
          dataSource={audits}
          columns={[
            { title: '时间', dataIndex: 'created_at', width: 200 },
            { title: '动作', dataIndex: 'action' },
            { title: '详情', dataIndex: 'detail', ellipsis: true },
            { title: '操作者', dataIndex: 'actor_user_id', ellipsis: true },
          ]}
        />
      </Modal>
    </div>
  )
}
