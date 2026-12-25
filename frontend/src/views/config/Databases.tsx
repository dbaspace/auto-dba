import LogicalDatabases from './LogicalDatabases'
import React, { useEffect, useMemo, useRef, useState } from 'react'
import { Alert, Button, Checkbox, Dropdown, Input, InputNumber, Modal, Pagination, Popover, Radio, Select, Space, Tabs, Tag, message } from 'antd'
import { SettingOutlined } from '@ant-design/icons'
import type { ColumnsType } from 'antd/es/table'
import ResponsiveTable from '../../components/ResponsiveTable'
import api from '../../api/request'
import Auth from '../../components/Auth'
import { canAssignTenant, Perm, usePermission } from '../../hooks/usePermission'
import DbTypeIcon from '../../components/DbTypeIcon'
import { useAppSelector } from '../../store'
import { splitTypeTabsByDataCount } from '../../utils/typeTabs'
import { filterNamesByMembers } from '../../utils/tenantMembers'
import { ApproverTemplateFields, templateOptionLabel, toTemplateOptions, type ApproverTemplateOption } from './ApproverTemplateBinds'
import { RESOURCE_APPROVER_TEMPLATE_TYPES, TENANT_ONLY_TEMPLATE_TYPES } from '../../utils/approvalFlow'
import './Databases.css'

interface TypeOption {
  value: string
  label: string
}

interface InstanceRow {
  id?: string
  name?: string
  db_type?: string
  idc?: string
  domains?: string[]
  domain_name?: string
  approvers?: string[]
  tenant_id?: string
}

interface RoleRow {
  id?: string
  name?: string
  code?: string
}

interface LiveDb {
  name: string
  system?: boolean
  registered?: boolean
}

interface DatabaseRow {
  id?: string
  tenant_id?: string
  tenant_name?: string
  db_name?: string
  db_names?: string[]
  instance_id?: string
  instance_name?: string
  domains?: string[]
  tags?: string[]
  visibility?: string
  access_users?: string[]
  role_ids?: string[]
  approvers?: string[]
  approver_template_id?: string
  approver_template_by_type?: Record<string, string>
  query_timeout_sec?: number
}

const OTHER = '__other__'

function parseInstanceTypes(raw: string): TypeOption[] {
  try {
    const arr = JSON.parse(String(raw || '').trim() || '[]')
    if (!Array.isArray(arr)) return []
    const seen = new Set<string>()
    const out: TypeOption[] = []
    for (const it of arr) {
      const value = String(it?.value ?? '').trim()
      if (!value || seen.has(value) || value === 'kafka' || value === 'redis') continue
      seen.add(value)
      out.push({ value, label: String(it?.label || value).trim() || value })
    }
    return out
  } catch {
    return []
  }
}

function emptyMeta(): Partial<DatabaseRow> {
  return { visibility: 'global', access_users: [], role_ids: [], tags: [], domains: [], query_timeout_sec: 0 }
}

function normalizeQueryTimeout(v: unknown): number {
  const n = typeof v === 'number' ? v : Number(v)
  if (!Number.isFinite(n) || n <= 0) return 0
  return Math.min(120, Math.floor(n))
}

function defaultApprovers(inst?: InstanceRow): string[] {
  const fromInst = (inst?.approvers || []).map((s) => String(s).trim()).filter(Boolean)
  return fromInst.length ? fromInst : ['admin']
}


/** 从 tags 的 idc= 解析环境；无则回退实例 idc */
function resolveRowEnv(row: DatabaseRow, inst?: InstanceRow): string {
  for (const raw of row.tags || []) {
    const t = String(raw || '').trim()
    const i = t.indexOf('=')
    if (i <= 0) continue
    if (t.slice(0, i).trim().toLowerCase() === 'idc') {
      const v = t.slice(i + 1).trim()
      if (v) return v
    }
  }
  return String(inst?.idc || '').trim()
}

/**
 * 已登记库是明细：每行只展示该库自己的绑定域名。
 * 优先 domains，其次 tags 的 domain=；仅当库本身未绑定时才回退实例主域名（不含实例 domains 全集）。
 */
function resolveRowDomains(row: DatabaseRow, inst?: InstanceRow): string[] {
  const seen = new Set<string>()
  const out: string[] = []
  const add = (raw?: string) => {
    const v = String(raw || '').trim()
    if (!v) return
    const key = v.toLowerCase()
    if (seen.has(key)) return
    seen.add(key)
    out.push(v)
  }
  for (const d of row.domains || []) add(d)
  for (const raw of row.tags || []) {
    const t = String(raw || '').trim()
    const i = t.indexOf('=')
    if (i <= 0) continue
    if (t.slice(0, i).trim().toLowerCase() === 'domain') add(t.slice(i + 1))
  }
  if (!out.length && inst) {
    add(inst.domain_name)
  }
  return out
}

const COLUMN_STORAGE_KEY = 'auto-dba-databases-visible-columns'
const COLUMN_REV_KEY = 'auto-dba-databases-column-rev'
const COLUMN_REV = '3'
const FIXED_COLUMNS = new Set(['db_name', 'actions'])
const COLUMN_OPTIONS: { key: string; label: string; auditOnly?: boolean }[] = [
  { key: 'env', label: '环境' },
  { key: 'domains', label: '绑定域名' },
  { key: 'db_name', label: '库名' },
  { key: 'query_timeout', label: '读查询超时' },
  { key: 'tenant', label: '所属租户', auditOnly: true },
  { key: 'tags', label: '标签' },
  { key: 'visibility', label: '范围' },
  { key: 'access_users', label: '可访问用户' },
  { key: 'role_ids', label: '绑定角色' },
  { key: 'instance', label: '实例' },
  { key: 'approvers', label: '库审批人' },
  { key: 'approver_template', label: '审核人模版' },
  { key: 'actions', label: '操作' },
]
const DEFAULT_COLUMNS = COLUMN_OPTIONS.map((c) => c.key)

function loadVisibleColumns(): string[] {
  try {
    const arr = JSON.parse(localStorage.getItem(COLUMN_STORAGE_KEY) || 'null')
    const rev = localStorage.getItem(COLUMN_REV_KEY)
    if (Array.isArray(arr)) {
      const known = new Set(DEFAULT_COLUMNS)
      const keys = arr.map(String).filter((k) => known.has(k))
      const next = [...new Set([...keys, ...FIXED_COLUMNS])]
      if (rev !== COLUMN_REV && !next.includes('query_timeout')) {
        const at = next.indexOf('db_name')
        next.splice(at >= 0 ? at + 1 : next.length, 0, 'query_timeout')
        localStorage.setItem(COLUMN_STORAGE_KEY, JSON.stringify(next))
      }
      if (rev !== COLUMN_REV && !next.includes('approver_template')) {
        const at = next.indexOf('approvers')
        next.splice(at >= 0 ? at : next.length, 0, 'approver_template')
        localStorage.setItem(COLUMN_STORAGE_KEY, JSON.stringify(next))
      }
      if (rev !== COLUMN_REV) localStorage.setItem(COLUMN_REV_KEY, COLUMN_REV)
      return next
    }
  } catch {
    /* ignore */
  }
  try {
    localStorage.setItem(COLUMN_REV_KEY, COLUMN_REV)
  } catch {
    /* ignore */
  }
  return DEFAULT_COLUMNS
}

type DatabasesBoot = {
  instances: InstanceRow[]
  args: { key?: string; value?: string }[]
  envs: { code?: string; name?: string }[]
  databases: DatabaseRow[]
}

const databasesBootInflight = new Map<string, Promise<DatabasesBoot>>()

function fetchDatabasesBoot() {
  return Promise.all([
    api.get('/instances', { params: { scope: 'platform' } }),
    api.get('/global-args'),
    api.get('/environments').catch(() => ({ data: { data: [] } })),
    api.get('/databases', { params: { scope: 'platform' } }),
  ]).then(([instRes, argRes, envRes, dbRes]) => ({
    instances: (instRes.data.data || []) as InstanceRow[],
    args: (argRes.data.data || []) as { key?: string; value?: string }[],
    envs: (envRes.data.data || []) as { code?: string; name?: string }[],
    databases: (dbRes.data.data || []) as DatabaseRow[],
  }))
}

// StrictMode 会装载两次。进行中的首屏请求复用同一次，避免 /instances 和 /databases 各打两遍。
function loadDatabasesBootOnce(key: string) {
  const pending = databasesBootInflight.get(key)
  if (pending) return pending
  const request = fetchDatabasesBoot().finally(() => databasesBootInflight.delete(key))
  databasesBootInflight.set(key, request)
  return request
}

