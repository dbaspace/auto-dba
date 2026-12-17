const META_PREFIX = '-- auto-dba-cdc:'
/** 与前端路由静态段冲突的 id（如 /ops/cdc/create） */
const CDC_RESERVED_IDS = new Set(['create'])

export function isValidCdcTaskID(id: any): boolean {
  const s = String(id || '').trim()
  if (!s || /[/?#]/.test(s)) return false
  return !CDC_RESERVED_IDS.has(s.toLowerCase())
}

export function normalizeKafkaBootstrap(s: any): string {
  return String(s || '')
    .split(',')
    .map((part) => {
      const p = part.trim()
      if (!p || p.startsWith('[')) return p
      const m = p.match(/^(.*):(\d+):(\d+)$/)
      if (m && m[2] === m[3]) return `${m[1]}:${m[2]}`
      return p
    })
    .filter(Boolean)
    .join(',')
}

export function kafkaInstanceAddress(i: any): string {
  const host = String(i?.host || i?.domain_name || '').trim()
  const port = Number(i?.port)
  if (!host) return ''
  const cleaned = normalizeKafkaBootstrap(host)
  if (/:\d+$/.test(cleaned) || cleaned.includes(',')) return cleaned
  if (Number.isFinite(port) && port > 0) return `${cleaned}:${port}`
  return cleaned
}

export const TYPE_LABELS: Record<string, string> = {
  init: '初始化',
  add_table: '新增表',
  remove_table: '移除表',
  alter_schema: '源表加列',
  delete_task: '删除任务',
  config_patch: '配置变更',
}

export const PAGE_TITLES: Record<string, string> = {
  init: '初始化同步',
  add_table: '新增同步表',
  alter_schema: '源表加列',
  remove_table: '移除同步表',
}

export const PAGE_HINTS: Record<string, string> = {
  init: '首次为某个 PostgreSQL / MySQL 数据库创建完整同步链路',
  add_table: '在已有同步任务基础上追加新表（继承 Connector / Debezium 模式）',
  alter_schema: '源端表新增列后，同步到 StarRocks 目标表并更新 Routine Load',
  remove_table: '从已有初始化任务的 Publication 中移除表并收缩同步范围',
}

export interface CdcExtra {
  tables?: string[]
  mappings?: any[]
  publication_name?: string
  debezium_mode?: string
  env?: string
  created_by?: string
  source_db_prefix?: string
  source_db_names?: string[]
  [k: string]: any
}

const STRING_ARRAY_KEYS = ['tables', 'source_db_names', 'parent_ids'] as const
const OBJECT_KEYS = ['mappings', 'table_map', 'sql_overrides', 'sr_dynamic_partition', 'alter_schema_tables', 'config_patch_items'] as const
const BOOL_KEYS = ['auto_create_table', 'filter_delete_events', 'sr_dynamic_partition_enable', 'shard_db'] as const
const NUMBER_KEYS = [
  'kafka_topic_partitions',
  'kafka_topic_replication_factor',
  'sr_auto_buckets',
  'sr_replication_num',
  'routine_load_parallelism',
] as const

function asStringArray(v: any): string[] {
  if (Array.isArray(v)) return v.map((x) => String(x ?? '').trim()).filter(Boolean)
  if (v == null || v === '') return []
  if (typeof v === 'string') {
    const s = v.trim()
    if (!s) return []
    if (s.startsWith('[')) {
      try {
        const parsed = JSON.parse(s)
        if (Array.isArray(parsed)) return asStringArray(parsed)
      } catch {
        /* fall through to CSV */
      }
    }
    return s
      .split(/[,，]/)
      .map((p) => p.trim())
      .filter(Boolean)
  }
  return []
}

function asParsedJSON(v: any, fallback: any): any {
  if (v == null || v === '') return fallback
  if (typeof v !== 'string') return v
  const s = v.trim()
  if (!s || s === 'null') return fallback
  try {
    return JSON.parse(s)
  } catch {
    return fallback
  }
}

function asBool(v: any): boolean | undefined {
  if (typeof v === 'boolean') return v
  if (v == null || v === '') return undefined
  if (typeof v === 'number') return v !== 0
  const s = String(v).trim().toLowerCase()
  if (s === 'true' || s === '1' || s === 'yes' || s === 'on') return true
  if (s === 'false' || s === '0' || s === 'no' || s === 'off') return false
  return undefined
}

function asNumber(v: any): number | undefined {
  if (typeof v === 'number' && Number.isFinite(v)) return v
  if (v == null || v === '') return undefined
  const n = Number(v)
  return Number.isFinite(n) ? n : undefined
}

/** 后端 saveExtra 把 extra 全写成 string；前端消费前在此统一还原类型 */
export function normalizeCdcExtra(raw: any): CdcExtra {
  if (!raw || typeof raw !== 'object' || Array.isArray(raw)) return {}
  const out: CdcExtra = { ...raw }

  for (const k of STRING_ARRAY_KEYS) {
    if (k in out) out[k] = asStringArray(out[k])
  }

  for (const k of OBJECT_KEYS) {
    if (!(k in out)) continue
    const fallback = k === 'mappings' || k === 'alter_schema_tables' || k === 'config_patch_items' ? [] : {}
    const parsed = asParsedJSON(out[k], fallback)
    if (k === 'mappings' || k === 'alter_schema_tables' || k === 'config_patch_items') {
      out[k] = Array.isArray(parsed) ? parsed : fallback
    } else {
      out[k] = parsed && typeof parsed === 'object' && !Array.isArray(parsed) ? parsed : fallback
    }
  }

  for (const k of BOOL_KEYS) {
    if (!(k in out)) continue
    const b = asBool(out[k])
    if (b === undefined) delete out[k]
    else out[k] = b
  }

  for (const k of NUMBER_KEYS) {
    if (!(k in out)) continue
    const n = asNumber(out[k])
    if (n === undefined) delete out[k]
    else out[k] = n
  }

  return out
}

export function syncTableCountView(extra: CdcExtra) {
  const pre = (extra as any)?.list_table_counts
  if (pre && typeof pre === 'object') {
    const source = Number(pre.source)
    const target = Number(pre.target)
    const shard = Number(pre.shard)
    if (Number.isFinite(source) || Number.isFinite(target) || Number.isFinite(shard)) {
      return {
        source: Number.isFinite(source) ? source : 0,
        target: Number.isFinite(target) ? target : 0,
        shard: Number.isFinite(shard) ? shard : 0,
      }
    }
  }
  const tables = Array.isArray(extra?.tables) ? extra.tables : []
  const maps = Array.isArray(extra?.mappings) ? extra.mappings : []
  const shard = maps.filter((m: any) => m.is_shard_group || (m.source_tables || []).length > 1).length
  const source = tables.length || maps.reduce((n: number, m: any) => n + (m.source_tables || []).length, 0)
  return {
    source,
    target: maps.length || tables.length,
    shard,
  }
}

export function encodeCdcExtra(userDesc: string, extra: CdcExtra): string {
  const text = String(userDesc || '').trim()
  const blob = META_PREFIX + JSON.stringify(extra || {})
  return text ? `${text}\n${blob}` : blob
}

export function decodeCdcExtra(description: any): { text: string; extra: CdcExtra } {
  const raw = String(description || '')
  const idx = raw.indexOf(META_PREFIX)
  if (idx < 0) return { text: raw.trim(), extra: {} }
  const text = raw.slice(0, idx).trim()
  try {
    const extra = JSON.parse(raw.slice(idx + META_PREFIX.length) || '{}')
    return { text, extra: normalizeCdcExtra(extra && typeof extra === 'object' ? extra : {}) }
  } catch {
    return { text, extra: {} }
  }
}

export function typeText(t: string): string {
  return TYPE_LABELS[t] || t || '—'
}

// AntD Tag 颜色（对齐 universe-fe SyncTaskTypeTag）
export function typeTagColor(t: string): string {
  return (
    { init: 'blue', add_table: 'green', remove_table: 'orange', alter_schema: 'purple', delete_task: 'red', config_patch: 'cyan' }[
      t
    ] || 'default'
  )
}

export function envTagColor(e: string): string {
  if (e === 'prod' || e === '生产') return 'red'
  if (e === 'test' || e === '测试') return 'green'
  return 'blue'
}

export function statusText(s: string): string {
  return (
    {
      init: '编排中',
      creating: '编排中',
      provisioning: '编排中',
      configuring: '编排中',
      running: '运行中',
      paused: '已暂停',
      pending: '待审批',
      error: '异常',
      failed: '失败',
      approved: '已通过',
      rejected: '已驳回',
      canceled: '已撤销',
      cancelled: '已撤销',
      reinitializing: '重新初始化中',
      succeeded: '已执行',
    }[s] || s || '—'
  )
}

// AntD Tag status 颜色
export function statusTagColor(s: string): string {
  if (s === 'running') return 'success'
  if (s === 'reinitializing') return 'processing'
  if (s === 'paused' || s === 'pending' || s === 'init' || s === 'creating' || s === 'provisioning') return 'warning'
  if (s === 'error' || s === 'failed' || s === 'rejected') return 'error'
  return 'default'
}

export function approvalText(s: string): string {
  return (
    { pending: '待审批', approved: '已通过', rejected: '已驳回', canceled: '已撤销', cancelled: '已撤销', none: '—' }[
      s
    ] || s || '—'
  )
}

export function instLabel(i: any): string {
  if (!i) return '—'
  const addr = i.host ? `${i.host}:${i.port}` : ''
  return i.name && addr ? `${i.name} — ${addr}` : i.name || addr || i.id
}

export function instAddr(i: any): string {
  if (!i) return '—'
  return i.host ? `${i.host}:${i.port}` : i.name || '—'
}

function extraEndpoint(host: any, port: any): string {
  const h = String(host || '').trim()
  const p = Number(port || 0)
  if (h && p > 0) return `${h}:${p}`
  return h
}

/** 用任务记下的主机端口回填实例。端口为 0 时只比主机。 */
export function matchInstanceByEndpoint(list: any[], host: any, port: any): any | undefined {
  const h = String(host || '').trim().toLowerCase()
  if (!h) return undefined
  const p = Number(port || 0)
  return (list || []).find((i) => {
    const names = [i?.host, i?.domain_name]
    if (Array.isArray(i?.domains)) names.push(...i.domains)
    const hit = names.some((n) => String(n || '').split(',')[0].trim().toLowerCase() === h)
    if (!hit) return false
    return !p || Number(i?.port) === p
  })
}

/** 实例对不上时仍展示任务里记下的主机端口。 */
export function endpointLabel(instance: any, host: any, port: any, withName = false): string {
  const raw = extraEndpoint(host, port)
  if (!instance) return raw || '—'
  const label = withName ? instLabel(instance) : instAddr(instance)
  if (!raw || label.includes(raw)) return label
  return `${label}（${raw}）`
}

function debeziumConfigOf(extra: any): Record<string, any> | null {
  let cfg = extra?.debezium_config
  if (typeof cfg === 'string') {
    try {
      cfg = JSON.parse(cfg)
    } catch {
      return null
    }
  }
  return cfg && typeof cfg === 'object' ? cfg : null
}

/** 任务实际使用的源端地址：任务 source_host > Debezium database.hostname > 实例 host。 */
export function effectiveSourceEndpoint(extra: any, instance: any): { host: string; port: number } {
  let host = String(extra?.source_host || '').trim()
  let port = Number(extra?.source_port || 0)
  if (!host) {
    const cfg = debeziumConfigOf(extra)
    host = String(cfg?.['database.hostname'] || '').trim()
    const p = Number(cfg?.['database.port'] || 0)
    if (p > 0) port = p
  }
  if (!host) host = String(instance?.host || instance?.domain_name || '').trim()
  if (!(port > 0)) port = Number(instance?.port || 0)
  return { host, port: port > 0 ? port : 0 }
}

/** 源端只展示生效地址；withName 时带实例名。 */
export function sourceEndpointLabel(instance: any, extra: any, withName = false): string {
  const { host, port } = effectiveSourceEndpoint(extra, instance)
  const addr = extraEndpoint(host, port)
  if (withName && instance?.name) return addr ? `${instance.name} — ${addr}` : instance.name
  return addr || instance?.name || '—'
}

const RL_SOURCE_TEXT: Record<string, string> = {
  bound: '绑定',
  derived: '规则',
  discovered: '自动识别',
  ambiguous: '需确认',
  missing: '不存在',
}

export function rlSourceText(s: any): string {
  return RL_SOURCE_TEXT[String(s || '')] || '—'
}

export function rlSourceTagColor(s: any): string {
  switch (String(s || '')) {
    case 'bound':
      return 'blue'
    case 'derived':
      return 'default'
    case 'discovered':
      return 'cyan'
    case 'ambiguous':
      return 'warning'
    case 'missing':
      return 'error'
    default:
      return 'default'
  }
}

export function targetEndpointBound(extra: any): boolean {
  return String(extra?.target_host_bound || '') === '1' && !!String(extra?.target_host || '').trim()
}

/** 目标端生效地址：绑定过时用绑定地址，否则用实例地址；没有登记实例时用任务记下的地址。 */
export function effectiveTargetEndpoint(extra: any, instance: any): { host: string; port: number } {
  if (targetEndpointBound(extra) || !instance) {
    const host = String(extra?.target_host || '').trim()
    const port = Number(extra?.target_port || 0) || Number(instance?.port || 0)
    if (host) return { host, port: port > 0 ? port : 0 }
  }
  const host = String(instance?.host || instance?.domain_name || '').trim()
  const port = Number(instance?.port || 0)
  return { host, port: port > 0 ? port : 0 }
}

/** 目标端只展示一个生效地址；withName 时带实例名。 */
export function targetEndpointLabel(instance: any, extra: any, withName = false): string {
  const { host, port } = effectiveTargetEndpoint(extra, instance)
  const addr = extraEndpoint(host, port)
  if (withName && instance?.name) return addr ? `${instance.name} — ${addr}` : instance.name
  return addr || instance?.name || '—'
}

/** 实例登记的全部地址（host / domain_name / domains），去重。 */
export function instanceEndpoints(instance: any): string[] {
  const seen = new Set<string>()
  const out: string[] = []
  const add = (raw: any) => {
    for (const part of String(raw || '').split(',')) {
      const v = part.trim()
      if (!v || seen.has(v.toLowerCase())) continue
      seen.add(v.toLowerCase())
      out.push(v)
    }
  }
  add(instance?.host)
  add(instance?.domain_name)
  for (const d of instance?.domains || []) add(d)
  return out
}

export function instEnv(i: any): string {
  return i?.idc || i?.env || i?.env_code || ''
}

export interface GrantedDialDomain {
  domain: string
  port: number
  env_code: string
}

/** 实例上当前用户可拨号的授权域名。本租实例通常为空。 */
export function grantedDomainsOf(i: any): GrantedDialDomain[] {
  const raw = i?.granted_domains
  if (!Array.isArray(raw)) return []
  return raw
    .map((d) => ({
      domain: String(d?.domain || '').trim(),
      port: Number(d?.port || 0),
      env_code: String(d?.env_code || '').trim(),
    }))
    .filter((d) => d.domain)
}

/** 所选环境下用来拨号的授权域名。没有匹配域名时返回空，调用方继续用实例 host。 */
export function pickGrantedDomain(i: any, env: string): GrantedDialDomain | undefined {
  const all = grantedDomainsOf(i)
  const want = String(env || '').trim()
  if (!want) return all[0]
  return all.find((d) => !d.env_code || d.env_code === want)
}

/** 环境匹配实例 idc，或该实例带回的授权域名环境；实例没有环境时保留。 */
export function instVisibleInEnv(i: any, env: string): boolean {
  const want = String(env || '').trim()
  if (!want) return true
  if (!instEnv(i) || instEnv(i) === want) return true
  return grantedDomainsOf(i).some((d) => !d.env_code || d.env_code === want)
}

/** 有匹配授权域名时展示域名，否则展示实例 host。 */
export function cdcInstLabel(i: any, env?: string): string {
  const d = pickGrantedDomain(i, env || '')
  if (!d) return instLabel(i)
  const addr = d.port > 0 ? `${d.domain}:${d.port}` : d.domain
  return i?.name ? `${i.name} — ${addr}` : addr
}

const CDC_MYSQL_FAMILY = ['mysql', 'tidb', 'oceanbase', 'mariadb']

/** 初始化源端：按环境和源引擎过滤域名管理行。MySQL 引擎含 TiDB / OceanBase / MariaDB。 */
export function cdcSourceDomainRows(rows: any[], env: string, engine: string): any[] {
  const want = String(env || '').trim()
  const types = engine === 'mysql' ? CDC_MYSQL_FAMILY : ['postgres']
  return (rows || []).filter((r) => {
    if (want && String(r?.env_code || '').trim() !== want) return false
    const key = String(r?.db_type || '').trim().toLowerCase()
    const normalized = key === 'postgresql' || key === 'pg' || key === 'pgsql' ? 'postgres' : key
    return types.includes(normalized)
  })
}

/** 域名选项标签：域名:端口 — 实例名。没有端口时只显示域名。 */
export function cdcDomainOptionLabel(domain: string, port: number, name: string): string {
  const d = String(domain || '').trim()
  const addr = port > 0 ? `${d}:${port}` : d
  const n = String(name || '').trim()
  return n ? `${addr} — ${n}` : addr
}

export function formatSourceScopeLabel(dbName: string, prefix: string, dbNames?: string[]): string {
  const names = dbNames || []
  if (names.length > 1) {
    const pre = String(prefix || '').trim()
    return `${pre ? `${pre}*` : names[0]}（${names.length} 库）`
  }
  return String(dbName || names[0] || '—')
}

export function debeziumLabel(v: string): string {
  return { after_only: 'after_only', before_after: 'before_after' }[v] || v || 'after_only'
}

export function currentUsername(): string {
  try {
    return String(JSON.parse(localStorage.getItem('user') || '{}').username || '').trim()
  } catch {
    return ''
  }
}

export function sameUser(a: any, b: any): boolean {
  const x = String(a || '').trim().toLowerCase()
  const y = String(b || '').trim().toLowerCase()
  return Boolean(x && x === y)
}

export function createdByOf(task: any, extra: CdcExtra): string {
  return String(extra?.created_by || task?.created_by || '').trim()
}

export function assignedToOf(task: any, extra: CdcExtra): string {
  return String(extra?.assigned_to || extra?.reviewer || extra?.approver || task?.assigned_to || '').trim()
}

export function pipelineBundle(status: any): any {
  return status?.pipeline && typeof status.pipeline === 'object' ? status.pipeline : status || {}
}

export function connectorWorkerURL(extra: CdcExtra, detail: any): string {
  const raw = String(
    detail?.connect_base_url || detail?.worker_url || extra?.connect_base_url || extra?.worker_url || '',
  ).trim()
  if (!raw) return ''
  return /^https?:\/\//i.test(raw) ? raw : `http://${raw}`
}

/** 全链路节点状态文案：Connector 在 Connect 上 404 显示「缺失」 */
export function pipelineStateText(state: any): string {
  const st = String(state || '').toUpperCase()
  if (st === 'NOT_FOUND') return '缺失'
  return String(state || '')
}

// PipelineVisualization 节点色调（CSS class）
export function pipelineNodeTone(state: any): string {
  const st = String(state || '').toUpperCase()
  if (['UNREACHABLE', 'FAILED', 'MISSING', 'DEGRADED', 'NOT_FOUND', 'ERROR'].includes(st)) return 'is-error'
  if (['READY', 'RUNNING', 'OK', 'SUCCESS'].includes(st)) return 'is-ok'
  if (['PAUSED', 'SKIPPED'].includes(st)) return 'is-warn'
  if (st === 'UNKNOWN' || st === '') return ''
  return 'is-run'
}

/** 手动 DDL：不自动建表 / Routine Load（与详情横幅一致，不论是否配置目标端） */
export function isCdcManualDDL(extraOrTask?: { auto_create_table?: any } | null): boolean {
  return extraOrTask?.auto_create_table === false
}

/**
 * Debezium Connector 是否异常（对齐老项目 isDebeziumConnectorAbnormal）。
 * 用于决定是否展示「重新初始化」：仅 FAILED / NOT_FOUND(404) / task 全挂时为 true；
 * 探测未完成（无 connector）返回 false，不展示按钮。
 */
export function isDebeziumConnectorAbnormal(
  pipelineOrConnector?: {
    connector?: { state?: string; tasks?: { state?: string }[] } | null
    state?: string
    tasks?: { state?: string }[]
  } | null,
): boolean {
  if (!pipelineOrConnector) return false
  const conn =
    pipelineOrConnector.connector !== undefined
      ? pipelineOrConnector.connector
      : (pipelineOrConnector as { state?: string; tasks?: { state?: string }[] })
  if (!conn) return false
  const st = String(conn.state || '').toUpperCase()
  if (st === 'FAILED' || st === 'NOT_FOUND' || st === 'ERROR') return true
  const tasks = conn.tasks || []
  if (st === 'RUNNING' && tasks.length) {
    const running = tasks.filter((t) => String(t.state || '').toUpperCase() === 'RUNNING').length
    if (running === 0) return true
  }
  return false
}

/**
 * 列表「异常」判定，对齐老项目 isPipelineUnhealthy：
 * - Kafka MISSING/PARTIAL 不降级为异常（仅 UNREACHABLE/FAILED/ERROR）
 * - 手动 DDL 豁免 SR/RL
 */
export function isPipelineUnhealthy(
  pipeline?: {
    connector?: { state?: string; tasks?: { state?: string }[] } | null
    kafka?: { state?: string } | null
    slot?: { active?: boolean; state?: string } | null
    starrocks?: { state?: string } | null
    routine_loads?: { state?: string }[] | null
    healthy?: boolean
  } | null,
  opts?: { auto_create_table?: any },
): boolean {
  if (!pipeline) return false
  const slot = pipeline.slot
  if (slot && slot.active === false) return true

  const conn = pipeline.connector
  if (conn) {
    const st = String(conn.state || '').toUpperCase()
    if (st === 'FAILED' || st === 'NOT_FOUND' || st === 'ERROR') return true
    const tasks = conn.tasks || []
    if (st === 'RUNNING' && tasks.length) {
      const running = tasks.filter((t) => String(t.state || '').toUpperCase() === 'RUNNING').length
      if (running === 0) return true
    }
  }

  const kafkaSt = String(pipeline.kafka?.state || '').toUpperCase()
  if (['UNREACHABLE', 'FAILED', 'ERROR'].includes(kafkaSt)) return true
  // MISSING / PARTIAL：不刷列表异常（与老项目一致）

  if (isCdcManualDDL(opts)) return false

  const srSt = String(pipeline.starrocks?.state || '').toUpperCase()
  if (['UNREACHABLE', 'FAILED', 'ERROR', 'DEGRADED'].includes(srSt)) return true

  const loads = pipeline.routine_loads || []
  if (loads.length) {
    const bad = loads.some((l) => {
      const s = String(l.state || '').toUpperCase()
      return s === 'STOPPED' || s === 'FAILED' || s === 'CANCELLED' || s === 'CANCELED'
    })
    if (bad) return true
  }
  return false
}

export function formatLagBytes(n: any): string {
  const b = Number(n)
  if (!Number.isFinite(b) || b < 0) return '—'
  if (b < 1024) return `${b} B`
  if (b < 1024 * 1024) return `${(b / 1024).toFixed(1)} kB`
  if (b < 1024 * 1024 * 1024) return `${(b / (1024 * 1024)).toFixed(1)} MB`
  return `${(b / (1024 * 1024 * 1024)).toFixed(1)} GB`
}

export function mappingSourceText(src: string): string {
  return (
    { add_table: '新增表', remove_table: '移除表', alter_schema: '源表加列', add_column: '源表加列', init: '初始化' }[
      src
    ] || '初始化'
  )
}

export function mappingSourceTagColor(src: string): string {
  return (
    { add_table: 'green', remove_table: 'orange', alter_schema: 'blue', add_column: 'blue', init: 'default' }[src] ||
    'default'
  )
}

export const LOG_STEP_OPTIONS = [
  { value: 'create', label: '创建任务' },
  { value: 'orchestrate', label: '编排' },
  { value: 'pg', label: 'PG Publication/Slot' },
  { value: 'kafka', label: 'Kafka Topic' },
  { value: 'debezium', label: 'Debezium Connector' },
  { value: 'starrocks', label: 'StarRocks 建表/Routine Load' },
  { value: 'manual', label: '人工操作' },
  { value: 'pause', label: '暂停' },
  { value: 'delete', label: '删除' },
  { value: 'reinit', label: '重新初始化' },
]

export function logStepText(step: string): string {
  return LOG_STEP_OPTIONS.find((s) => s.value === step)?.label || step || '—'
}

export function formatLogTime(s: any): string {
  if (!s) return '—'
  const d = new Date(s)
  if (Number.isNaN(d.getTime())) return String(s).replace('T', ' ').replace('Z', '')
  const pad = (n: number) => String(n).padStart(2, '0')
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}:${pad(d.getSeconds())}`
}

export interface KeyModel {
  value: string
  label: string
  hint: string
  recommended?: boolean
  mechanism: string
  scenarios: string
  keywords: string[]
  keyColumnHint: string
}

export const KEY_MODELS: KeyModel[] = [
  {
    value: 'unique_key',
    label: '更新模型 UNIQUE KEY',
    hint: '以唯一键去重更新，CDC 常用',
    recommended: true,
    mechanism: '以唯一键为准，键冲突时新数据覆盖旧数据。',
    scenarios: 'CDC 常用覆盖更新；历史兼容场景。',
    keywords: ['覆盖更新', '实现简单', '历史兼容'],
    keyColumnHint: '唯一键（UNIQUE KEY 列），至少 1 列',
  },
  {
    value: 'primary_key',
    label: '主键模型 PRIMARY KEY',
    hint: '高频更新场景',
    mechanism: '以主键为唯一标识，写入冲突时标记删除并写入新文件。',
    scenarios: '实时高频更新：用户画像、订单状态。',
    keywords: ['实时更新', '高性能查询', '部分列更新'],
    keyColumnHint: '主键列，至少 1 列',
  },
  {
    value: 'duplicate_key',
    label: '明细模型 DUPLICATE KEY',
    hint: '只追加不更新',
    mechanism: '全量保留原始数据，相同 KEY 可重复存在。',
    scenarios: '行为日志、操作记录、时序追加写入。',
    keywords: ['存储原始日志', '保证完整性'],
    keyColumnHint: '排序键，可不选',
  },
  {
    value: 'aggregate_key',
    label: '聚合模型 AGGREGATE KEY',
    hint: '按维度预聚合',
    mechanism: '按 AGGREGATE KEY 分组，对指标列执行 SUM/MAX/MIN 等。',
    scenarios: 'PV/UV、GMV 等固定维度预聚合。',
    keywords: ['预聚合', '统计分析'],
    keyColumnHint: '聚合键至少 1 列',
  },
]

export function keyModelLabel(v: string): string {
  return KEY_MODELS.find((m) => m.value === v)?.label || v || '—'
}

export const CDC_DYNAMIC_PARTITION_DEFAULTS: Record<string, string> = {
  'dynamic_partition.enable': 'true',
  'dynamic_partition.time_unit': 'DAY',
  'dynamic_partition.start': '-3',
  'dynamic_partition.end': '3',
  'dynamic_partition.prefix': 'p',
}
export const SR_DP_TIME_UNITS = ['DAY', 'HOUR', 'WEEK', 'MONTH']

export const CDC_INFRA_DEFAULTS = {
  kafka_topic_partitions: 3,
  kafka_topic_replication_factor: 1,
  sr_auto_buckets: 10,
  sr_replication_num: 1,
  routine_load_parallelism: 3,
}

export function positiveInt(v: any, fallback: number): number {
  const n = Number(v)
  if (!Number.isFinite(n) || n <= 0 || !Number.isInteger(n)) return fallback
  return n
}

export function isPartitionEligibleColumn(col: any): boolean {
  const hay = `${col?.data_type || ''} ${col?.udt_name || ''}`.toLowerCase()
  if (hay.includes('time') && !hay.includes('timestamp') && !hay.includes('datetime')) return false
  return hay.includes('date') || hay.includes('timestamp') || hay.includes('datetime')
}

export function resolveEffectivePartitionColumn(taskCol: any, mappingCol: any): string {
  const mapCol = String(mappingCol || '').trim()
  if (mapCol) return mapCol
  return String(taskCol || '').trim()
}

export function buildSrDynamicPartitionObject(form: any): Record<string, string> | undefined {
  const obj: Record<string, string> = {}
  const unit = String(form?.sr_dp_time_unit || '').trim()
  const start = form?.sr_dp_start
  const end = form?.sr_dp_end
  const prefix = String(form?.sr_dp_prefix || '').trim()
  if (unit) obj['dynamic_partition.time_unit'] = unit
  if (start !== undefined && start !== null && String(start).trim() !== '')
    obj['dynamic_partition.start'] = String(start).trim()
  if (end !== undefined && end !== null && String(end).trim() !== '') obj['dynamic_partition.end'] = String(end).trim()
  if (prefix) obj['dynamic_partition.prefix'] = prefix
  for (const row of form?.sr_dynamic_partition_extra || []) {
    const k = String(row.key || '').trim()
    const val = String(row.value ?? '').trim()
    if (!k.startsWith('dynamic_partition.') || !val) continue
    obj[k] = val
  }
  return Object.keys(obj).length ? obj : undefined
}

export function formatSrDynamicPartitionDisplay(obj: Record<string, string> | undefined): string {
  if (!obj || !Object.keys(obj).length) return '（平台默认）'
  return Object.entries(obj)
    .map(([k, v]) => `${k} = ${v}`)
    .join('； ')
}

export function validatePartitionColumnsForMappings(
  enable: boolean,
  autoCreate: boolean,
  taskColumn: any,
  mappings: any[],
): string {
  if (!enable || !autoCreate) return ''
  const taskCol = String(taskColumn || '').trim()
  for (const m of mappings || []) {
    if (!resolveEffectivePartitionColumn(taskCol, m.partition_column)) {
      return `表「${m.target_table || m.source_tables?.[0] || '—'}」须配置分区列，或在任务级填写默认分区键`
    }
  }
  return ''
}

export function isValidCdcNaming(v: any): boolean {
  return /^[a-zA-Z0-9_\-]+$/.test(String(v || '').trim())
}

const SHARD_SUFFIX_RE = /^(.*?)(_?\d+)$/
export function parseShardSuffix(name: any): { base: string; num: number } | null {
  const m = SHARD_SUFFIX_RE.exec(String(name || ''))
  if (!m?.[1]) return null
  const num = Number(String(m[2] || '').replace(/^_/, ''))
  if (Number.isNaN(num)) return null
  return { base: m[1], num }
}

export interface ShardGroup {
  base: string
  pattern: string
  targetTable: string
  members: string[]
  /** 父任务已有同名分表组，加表后并入该组（同一逻辑 topic / 目标表） */
  joinParent?: boolean
}

function isParentShardMapping(m: any): boolean {
  const src: string[] = (m?.source_tables || []).map((s: any) => String(s || '').trim()).filter(Boolean)
  const tgt = String(m?.target_table || '').trim()
  if (m?.is_shard_group || src.length > 1 || String(m?.shard_pattern || '').trim()) return true
  return !!tgt && src.some((s) => s.toLowerCase() !== tgt.toLowerCase())
}

function escapeRegExp(s: string): string {
  return s.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')
}

/**
 * 加表用：先按数字后缀归组，再把能匹配父任务已有分表组（target + _N / N，与后端分表路由一致）的表
 * 并进该组，单张新分表也归组，避免被当成单表按物理表名建 topic。
 */
export function groupShardTablesWithParents(names: string[], parentMappings: any[]): { groups: ShardGroup[]; singles: string[] } {
  const base = groupShardTables(names)
  const parents: { target: string; pattern: string; re: RegExp }[] = []
  const seen = new Set<string>()
  for (const m of parentMappings || []) {
    if (m?.status === 'deleted' || !isParentShardMapping(m)) continue
    const target = String(m.target_table || '').trim()
    if (!target || seen.has(target.toLowerCase())) continue
    seen.add(target.toLowerCase())
    parents.push({
      target,
      pattern: String(m.shard_pattern || '').trim() || `${target}_*`,
      re: new RegExp(`^${escapeRegExp(target)}(_[0-9]+|[0-9]+)$`),
    })
  }
  if (!parents.length) return base
  const groups = base.groups.map((g) => ({ ...g, members: [...g.members] }))
  const byTarget = new Map<string, ShardGroup>()
  for (const g of groups) {
    const p = parents.find((x) => x.target.toLowerCase() === String(g.targetTable || '').toLowerCase())
    if (p) {
      g.joinParent = true
      byTarget.set(p.target.toLowerCase(), g)
    }
  }
  const singles: string[] = []
  for (const s of base.singles) {
    const p = parents.find((x) => x.re.test(s))
    if (!p) {
      singles.push(s)
      continue
    }
    const key = p.target.toLowerCase()
    let g = byTarget.get(key)
    if (!g) {
      g = { base: p.target, pattern: p.pattern, targetTable: p.target, members: [], joinParent: true }
      byTarget.set(key, g)
      groups.push(g)
    }
    g.members.push(s)
  }
  for (const g of groups) {
    g.members.sort((a, b) => (parseShardSuffix(a)?.num ?? 0) - (parseShardSuffix(b)?.num ?? 0))
  }
  groups.sort((a, b) => a.base.localeCompare(b.base))
  return { groups, singles }
}
export function groupShardTables(names: string[]): { groups: ShardGroup[]; singles: string[] } {
  const byBase = new Map<string, { name: string; num: number }[]>()
  const noSuffix: string[] = []
  for (const name of names || []) {
    const parsed = parseShardSuffix(name)
    if (!parsed) {
      noSuffix.push(name)
      continue
    }
    const arr = byBase.get(parsed.base) || []
    arr.push({ name, num: parsed.num })
    byBase.set(parsed.base, arr)
  }
  const groups: ShardGroup[] = []
  const singles = [...noSuffix]
  for (const [base, arr] of byBase) {
    if (arr.length < 2) {
      singles.push(arr[0].name)
      continue
    }
    groups.push({
      base,
      pattern: `${base}*`,
      targetTable: base.replace(/_+$/, ''),
      members: arr.sort((a, b) => a.num - b.num).map((x) => x.name),
    })
  }
  groups.sort((a, b) => a.base.localeCompare(b.base))
  singles.sort((a, b) => a.localeCompare(b))
  return { groups, singles }
}

export function matchGlob(pattern: string, name: string): boolean {
  const p = String(pattern || '').trim()
  const n = String(name || '')
  if (!p) return false
  const esc = p.replace(/[.+^${}()|[\]\\]/g, '\\$&').replace(/\*/g, '.*').replace(/\?/g, '.')
  return new RegExp(`^${esc}$`).test(n)
}

export function syncTablesFromMappings(mappings: any[]): { tables: string[]; table_map: Record<string, string> } {
  const tables: string[] = []
  const tableMap: Record<string, string> = {}
  for (const m of mappings || []) {
    const tgt = String(m.target_table || '').trim()
    for (const src of m.source_tables || []) {
      if (!src) continue
      tables.push(src)
      if (tgt) tableMap[src] = tgt
    }
  }
  return { tables: [...new Set(tables)], table_map: tableMap }
}

export function normalizeSyncTableMode(v: any): string {
  const s = String(v || '').trim().toLowerCase()
  if (s === 'initialization' || s === 'initial' || s === 'init') return 'initialization'
  return 'incremental'
}
export function syncTableModeLabel(v: any): string {
  return normalizeSyncTableMode(v) === 'initialization' ? '初始化（写 snapshot）' : '增量'
}

export function formatDebeziumConfig(cfg: any): string {
  if (!cfg || typeof cfg !== 'object') return ''
  const keys = Object.keys(cfg).sort()
  const ordered: Record<string, any> = {}
  for (const k of keys) ordered[k] = cfg[k]
  return JSON.stringify(ordered, null, 2)
}

/** 排序 + 敏感字段脱敏后的 pretty JSON（对齐老项目配置对比） */
export function configToPrettyJson(cfg: Record<string, any> | null | undefined): string {
  if (!cfg || typeof cfg !== 'object') return '{\n}'
  const ordered: Record<string, string> = {}
  for (const k of Object.keys(cfg).sort((a, b) => a.localeCompare(b))) {
    ordered[k] = isSensitiveConfigKey(k) ? '********' : String(cfg[k] ?? '')
  }
  return JSON.stringify(ordered, null, 2)
}

export type SideBySideLine = {
  leftNo?: number
  rightNo?: number
  leftText: string
  rightText: string
  /** equal | add(仅左有=当前新增) | del(仅右有=历史有而当前无) | change */
  kind: 'equal' | 'add' | 'del' | 'change'
}

/** 对两段文本按行 LCS 对齐，产出左右并排行（左=current，右=historical） */
export function buildSideBySideLines(leftText: string, rightText: string): SideBySideLine[] {
  const a = String(leftText || '').split('\n')
  const b = String(rightText || '').split('\n')
  const n = a.length
  const m = b.length
  const dp: number[][] = Array.from({ length: n + 1 }, () => Array(m + 1).fill(0))
  for (let i = n - 1; i >= 0; i--) {
    for (let j = m - 1; j >= 0; j--) {
      dp[i][j] = a[i] === b[j] ? dp[i + 1][j + 1] + 1 : Math.max(dp[i + 1][j], dp[i][j + 1])
    }
  }
  type Op = { t: 'eq' | 'add' | 'del'; ai?: number; bi?: number }
  const ops: Op[] = []
  let i = 0
  let j = 0
  while (i < n && j < m) {
    if (a[i] === b[j]) {
      ops.push({ t: 'eq', ai: i, bi: j })
      i++
      j++
    } else if (dp[i + 1][j] >= dp[i][j + 1]) {
      ops.push({ t: 'add', ai: i })
      i++
    } else {
      ops.push({ t: 'del', bi: j })
      j++
    }
  }
  while (i < n) {
    ops.push({ t: 'add', ai: i })
    i++
  }
  while (j < m) {
    ops.push({ t: 'del', bi: j })
    j++
  }

  const out: SideBySideLine[] = []
  for (let k = 0; k < ops.length; k++) {
    const op = ops[k]
    if (op.t === 'eq') {
      out.push({
        leftNo: (op.ai ?? 0) + 1,
        rightNo: (op.bi ?? 0) + 1,
        leftText: a[op.ai!],
        rightText: b[op.bi!],
        kind: 'equal',
      })
      continue
    }
    // 相邻 add+del 合并为 change，对齐展示
    if (op.t === 'add' && ops[k + 1]?.t === 'del') {
      const del = ops[k + 1]
      out.push({
        leftNo: (op.ai ?? 0) + 1,
        rightNo: (del.bi ?? 0) + 1,
        leftText: a[op.ai!],
        rightText: b[del.bi!],
        kind: 'change',
      })
      k++
      continue
    }
    if (op.t === 'del' && ops[k + 1]?.t === 'add') {
      const add = ops[k + 1]
      out.push({
        leftNo: (add.ai ?? 0) + 1,
        rightNo: (op.bi ?? 0) + 1,
        leftText: a[add.ai!],
        rightText: b[op.bi!],
        kind: 'change',
      })
      k++
      continue
    }
    if (op.t === 'add') {
      out.push({
        leftNo: (op.ai ?? 0) + 1,
        leftText: a[op.ai!],
        rightText: '',
        kind: 'add',
      })
    } else {
      out.push({
        rightNo: (op.bi ?? 0) + 1,
        leftText: '',
        rightText: b[op.bi!],
        kind: 'del',
      })
    }
  }
  return out
}

export function collectSqlOverrides(previews: any[]): Record<string, any> {
  const out: Record<string, any> = {}
  for (const it of previews || []) {
    const table = String(it?.table || '').trim()
    if (!table) continue
    const ddl = String(it.ddl || '').trim()
    const load = String(it.load || '').trim()
    const ddlGen = it.ddl_generated == null ? ddl : String(it.ddl_generated || '').trim()
    const loadGen = it.load_generated == null ? load : String(it.load_generated || '').trim()
    const item: Record<string, string> = {}
    if (ddl && ddl !== ddlGen) item.create_table_sql = ddl
    if (load && load !== loadGen) item.routine_load_sql = load
    if (!item.create_table_sql && !item.routine_load_sql) continue
    out[table] = item
  }
  return out
}

/** 分库名须以前缀开头，且去掉可选一个分隔 `_` 后后缀为非空纯数字（与后端 MatchNumericShardName 一致）。 */
export function matchNumericShardName(name: string, prefix: string): boolean {
  const n = String(name || '').trim()
  const pre = String(prefix || '').trim()
  if (!n || !pre) return false
  if (!n.startsWith(pre)) return false
  let rest = n.slice(pre.length)
  if (rest.startsWith('_')) rest = rest.slice(1)
  if (!rest) return false
  for (let i = 0; i < rest.length; i++) {
    const c = rest.charCodeAt(i)
    if (c < 48 || c > 57) return false
  }
  return true
}

export function filterShardDatabases(names: string[], prefix: string): string[] {
  const pre = String(prefix || '').trim()
  if (!pre) return []
  return (names || [])
    .filter((n) => matchNumericShardName(String(n || ''), pre))
    .sort((a, b) => a.localeCompare(b))
}

export function resolveSourceScope(opts: {
  mode: string
  representativeDb: string
  dbPrefix: string
  names: string[]
}): { mode: string; representative_db: string; db_prefix?: string; resolved_db_names: string[] } {
  const representative_db = String(opts.representativeDb || '').trim()
  if (opts.mode !== 'multi_db') {
    return { mode: 'single_db', representative_db, resolved_db_names: representative_db ? [representative_db] : [] }
  }
  const resolved = filterShardDatabases(opts.names, opts.dbPrefix)
  return {
    mode: 'multi_db',
    representative_db,
    db_prefix: String(opts.dbPrefix || '').trim(),
    resolved_db_names: resolved,
  }
}

export function shardDbPrefixHint(database: string, prefix: string): string {
  const db = String(database || '').trim().toLowerCase()
  const pre = String(prefix || '').trim().toLowerCase()
  if (!db || !pre) return ''
  if (db.startsWith(pre)) return ''
  let i = 0
  while (i < db.length && i < pre.length && db[i] === pre[i]) i += 1
  const ratio = i / Math.max(db.length, pre.length)
  if (ratio >= 0.72) return '逻辑库名未以分库前缀开头，但两者前缀较相似，请确认分库前缀是否正确'
  return '逻辑库名与分库前缀不一致，建议检查是否选错源库或前缀填写错误'
}

export function isMultiDbScope(mode: string, names: string[]): boolean {
  return mode === 'multi_db' && (names || []).length >= 2
}

export function parentTablesOf(row: any): string[] {
  const extra = decodeCdcExtra(row?.description).extra
  const tables = extra.tables
  if (Array.isArray(tables)) return tables.filter(Boolean)
  return String(tables || '')
    .split(/[,，]/)
    .map((s) => s.trim())
    .filter(Boolean)
}

export function countTasksSyncedTable(tableName: string, parents: any[]): number {
  const n = String(tableName || '').toLowerCase()
  let c = 0
  for (const p of parents || []) {
    if (parentTablesOf(p).some((t) => String(t).toLowerCase() === n)) c += 1
  }
  return c
}

export function tablesSyncedInAllParents(parents: any[]): string[] {
  if (!parents?.length) return []
  const lists = parents.map((p) => parentTablesOf(p).map((t) => String(t).toLowerCase()))
  if (lists.some((l) => !l.length)) return []
  const [first, ...rest] = lists
  const seen = new Set<string>()
  const out: string[] = []
  for (const t of first) {
    if (seen.has(t)) continue
    seen.add(t)
    if (rest.every((l) => l.includes(t))) out.push(t)
  }
  return out
}

export function resolveParentInstanceKey(row: any, inst: any): string {
  const host = String(inst?.host || inst?.domain_name || '').trim()
  if (host) return `${host}:${inst?.port ?? ''}`
  if (row?.source_host) return `${row.source_host}:${row.source_port ?? ''}`
  return String(row?.source_instance_id || '').trim()
}

/** 至少选一个父任务；允许多分库、多实例批量（对齐业务批量加表）。 */
export function validateAddTableParents(rows: any[], _instOf?: (id: string) => any): string {
  if (!rows?.length) return '请至少选择一个已有初始化任务'
  return ''
}

/** 多选父任务：勾选累加、取消移除，不按源库/实例顶替。 */
export function nextAddTableParentIds(currentIds: string[], rowId: string, checked: boolean): string[] {
  const id = String(rowId || '').trim()
  if (!id) return [...(currentIds || [])]
  const cur = (currentIds || []).map((x) => String(x)).filter(Boolean)
  if (!checked) return cur.filter((x) => x !== id)
  if (cur.includes(id)) return cur
  return [...cur, id]
}

export type CdcOccupancyEntry = {
  parent_id?: string
  parent_name?: string
  source_db?: string
  table: string
  by_task_id?: string
  by_task_name?: string
  status?: string
}

/** 批量可选表：某父任务及其 SourceDB 引用（由 parents 字典解析后用于展示） */
export type BatchParentTableRef = {
  parent_id: string
  name?: string
  source_db?: string
}

/** POST /cdc-sync/tasks/batch-add-table/available-tables 返回（瘦身：缺表/占用只回 parent_id 列表） */
export type BatchAvailableTables = {
  tables: {
    name: string
    addable: number
    exists: number
    missing_parent_ids?: string[]
    occupied_parent_ids?: string[]
    /** @deprecated v1.12.74 对象列表，兼容旧响应 */
    missing?: BatchParentTableRef[]
    occupied?: BatchParentTableRef[]
  }[]
  parents: Record<
    string,
    {
      name?: string
      source_db?: string
      instance_name?: string
      occupied_count: number
      exists_checked: boolean
      via_agent?: boolean
    }
  >
  in_flight: CdcOccupancyEntry[]
  stale: CdcOccupancyEntry[]
  failed: { parent_id: string; name?: string; message: string }[]
  total: number
}

/** 占用提示：同一任务的多张表合并成一行。 */
export function summarizeOccupancy(entries: CdcOccupancyEntry[], limit = 8): string[] {
  const byTask = new Map<string, { label: string; tables: string[] }>()
  for (const e of entries || []) {
    const key = `${e.parent_id || ''}|${e.by_task_id || ''}`
    let g = byTask.get(key)
    if (!g) {
      const who = e.by_task_name || e.by_task_id || '—'
      const where = e.parent_name && e.parent_name !== e.by_task_name ? `${e.parent_name} · ` : ''
      g = { label: `${where}${who}${e.status ? `（${e.status}）` : ''}`, tables: [] }
      byTask.set(key, g)
    }
    g.tables.push(e.table)
  }
  const lines = [...byTask.values()].map((g) => {
    const shown = g.tables.slice(0, 4).join('、')
    return `${g.label}：${shown}${g.tables.length > 4 ? ` 等 ${g.tables.length} 张` : ''}`
  })
  if (lines.length > limit) return [...lines.slice(0, limit), `… 另有 ${lines.length - limit} 个任务`]
  return lines
}

export type BatchAddTablePlanRow = {
  parent_id: string
  parent_name: string
  source_db: string
  child_name: string
  tables_to_add: string[]
  skipped_tables: string[]
  /** 该父任务源库不存在的表（仅在已核对 existing_tables 时） */
  missing_tables: string[]
  skipped: boolean
  publication_name: string
  connector_name: string
  slot_name: string
}

function bareTableKey(name: string): string {
  const n = String(name || '').trim().toLowerCase()
  const i = n.lastIndexOf('.')
  return i >= 0 ? n.slice(i + 1) : n
}

/** 确认页批量提交计划：按父任务跳过已同步表、该库不存在的表（传入 existing_tables 时）并生成子任务名。 */
export function buildBatchAddTablePlan(opts: {
  parents: any[]
  tables: string[]
  baseName?: string
}): BatchAddTablePlanRow[] {
  const tables = (opts.tables || []).map((t) => String(t || '').trim()).filter(Boolean)
  const base = String(opts.baseName || '').trim()
  const multi = (opts.parents || []).length > 1
  return (opts.parents || []).map((p) => {
    const synced = Array.isArray(p?.synced_tables) ? p.synced_tables.map(String) : parentTablesOf(p)
    const syncedSet = new Set(synced.map((t: string) => String(t).toLowerCase()))
    const existing: Set<string> | null = Array.isArray(p?.existing_tables)
      ? new Set(p.existing_tables.map((t: string) => bareTableKey(t)))
      : null
    const notSynced = tables.filter((t) => !syncedSet.has(t.toLowerCase()))
    // 清单没返回的显式表仍提交，不从待加名单删掉。missing 只提示。
    const tablesToAdd = notSynced
    const missing = existing ? notSynced.filter((t) => !existing.has(bareTableKey(t))) : []
    const skipped = tables.filter((t) => syncedSet.has(t.toLowerCase()))
    let childName = base || `${p.name || p.id}_加表`
    if (multi && base) childName = `${base}_${p.name || p.id}`
    else if (multi && !base) childName = `${p.name || p.id}_加表`
    const extra = decodeCdcExtra(p?.description).extra
    return {
      parent_id: String(p.id || ''),
      parent_name: String(p.name || p.id || ''),
      source_db: String(p.source_db || ''),
      child_name: childName,
      tables_to_add: tablesToAdd,
      skipped_tables: skipped,
      missing_tables: missing,
      skipped: tablesToAdd.length === 0,
      publication_name: String(extra.publication_name || '').trim(),
      connector_name: String(extra.connector_name || '').trim(),
      slot_name: String(extra.slot_name || '').trim(),
    }
  })
}

export type AlterDiffItem = {
  target_table: string
  source_tables?: string[]
  columns_to_add?: any[]
  warnings?: string[]
  error?: string
}

/** 分表组里只有部分源表有的列不能补，需先在 PG 补齐。 */
export function alterColumnSelectable(c: any): boolean {
  const total = Number(c?.shard_total_count || 0)
  return total <= 1 || Number(c?.shard_present_count || 0) >= total
}

/** 多个父任务的差异字段按目标表、列名合并；分表一致性取最差的一份。 */
export function mergeAlterDiffItems(lists: AlterDiffItem[][]): AlterDiffItem[] {
  const out: AlterDiffItem[] = []
  const byTable = new Map<string, AlterDiffItem>()
  for (const list of lists) {
    for (const it of list || []) {
      const key = String(it.target_table || '').toLowerCase()
      if (!key) continue
      let cur = byTable.get(key)
      if (!cur) {
        cur = { ...it, columns_to_add: [...(it.columns_to_add || [])] }
        byTable.set(key, cur)
        out.push(cur)
        continue
      }
      if (!cur.error && it.error && !(cur.columns_to_add || []).length) cur.error = it.error
      const cols = cur.columns_to_add || []
      for (const c of it.columns_to_add || []) {
        const i = cols.findIndex((x: any) => String(x.name).toLowerCase() === String(c.name).toLowerCase())
        if (i < 0) cols.push({ ...c })
        else {
          cols[i] = mergeAlterColumnDef(cols[i], c)
          if (!alterColumnSelectable(c) && alterColumnSelectable(cols[i])) cols[i] = { ...cols[i], ...pickShard(c), selected: false }
        }
      }
      cur.columns_to_add = cols
    }
  }
  return out
}

/** 提交给 alter_schema 的字段：带上源端约束、默认值、注释，执行时按它们生成 ADD COLUMN。 */
export function alterSubmitColumn(c: any) {
  const out: Record<string, any> = { name: c.name, pg_type: c.pg_type, sr_type: c.sr_type, selected: true }
  if (c.pg_type_full) out.pg_type_full = c.pg_type_full
  if (c.not_null) out.not_null = true
  if (c.pg_default) out.pg_default = c.pg_default
  if (c.comment) out.comment = c.comment
  return out
}

/** 同一列在多个父任务里定义不一致时：NOT NULL 需全部一致，注释取首个非空，默认值不一致则去掉。 */
function mergeAlterColumnDef(a: any, b: any) {
  const out = { ...a }
  out.not_null = !!a.not_null && !!b.not_null
  if (!out.comment && b.comment) out.comment = b.comment
  if ((a.pg_default || '') !== (b.pg_default || '')) {
    delete out.pg_default
    delete out.sr_default
  }
  return out
}

function pickShard(c: any) {
  return {
    shard_present_count: c.shard_present_count,
    shard_total_count: c.shard_total_count,
    shard_missing_tables: c.shard_missing_tables,
  }
}

export type BatchAlterSchemaPlanRow = {
  parent_id: string
  parent_name: string
  source_db: string
  child_name: string
  /** 有待补字段的目标表 */
  tables_to_alter: string[]
  /** 表.列 */
  columns_to_add: string[]
  /** 目标 SR 已包含所选字段 */
  no_diff_tables: string[]
  /** 该父任务未同步的表 */
  not_synced_tables: string[]
  skipped: boolean
  publication_name: string
  connector_name: string
  slot_name: string
  target_instance_id: string
  target_db: string
  /** 提交给该父任务的 alter_schema_tables */
  alter_tables: { target_table: string; source_tables: string[]; columns: any[] }[]
}

/**
 * 源表加列确认页：按父任务计算要补的差异字段。
 * 父任务已同步该表、并且它的目标 SR 表缺所选字段时才补；SR 已齐或未同步的表跳过。
 * 某个父任务没有对比结果（未加载或对比失败）时按所选字段处理，执行时后端会再按 SR 实际列核对。
 */
export function buildBatchAlterSchemaPlan(opts: {
  parents: any[]
  tables: string[]
  baseName?: string
  mappings: any[]
  selected: AlterDiffItem[]
  diffByParent: Record<string, AlterDiffItem[] | undefined>
}): BatchAlterSchemaPlanRow[] {
  const tables = (opts.tables || []).map((t) => String(t || '').trim()).filter(Boolean)
  const base = String(opts.baseName || '').trim()
  const multi = (opts.parents || []).length > 1
  const pickedCols = (target: string) => {
    const it = (opts.selected || []).find((x) => String(x.target_table).toLowerCase() === target.toLowerCase())
    return (it?.columns_to_add || []).filter((c: any) => c.selected && alterColumnSelectable(c))
  }
  const sourcesOf = (target: string): string[] => {
    const m = (opts.mappings || []).find((x: any) => String(x.target_table || '').toLowerCase() === target.toLowerCase())
    return m?.source_tables?.length ? m.source_tables.map(String) : [target]
  }
  return (opts.parents || []).map((p) => {
    const synced = Array.isArray(p?.synced_tables) ? p.synced_tables.map(String) : parentTablesOf(p)
    const syncedSet = new Set(synced.map((t: string) => bareTableKey(t)))
    const diff = opts.diffByParent?.[String(p.id)]
    const tablesToAlter: string[] = []
    const noDiff: string[] = []
    const notSynced: string[] = []
    const columns: string[] = []
    const alterTables: BatchAlterSchemaPlanRow['alter_tables'] = []
    for (const t of tables) {
      const sources = sourcesOf(t)
      const isSynced =
        !syncedSet.size || syncedSet.has(bareTableKey(t)) || sources.some((s) => syncedSet.has(bareTableKey(s)))
      if (!isSynced) {
        notSynced.push(t)
        continue
      }
      let cols = pickedCols(t)
      const item = diff?.find((x) => String(x.target_table).toLowerCase() === t.toLowerCase())
      if (item && !item.error) {
        const missing = new Set((item.columns_to_add || []).map((c: any) => String(c.name).toLowerCase()))
        cols = cols.filter((c: any) => missing.has(String(c.name).toLowerCase()))
      }
      if (!cols.length) {
        noDiff.push(t)
        continue
      }
      tablesToAlter.push(t)
      for (const c of cols) columns.push(`${t}.${c.name}`)
      alterTables.push({
        target_table: t,
        source_tables: sources,
        columns: cols.map(alterSubmitColumn),
      })
    }
    let childName = base || `${p.name || p.id}_加列`
    if (multi) childName = base ? `${base}_${p.name || p.id}` : `${p.name || p.id}_加列`
    const extra = decodeCdcExtra(p?.description).extra
    return {
      parent_id: String(p.id || ''),
      parent_name: String(p.name || p.id || ''),
      source_db: String(p.source_db || ''),
      child_name: childName,
      tables_to_alter: tablesToAlter,
      columns_to_add: columns,
      no_diff_tables: noDiff,
      not_synced_tables: notSynced,
      skipped: columns.length === 0,
      publication_name: String(extra.publication_name || '').trim(),
      connector_name: String(extra.connector_name || '').trim(),
      slot_name: String(extra.slot_name || '').trim(),
      target_instance_id: String(p.target_instance_id || ''),
      target_db: String(p.target_db || ''),
      alter_tables: alterTables,
    }
  })
}

export type AlterPlanGroup = {
  key: string
  primary_parent_id: string
  parent_ids: string[]
  parent_names: string[]
  source_dbs: string[]
  child_name: string
  tables_to_alter: string[]
  columns_to_add: string[]
  alter_tables: BatchAlterSchemaPlanRow['alter_tables']
}

/** 与后端分组规则一致：目标实例、目标库、待补字段的目标表都相同的父任务（分库）合并。 */
function alterGroupKey(r: BatchAlterSchemaPlanRow): string {
  const tid = r.target_instance_id.trim().toLowerCase()
  const tdb = r.target_db.trim().toLowerCase()
  const tables = [...new Set(r.alter_tables.map((t) => t.target_table.trim().toLowerCase()).filter(Boolean))].sort()
  if (!tid || !tdb || !tables.length) return ''
  return `${tid}\u0000${tdb}\u0000${tables.join(',')}`
}

/**
 * 分库父任务共用同一张 StarRocks 目标表时合并为一组：只建一个任务、ALTER 一次，
 * 各分库的 Routine Load 在该任务里逐个原地更新。组内第一个父任务为主父任务。跳过的父任务不参与。
 */
export function groupBatchAlterSchemaPlan(rows: BatchAlterSchemaPlanRow[]): AlterPlanGroup[] {
  const groups: AlterPlanGroup[] = []
  const index = new Map<string, AlterPlanGroup>()
  for (const r of rows || []) {
    if (r.skipped) continue
    const key = alterGroupKey(r)
    const cur = key ? index.get(key) : undefined
    if (!cur) {
      const g: AlterPlanGroup = {
        key: key || r.parent_id,
        primary_parent_id: r.parent_id,
        parent_ids: [r.parent_id],
        parent_names: [r.parent_name],
        source_dbs: [r.source_db],
        child_name: r.child_name,
        tables_to_alter: [...r.tables_to_alter],
        columns_to_add: [...r.columns_to_add],
        alter_tables: r.alter_tables.map((t) => ({ ...t, source_tables: [...t.source_tables], columns: [...t.columns] })),
      }
      groups.push(g)
      if (key) index.set(key, g)
      continue
    }
    cur.parent_ids.push(r.parent_id)
    cur.parent_names.push(r.parent_name)
    cur.source_dbs.push(r.source_db)
    for (const t of r.tables_to_alter) if (!cur.tables_to_alter.includes(t)) cur.tables_to_alter.push(t)
    for (const c of r.columns_to_add) if (!cur.columns_to_add.includes(c)) cur.columns_to_add.push(c)
    for (const t of r.alter_tables) {
      const hit = cur.alter_tables.find((x) => x.target_table.toLowerCase() === t.target_table.toLowerCase())
      if (!hit) {
        cur.alter_tables.push({ ...t, source_tables: [...t.source_tables], columns: [...t.columns] })
        continue
      }
      for (const s of t.source_tables) if (!hit.source_tables.includes(s)) hit.source_tables.push(s)
      for (const c of t.columns) {
        const name = String(c.name).toLowerCase()
        if (!hit.columns.some((x: any) => String(x.name).toLowerCase() === name)) hit.columns.push(c)
      }
    }
  }
  return groups
}

/** 比较迁移 SQL 是否被改过时忽略换行符差异和首尾空白。 */
export function normSql(s: string): string {
  return String(s || '').replace(/\r\n?/g, '\n').trim()
}

export function pgTypeToStarRocksType(col: any): string {
  const dt = String(col?.data_type || col?.udt_name || '').toLowerCase()
  if (dt.includes('int8') || dt.includes('bigint')) return 'BIGINT'
  if (dt.includes('int4') || dt === 'int' || dt.includes('integer')) return 'INT'
  if (dt.includes('int2') || dt.includes('smallint')) return 'SMALLINT'
  if (dt.includes('bool')) return 'BOOLEAN'
  if (dt.includes('float8') || dt.includes('double')) return 'DOUBLE'
  if (dt.includes('float4') || dt === 'real') return 'FLOAT'
  if (dt.includes('numeric') || dt.includes('decimal')) return 'DECIMAL(38,10)'
  if (dt.includes('timestamp')) return 'DATETIME'
  if (dt === 'date') return 'DATE'
  if (dt.includes('json')) return 'JSON'
  return 'STRING'
}

export function computeColumnsToAdd(pgCols: any[], srNames: string[], primaryKeys: string[]): any[] {
  const sr = new Set((srNames || []).map((n) => String(n).toLowerCase()))
  const pks = new Set((primaryKeys || []).map((n) => String(n).toLowerCase()))
  return (pgCols || [])
    .filter((c) => {
      const name = String(c.name || '').toLowerCase()
      if (!name || pks.has(name) || c.is_primary_key) return false
      return !sr.has(name)
    })
    .map((c) => ({
      name: c.name,
      pg_type: c.data_type || '—',
      sr_type: pgTypeToStarRocksType(c),
      selected: true,
    }))
}

export function buildSqlPreview(form: any, mappingList: any[], kafkaBrokers: string): any[] {
  const db = form.target_db || 'target_db'
  const model = (form.key_model || 'unique_key').replace('_', ' ').toUpperCase()
  const mode = form.debezium_mode || 'after_only'
  const buckets = positiveInt(form.sr_auto_buckets, CDC_INFRA_DEFAULTS.sr_auto_buckets)
  const repl = positiveInt(form.sr_replication_num, CDC_INFRA_DEFAULTS.sr_replication_num)
  const rl = positiveInt(form.routine_load_parallelism, CDC_INFRA_DEFAULTS.routine_load_parallelism)
  const prefix = form.topic_prefix || form.name || 'cdc'
  const schema = form.source_schema || 'public'
  const env = String(form.env || '').trim()
  const sourceDb = String(form.source_db || '').trim()
  const defaultPrefix = [env, sourceDb].filter(Boolean).join('_')
  const rlNameOf = (tgt: string) => {
    const table = String(tgt || '').trim().replace(/[^a-zA-Z0-9_]/g, '_') || 'table'
    if (form.task_type === 'add_table') return `rl_${table}`
    if (prefix && defaultPrefix && prefix !== defaultPrefix) return `rl_${prefix}_${table}`
    if (env || sourceDb) return `rl_${[env, sourceDb, table].filter(Boolean).join('_')}`
    return `rl_${table}`
  }
  const brokers = String(kafkaBrokers || form.kafka_bootstrap_servers || '').trim() || 'kafka:9092'
  const dpOn = !!form.sr_dynamic_partition_enable
  const dpObj = dpOn ? buildSrDynamicPartitionObject(form) || { ...CDC_DYNAMIC_PARTITION_DEFAULTS } : null
  const maps = (mappingList || []).length
    ? mappingList
    : (form.tables || []).map((table: string) => ({
        source_tables: [table],
        target_table: form.table_map?.[table] || table,
        key_columns: ['id'],
      }))
  const seen = new Set<string>()
  return maps
    .map((m: any) => {
      const tgt = m.target_table || m.source_tables?.[0] || 'example_table'
      const bare = String(tgt).split('.').pop()
      if (bare === 'debezium_signal' || seen.has(tgt)) return null
      seen.add(tgt)
      const keys = (m.key_columns || []).length ? m.key_columns : ['id']
      const shard = (m.shard_keys || []).length ? m.shard_keys : keys
      const source = (m.source_tables || []).join(', ')
      const keyCols = keys.map((k: string) => `  \`${k}\` BIGINT NOT NULL`).join(',\n')
      const partCol = dpOn ? resolveEffectivePartitionColumn(form.sr_partition_column, m.partition_column) : ''
      const topics = (m.source_tables || [tgt]).map((t: string) => `${prefix}.${schema}.${t}`).join(',')
      const jsonpaths =
        mode === 'before_after'
          ? `[${keys.map((k: string) => `"$.after.${k}"`).join(',')},"$.op"]`
          : `[${keys.map((k: string) => `"$.${k}"`).join(',')},"$.__op"]`
      const props = [`  "replication_num" = "${repl}"`, '  "enable_persistent_index" = "true"']
      if (partCol && dpObj) {
        Object.entries({ ...CDC_DYNAMIC_PARTITION_DEFAULTS, ...dpObj, ...(m.sr_dynamic_partition || {}) }).forEach(
          ([k, v]) => {
            props.push(`  "${k}" = "${v}"`)
          },
        )
      }
      const rlName = rlNameOf(tgt)
      const load = [
        `CREATE ROUTINE LOAD \`${db}\`.\`${rlName}\` ON \`${tgt}\``,
        `COLUMNS(${keys.join(', ')}, __op)`,
        `PROPERTIES (`,
        `  "format" = "json",`,
        `  "jsonpaths" = "${jsonpaths.replace(/"/g, '\\"')}",`,
        `  "desired_concurrent_number" = "${rl}"`,
        `)`,
        `FROM KAFKA (`,
        `  "kafka_broker_list" = "${brokers}",`,
        `  "kafka_topic" = "${topics}",`,
        `  "property.group.id" = "${rlName}",`,
        `  "property.kafka_default_offsets" = "OFFSET_BEGINNING"`,
        `);`,
      ]
      return {
        table: tgt,
        source,
        ddl: [
          `-- ${db}.${tgt}（按所选 KEY 列预览）`,
          `CREATE TABLE IF NOT EXISTS \`${db}\`.\`${tgt}\` (`,
          `${keyCols}`,
          `) ENGINE=OLAP`,
          `${model}(${keys.join(', ')})`,
          partCol ? `PARTITION BY RANGE(\`${partCol}\`) ()` : null,
          `DISTRIBUTED BY HASH(${shard.join(', ')}) BUCKETS ${buckets}`,
          `PROPERTIES (\n${props.join(',\n')}\n);`,
        ]
          .filter(Boolean)
          .join('\n'),
        load: load.join('\n'),
      }
    })
    .filter(Boolean)
}

export function snapshotLabel(v: string): string {
  return { initial: '全量 + 增量', never: '增量' }[v] || v || '—'
}

export function isSensitiveConfigKey(key: any): boolean {
  return /password|secret|token|credential/i.test(String(key || ''))
}

export function formatOperationType(source: string): string {
  return (
    { ui_save: '修改', restore: '恢复', add_table: '新增表', remove_table: '移除表', reinit: '重新初始化', repair_source: '修复源端', batch_config: '批量修改' }[source] ||
    (source ? '修改' : '—')
  )
}

// AntD Tag 颜色
export function operationTypeTagColor(source: string): string {
  return (
    { restore: 'orange', add_table: 'green', remove_table: 'red', ui_save: 'default', reinit: 'purple', repair_source: 'blue', batch_config: 'cyan' }[source] ||
    'default'
  )
}