export default function Databases() {
  const user = useAppSelector((s) => s.auth.user)
  const platformView = canAssignTenant(user)
  const currentTenant = (user as { current_tenant?: { id?: string; name?: string; code?: string } })?.current_tenant
  const currentTenantId = String(currentTenant?.id || '')
  const [typeOptions, setTypeOptions] = useState<TypeOption[]>([])
  const [activeType, setActiveType] = useState('')
  const [instances, setInstances] = useState<InstanceRow[]>([])
  const [rows, setRows] = useState<DatabaseRow[]>([])
  const [initLoading, setInitLoading] = useState(true)
  const [dbNameQ, setDbNameQ] = useState('')
  const [approverQ, setApproverQ] = useState('')
  const [domainFilter, setDomainFilter] = useState('')
  const [envFilter, setEnvFilter] = useState('')
  const [tenantFilter, setTenantFilter] = useState('')
  const [envCatalog, setEnvCatalog] = useState<{ code: string; name: string }[]>([])
  const [visible, setVisible] = useState(false)
  const [form, setForm] = useState<DatabaseRow>({})
  const templateRequest = useRef(0)
  const [templateOptions, setTemplateOptions] = useState<ApproverTemplateOption[]>([])
  const [templateResourceTenantId, setTemplateResourceTenantId] = useState('')
  const [batchTplType, setBatchTplType] = useState('')
  const [batchTplOpen, setBatchTplOpen] = useState(false)
  const [batchTplId, setBatchTplId] = useState('')
  const [batchTplSaving, setBatchTplSaving] = useState(false)
  const [liveDbs, setLiveDbs] = useState<LiveDb[]>([])
  const [dbLoading, setDbLoading] = useState(false)
  const [liveHint, setLiveHint] = useState('')
  const [showSystemDb, setShowSystemDb] = useState(false)
  const [dbSearch, setDbSearch] = useState('')
  const [userOptions, setUserOptions] = useState<string[]>(['admin'])
  const [aclLoading, setAclLoading] = useState(false)
  const aclReq = useRef(0)
  const [roles, setRoles] = useState<RoleRow[]>([])
  const [usedTags, setUsedTags] = useState<string[]>([])
  const [saving, setSaving] = useState(false)
  const [page, setPage] = useState(1)
  const [pageSize, setPageSize] = useState(10)
  const [tenants, setTenants] = useState<{ id: string; name?: string; code?: string }[]>([])
  const [assignRows, setAssignRows] = useState<DatabaseRow[]>([])
  const [assignTid, setAssignTid] = useState('')
  const [assigning, setAssigning] = useState(false)
  const [logicalAccess, setLogicalAccess] = useState(false)
  const [selectedKeys, setSelectedKeys] = useState<React.Key[]>([])
  const { hasUrn } = usePermission()
  const canEdit = hasUrn(Perm.databases.edit)
  const canDelete = hasUrn(Perm.databases.delete)
  const [batchMode, setBatchMode] = useState<'approvers' | 'access' | 'revoke-approvers' | null>(null)
  const [batchRows, setBatchRows] = useState<DatabaseRow[]>([])
  const [batchUsers, setBatchUsers] = useState<string[]>([])
  const [batchOptions, setBatchOptions] = useState<string[]>([])
  const [batchSaving, setBatchSaving] = useState(false)
  const [visibleColumns, setVisibleColumns] = useState<string[]>(loadVisibleColumns)

  function updateVisibleColumns(keys: string[]) {
    const next = [...new Set([...keys, ...FIXED_COLUMNS])]
    setVisibleColumns(next)
    localStorage.setItem(COLUMN_STORAGE_KEY, JSON.stringify(next))
  }

  const knownTypes = useMemo(() => new Set(typeOptions.map((t) => t.value)), [typeOptions])

  /** 解析库所属引擎；父实例不在 /instances（跨租授权边缘）时返回 OTHER，避免 PostgreSQL Tab 滤空 */
  function instanceType(id?: string) {
    const iid = String(id || '').trim()
    if (!iid) return ''
    const inst = instances.find((i) => i.id === iid)
    if (inst?.db_type) return inst.db_type
    if (!inst) return OTHER
    return ''
  }

  function matchType(dbType: string, tab: string) {
    if (tab === OTHER) return dbType === OTHER || (!!dbType && !knownTypes.has(dbType))
    return dbType === tab
  }

  const visibleDbs = useMemo(() => {
    if (showSystemDb) return liveDbs
    return liveDbs.filter((d) => !d.system || d.registered)
  }, [liveDbs, showSystemDb])

  const matchedSelectable = useMemo(() => {
    const q = dbSearch.trim().toLowerCase()
    return visibleDbs.filter((d) => {
      if (d.registered) return false
      if (!q) return true
      return d.name.toLowerCase().includes(q)
    })
  }, [visibleDbs, dbSearch])

  const selectedDbNames = useMemo(() => new Set(form.db_names || []), [form.db_names])
  const matchedSelectedCount = matchedSelectable.filter((d) => selectedDbNames.has(d.name)).length
  const matchedAllChecked = matchedSelectable.length > 0 && matchedSelectedCount === matchedSelectable.length
  const matchedIndeterminate = matchedSelectedCount > 0 && matchedSelectedCount < matchedSelectable.length

  const instanceDomains = useMemo(() => {
    const inst = instances.find((i) => i.id === form.instance_id)
    if (!inst) return [] as string[]
    const list = [...(inst.domains || [])]
    if (inst.domain_name && !list.includes(inst.domain_name)) list.unshift(inst.domain_name)
    return [...new Set(list.filter(Boolean))]
  }, [instances, form.instance_id])

  const tabs = useMemo(() => {
    const list = typeOptions.map((t) => ({ value: t.value, label: t.label }))
    const hasOther =
      instances.some((i) => i.db_type && !knownTypes.has(i.db_type)) ||
      rows.some((r) => {
        const iid = String(r.instance_id || '').trim()
        return iid && !instances.some((i) => i.id === iid)
      })
    if (hasOther) list.push({ value: OTHER, label: '其他' })
    return list
  }, [typeOptions, instances, knownTypes, rows])

  // 顶部过滤栏条件（不含类型 Tab）；类型 Tab 数字与表格共用
  const barFilteredRows = useMemo(() => {
    const q = dbNameQ.trim().toLowerCase()
    const approver = approverQ.trim().toLowerCase()
    const dom = domainFilter.trim().toLowerCase()
    return rows.filter((r) => {
      const inst = instances.find((i) => i.id === r.instance_id)
      if (q && !String(r.db_name || '').toLowerCase().includes(q)) return false
      if (approver) {
        const names = (r.approvers || []).map((n) => String(n || '').trim().toLowerCase()).filter(Boolean)
        if (!names.includes(approver)) return false
      }
      if (envFilter) {
        if (resolveRowEnv(r, inst) !== envFilter) return false
      }
      if (tenantFilter) {
        if (String(r.tenant_id || '').trim() !== tenantFilter) return false
      }
      if (dom) {
        const domains = resolveRowDomains(r, inst)
        if (!domains.some((d) => d.toLowerCase() === dom || d.toLowerCase().includes(dom))) return false
      }
      return true
    })
  }, [rows, dbNameQ, approverQ, domainFilter, envFilter, tenantFilter, instances])

  function typeCount(value: string) {
    return barFilteredRows.filter((r) => matchType(instanceType(r.instance_id), value)).length
  }

  const { visible: visibleTypeTabs, more: moreTypeTabs } = useMemo(
    () => splitTypeTabsByDataCount(tabs, typeCount, activeType),
    // eslint-disable-next-line react-hooks/exhaustive-deps
    [tabs, barFilteredRows, instances, knownTypes, activeType],
  )

  const tabInstances = useMemo(() => {
    if (!activeType) return instances
    return instances.filter((i) => matchType(i.db_type || '', activeType))
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [instances, activeType, knownTypes])

  const formInstances = useMemo(() => {
    if (form.id) {
      const cur = instances.find((i) => i.id === form.instance_id)
      return cur ? [cur] : tabInstances
    }
    return tabInstances
  }, [form.id, form.instance_id, instances, tabInstances])

  const envFilterOptions = useMemo(() => {
    const codes = new Map<string, string>()
    for (const e of envCatalog) {
      if (e.code) codes.set(e.code, e.name || e.code)
    }
    for (const r of rows) {
      const inst = instances.find((i) => i.id === r.instance_id)
      const code = resolveRowEnv(r, inst)
      if (code && !codes.has(code)) codes.set(code, code)
    }
    return [...codes.entries()]
      .sort((a, b) => a[0].localeCompare(b[0], 'zh-CN'))
      .map(([value, label]) => ({ value, label: label !== value ? `${label}（${value}）` : value }))
  }, [envCatalog, rows, instances])

  const domainFilterOptions = useMemo(() => {
    const set = new Set<string>()
    for (const r of rows) {
      const inst = instances.find((i) => i.id === r.instance_id)
      for (const d of resolveRowDomains(r, inst)) set.add(d)
    }
    return [...set]
      .sort((a, b) => a.localeCompare(b, 'zh-CN'))
      .map((value) => ({ value, label: value }))
  }, [rows, instances])

  const tenantFilterOptions = useMemo(() => {
    const map = new Map<string, string>()
    for (const t of tenants) {
      const id = String(t.id || '').trim()
      if (!id) continue
      const base = String(t.name || t.code || id).trim() || id
      map.set(id, id === currentTenantId ? `${base}（当前）` : base)
    }
    for (const r of rows) {
      const id = String(r.tenant_id || '').trim()
      if (!id || map.has(id)) continue
      const base = String(r.tenant_name || id).trim() || id
      map.set(id, id === currentTenantId ? `${base}（当前）` : base)
    }
    return [...map.entries()]
      .sort((a, b) => a[1].localeCompare(b[1], 'zh-CN'))
      .map(([value, label]) => ({ value, label }))
  }, [tenants, rows, currentTenantId])

  const filteredRows = useMemo(() => {
    return barFilteredRows.filter((r) => {
      if (!activeType) return true
      return matchType(instanceType(r.instance_id), activeType)
    })
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [barFilteredRows, activeType, instances, knownTypes])

  const pagedRows = useMemo(() => {
    const start = (page - 1) * pageSize
    return filteredRows.slice(start, start + pageSize)
  }, [filteredRows, page, pageSize])

  useEffect(() => {
    setPage(1)
    setSelectedKeys([])
  }, [currentTenantId, platformView, activeType, dbNameQ, approverQ, domainFilter, envFilter, tenantFilter])

  useEffect(() => {
    void loadTemplates(currentTenantId)
  }, [currentTenantId])

  useEffect(() => {
    const maxPage = Math.max(1, Math.ceil(filteredRows.length / pageSize) || 1)
    if (page > maxPage) setPage(maxPage)
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [filteredRows, pageSize])

  function instanceName(id?: string, fallback?: string) {
    return fallback || instances.find((i) => i.id === id)?.name || id || ''
  }

  function roleNames(ids?: string[]) {
    return (ids || []).map((id) => roles.find((r) => r.id === id)?.name || id).join(',')
  }

  function aclParams(tenantId?: string) {
    const tid = tenantId || currentTenantId
    return { params: tid ? { tenant_id: tid } : {} }
  }

  function applyAclOptions(payload: any) {
    const names = (payload?.users || []).map((u: any) => u.username || u.name).filter(Boolean)
    setUserOptions([...new Set(names as string[])])
    setRoles(payload?.roles || [])
  }

  async function loadAclOptions(tenantId?: string) {
    const { data } = await api.get('/tenant-acl-options', aclParams(tenantId))
    applyAclOptions(data.data || {})
  }

  function applyBoot(boot: DatabasesBoot) {
    setInstances(boot.instances || [])
    setEnvCatalog(
      (boot.envs || [])
        .map((e) => ({ code: String(e.code || '').trim(), name: String(e.name || e.code || '').trim() }))
        .filter((e) => e.code),
    )
    const raw = (boot.args || []).find((a) => a.key === 'ticket_instance_types')?.value || ''
    setTypeOptions(parseInstanceTypes(raw))
    applyRows(boot.databases || [])
  }

  async function loadInitial() {
    applyBoot(await fetchDatabasesBoot())
  }

  async function load(): Promise<DatabaseRow[]> {
    const { data } = await api.get('/databases', { params: { scope: 'platform' } })
    const list: DatabaseRow[] = data.data || []
    applyRows(list)
    return list
  }

  /** 展开逗号粘连的脏审核人名，便于写后复核。 */
  function expandApproverNames(names: string[] | undefined): string[] {
    const out: string[] = []
    const seen = new Set<string>()
    for (const raw of names || []) {
      const parts = String(raw || '')
        .split(/[,，]/)
        .map((s) => s.trim())
        .filter(Boolean)
      for (const n of parts.length ? parts : []) {
        const key = n.toLowerCase()
        if (seen.has(key)) continue
        seen.add(key)
        out.push(n)
      }
    }
    return out
  }

  function rowHasAnyApprover(row: DatabaseRow | undefined, targets: Set<string>): boolean {
    if (!row || !targets.size) return false
    for (const n of expandApproverNames(row.approvers)) {
      if (targets.has(n.toLowerCase())) return true
    }
    return false
  }

  function applyRows(list: DatabaseRow[]) {
    setRows(list)
    setUsedTags((prev) => {
      const tags = new Set(prev)
      for (const row of list) {
        for (const t of row.tags || []) if (t) tags.add(t)
      }
      return [...tags]
    })
  }

  async function loadLiveDbs(id?: string) {
    setLiveDbs([])
    setLiveHint('')
    if (!id) return
    setDbLoading(true)
    try {
      const { data } = await api.get(`/instances/${id}/databases`)
      setLiveDbs(data.data || [])
      setLiveHint(data.live ? '' : data.message || '未能拉取实例库，可手动输入库名')
    } catch (e: any) {
      setLiveHint(e.response?.data?.message || '未能拉取实例库，可手动输入库名')
    } finally {
      setDbLoading(false)
    }
  }

  function onInstanceChange(id?: string) {
    const inst = instances.find((i) => i.id === id)
    setDbSearch('')
    setForm((f) => ({
      ...f,
      instance_id: id,
      db_names: [],
      domains: [],
      approvers: f.id ? f.approvers : defaultApprovers(inst),
    }))
    void loadAclOptions(inst?.tenant_id || currentTenantId)
    loadLiveDbs(id)
  }

  function selectMatchedDbs() {
    const names = matchedSelectable.map((d) => d.name)
    setForm((f) => ({ ...f, db_names: [...new Set([...(f.db_names || []), ...names])] }))
  }

  function deselectMatchedDbs() {
    const remove = new Set(matchedSelectable.map((d) => d.name))
    setForm((f) => ({ ...f, db_names: (f.db_names || []).filter((n) => !remove.has(n)) }))
  }

  async function open(row?: DatabaseRow) {
    setDbSearch('')
    const req = ++aclReq.current
    if (row) {
      const inst = instances.find((i) => i.id === row.instance_id)
      const tid = row.tenant_id || inst?.tenant_id || currentTenantId
      setForm({
        ...emptyMeta(),
        ...row,
        approvers: [...(row.approvers || [])],
        access_users: [...(row.access_users || [])],
        role_ids: [...(row.role_ids || [])],
        tags: [...(row.tags || [])],
        domains: [...(row.domains || [])],
        visibility: row.visibility === 'private' ? 'private' : 'global',
      })
      setLiveDbs([])
      setLiveHint('')
      setVisible(true)
      setAclLoading(true)
      void loadTemplates(tid)
      try {
        const { data } = await api.get('/tenant-acl-options', aclParams(tid))
        if (aclReq.current !== req) return
        applyAclOptions(data.data || {})
        const members = ((data.data || {}).users || []).map((u: any) => u.username || u.name).filter(Boolean)
        const ap = filterNamesByMembers(row.approvers, members)
        const au = filterNamesByMembers(row.access_users, members)
        const dropped = [...new Set([...ap.dropped, ...au.dropped])]
        if (dropped.length) {
          message.warning(`已忽略非本租户成员：${dropped.join('、')}（保存后从名单去掉；设置其它人会追加到现有合法审核人）`)
        }
        setForm((f) => (f.id === row.id ? { ...f, approvers: ap.kept, access_users: au.kept } : f))
      } catch {
        if (aclReq.current !== req) return
        const ap = filterNamesByMembers(row.approvers, [])
        const au = filterNamesByMembers(row.access_users, [])
        const dropped = [...new Set([...ap.dropped, ...au.dropped])]
        if (dropped.length) {
          message.warning(`已忽略非本租户成员：${dropped.join('、')}（保存后从名单去掉；设置其它人会追加到现有合法审核人）`)
        }
        setUserOptions([])
        setRoles([])
        setForm((f) => (f.id === row.id ? { ...f, approvers: ap.kept, access_users: au.kept } : f))
      } finally {
        if (aclReq.current === req) setAclLoading(false)
      }
      return
    }
    setAclLoading(false)
    setForm({
      instance_id: '',
      db_names: [],
      approvers: defaultApprovers(),
      ...emptyMeta(),
    })
    void loadAclOptions(currentTenantId)
    loadLiveDbs()
    setVisible(true)
  }

  function payloadMeta() {
    const { kept: approvers } = filterNamesByMembers(form.approvers, userOptions)
    const visibility = form.visibility === 'private' ? 'private' : 'global'
    const tags = (form.tags || []).map((s) => String(s).trim()).filter(Boolean)
    const domains = (form.domains || []).map((s) => String(s).trim()).filter(Boolean)
    const access_users = visibility === 'private'
      ? (form.access_users || []).map((s) => String(s).trim()).filter(Boolean)
      : []
    const role_ids = visibility === 'private' ? [...(form.role_ids || [])] : []
    return { approvers, visibility, access_users, role_ids, tags, domains, query_timeout_sec: normalizeQueryTimeout(form.query_timeout_sec) }
  }

  async function save() {
    const meta = payloadMeta()
    if (!meta.domains.length) {
      message.warning('请绑定域名')
      return
    }
    if (!meta.approvers.length) {
      message.warning('请至少选择一名审批人')
      return
    }
    if (meta.visibility === 'private' && !meta.access_users.length && !meta.role_ids.length) {
      message.warning('私有库请至少选择可访问用户或绑定角色')
      return
    }
    setSaving(true)
    try {
      if (form.id) {
        await api.put('/databases/' + form.id, { ...form, ...meta })
        await api.put('/databases/' + form.id + '/approver-template', {
          template_id: form.approver_template_id || '',
          by_type: form.approver_template_by_type || {},
          write_by_type: true,
        })
        message.success('已保存')
      } else {
        const dbNames = (form.db_names || []).map((s) => String(s).trim()).filter(Boolean)
        if (!form.instance_id || !dbNames.length) {
          message.warning('请选择实例并至少选择一个库')
          return
        }
        const { data } = await api.post('/databases/batch', {
          instance_id: form.instance_id,
          db_names: dbNames,
          ...meta,
        })
        const created = data.data?.created || []
        const skipped = data.data?.skipped || []
        message.success(
          skipped.length
            ? `已登记 ${created.length} 个库，跳过已存在 ${skipped.length} 个`
            : `已登记 ${created.length} 个库`,
        )
      }
      const savedType = instanceType(form.instance_id)
      setVisible(false)
      await load()
      if (savedType) setActiveType(savedType)
    } finally {
      setSaving(false)
    }
  }

  /** 按勾选 key 从全量 rows 解析；跨页勾选依赖 preserveSelectedRowKeys。仅认 id。 */
  function resolveSelectedRows(keys: React.Key[] = selectedKeys): DatabaseRow[] | null {
    const want = [...new Set(keys.map(String).filter(Boolean))]
    if (!want.length) {
      message.warning('请先勾选库')
      return null
    }
    if (want.length !== keys.filter(Boolean).length) {
      message.warning(`勾选 key 有重复（${keys.filter(Boolean).length}→${want.length}），请取消后重新勾选`)
      return null
    }
    const byID = new Map(rows.filter((r) => r.id).map((r) => [String(r.id), r]))
    const list: DatabaseRow[] = []
    const missing: string[] = []
    for (const id of want) {
      const row = byID.get(id)
      if (row?.id) list.push(row)
      else missing.push(id)
    }
    if (missing.length) {
      message.warning(`有 ${missing.length} 条勾选已不在当前列表，请重新勾选后再操作`)
      return null
    }
    if (list.length !== want.length) {
      message.warning(`勾选 ${want.length} 条，可提交仅 ${list.length} 条，请重新勾选`)
      return null
    }
    return list
  }

  function openAssign(rows?: DatabaseRow[]) {
    const list = (rows || resolveSelectedRows() || []).filter((r) => r.id)
    if (!list.length) {
      if (!rows) return
      message.warning('请先勾选库')
      return
    }
    setAssignTid(currentTenantId)
    setAssignRows(list)
  }

  async function confirmAssign() {
    if (!assignRows.length || !assignTid) {
      message.warning('请选择目标租户')
      return
    }
    const ids = assignRows.map((r) => r.id!).filter(Boolean)
    setAssigning(true)
    try {
      const { data } = await api.post('/databases/assign-tenant', { tenant_id: assignTid, ids })
      const label =
        tenants.find((t) => t.id === assignTid)?.name || tenants.find((t) => t.id === assignTid)?.code || assignTid
      const okCount = Number(data.ok_count || 0)
      const failCount = Number(data.fail_count || 0)
      const failed: { id?: string; db_name?: string; message?: string }[] = data.failed || []
      if (failCount === 0) {
        message.success(`已划拨 ${okCount} 个库到 ${label}`)
      } else {
        Modal.warning({
          title: `划拨完成：成功 ${okCount}，失败 ${failCount}`,
          content: (
            <ul style={{ margin: 0, paddingLeft: 18, maxHeight: 240, overflow: 'auto' }}>
              {failed.map((f) => (
                <li key={f.id || f.db_name}>
                  {f.db_name || f.id}：{f.message || '失败'}
                </li>
              ))}
            </ul>
          ),
        })
      }
      setAssignRows([])
      setSelectedKeys([])
      await loadInitial()
    } finally {
      setAssigning(false)
    }
  }

  async function loadTemplates(tenantId?: string) {
    const request = ++templateRequest.current
    setTemplateOptions([])
    const tid = String(tenantId || currentTenantId || '').trim()
    setTemplateResourceTenantId(tid)
    if (!tid) return
    try {
      const { data } = await api.get('/approver-templates', { params: { tenant_id: tid, include_global: 1 }, silent: true })
      if (request === templateRequest.current) setTemplateOptions(toTemplateOptions(data?.data))
    } catch {
      if (request === templateRequest.current) setTemplateOptions([])
    }
  }

  function rowTenantId(row: DatabaseRow) {
    const inst = instances.find((i) => i.id === row.instance_id)
    const rowTid = String(row.tenant_id || '').trim()
    const instTid = String(inst?.tenant_id || '').trim()
    // 与后端 EffectiveDatabaseTenantID 对齐：行上为默认租户且实例非默认时，用实例租户
    if (rowTid && rowTid !== 'tenant-default') return rowTid
    if (instTid && instTid !== 'tenant-default') return instTid
    return rowTid || instTid || String(currentTenantId || '')
  }

  function sameList(lists: string[][]) {
    if (!lists.length) return [] as string[]
    const key = (l: string[]) => [...l].sort().join('\u0000')
    const first = key(lists[0])
    return lists.every((l) => key(l) === first) ? [...lists[0]] : []
  }

  async function openBatchTemplate() {
    const list = resolveSelectedRows()
    if (!list?.length) return
    const tids = new Set(list.map(rowTenantId))
    if (tids.size !== 1) {
      message.warning('请选择同一租户下的库')
      return
    }
    await loadTemplates([...tids][0])
    setBatchTplId('')
    setBatchTplType('')
    setBatchTplOpen(true)
  }

  async function saveBatchTemplate() {
    const list = resolveSelectedRows()
    if (!list?.length) return
    setBatchTplSaving(true)
    try {
      await api.post('/databases/batch-approver-template', {
        ids: list.map((row) => row.id),
        template_id: batchTplId,
        issue_type: batchTplId ? '' : batchTplType,
      })
      message.success(batchTplId ? '已设置审核人模版' : '已解除该类型的审核人模版')
      setBatchTplOpen(false)
      await load()
    } finally {
      setBatchTplSaving(false)
    }
  }

  async function openBatch(mode: 'approvers' | 'access' | 'revoke-approvers') {
    const list = resolveSelectedRows()
    if (!list?.length) return
    const ids = list.map((r) => String(r.id))
    if (ids.length !== selectedKeys.length || new Set(ids).size !== ids.length) {
      message.warning(`勾选 ${selectedKeys.length}，可提交唯一 id ${new Set(ids).size}，请重新勾选`)
      return
    }
    const tids = new Set(list.map(rowTenantId))
    if (tids.size > 1) {
      message.warning('请选择同一租户下的库')
      return
    }
    if (mode === 'access') {
      const globals = list.filter((r) => r.visibility !== 'private')
      if (globals.length) {
        message.warning(`仅可对私有库批量设置可访问用户，所选含全局库：${globals.map((r) => r.db_name).join('、')}`)
        return
      }
    }
    if (mode === 'revoke-approvers') {
      const union: string[] = []
      const seen = new Set<string>()
      for (const r of list) {
        for (const raw of r.approvers || []) {
          const n = String(raw || '').trim()
          if (!n) continue
          const key = n.toLowerCase()
          if (seen.has(key)) continue
          seen.add(key)
          union.push(n)
        }
      }
      if (!union.length) {
        message.info('所选库均无库级审核人可撤销')
        return
      }
      setBatchOptions(union)
      setBatchUsers([])
      setBatchRows(list)
      setBatchMode(mode)
      return
    }
    const tid = [...tids][0]
    let names: string[] = []
    try {
      const { data } = await api.get('/tenant-acl-options', { params: tid ? { tenant_id: tid } : {} })
      names = ((data.data || {}).users || []).map((u: any) => u.username || u.name).filter(Boolean)
      setBatchOptions([...new Set(names as string[])])
    } catch {
      return
    }
    if (mode === 'approvers') {
      const orphan = new Set<string>()
      for (const r of list) {
        for (const n of filterNamesByMembers(r.approvers, names).dropped) orphan.add(n)
      }
      if (orphan.size) {
        message.warning(`已忽略非本租户成员：${[...orphan].join('、')}（批量追加不会提交这些人）`)
      }
      // 追加语义：选择器表示要追加的人，不预填现有名单
      setBatchUsers([])
    } else {
      const same = sameList(list.map((r) => r.access_users || []))
      setBatchUsers(filterNamesByMembers(same, names).kept)
    }
    setBatchRows(list)
    setBatchMode(mode)
  }

  function closeBatch() {
    if (batchSaving) return
    setBatchMode(null)
    setBatchRows([])
    setBatchUsers([])
  }

  async function confirmBatch() {
    if (batchSaving) return
    if (!batchMode || !batchRows.length) return
    const mode = batchMode
    const revoke = mode === 'revoke-approvers'
    let users: string[]
    if (revoke) {
      const seen = new Set<string>()
      users = []
      for (const raw of batchUsers) {
        const n = String(raw || '').trim()
        if (!n) continue
        const key = n.toLowerCase()
        if (seen.has(key)) continue
        seen.add(key)
        users.push(n)
      }
      if (!users.length) {
        message.warning('请选择要撤销的审核人')
        return
      }
    } else {
      const filtered = filterNamesByMembers(batchUsers, batchOptions)
      users = filtered.kept
      if (filtered.dropped.length) {
        message.warning(`已忽略非本租户成员：${filtered.dropped.join('、')}`)
      }
      if (mode === 'access' && !users.length) {
        const noRole = batchRows.filter((r) => !(r.role_ids || []).length)
        if (noRole.length) {
          message.warning(`私有库须至少保留一个可访问用户或角色：${noRole.map((r) => r.db_name).join('、')}`)
          return
        }
      }
    }
    const ids = [...new Set(batchRows.map((r) => String(r.id || '')).filter(Boolean))]
    if (ids.length !== batchRows.length) {
      message.warning(`勾选 ${batchRows.length}，将提交唯一 id ${ids.length}，数量不一致已中止`)
      return
    }
    const url =
      mode === 'approvers'
        ? '/databases/batch-approvers'
        : mode === 'revoke-approvers'
          ? '/databases/batch-remove-approvers'
          : '/databases/batch-access-users'
    const label = mode === 'access' ? '可访问用户' : '审核人'
    const verb = mode === 'approvers' ? '追加' : mode === 'revoke-approvers' ? '撤销' : '设置'
    const appendLower = mode === 'approvers' ? new Set(users.map((u) => u.toLowerCase())) : new Set<string>()
    const revokeLower = revoke ? new Set(users.map((u) => u.toLowerCase())) : new Set<string>()
    const batchTimeout = 120000

    type BatchACLPayload = {
      ok_count?: number
      fail_count?: number
      skip_count?: number
      requested?: number
      failed?: { id?: string; db_name?: string; message?: string }[]
      skipped?: { id?: string; db_name?: string; message?: string }[]
      dropped?: string[]
      updated?: { id?: string; db_name?: string; approvers?: string[] }[]
    }

    async function postBatch(postIDs: string[]): Promise<{ data: BatchACLPayload | null; timedOut: boolean }> {
      const body =
        mode === 'access' ? { ids: postIDs, access_users: users } : { ids: postIDs, approvers: users }
      try {
        // silent：超时走复核文案，避免全局 interceptor 再弹一层 error
        const { data } = await api.post(url, body, { timeout: batchTimeout, silent: true })
        return { data: data as BatchACLPayload, timedOut: false }
      } catch (err: any) {
        const timedOut =
          err?.code === 'ECONNABORTED' || /timeout/i.test(String(err?.message || ''))
        if (timedOut) {
          message.warning(`${verb}${label}请求超时，可能部分已写入，正在复核…`)
          return { data: null, timedOut: true }
        }
        const msg = err?.response?.data?.message || err?.message || '请求失败'
        message.error(msg)
        throw err
      }
    }

    function applyUpdated(updated: { id?: string; db_name?: string; approvers?: string[] }[]) {
      if (!(mode === 'approvers' || revoke) || !updated.length) return
      const byID = new Map(updated.filter((u) => u.id).map((u) => [String(u.id), u.approvers || []]))
      setRows((prev) =>
        prev.map((r) => {
          if (!r.id || !byID.has(r.id)) return r
          return { ...r, approvers: byID.get(r.id) || [] }
        }),
      )
    }

    setBatchSaving(true)
    try {
      const first = await postBatch(ids)
      let data = first.data
      if (data?.updated) applyUpdated(data.updated)

      let okCount = Number(data?.ok_count || 0)
      let failCount = Number(data?.fail_count || 0)
      let skipCount = Number(data?.skip_count || 0)
      let requested = Number(data?.requested || ids.length)
      let failed: { id?: string; db_name?: string; message?: string }[] = data?.failed || []
      let skippedRows: { id?: string; db_name?: string; message?: string }[] = data?.skipped || []
      const dropped: string[] = Array.isArray(data?.dropped) ? data!.dropped!.map(String) : []
      let updated: { id?: string; db_name?: string; approvers?: string[] }[] = Array.isArray(data?.updated)
        ? data!.updated!
        : []

      const selected = ids.length
      const failIDs = new Set(failed.map((f) => String(f.id || '')).filter(Boolean))
      const skipIDs = new Set(skippedRows.map((f) => String(f.id || '')).filter(Boolean))
      const keepKeys = new Set<string>([...failIDs, ...skipIDs])

      const latest = await load()
      const byLatest = new Map(latest.filter((r) => r.id).map((r) => [String(r.id), r]))

      if (revoke && revokeLower.size) {
        let leftoverIDs = ids.filter((id) => rowHasAnyApprover(byLatest.get(id), revokeLower))
        if (leftoverIDs.length) {
          message.info(`写后复核：${leftoverIDs.length} 个库仍含待撤销审核人，正在自动重试…`)
          const retry = await postBatch(leftoverIDs)
          if (retry.data) {
            data = retry.data
            if (retry.data.updated) applyUpdated(retry.data.updated)
            okCount += Number(retry.data.ok_count || 0)
            failCount = Number(retry.data.fail_count || 0)
            skipCount = Number(retry.data.skip_count || 0)
            requested = selected
            failed = [...failed, ...(retry.data.failed || [])]
            skippedRows = retry.data.skipped || []
            updated = [...updated, ...(retry.data.updated || [])]
            for (const f of retry.data.failed || []) {
              const id = String(f.id || '')
              if (id) keepKeys.add(id)
            }
          }
          const afterRetry = await load()
          const byAfter = new Map(afterRetry.filter((r) => r.id).map((r) => [String(r.id), r]))
          leftoverIDs = ids.filter((id) => rowHasAnyApprover(byAfter.get(id), revokeLower))
          if (leftoverIDs.length) {
            for (const id of leftoverIDs) keepKeys.add(id)
            Modal.warning({
              title: `写后复核：仍有 ${leftoverIDs.length} 个库未撤干净`,
              content: (
                <ul style={{ margin: 0, paddingLeft: 18, maxHeight: 240, overflow: 'auto' }}>
                  {leftoverIDs.map((id) => {
                    const row = byAfter.get(id)
                    return (
                      <li key={id}>
                        {row?.db_name || id}：{(row?.approvers || []).join(',') || '—'}
                      </li>
                    )
                  })}
                </ul>
              ),
            })
          } else {
            message.success(
              first.timedOut
                ? `复核通过：${selected} 个库已${verb}${label}`
                : `已为 ${selected} 个库${verb}${label}`,
            )
          }
        } else if (!first.timedOut && failCount === 0 && skipCount === 0 && okCount === selected) {
          message.success(
            `已为 ${okCount} 个库${verb}${label}` +
              (dropped.length ? `（已忽略非成员：${dropped.join('、')}）` : ''),
          )
        } else if (!first.timedOut) {
          Modal.warning({
            title: `${verb}${label}完成：勾选 ${selected}，请求 ${requested}，成功 ${okCount}，失败 ${failCount}，跳过 ${skipCount}`,
            content: (
              <div>
                {dropped.length ? <p style={{ marginBottom: 8 }}>已忽略非本租户成员：{dropped.join('、')}</p> : null}
                <ul style={{ margin: 0, paddingLeft: 18, maxHeight: 240, overflow: 'auto' }}>
                  {failed.map((f) => (
                    <li key={`f-${f.id || f.db_name}`}>
                      {f.db_name || f.id}：{f.message || '失败'}
                    </li>
                  ))}
                  {skippedRows.map((f) => (
                    <li key={`s-${f.id || f.db_name}`}>
                      {f.db_name || f.id}：{f.message || '跳过'}
                    </li>
                  ))}
                </ul>
              </div>
            ),
          })
        } else {
          message.success(`复核通过：${selected} 个库已${verb}${label}`)
        }
        const cleared = updated.filter((u) => Array.isArray(u.approvers) && u.approvers.length === 0).length
        if (cleared > 0) {
          message.info(`${cleared} 个库审核人已清空`)
        }
      } else if (!first.timedOut) {
        if (failCount === 0 && skipCount === 0 && okCount === selected) {
          message.success(
            `已为 ${okCount} 个库${verb}${label}` +
              (dropped.length ? `（已忽略非成员：${dropped.join('、')}）` : ''),
          )
        } else {
          Modal.warning({
            title: `${verb}${label}完成：勾选 ${selected}，请求 ${requested}，成功 ${okCount}，失败 ${failCount}，跳过 ${skipCount}`,
            content: (
              <div>
                {dropped.length ? <p style={{ marginBottom: 8 }}>已忽略非本租户成员：{dropped.join('、')}</p> : null}
                <ul style={{ margin: 0, paddingLeft: 18, maxHeight: 240, overflow: 'auto' }}>
                  {failed.map((f) => (
                    <li key={`f-${f.id || f.db_name}`}>
                      {f.db_name || f.id}：{f.message || '失败'}
                    </li>
                  ))}
                  {skippedRows.map((f) => (
                    <li key={`s-${f.id || f.db_name}`}>
                      {f.db_name || f.id}：{f.message || '跳过'}
                    </li>
                  ))}
                </ul>
              </div>
            ),
          })
        }
        if (mode === 'approvers' && appendLower.size) {
          const missLabels: string[] = []
          for (const id of ids) {
            if (failIDs.has(id)) continue
            const row = byLatest.get(id)
            const have = new Set(expandApproverNames(row?.approvers).map((a) => a.toLowerCase()))
            let ok = true
            for (const name of appendLower) {
              if (!have.has(name)) {
                ok = false
                break
              }
            }
            if (!ok) {
              missLabels.push(row?.db_name || id)
              keepKeys.add(id)
            }
          }
          if (missLabels.length) {
            Modal.warning({
              title: `写后复核：${missLabels.length} 个库未包含本次追加的审核人`,
              content: (
                <ul style={{ margin: 0, paddingLeft: 18, maxHeight: 240, overflow: 'auto' }}>
                  {missLabels.map((m) => (
                    <li key={m}>{m}</li>
                  ))}
                </ul>
              ),
            })
          }
        }
      }

      setSelectedKeys(keepKeys.size ? [...keepKeys] : [])
      setBatchMode(null)
      setBatchRows([])
      setBatchUsers([])
    } finally {
      setBatchSaving(false)
    }
  }

  function remove(row: DatabaseRow) {
    Modal.confirm({
      title: '提示',
      content: '删除该登记库？',
      okButtonProps: { danger: true },
      onOk: async () => {
        await api.delete('/databases/' + row.id)
        await load()
      },
    })
  }

  function removeSelected() {
    const next = resolveSelectedRows()
    if (!next?.length) return
    Modal.confirm({
      title: `删除 ${next.length} 个登记库`,
      okText: '删除',
      okButtonProps: { danger: true },
      content: (
        <div>
          <p style={{ marginBottom: 8 }}>只删除已登记库，不删除实例。</p>
          <ul style={{ margin: 0, paddingLeft: 18, maxHeight: 160, overflow: 'auto' }}>
            {next.map((r) => (
              <li key={r.id}>{r.db_name || r.id}</li>
            ))}
          </ul>
        </div>
      ),
      onOk: async () => {
        const { data } = await api.post('/databases/batch-delete', { ids: next.map((r) => r.id) })
        const okCount = Number(data.ok_count || 0)
        const failCount = Number(data.fail_count || 0)
        const failed: { id?: string; db_name?: string; message?: string }[] = data.failed || []
        if (failCount === 0) {
          message.success(`已删除 ${okCount} 个库`)
        } else {
          Modal.warning({
            title: `删除完成：成功 ${okCount}，失败 ${failCount}`,
            content: (
              <ul style={{ margin: 0, paddingLeft: 18, maxHeight: 240, overflow: 'auto' }}>
                {failed.map((f) => (
                  <li key={f.id || f.db_name}>
                    {f.db_name || f.id}：{f.message || '失败'}
                  </li>
                ))}
              </ul>
            ),
          })
        }
        setSelectedKeys([])
        await load()
      },
    })
  }

  useEffect(() => {
    let live = true
    loadDatabasesBootOnce(JSON.stringify([user.id, currentTenantId, user.impersonating]))
      .then((boot) => {
        if (live) applyBoot(boot)
      })
      .finally(() => {
        if (live) setInitLoading(false)
      })
    if (platformView) {
      api
        .get('/tenants')
        .then(({ data }) => setTenants((data.data || []).filter((t: { status?: string }) => t.status !== 'disabled')))
        .catch(() => setTenants([]))
    }
    return () => {
      live = false
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [])

  useEffect(() => {
    if (initLoading) return
    setActiveType((cur) => {
      if (tabs.some((t) => t.value === cur)) return cur
      return visibleTypeTabs[0]?.value || tabs[0]?.value || ''
    })
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [initLoading, tabs, visibleTypeTabs])

  const visibility = form.visibility === 'private' ? 'private' : 'global'

  return (
    <div className="ops-page">
      <div className="ops-filters db-filters">
        <LogicalDatabases selected={selectedKeys.map(String)} onAccess={setLogicalAccess}
          tenantForSelection={() => resolveSelectedRows()?.map(rowTenantId)} />
        <div className="filter-item filter-item-fixed">
          <span className="label">环境：</span>
          <Select
            allowClear
            showSearch
            optionFilterProp="label"
            placeholder="全部环境"
            style={{ width: 160 }}
            popupMatchSelectWidth={false}
            dropdownStyle={{ minWidth: 160, maxWidth: 220 }}
            value={envFilter || undefined}
            onChange={(v) => setEnvFilter(v || '')}
            options={envFilterOptions}
          />
        </div>
        <div className="filter-item filter-item-fixed">
          <span className="label">租户：</span>
          <Select
            allowClear
            showSearch
            optionFilterProp="label"
            placeholder="全部租户"
            style={{ width: 180 }}
            popupMatchSelectWidth={false}
            dropdownStyle={{ minWidth: 180, maxWidth: 280 }}
            value={tenantFilter || undefined}
            onChange={(v) => setTenantFilter(v || '')}
            options={tenantFilterOptions}
          />
        </div>
        <div className="filter-item filter-item-fixed">
          <span className="label">域名：</span>
          <Select
            allowClear
            showSearch
            optionFilterProp="label"
            placeholder="全部域名"
            style={{ width: 240 }}
            popupMatchSelectWidth={false}
            dropdownStyle={{ minWidth: 240, maxWidth: 360 }}
            value={domainFilter || undefined}
            onChange={(v) => setDomainFilter(v || '')}
            options={domainFilterOptions}
          />
        </div>
        <div className="filter-item filter-item-fixed">
          <span className="label">审核人：</span>
          <Input
            value={approverQ}
            placeholder="请输入审核人名"
            allowClear
            style={{ width: 180 }}
            onChange={(e) => setApproverQ(e.target.value)}
          />
        </div>
        <div className="filter-item filter-item-fixed">
          <span className="label">库名：</span>
          <Input
            value={dbNameQ}
            placeholder="请输入库名"
            allowClear
            style={{ width: 180 }}
            onChange={(e) => setDbNameQ(e.target.value)}
            onPressEnter={load}
          />
        </div>
        <div className="toolbar" style={{ margin: 0, flexShrink: 0 }}>
          <Button type="primary" onClick={load}>
            查询
          </Button>
          <Button type="primary" onClick={() => open()}>
            登记库
          </Button>
          {platformView ? (
            <Auth urn={Perm.tenants.impersonate}>
              <Button disabled={!selectedKeys.length} onClick={() => openAssign()}>
                批量指定租户{selectedKeys.length ? `（${selectedKeys.length}）` : ''}
              </Button>
            </Auth>
          ) : null}
          {canDelete ? (
            <Button danger disabled={!selectedKeys.length} onClick={removeSelected}>
              批量删除{selectedKeys.length ? `（${selectedKeys.length}）` : ''}
            </Button>
          ) : null}
          {canEdit ? (
            <>
              <Button disabled={!selectedKeys.length} onClick={() => openBatch('approvers')}>
                批量设置审核人{selectedKeys.length ? `（${selectedKeys.length}）` : ''}
              </Button>
              <Button disabled={!selectedKeys.length} onClick={() => void openBatchTemplate()}>
                批量设置审核人模版{selectedKeys.length ? `（${selectedKeys.length}）` : ''}
              </Button>
              <Button disabled={!selectedKeys.length} onClick={() => openBatch('revoke-approvers')}>
                批量撤销审核人{selectedKeys.length ? `（${selectedKeys.length}）` : ''}
              </Button>
              <Button disabled={!selectedKeys.length} onClick={() => openBatch('access')}>
                批量设置可访问用户{selectedKeys.length ? `（${selectedKeys.length}）` : ''}
              </Button>
            </>
          ) : null}
          <Popover
            trigger="click"
            placement="bottomRight"
            content={
              <div className="db-col-setting">
                {COLUMN_OPTIONS.filter((c) => !c.auditOnly || platformView).map((c) => (
                  <Checkbox
                    key={c.key}
                    checked={visibleColumns.includes(c.key)}
                    disabled={FIXED_COLUMNS.has(c.key)}
                    onChange={(e) =>
                      updateVisibleColumns(
                        e.target.checked
                          ? [...visibleColumns, c.key]
                          : visibleColumns.filter((k) => k !== c.key),
                      )
                    }
                  >
                    {c.label}
                  </Checkbox>
                ))}
                <div className="db-col-setting-footer">
                  <Button size="small" type="link" onClick={() => updateVisibleColumns(DEFAULT_COLUMNS)}>
                    恢复默认
                  </Button>
                </div>
              </div>
            }
          >
            <Button
              className="db-col-setting-btn"
              icon={<SettingOutlined />}
              title="自定义列表字段"
              aria-label="自定义列表字段"
            />
          </Popover>
        </div>
      </div>
      {platformView ? (
        <Alert
          type="info"
          showIcon
          style={{ marginBottom: 12 }}
          message={`可指定库的归属租户（单一归属）。实例地址可留在原租户；跨租户共用请到「租户管理 → 授权」（只读），不要多租户共编同一行。本页「可访问用户」仅限本租私有可见，不是跨租授权。`}
        />
      ) : (
        <Alert
          type="info"
          showIcon
          style={{ marginBottom: 12 }}
          message="跨租只读请到「租户管理 → 授权」；本页「可访问用户 / 可见范围」只作用于本租 ACL，「指定租户」是划拨归属。"
        />
      )}
      {initLoading ? null : (
      <Tabs
        className="inst-tabs inst-tabs-fixed6"
        activeKey={activeType}
        onChange={(k) => {
          setActiveType(k)
          setPage(1)
          setSelectedKeys([])
        }}
        tabBarExtraContent={
          moreTypeTabs.length ? (
            <Dropdown
              trigger={['click']}
              menu={{
                selectedKeys: moreTypeTabs.some((t) => t.value === activeType) ? [activeType] : [],
                items: moreTypeTabs.map((t) => ({
                  key: t.value,
                  label: (
                    <span className="tab-label">
                      <DbTypeIcon type={t.value} size={16} />
                      <span>
                        {t.label} ({t.count})
                      </span>
                    </span>
                  ),
                })),
                onClick: ({ key }) => {
                  setActiveType(String(key))
                  setPage(1)
                  setSelectedKeys([])
                },
              }}
            >
              <Button type="text" className="inst-tabs-more-btn" aria-label="更多类型">
                …
              </Button>
            </Dropdown>
          ) : null
        }
        items={visibleTypeTabs.map((t) => ({
          key: t.value,
          label: (
            <span className="tab-label">
              <DbTypeIcon type={t.value} size={16} />
              <span>
                {t.label} ({t.count})
              </span>
            </span>
          ),
        }))}
      />
      )}
      <div className="ops-table">
        <ResponsiveTable
          rowKey={(r) => r.id || ''}
          dataSource={pagedRows}
          loading={initLoading}
          bordered
          pagination={false}
          scroll={{ y: 'calc(100% - 47px)' }}
          style={{ height: '100%' }}
          rowSelection={
            platformView || canEdit || canDelete || logicalAccess
              ? {
                  selectedRowKeys: selectedKeys,
                  preserveSelectedRowKeys: true,
                  onChange: (keys) => setSelectedKeys(keys),
                  getCheckboxProps: (row: DatabaseRow) => ({ disabled: !row.id }),
                }
              : undefined
          }
          columns={([
            {
              key: 'env',
              title: '环境',
              width: 110,
              ellipsis: true,
              render: (_, row) => {
                const inst = instances.find((i) => i.id === row.instance_id)
                return resolveRowEnv(row, inst) || '—'
              },
            },
            {
              key: 'domains',
              title: '绑定域名',
              width: 200,
              ellipsis: true,
              render: (_, row) => {
                const inst = instances.find((i) => i.id === row.instance_id)
                const list = resolveRowDomains(row, inst)
                return list.length ? list.join(', ') : '—'
              },
            },
            { key: 'db_name', title: '库名', dataIndex: 'db_name', width: 140, ellipsis: true },
            {
              key: 'query_timeout',
              title: '读查询超时',
              width: 120,
              render: (_, row) => {
                const sec = normalizeQueryTimeout(row.query_timeout_sec)
                return sec > 0 ? `${sec} 秒` : '默认 5 秒'
              },
            },
            ...(platformView
              ? [
                  {
                    key: 'tenant',
                    title: '所属租户',
                    width: 120,
                    render: (_: unknown, row: DatabaseRow) => {
                      const same = row.tenant_id && currentTenantId && row.tenant_id === currentTenantId
                      const label = row.tenant_name || row.tenant_id || '—'
                      return same ? <Tag color="green">{label}</Tag> : <Tag color="orange">{label}</Tag>
                    },
                  },
                ]
              : []),
            {
              key: 'tags',
              title: '标签',
              width: 140,
              ellipsis: true,
              render: (_, row) => (row.tags || []).join(', ') || '—',
            },
            {
              key: 'visibility',
              title: '范围',
              width: 80,
              render: (_, row) => (row.visibility === 'private' ? '私有' : '全局'),
            },
            {
              key: 'access_users',
              title: '可访问用户',
              width: 140,
              ellipsis: true,
              render: (_, row) =>
                row.visibility === 'private' ? (row.access_users || []).join(',') || '—' : '全部',
            },
            {
              key: 'role_ids',
              title: '绑定角色',
              width: 140,
              ellipsis: true,
              render: (_, row) => (row.visibility === 'private' ? roleNames(row.role_ids) || '—' : '—'),
            },
            {
              key: 'instance',
              title: '实例',
              width: 120,
              ellipsis: true,
              render: (_, row) => instanceName(row.instance_id, row.instance_name),
            },
            {
              key: 'approver_template',
              title: '审核人模版',
              width: 140,
              ellipsis: true,
              render: (_, row) => {
                const ids = [row.approver_template_id, ...Object.values(row.approver_template_by_type || {})].filter(Boolean) as string[]
                const names = [...new Set(ids)].map((id) => {
                  const item = templateOptions.find((option) => option.id === id)
                  return item ? (item.scope === 'global' ? '[全局] ' : '') + item.name : '已绑定'
                })
                return names.length ? names.join('、') : '—'
              },
            },
            {
              key: 'approvers',
              title: '库审批人',
              width: 120,
              ellipsis: true,
              render: (_, row) => (row.approvers || []).join(','),
            },
            {
              key: 'actions',
              title: '操作',
              width: platformView ? 280 : 160,
              fixed: 'right',
              render: (_, row) => (
                <Space size={0}>
                  {platformView ? (
                    <Auth urn={Perm.tenants.impersonate}>
                      <Button type="link" onClick={() => openAssign([row])}>
                        指定租户
                      </Button>
                    </Auth>
                  ) : null}
                  <Button type="link" onClick={() => open(row)}>
                    编辑
                  </Button>
                  <Button type="link" danger onClick={() => remove(row)}>
                    删除
                  </Button>
                </Space>
              ),
            },
          ] as ColumnsType<DatabaseRow>).filter((c) => visibleColumns.includes(String(c.key)))}
        />
      </div>
      <div className="pager">
        <span className="pager-total">共 {filteredRows.length} 条</span>
        <Pagination
          current={page}
          pageSize={pageSize}
          total={filteredRows.length}
          showSizeChanger
          pageSizeOptions={['10', '20', '50', '100']}
          onChange={(p, ps) => {
            setPage(p)
            if (ps && ps !== pageSize) setPageSize(ps)
          }}
        />
      </div>

      <Modal
        open={assignRows.length > 0}
        title={assignRows.length > 1 ? `批量指定库归属租户（${assignRows.length}）` : '指定库归属租户'}
        okText="划拨"
        confirmLoading={assigning}
        onCancel={() => !assigning && setAssignRows([])}
        onOk={confirmAssign}
      >
        <p style={{ marginBottom: 12 }}>
          {assignRows.length === 1 ? (
            <>
              将库「{assignRows[0].db_name}」（实例{' '}
              {instanceName(assignRows[0].instance_id, assignRows[0].instance_name)}
              ）划到指定租户。实例地址不迁；该库账号随库走。其它租户要用请走授权（只读）。
            </>
          ) : (
            <>
              将以下 {assignRows.length} 个库划到同一目标租户。实例地址不迁；各库账号随库走。其它租户要用请走授权（只读）。
              <ul style={{ margin: '8px 0 0', paddingLeft: 18, maxHeight: 160, overflow: 'auto' }}>
                {assignRows.map((r) => (
                  <li key={r.id}>
                    {r.db_name}（{instanceName(r.instance_id, r.instance_name)}）
                  </li>
                ))}
              </ul>
            </>
          )}
        </p>
        <Select
          style={{ width: '100%' }}
          showSearch
          optionFilterProp="label"
          value={assignTid || undefined}
          onChange={(v) => setAssignTid(v)}
          options={tenants.map((t) => ({
            value: t.id,
            label: `${t.name || t.code || t.id}${t.id === currentTenantId ? '（当前工作租户）' : ''}`,
          }))}
        />
      </Modal>
      <Modal
        open={!!batchMode}
        title={`${
          batchMode === 'approvers'
            ? '批量设置审核人'
            : batchMode === 'revoke-approvers'
              ? '批量撤销审核人'
              : '批量设置可访问用户'
        }（勾选 ${selectedKeys.length} / 将提交 ${batchRows.length}）`}
        okText="保存"
        confirmLoading={batchSaving}
        onCancel={closeBatch}
        onOk={confirmBatch}
        destroyOnClose
      >
        <p style={{ marginBottom: 8 }}>
          {batchMode === 'approvers' ? (
            <>
              将所选审核人<strong>追加</strong>到各库现有名单（并集）；已不在本租户的会自动去掉；不会删除仍有效的审核人。
              留空表示不追加新人（仍会清理各库上的非本租户成员）。候选人仅限该租户成员。
            </>
          ) : batchMode === 'revoke-approvers' ? (
            <>
              从各库名单中<strong>移除</strong>所选用户；某库没有该人则跳过该库；可全部撤空（工单将回退实例审批人）。
              选项为勾选库审核人并集，含非本租户成员（划拨残留）以便清干净。
            </>
          ) : (
            <>
              以下库的可访问用户将被<strong>覆盖</strong>为所选名单，候选人仅限该租户成员。库的可见范围与绑定角色不变。
            </>
          )}
        </p>
        <ul style={{ margin: '0 0 12px', paddingLeft: 18, maxHeight: 160, overflow: 'auto' }}>
          {batchRows.map((r) => (
            <li key={r.id}>
              {r.db_name}（{instanceName(r.instance_id, r.instance_name)}）
              {r.id ? (
                <span style={{ color: '#888', marginLeft: 6 }}>{String(r.id).slice(0, 8)}</span>
              ) : null}
            </li>
          ))}
        </ul>
        <Select
          mode="multiple"
          style={{ width: '100%' }}
          placeholder={
            batchMode === 'approvers'
              ? '选择要追加的审核人'
              : batchMode === 'revoke-approvers'
                ? '选择要撤销的审核人'
                : '选择可访问用户'
          }
          value={batchUsers}
          onChange={(v) => setBatchUsers(v)}
          options={batchOptions.map((u) => ({ value: u, label: u }))}
          showSearch
          optionFilterProp="label"
        />
      </Modal>
      <Modal
        open={visible}
        title="登记库"
        width={640}
        destroyOnClose
        centered
        onCancel={() => setVisible(false)}
        footer={[
          <Button key="cancel" onClick={() => setVisible(false)}>
            取消
          </Button>,
          <Button key="ok" type="primary" loading={saving} onClick={save}>
            保存
          </Button>,
        ]}
      >
        <div className="db-form">
          <div className="fi">
            <label>实例</label>
            <Select
              value={form.instance_id || undefined}
              showSearch
              disabled={!!form.id}
              style={{ width: '100%' }}
              placeholder="请选择实例"
              optionFilterProp="label"
              options={formInstances.map((i) => {
                const name = String(i.name || '').trim()
                const idc = String(i.idc || '').trim()
                return { value: i.id as string, label: name && idc ? `${name} · ${idc}` : name || idc }
              })}
              onChange={(v) => onInstanceChange(v)}
            />
          </div>
          <div className="fi">
            <label>域名</label>
            <div className="fi-body">
              <Select
                mode="multiple"
                value={form.domains || []}
                showSearch
                allowClear
                disabled={!form.instance_id}
                placeholder={
                  form.instance_id
                    ? instanceDomains.length
                      ? '输入关键字搜索并选择域名，不默认填充'
                      : '该实例尚未配置域名'
                    : '请先选择实例'
                }
                style={{ width: '100%' }}
                optionFilterProp="label"
                options={instanceDomains.map((d) => ({ value: d, label: d }))}
                onChange={(v) => setForm((f) => ({ ...f, domains: v }))}
              />
              <div className="type-hint">从该实例已配置的域名中按需选择，至少选一个，支持搜索</div>
            </div>
          </div>
          {form.id ? (
            <div className="fi">
              <label>库名</label>
              <Input value={form.db_name || ''} disabled />
            </div>
          ) : (
            <div className="fi">
              <label>库名</label>
              <div className="fi-body">
                <Select
                  mode="tags"
                  value={form.db_names || []}
                  showSearch
                  allowClear
                  loading={dbLoading}
                  disabled={!form.instance_id}
                  placeholder="输入关键字搜索库名，可多选，也可输入后回车"
                  style={{ width: '100%' }}
                  optionFilterProp="label"
                  searchValue={dbSearch}
                  onSearch={setDbSearch}
                  onDropdownVisibleChange={(open) => {
                    if (!open) setDbSearch('')
                  }}
                  dropdownRender={(menu) => (
                    <>
                      <div className="db-select-match-bar" onMouseDown={(e) => e.preventDefault()}>
                        <Checkbox
                          checked={matchedAllChecked}
                          indeterminate={matchedIndeterminate}
                          disabled={!form.instance_id || matchedSelectable.length === 0}
                          onChange={(e) => {
                            if (e.target.checked) selectMatchedDbs()
                            else deselectMatchedDbs()
                          }}
                        >
                          全选当前匹配 ({matchedSelectable.length})
                        </Checkbox>
                      </div>
                      {menu}
                    </>
                  )}
                  options={visibleDbs.map((d) => ({
                    value: d.name,
                    label: d.registered ? `${d.name}（已登记）` : d.name,
                    disabled: d.registered,
                  }))}
                  onChange={(v) => setForm((f) => ({ ...f, db_names: v }))}
                />
                <div className="type-hint">
                  <Checkbox checked={showSystemDb} onChange={(e) => setShowSystemDb(e.target.checked)}>
                    显示系统库
                  </Checkbox>
                  <span>下拉内可全选当前搜索结果</span>
                  {liveHint && <span className="live-hint">{liveHint}</span>}
                </div>
              </div>
            </div>
          )}
          <div className="fi">
            <label>读查询超时(秒)</label>
            <div className="fi-body">
              <InputNumber
                style={{ width: '100%' }}
                min={0}
                max={120}
                precision={0}
                value={form.query_timeout_sec ?? 0}
                onChange={(v) => setForm((f) => ({ ...f, query_timeout_sec: v == null ? 0 : Number(v) }))}
              />
              <div className="type-hint">0 表示默认 5 秒，最大 120 秒。只作用于平台查询窗口的读查询。</div>
            </div>
          </div>
          <div className="fi">
            <label>标签</label>
            <div className="fi-body">
              <Select
                mode="tags"
                value={form.tags || []}
                showSearch
                maxTagCount="responsive"
                placeholder="如 alias=账单ODS ，回车添加"
                style={{ width: '100%' }}
                optionFilterProp="label"
                options={usedTags.map((t) => ({ value: t, label: t }))}
                onChange={(v) => setForm((f) => ({ ...f, tags: v }))}
              />
              <div className="type-hint">
                格式 <code>key=value</code>。约定：
                <code>alias=</code>（或兼容 <code>label=</code>）为查询树短名，同环境同库名时用来区分实例/业务；
                <code>idc=</code> 环境；
                <code>domain=</code> 访问域名。
                查询树只显示 alias/label，不会把 idc、domain 整串挂在库名后。
              </div>
            </div>
          </div>
          <div className="fi">
            <label>可见范围</label>
            <div className="fi-body">
              <Radio.Group
                value={visibility}
                onChange={(e) => setForm((f) => ({ ...f, visibility: e.target.value }))}
              >
                <Radio.Button value="global">全局</Radio.Button>
                <Radio.Button value="private">私有</Radio.Button>
              </Radio.Group>
              <div className="type-hint">
                全局：本租户内可见。私有：仅可访问用户，以及绑定角色下的本租户成员可见
              </div>
            </div>
          </div>
          {visibility === 'private' && (
            <>
              <div className="fi">
                <label>可访问用户</label>
                <Select
                  mode="multiple"
                  loading={aclLoading}
                  value={form.access_users || []}
                  showSearch
                  maxTagCount="responsive"
                  placeholder="选择本库所属租户成员"
                  style={{ width: '100%' }}
                  optionFilterProp="label"
                  options={userOptions.map((u) => ({ value: u, label: u }))}
                  onChange={(v) => setForm((f) => ({ ...f, access_users: v }))}
                />
              </div>
              <div className="fi">
                <label>绑定角色</label>
                <Select
                  mode="multiple"
                  loading={aclLoading}
                  value={form.role_ids || []}
                  showSearch
                  maxTagCount="responsive"
                  placeholder="绑定后，本租户内该角色成员可见"
                  style={{ width: '100%' }}
                  optionFilterProp="label"
                  options={roles.map((r) => ({ value: r.id as string, label: r.name || r.code }))}
                  onChange={(v) => setForm((f) => ({ ...f, role_ids: v }))}
                />
              </div>
            </>
          )}
          <div className="fi">
            <label>审核人模版</label>
            <div className="fi-body">
              <ApproverTemplateFields
                templates={templateOptions}
                legacyId={form.approver_template_id}
                byType={form.approver_template_by_type}
                onChange={({ legacyId, byType }) => setForm((f) => ({ ...f, approver_template_id: legacyId, approver_template_by_type: byType }))}
                resourceTenantId={templateResourceTenantId}
                excludeTypes={TENANT_ONLY_TEMPLATE_TYPES}
                hint="某一类没单独绑定时，沿用这里的未分类模版；都没有则使用实例或租户上的同类模版。"
              />
            </div>
          </div>
          <div className="fi">
            <label>库审批人</label>
            <div className="fi-body">
              <Select
                mode="multiple"
                loading={aclLoading}
                value={form.approvers || []}
                showSearch
                maxTagCount="responsive"
                placeholder="仅限本库所属租户成员（授权用户≠审批人）"
                style={{ width: '100%' }}
                optionFilterProp="label"
                options={userOptions.map((u) => ({ value: u, label: u }))}
                onChange={(v) => setForm((f) => ({ ...f, approvers: v }))}
              />
              <div className="type-hint">
                绑定模版后，这里的人是第一级「库审批」，不能跳过。未绑模版时，工单仍直接使用这里或实例上的审批人。
              </div>
            </div>
          </div>
        </div>
      </Modal>
      <Modal
        title="批量设置审核人模版"
        open={batchTplOpen}
        confirmLoading={batchTplSaving}
        onCancel={() => setBatchTplOpen(false)}
        onOk={() => void saveBatchTemplate()}
        okText={batchTplId ? '绑定' : '解除绑定'}
      >
        <Select
          allowClear
          showSearch
          value={batchTplId || undefined}
          placeholder="留空表示解除某一类绑定"
          style={{ width: '100%', marginBottom: 8 }}
          optionFilterProp="label"
          options={templateOptions
            .filter((item) => !TENANT_ONLY_TEMPLATE_TYPES.includes(item.issue_type || ''))
            .map((item) => ({ value: item.id, label: templateOptionLabel(item, templateResourceTenantId) }))}
          onChange={(value) => setBatchTplId(value || '')}
        />
        {batchTplId ? null : (
          <Select
            style={{ width: '100%' }}
            placeholder="选择要解除的类型"
            value={batchTplType}
            options={[{ value: '', label: '未分类绑定' }, ...RESOURCE_APPROVER_TEMPLATE_TYPES.map((item) => ({ value: item.value, label: item.label }))]}
            onChange={(value) => setBatchTplType(value)}
          />
        )}
      </Modal>
    </div>
  )
}
