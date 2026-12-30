import ClientAccessTicket from './ClientAccessTicket'
import { notifyClientTicketChange } from './useTicketRefresh'
import { waitingForDelivery } from './clientApplication'
import { PublicationReport } from './DdlMatch'
import { TicketPublicationScope } from './DdlScope'
import React, { useEffect, useMemo, useRef, useState } from 'react'
import { useLocation, useNavigate, useParams } from 'react-router-dom'
import { Alert, Avatar, Button, Checkbox, Descriptions, Input, Modal, Progress, Select, Spin, Tag, message } from 'antd'
import ResponsiveTable from '../../components/ResponsiveTable'
import api, { getAuthEpoch } from '../../api/request'
import { useAppDispatch, useAppSelector } from '../../store'
import { closeTab, openTab, tabKey } from '../../store/tabsSlice'
import CollapsibleSqlBlock from '../../components/CollapsibleSqlBlock'
import DqlDataPreview from './DqlDataPreview'
import DdlExecImpact from './DdlExecImpact'
import { formatTicketTime } from './ticketTime'
import { dqlFlowStatus, isDqlFlowOnly, parseTicketFlow, ticketSnapshotSteps } from './ticketFlow'
import { normalizeExecHost } from './ddlExecGroups'
import { currentExecLine, ddlProgressView, finishedInstanceIDs } from './execProgress'
import DnsChangeDiff, { payloadRows } from '../dns/DnsChangeDiff'
import { countNonEmptyLines, lineVsStatementHint, shouldHintLineVsStatement } from './sqlStatementCount'
import { dmlDetailDatabaseText, type DmlStoredTarget } from '../../utils/dmlTargets'
import { envCodeForSource } from '../../utils/ticketEnv'
import { permissionLabel } from '../../utils/dbPermissions'
import { decodeCdcExtra } from '../ops/cdc'
import type { AccessDomainRow } from '../../utils/instanceSource'
import SqlVersionPanel from './SqlVersionPanel'
import './TicketDetail.css'

const SQL_TYPES = new Set(['ddl', 'dml'])

function DqlFlowNotice({ extra }: { extra: any }) {
  if (!extra) return null
  const cols = Array.isArray(extra.sensitive_columns) ? extra.sensitive_columns.filter(Boolean) : []
  const lines: string[] = []
  if (extra.encrypt_export) {
    lines.push(cols.length ? `敏感列将导出为 ***：${cols.join('、')}` : '敏感列将导出为 ***')
  } else if (extra.need_sensitive_data) {
    lines.push(cols.length ? `本次导出包含敏感列，未开启加密，将明文导出：${cols.join('、')}` : '敏感列明文导出')
  }
  if (Number(extra.row_count) > 500) lines.push('导出超过 500 行')
  if (!lines.length) return null
  return <div className="timeout-hint">{lines.join('。')}</div>
}

interface KafkaTicketParams {
  action?: string
  topic?: string
  partition?: number
  replication?: number
  cleanup_policy?: string
  retention_ms?: number
}

/** Kafka 工单参数：新工单在 need_rollback 里；早期工单只有 sql_content 与说明末行的 key=value。 */
function kafkaTicketParams(it: any): KafkaTicketParams {
  let p: KafkaTicketParams = {}
  try {
    const raw = String(it?.need_rollback || '').trim()
    if (raw.startsWith('{')) p = JSON.parse(raw) || {}
  } catch {
    p = {}
  }
  const [action, target] = String(it?.sql_content || '').trim().split(/\s+/)
  if (!p.action) p.action = action
  if (!p.topic && target) p.topic = target.slice(target.lastIndexOf('/') + 1)
  const lines = String(it?.description || '').trim().split('\n')
  if (lines.length > 1) {
    const kv: Record<string, string> = {}
    for (const f of lines[lines.length - 1].split(/\s+/)) {
      const i = f.indexOf('=')
      if (i > 0) kv[f.slice(0, i)] = f.slice(i + 1)
    }
    if (!p.partition && kv.partition) p.partition = Number(kv.partition)
    if (!p.replication && kv.rf) p.replication = Number(kv.rf)
    if (!p.cleanup_policy && kv.cleanup) p.cleanup_policy = kv.cleanup
    if (!p.retention_ms && kv.retention) p.retention_ms = Number(kv.retention)
  }
  return p
}

const me: any = (() => {
  try {
    return JSON.parse(localStorage.getItem('user') || '{}')
  } catch {
    return {}
  }
})()

function cdcTicketReason(description: any): string {
  const raw = String(description || '')
  const mark = '-- auto-dba-cdc:'
  const i = raw.indexOf(mark)
  if (i < 0) return raw.trim()
  return raw.slice(0, i).trim()
}

function archiveTicketReason(description: any): string {
  const raw = String(description || '').trim()
  if (!raw || raw.startsWith('-- auto-dba-archive:')) return ''
  return raw
}

function archiveTicketScheduled(it: any): boolean {
  const sql = String(it?.sql_content || '')
  if (/\sscheduled\s*$/.test(sql)) return true
  const desc = String(it?.description || '')
  const matched = desc.match(/^-- auto-dba-archive:[^,\n]*,\s*([^\s,]+)/)
  return !!matched && /scheduled|daily/.test(matched[1])
}

function notifyAuditSummary(rows: any[] | null | undefined): { type: 'success' | 'warning' | 'info'; text: string } {
  const list = Array.isArray(rows) ? rows : []
  if (!list.length) {
    return { type: 'info', text: '没有待审批通知记录。可能是旧版本或审计写入失败，请查平台日志' }
  }
  const fails = list.filter((row) => !row?.success)
  if (!fails.length) return { type: 'success', text: '待审批通知已发出' }
  const text = fails
    .map((row) => {
      const who = String(row.display_name || row.username || '审批人')
      const why = String(row.message || row.target || '失败')
      return `${who}：${why}`
    })
    .join('；')
  return { type: 'warning', text }
}

function cloudExecResult(it: any): string {
  const status = String(it?.status || '')
  const exec = it?.exec || {}
  const msg = String(exec.message || exec.summary || '').trim()
  if (status === 'executed') return msg || '执行完成'
  if (status === 'failed' || status === 'stopped') {
    if (!msg) return status === 'stopped' ? '已终止' : '执行失败'
    if (/UnauthorizedOperation|AuthFailure|无权限|没有权限|权限不足/i.test(msg)) {
      return msg.startsWith('密钥没有该操作权限') ? msg : `密钥没有该操作权限。${msg}`
    }
    return msg
  }
  if (status === 'running') return msg || '执行中'
  return '尚未执行'
}

type ProxyApproval = {
  action: 'approved' | 'rejected'
  actor: string
  forUser: string
  role: string
}

function proxyRoleLabel(role: string) {
  if (role === 'builtin_admin') return '内置管理员'
  if (role === 'platform_admin') return '平台管理员'
  if (role === 'whitelist') return '审核白名单'
  if (role === 'dba_tenant') return 'dba 租户'
  return role || '代审'
}

function proxyApprovalText(row: ProxyApproval) {
  const act = row.action === 'rejected' ? '代驳回' : '代审批'
  return `由 ${row.actor} 以${proxyRoleLabel(row.role)}${act}`
}

function parseProxyApprovals(raw: unknown): ProxyApproval[] {
  let lines: unknown[] = []
  if (Array.isArray(raw)) lines = raw
  else {
    try {
      const parsed = JSON.parse(String(raw || '[]'))
      lines = Array.isArray(parsed) ? parsed : []
    } catch {
      lines = []
    }
  }
  const out: ProxyApproval[] = []
  for (const line of lines) {
    const s = String(line || '')
    const legacy = s.match(/^(approved|rejected)_by_whitelist=(\S+)/)
    if (legacy) {
      out.push({
        action: legacy[1] === 'rejected' ? 'rejected' : 'approved',
        actor: legacy[2],
        forUser: '',
        role: 'whitelist',
      })
      continue
    }
    const cur = s.match(/^proxy_(approved|rejected) by=(\S+) for=(\S*) role=(\S+)/)
    if (!cur) continue
    out.push({
      action: cur[1] === 'rejected' ? 'rejected' : 'approved',
      actor: cur[2],
      forUser: cur[3] === '-' ? '' : cur[3],
      role: cur[4],
    })
  }
  return out
}

function proxyForStep(rows: ProxyApproval[], designated: string, allowLegacy = false): ProxyApproval | null {
  const want = designated.trim().toLowerCase()
  let legacy: ProxyApproval | null = null
  let matched: ProxyApproval | null = null
  for (const row of rows) {
    if (!row.forUser) legacy = row
    else if (want && row.forUser.toLowerCase() === want) matched = row
  }
  if (matched) return matched
  return allowLegacy ? legacy : null
}

function fmtTime(v: any): string {
  if (!v) return '-'
  const d = new Date(v)
  if (Number.isNaN(d.getTime())) return String(v)
  const p = (n: number) => String(n).padStart(2, '0')
  return `${d.getFullYear()}-${p(d.getMonth() + 1)}-${p(d.getDate())} ${p(d.getHours())}:${p(d.getMinutes())}:${p(d.getSeconds())}`
}

function userInitial(name: any): string {
  const s = String(name || '').trim()
  return s ? s.slice(0, 1).toUpperCase() : '?'
}

function isPrivileged(): boolean {
  return ['admin', 'platform_admin', 'super_admin', 'operator', 'dba'].includes(
    String(me.role || '').toLowerCase(),
  )
}

function seedAuthCookie() {
  const token = localStorage.getItem('token') || ''
  if (token) {
    document.cookie = `token=${encodeURIComponent(token)}; path=/; SameSite=Lax`
  }
}

/** 浏览器原生下载（不经 axios blob），刷新页面不中断 */
function dqlExportFileURL(ticketId: string) {
  const token = localStorage.getItem('token') || ''
  const q = token ? `?access_token=${encodeURIComponent(token)}` : ''
  return `/api/v1/tickets/${encodeURIComponent(ticketId)}/export/file${q}`
}

const DQL_EXPORT_PIPELINE = [
  { key: 'accepted', title: '已受理' },
  { key: 'routing', title: '选择导出方式' },
  { key: 'remote_submit', title: '下发到就近执行器' },
  { key: 'querying', title: '查询数据并生成压缩文件' },
  { key: 'transferring', title: '传回平台临时目录' },
  { key: 'ready', title: '文件就绪' },
] as const

const DQL_EXPORT_STAGE_ORDER = DQL_EXPORT_PIPELINE.map((s) => s.key)

function dqlExportStageLabel(stage: string): string {
  const hit = DQL_EXPORT_PIPELINE.find((s) => s.key === stage)
  if (hit) return hit.title
  if (stage === 'failed') return '导出失败'
  return stage || '准备中'
}

function dqlExportStepStatus(
  stepKey: string,
  stage: string,
  via: string,
  ticketStatus: string,
): 'wait' | 'process' | 'finish' | 'error' {
  if (ticketStatus === 'failed' || stage === 'failed') {
    const cur = stage === 'failed' ? 'querying' : stage
    const curIdx = Math.max(0, DQL_EXPORT_STAGE_ORDER.indexOf(cur as (typeof DQL_EXPORT_STAGE_ORDER)[number]))
    const stepIdx = DQL_EXPORT_STAGE_ORDER.indexOf(stepKey as (typeof DQL_EXPORT_STAGE_ORDER)[number])
    if (stepIdx < curIdx) return 'finish'
    if (stepIdx === curIdx) return 'error'
    return 'wait'
  }
  const local = String(via || '').toLowerCase() === 'local'
  if (local && (stepKey === 'remote_submit' || stepKey === 'transferring')) {
    const stageIdx = DQL_EXPORT_STAGE_ORDER.indexOf(stage as (typeof DQL_EXPORT_STAGE_ORDER)[number])
    const queryIdx = DQL_EXPORT_STAGE_ORDER.indexOf('querying')
    if (ticketStatus === 'executed' || stage === 'ready' || (stageIdx >= 0 && stageIdx >= queryIdx)) {
      return 'finish'
    }
    return 'wait'
  }
  if (ticketStatus === 'executed' || stage === 'ready') return 'finish'
  const stageIdx = DQL_EXPORT_STAGE_ORDER.indexOf(stage as (typeof DQL_EXPORT_STAGE_ORDER)[number])
  const stepIdx = DQL_EXPORT_STAGE_ORDER.indexOf(stepKey as (typeof DQL_EXPORT_STAGE_ORDER)[number])
  if (stageIdx < 0) return stepIdx === 0 && ticketStatus === 'running' ? 'process' : 'wait'
  if (stepIdx < stageIdx) return 'finish'
  if (stepIdx === stageIdx) return 'process'
  return 'wait'
}

interface ApplyField {
  key: string
  label: string
  value: any
  kind?: string
  span?: number
}

function DmlSourceInfo({ value }: { value: any }) {
  const domain = String(value?.domain || '').trim()
  const name = String(value?.name || '').trim()
  const host = String(value?.host || '').trim()
  const port = Number(value?.port || 0)
  const addr = host ? (port > 0 ? `${host}:${port}` : host) : ''
  const title = domain || name || '-'
  return (
    <div className="apply-source">
      <div className="apply-source-title">{title}</div>
      {name && domain ? <div className="apply-source-sub">实例 {name}</div> : null}
      {addr ? <div className="apply-source-sub">{addr}</div> : null}
    </div>
  )
}

function DatabaseTextBlock({ value }: { value: string }) {
  const text = String(value || '-')
  const groups = text.split('；').map((part) => part.trim()).filter(Boolean)
  const long = groups.length > 1 || text.length > 120
  const [open, setOpen] = useState(false)
  const shown = !long || open ? text : groups.length > 1 ? groups[0] : `${text.slice(0, 120)}…`
  const rest = groups.length > 1 ? groups.length - 1 : 0
  return (
    <div>
      <Tag color="blue" style={{ whiteSpace: 'normal', height: 'auto' }}>{shown}</Tag>
      {long ? (
        <div>
          <Button type="link" size="small" style={{ padding: 0, height: 'auto' }} onClick={() => setOpen((v) => !v)}>
            {open ? '收起' : rest > 0 ? `展开其余 ${rest} 个` : '展开'}
          </Button>
        </div>
      ) : null}
    </div>
  )
}

function DDLSourceList({ sources }: { sources: string[] }) {
  const [open, setOpen] = useState(false)
  const fold = sources.length > 2
  const shown = fold && !open ? sources.slice(0, 2) : sources
  const rest = sources.length - 2
  return (
    <div>
      {shown.map((s, i) => (
        <div key={`${s}-${i}`}>{s}</div>
      ))}
      {fold ? (
        <Button type="link" size="small" style={{ padding: 0, height: 'auto' }} onClick={() => setOpen((v) => !v)}>
          {open ? '收起' : `展开其余 ${rest} 个`}
        </Button>
      ) : null}
    </div>
  )
}

function parseDDLApplyExtra(raw: string) {
  if (!raw) return null
  try {
    const parsed = JSON.parse(raw)
    if (!parsed || typeof parsed !== 'object') return null
    const sources = (Array.isArray(parsed.data_sources) ? parsed.data_sources : [])
      .map((s: any) => ({
        instance_id: String(s?.instance_id || '').trim(),
        domain: String(s?.domain || '').trim(),
      }))
      .filter((s: { domain: string }) => Boolean(s.domain))
    return {
      sources,
      shardDB: !!parsed.shard_db,
      shardDBPrefix: String(parsed.shard_db_prefix || '').trim(),
      shardTable: !!parsed.shard_table,
      shardTablePrefix: String(parsed.shard_table_prefix || '').trim(),
      constraintCheckSkipped: !!parsed.constraint_check_skipped,
    }
  } catch {
    return null
  }
}

function dmlStoredTargets(raw: string): DmlStoredTarget[] {
  try {
    const parsed = JSON.parse(raw || '{}')
    if (!Array.isArray(parsed?.targets)) return []
    return parsed.targets.map((target: any) => ({
      instance_id: String(target?.instance_id || '').trim(),
      domain: String(target?.domain || '').trim(),
      db_name: String(target?.db_name || '').trim(),
    }))
  } catch {
    return []
  }
}

function dmlDbNames(raw: string, fallback: string): string[] {
  const names: string[] = []
  try {
    const parsed = JSON.parse(raw || '{}')
    if (Array.isArray(parsed?.db_names)) {
      for (const name of parsed.db_names) {
        const text = String(name || '').trim()
        if (text && !names.includes(text)) names.push(text)
      }
    }
  } catch {
    /* 旧工单没有库名列表 */
  }
  const one = String(fallback || '').trim()
  if (!names.length && one) names.push(one)
  return names
}

function ddlSourceLabel(
  s: { instance_id: string; domain: string },
  opts: {
    domains: AccessDomainRow[]
    envByInstanceId: Record<string, string>
    envByHost: Record<string, string>
  },
): string {
  const fromDomain = envCodeForSource(opts.domains, s.instance_id, s.domain)
  const fromId = String(opts.envByInstanceId[s.instance_id] || '').trim()
  const fromHost = String(opts.envByHost[normalizeExecHost(s.domain)] || '').trim()
  const env = fromDomain || fromId || fromHost
  return env ? `${env} · ${s.domain}` : s.domain
}

export default function TicketDetail() {
  const navigate = useNavigate()
  const location = useLocation()
  const params = useParams()
  const dispatch = useAppDispatch()
  const menus = useAppSelector((s) => s.auth.menus)
  const activeKey = useAppSelector((s) => s.tabs.activeKey)
  const impersonating = useAppSelector((s) => !!s.auth.user.impersonating)

  const backToTicketList = () => {
    const detailKey = tabKey(location.pathname, location.search)
    dispatch(openTab({ path: '/ops/tickets', menus, title: '工单列表' }))
    dispatch(closeTab(detailKey))
    navigate('/ops/tickets')
  }

  const goCdcApprovalResult = () => {
    const detailKey = tabKey(location.pathname, location.search)
    dispatch(openTab({ path: '/ops/cdc', menus, title: 'CDC 同步任务' }))
    dispatch(closeTab(detailKey))
    navigate('/ops/cdc?tab=approval_result')
  }

  const [item, setItem] = useState<any>(null)
  const [cdcBrief, setCdcBrief] = useState<{ mode: string; result: string } | null>(null)
  const [notifyAudits, setNotifyAudits] = useState<any[] | null>(null)
  const [canApproveFlag, setCanApproveFlag] = useState(false)
  const [canStop, setCanStop] = useState(false)
  const [stopInstanceIDs, setStopInstanceIDs] = useState<string[]>([])
  const [canTransferFlag, setCanTransferFlag] = useState(false)
  const [inst, setInst] = useState<any>(null)
  const [envByInstanceId, setEnvByInstanceId] = useState<Record<string, string>>({})
  const [envByHost, setEnvByHost] = useState<Record<string, string>>({})
  const [accessDomains, setAccessDomains] = useState<AccessDomainRow[]>([])
  const [loading, setLoading] = useState(true)
  const [loadError, setLoadError] = useState('')
  const [acting, setActing] = useState(false)
  const [downloading, setDownloading] = useState(false)
  const [comment, setComment] = useState('')
  const [fmtVisible, setFmtVisible] = useState(false)
  const [fileFormat, setFileFormat] = useState('csv')
  const [transferOpen, setTransferOpen] = useState(false)
  const [transferBusy, setTransferBusy] = useState(false)
  const [transferTo, setTransferTo] = useState<string | undefined>()
  const [approverOptions, setApproverOptions] = useState<{ value: string; label: string }[]>([])
  const [transferLoading, setTransferLoading] = useState(false)
  const [transferLoadFailed, setTransferLoadFailed] = useState(false)
  const envFetchedRef = useRef<Set<string>>(new Set())
  const detailRevision = useRef(0)
  const reloading = useRef(false)
  const flowOnly = isDqlFlowOnly(item)

  // 使用 ref 存放最新 item，供导出等异步逻辑读取，避免闭包过期
  const itemRef = useRef<any>(null)
  itemRef.current = item

  const notifySummary = useMemo(() => (notifyAudits ? notifyAuditSummary(notifyAudits) : null), [notifyAudits])

  const workflowName = useMemo(() => {
    const it = item
    if (!it) return '-'
    const prefix = String(it.issue_type || 'TK').toUpperCase()
    return `${prefix}-${it.ticket_no || it.id}`
  }, [item])

  const dbType = useMemo(() => String(inst?.db_type || '').toLowerCase(), [inst])
  const dbEnv = useMemo(() => inst?.idc || '', [inst])
  const dbPath = useMemo(() => {
    const env = dbEnv || '-'
    const name = item?.db_name || '-'
    return `${env} / ${name}`
  }, [dbEnv, item])

  const showSqlImpact = useMemo(() => SQL_TYPES.has(item?.issue_type), [item])

  const dqlExtra = useMemo(() => {
    const raw = item?.need_rollback
    if (!raw || item?.issue_type !== 'dql') return null
    try {
      const parsed = JSON.parse(raw)
      return parsed && typeof parsed === 'object' ? parsed : null
    } catch {
      return null
    }
  }, [item])

  const createdbExtra = useMemo(() => {
    const raw = item?.need_rollback
    if (!raw || item?.issue_type !== 'createdb') return null
    try {
      const parsed = JSON.parse(raw)
      return parsed && typeof parsed === 'object' ? parsed : null
    } catch {
      return null
    }
  }, [item])

  const resourceApplyExtra = useMemo(() => {
    const raw = item?.sql_content
    if (!raw || item?.issue_type !== 'resource_apply') return null
    try {
      const parsed = JSON.parse(raw)
      return parsed && typeof parsed === 'object' ? parsed : null
    } catch {
      return null
    }
  }, [item])

  useEffect(() => {
    const m = String(item?.sql_content || '').match(/^cdc_sync\s+\S+\s+([0-9a-fA-F-]{36})/i)
    const id = item?.issue_type === 'cdc_sync' ? m?.[1] || '' : ''
    if (!id) {
      setCdcBrief(null)
      return
    }
    let stop = false
    api
      .get('/cdc-sync/tasks/' + id)
      .then(({ data }) => {
        if (stop) return
        const row = data?.data || {}
        const extra = decodeCdcExtra(row.description).extra
        const mode = !row.target_instance_id && !extra.target_host
          ? '未配置目标端'
          : extra.auto_create_table === false
            ? '手动 DDL'
            : '自动建表 + Routine Load'
        setCdcBrief({ mode, result: String(extra.sr_provision_summary || '') })
      })
      .catch(() => {
        if (!stop) setCdcBrief(null)
      })
    return () => {
      stop = true
    }
  }, [item?.id, item?.issue_type, item?.sql_content])

  const applyFields = useMemo<ApplyField[]>(() => {
    const it = item
    if (!it) return []
    if (isDqlFlowOnly(it)) {
      return [
        { key: 'status', label: '工单状态', value: dqlFlowStatus(it.status) },
        { key: 'scope', label: '查看范围', value: '仅可查看本单审批流' },
      ]
    }
    if (it.issue_type === 'dml') {
      const domain = String(it.domain || inst?.domain_name || '').trim()
      const name = String(inst?.name || '').trim()
      const host = String(inst?.host || '').trim()
      const port = Number(inst?.port || 0)
      const extra = parseDDLApplyExtra(it.need_rollback)
      const dbNames = dmlDbNames(it.need_rollback, it.db_name)
      const dbText = dmlDetailDatabaseText(dmlStoredTargets(it.need_rollback), dbNames) || it.db_name || '-'
      const fields: ApplyField[] = [
        { key: 'reason', label: '原因', value: it.description || '-' },
        { key: 'env', label: '环境', value: dbEnv || '-' },
        { key: 'db_type', label: '数据库类型', kind: 'type-tag', value: dbType || '-' },
      ]
      if (extra && extra.sources.length > 1) {
        fields.push({
          key: 'source',
          label: '数据源',
          kind: 'ddl-sources',
          value: extra.sources.map((s) =>
            ddlSourceLabel(s, { domains: accessDomains, envByInstanceId, envByHost }),
          ),
        })
      } else {
        fields.push({
          key: 'source',
          label: '数据源',
          kind: 'dml-source',
          value: { domain, name, host, port },
        })
      }
      fields.push(
        { key: 'db', label: '数据库', kind: 'db-tag', value: dbText },
        { key: 'sql', label: '执行SQL', kind: 'sql', value: it.sql_content || '' },
        {
          key: 'schedule',
          label: 'SQL执行时间',
          kind: 'schedule',
          value: it.scheduled_at ? `定时 ${formatTicketTime(it.scheduled_at)}` : '审批完立即执行',
        },
        { key: 'created', label: '申请时间', value: fmtTime(it.created_at) },
      )
      return fields
    }
    const isResourceApply = it.issue_type === 'resource_apply'
    const reason =
      it.issue_type === 'cdc_sync'
        ? cdcTicketReason(it.description)
        : it.issue_type === 'archive'
          ? archiveTicketReason(it.description)
          : it.description || resourceApplyExtra?.reason || '-'
    const fields: ApplyField[] = [
      { key: 'reason', label: '原因', value: reason },
    ]
    if (it.issue_type === 'dns_change') {
      const p = payloadRows(it.sql_content || '')
      if (p.kind === 'rollback') fields.push({ key: 'dns_batch', label: '回滚批次', value: p.batchId || '-' })
      fields.push({ key: 'dns_diff', label: '变更内容', kind: 'dns-diff', value: it.sql_content || '' })
      fields.push({
        key: 'schedule',
        label: '执行方式',
        kind: 'schedule',
        value: '审批通过后自动执行 DNS 变更（执行前重新校验并检查冲突）',
      })
      return fields
    }
    if (it.issue_type === 'cloud_pg' || it.issue_type === 'cloud_mysql' || it.issue_type === 'cloud_redis' || it.issue_type === 'cloud_kafka' || it.issue_type === 'cloud_host') {
      let p: any = {}
      try { p = JSON.parse(it.sql_content || '{}') } catch { p = {} }
      fields.push({ key: 'action', label: '动作', value: p.action || '-' })
      if (p.action === 'scale_spec' || p.action === 'scale_disk' || p.action === 'create') {
        const mem = (mb: number) => {
          const n = Number(mb || 0)
          return n >= 1024 && n % 1024 === 0 ? `${n / 1024}GB` : `${n}MB`
        }
        fields.push({ key: 'before', label: '变更前', value: `${p.before_cpu || 0}核 / ${mem(p.before_memory_mb)} / ${p.before_disk_gb || 0}GB` })
        const specChanged = Number(p.cpu) > 0 && (Number(p.cpu) !== Number(p.before_cpu || 0) || Number(p.memory_mb) !== Number(p.before_memory_mb || 0))
        const diskChanged = Number(p.disk_gb) > 0 && Number(p.disk_gb) !== Number(p.before_disk_gb || 0)
        const afterSpec = specChanged ? `${p.cpu}核 / ${mem(p.memory_mb)}` : '规格不变'
        const afterDisk = diskChanged ? `${p.disk_gb}GB` : '磁盘不变'
        fields.push({ key: 'after', label: '变更后', value: p.action === 'create' ? `${p.cpu || 0}核 / ${mem(p.memory_mb)} / ${p.disk_gb || 0}GB` : `${afterSpec} / ${afterDisk}` })
        if (p.action === 'scale_spec' || p.action === 'scale_disk') {
          const plan = p.action === 'scale_disk' || (!specChanged && diskChanged) ? '仅扩容磁盘' : specChanged && diskChanged ? '调整规格并扩容磁盘' : specChanged ? '仅调整规格' : '—'
          fields.push({ key: 'plan', label: '将执行', value: plan })
        }
      }
      if (it.issue_type === 'cloud_pg' && (p.action === 'scale_spec' || p.action === 'scale_disk')) {
        const tag = Number(p.switch_tag || 0)
        const when = tag === 1 ? `指定时间 ${p.switch_start || ''}–${p.switch_end || ''}` : tag === 2 ? '维护时间内' : '升级完成时'
        fields.push({ key: 'switch', label: '切换时间', value: when })
      }
      fields.push({ key: 'impact', label: '影响', value: `${p.impact || '-'}；${p.blip ? '会造成闪断' : '默认不闪断'}` })
      fields.push({ key: 'quote', label: '询价差额', value: p.quote?.amount ?? '-' })
      fields.push({ key: 'task', label: '云上任务', value: p.task_id || '尚未提交' })
      fields.push({ key: 'exec', label: '执行结果', kind: 'pre', value: cloudExecResult(it) })
      return fields
    }
    let sr: any
    if (it.issue_type === 'sr_cluster') {
      try { sr = JSON.parse(it.sql_content || '{}') } catch { /* 兼容历史工单 */ }
    }
    if (sr?.cluster_id) {
      fields.push(
        { key: 'db_type', label: '数据库类型', kind: 'type-tag', value: 'StarRocks' },
        { key: 'db', label: '集群', kind: 'db-tag', value: [sr.environment, sr.cluster_name || sr.cluster_id].filter(Boolean).join(' / ') },
      )
    } else if (!isResourceApply) {
      const ddlExtra = it.issue_type === 'ddl' ? parseDDLApplyExtra(it.need_rollback) : null
      const multiSources = !!(ddlExtra && ddlExtra.sources.length >= 2)
      fields.push(
        { key: 'db_type', label: '数据库类型', kind: 'type-tag', value: dbType || '-' },
        {
          key: 'db',
          label: '数据库',
          kind: 'db-tag',
          // 多数据源时不把主实例 idc 写成整单唯一环境
          value: multiSources ? it.db_name || '-' : dbPath,
        },
      )
      if (it.issue_type === 'ddl') {
        if (ddlExtra && ddlExtra.sources.length >= 2) {
          fields.push({
            key: 'ddl_sources',
            label: '数据源',
            kind: 'ddl-sources',
            value: ddlExtra.sources.map((s) =>
              ddlSourceLabel(s, { domains: accessDomains, envByInstanceId, envByHost }),
            ),
          })
        }
        if (it.biz_service_name || it.biz_service_gone) {
          fields.push({
            key: 'biz_service',
            label: '服务',
            value: it.biz_service_gone ? '服务已删除' : it.biz_service_name,
          })
        }
        if (Array.isArray(it.ddl_original_services)) {
          fields.push({ key: 'original_services', label: '提交时服务', value: it.ddl_original_services.join('、') || '未绑定' })
        }
        if (ddlExtra && (ddlExtra.shardDB || ddlExtra.shardTable)) {
          const lines: string[] = []
          if (ddlExtra.shardDB) {
            lines.push(ddlExtra.shardDBPrefix ? `分库，前缀 ${ddlExtra.shardDBPrefix}` : '分库')
          }
          if (ddlExtra.shardTable) {
            lines.push(ddlExtra.shardTablePrefix ? `分表，前缀 ${ddlExtra.shardTablePrefix}` : '分表')
          }
          fields.push({ key: 'ddl_shard', label: '分库/分表', kind: 'pre', value: lines.join('\n') })
        }
        if (ddlExtra?.constraintCheckSkipped) {
          fields.push({ key: 'ddl_constraint_skipped', label: '约束检查', value: '提交时已关闭 DDL 约束检查' })
        }
      }
    } else if (resourceApplyExtra?.items?.length) {
      const actionMap: Record<string, string> = {
        acl: '同租ACL',
        grant: '跨租授权',
        assign: '划拨',
        approver: '加入库审核人',
      }
      const typeMap: Record<string, string> = {
        database: '库',
        domain: '域名',
        host: '主机',
        sr_cluster: 'SR集群',
        db_deploy_cluster: '部署集群',
      }
      const intentLabel =
        resourceApplyExtra.intent === 'approver' ? '库审核人' : resourceApplyExtra.intent === 'visibility' ? '资源可见' : ''
      if (intentLabel) {
        fields.push({ key: 'ra_intent', label: '申请意图', value: intentLabel })
      }
      const lines = resourceApplyExtra.items
        .map(
          (x: any) =>
            `${typeMap[x.resource_type] || x.resource_type} ${x.display_name || x.resource_id} → ${actionMap[x.action] || x.action}`,
        )
        .join('\n')
      fields.push({ key: 'ra_items', label: '申请资源', kind: 'sql', value: lines })
      const hasApprover = resourceApplyExtra.items.some((x: any) => x.action === 'approver')
      if (hasApprover) {
        const users = Array.from(
          new Set(
            (resourceApplyExtra.items || []).flatMap((x: any) =>
              Array.isArray(x.target_users) ? x.target_users.map(String).filter(Boolean) : [],
            ),
          ),
        )
        fields.push({
          key: 'ra_target_users',
          label: '库审核人',
          value: users.length
            ? users.join('、')
            : '（历史工单未记录目标用户；旧逻辑仅写入提交人）',
        })
      }
      fields.push({
        key: 'schedule',
        label: '执行方式',
        kind: 'schedule',
        value: hasApprover
          ? '审批通过后将指定用户写入库审核人名单（私有库同步开通可见）'
          : '审批通过后自动写入 ACL / grant / 划拨',
      })
    }
    if (it.sql_content && !isResourceApply) {
      const clusterOp =
        it.issue_type === 'sr_cluster' || it.issue_type === 'db_deploy' || it.issue_type === 'ha'
      const check = sr?.fe_check
      if (sr?.jdk_plan) fields.push({ key: 'jdk_plan', label: '目标主机 JDK', kind: 'pre', value: sr.jdk_plan })
      const approval = sr?.two_voter_approval
      if (approval?.plan) {
        fields.push(
          { key: 'risk', label: '高风险专项审批', kind: 'pre', value: '永久缩容 3 → 2，投票 FE 容错数 1 → 0。任一投票节点离线均可能导致集群不可用。' },
          { key: 'retained', label: '保留投票成员', value: approval.plan.remaining?.join('、') },
          { key: 'version', label: '保留 FE 运行版本', value: approval.plan.version || '待核实' },
          { key: 'confirmed', label: '申请人确认', value: [approval.confirmed_cluster, approval.traffic_confirmed && '已摘除流量', approval.risk_confirmed && '已确认风险'].filter(Boolean).join(' · ') },
        )
      }
      const summary = sr?.action === 'maintenance_enter' || sr?.action === 'remove_node' && sr?.host ? [
        sr.action === 'maintenance_enter' ? `临时维护 ${sr.minutes} 分钟，保留成员，人工恢复` : (sr.force_drop ? '强制下线' : '下线节点'),
        sr.host, sr.role,
        check && `投票成员 ${check.voters} → ${check.after}，操作后在线 ${check.online_after}，多数派要求 ${check.quorum}`,
        check && check.online_after === check.quorum && '无法再容忍投票 FE 故障',
      ].filter(Boolean).join(' · ') : ''
      fields.push({
        key: 'sql',
        label:
          it.issue_type === 'flashback' || it.issue_type === 'cdc_sync' || it.issue_type === 'migration' || clusterOp
            ? '任务摘要'
            : it.issue_type === 'kafka'
              ? 'Kafka 操作'
              : '执行SQL',
        kind: summary ? 'pre' : 'sql',
        value: summary || it.sql_content,
      })
      fields.push({
        key: 'schedule',
        label:
          it.issue_type === 'flashback' ||
          it.issue_type === 'cdc_sync' ||
          it.issue_type === 'migration' ||
          it.issue_type === 'archive' ||
          clusterOp
            ? '执行方式'
            : 'SQL执行时间',
        kind: 'schedule',
        value:
          it.issue_type === 'archive'
            ? archiveTicketScheduled(it)
              ? '等待定时执行'
              : '审批通过后立即执行归档'
            : it.issue_type === 'flashback'
            ? '审批通过后自动执行闪回解析'
            : it.issue_type === 'cdc_sync'
              ? String(it.sql_content || '').startsWith('批量修改 Debezium')
                ? '审批通过后按单个任务修改 Debezium 配置'
                : '审批通过后自动执行 CDC 同步'
              : it.issue_type === 'migration'
                ? '审批通过后由后端按启动方式自动执行'
                : it.issue_type === 'sr_cluster'
                  ? '审批通过后自动执行 StarRocks 集群变更'
                  : it.issue_type === 'db_deploy'
                    ? '审批通过后自动执行数据库集群部署变更'
                    : it.issue_type === 'ha'
                      ? '审批通过后自动执行高可用变更'
                      : it.scheduled_at
                        ? `定时 ${formatTicketTime(it.scheduled_at)}`
                        : '审批完立即执行',
      })
    }
    if (it.issue_type === 'createdb' && createdbExtra) {
      if (createdbExtra.username)
        fields.push({ key: 'acct', label: '数据库账号', value: createdbExtra.username })
      if (createdbExtra.permissions?.length) {
        fields.push({
          key: 'perms',
          label: '账号权限',
          value: createdbExtra.permissions.map((p: string) => permissionLabel(p)).join('， '),
        })
      }
    }
    if (it.issue_type === 'kafka') {
      const k = kafkaTicketParams(it)
      if (k.topic) fields.push({ key: 'kafka_topic', label: 'Topic', value: k.topic })
      if (k.action === 'create_topic') {
        fields.push({
          key: 'kafka_spec',
          label: 'Topic 参数',
          value: [
            `Partition ${k.partition || '-'}`,
            `Replication ${k.replication || '-'}`,
            `Cleanup ${k.cleanup_policy || '-'}`,
            `Retention ${k.retention_ms ? `${k.retention_ms} ms` : '-'}`,
          ].join('，'),
        })
      }
    }
    if (it.issue_type === 'dql' && dqlExtra) {
      const hasEncryptFlag = Object.prototype.hasOwnProperty.call(dqlExtra, 'encrypt_export')
      if (hasEncryptFlag) {
        if (dqlExtra.encrypt_export || dqlExtra.need_sensitive_data) {
          fields.push({
            key: 'sensitive',
            label: '加密导出敏感字段',
            value: dqlExtra.encrypt_export ? '开启' : '关闭',
          })
        }
      } else {
        fields.push({
          key: 'sensitive',
          label: '原文导出敏感字段',
          value: dqlExtra.need_sensitive_data ? '开启' : '关闭',
        })
      }
      fields.push({
        key: 'rows',
        label: '预估行数（审批参考）',
        value: String(dqlExtra.row_count ?? '-'),
      })
      if (dqlExtra.dba_assigned_to)
        fields.push({ key: 'dba', label: 'DBA审批人', value: dqlExtra.dba_assigned_to })
      if (dqlExtra.security_assigned_to)
        fields.push({ key: 'sec', label: '安全审批人', value: dqlExtra.security_assigned_to })
      fields.push({
        key: 'approver',
        label: '指定审批人',
        value: dqlExtra.export_assigned_to || it.assigned_to || '-',
      })
    } else {
      fields.push({ key: 'approver', label: '指定审批人', value: it.assigned_to || '-' })
    }
    if (it.issue_type === 'cdc_sync' && cdcBrief) {
      fields.push({ key: 'cdc_target_mode', label: '目标端执行方式', value: cdcBrief.mode })
      if (cdcBrief.result) {
        fields.push({ key: 'cdc_sr_result', label: '本次执行结果', value: cdcBrief.result })
      }
    }
    fields.push({ key: 'created', label: '申请时间', value: fmtTime(it.created_at) })
    return fields
  }, [item, inst, dbType, dbEnv, dbPath, createdbExtra, dqlExtra, resourceApplyExtra, accessDomains, envByInstanceId, envByHost, cdcBrief])

  const canApprove = item?.status === 'pending' && canApproveFlag

  const canCancel = useMemo(() => {
    if (item?.status !== 'pending') return false
    if (isPrivileged()) return true
    return (
      String(item?.submitter_name || '').toLowerCase() === String(me.username || '').toLowerCase()
    )
  }, [item])

  const canTransfer = useMemo(() => {
    if (item?.status !== 'pending') return false
    if (canTransferFlag) return true
    return String(item?.submitter_name || '').toLowerCase() === String(me.username || '').toLowerCase()
  }, [item, canTransferFlag])

  const isDQL = useMemo(() => item?.issue_type === 'dql', [item])
  const dqlMultiStep = useMemo(
    () =>
      !!(
        isDQL &&
        dqlExtra?.dba_assigned_to &&
        dqlExtra?.security_assigned_to
      ),
    [isDQL, dqlExtra],
  )
  const dqlPhase = useMemo(() => {
    if (!dqlMultiStep) return 'done'
    const s = String(item?.status || '')
    // 终态已通过/执行：各审批关均视为完成
    if (s && s !== 'pending' && s !== 'rejected' && s !== 'canceled') return 'done'
    // 驳回/取消：优先用记录的驳回关，避免误标到最后一关
    const rejectedPhase = String(dqlExtra?.rejected_phase || '').toLowerCase()
    if ((s === 'rejected' || s === 'canceled') &&
      (rejectedPhase === 'assignee' || rejectedPhase === 'dba' || rejectedPhase === 'security')) {
      return rejectedPhase
    }
    const p = String(dqlExtra?.dql_approval_phase || '').toLowerCase()
    if (p === 'assignee' || p === 'dba' || p === 'security') return p
    if (p === 'done') return 'done'
    // 多人相同时不能靠 assigned_to 推断；有 approved_by 则推到下一关
    if (dqlExtra?.security_approved_by) return s === 'pending' ? 'done' : 'security'
    if (dqlExtra?.dba_approved_by) return s === 'pending' ? 'security' : 'dba'
    if (dqlExtra?.assignee_approved_by) return s === 'pending' ? 'dba' : 'assignee'
    return 'assignee'
  }, [dqlMultiStep, dqlExtra, item])
  const proxyApprovals = useMemo(
    () => parseProxyApprovals(item?.assignee_transfer_history),
    [item?.assignee_transfer_history],
  )
  const dqlApprovalSteps = useMemo(() => {
    type Step = { key: string; title: string; user: string; approvedBy: string; rejectedBy?: string }
    if (!isDQL) return [] as Step[]
    const rejectedBy = String(dqlExtra?.rejected_by || '')
    const steps: Step[] = [
      {
        key: 'assignee',
        title: '指定人员审批',
        user: String(dqlExtra?.export_assigned_to || item?.assigned_to || ''),
        approvedBy: String(dqlExtra?.assignee_approved_by || ''),
        rejectedBy: dqlPhase === 'assignee' ? rejectedBy : '',
      },
    ]
    if (dqlMultiStep) {
      steps.push(
        {
          key: 'dba',
          title: 'DBA审批',
          user: String(dqlExtra?.dba_assigned_to || ''),
          approvedBy: String(dqlExtra?.dba_approved_by || ''),
          rejectedBy: dqlPhase === 'dba' ? rejectedBy : '',
        },
        {
          key: 'security',
          title: '安全审批',
          user: String(dqlExtra?.security_assigned_to || ''),
          approvedBy: String(dqlExtra?.security_approved_by || ''),
          rejectedBy: dqlPhase === 'security' ? rejectedBy : '',
        },
      )
    }
    return steps
  }, [isDQL, dqlMultiStep, dqlExtra, item, dqlPhase])
  const dqlStepState = (key: string): 'done' | 'active' | 'wait' | 'danger' => {
    const order = ['assignee', 'dba', 'security']
    const s = item?.status
    if (s === 'rejected' || s === 'canceled') {
      const phase = dqlPhase === 'done' ? 'assignee' : dqlPhase
      const pi = order.indexOf(phase)
      const ki = order.indexOf(key)
      if (ki === pi) return 'danger'
      if (ki >= 0 && pi >= 0 && ki < pi) return 'done'
      return 'wait'
    }
    if (s && s !== 'pending') return 'done'
    if (!dqlMultiStep) return s === 'pending' ? 'active' : 'done'
    if (dqlPhase === 'done') return 'done'
    const ki = order.indexOf(key)
    const pi = order.indexOf(dqlPhase)
    if (ki < pi) return 'done'
    if (ki === pi) return 'active'
    return 'wait'
  }
  const snapshotSteps = useMemo(
    () => item?.issue_type === 'client_access_apply' ? null : ticketSnapshotSteps(item),
    [item],
  )
  const legacySteps = (dqlApprovalSteps.length ? dqlApprovalSteps : [{
    key: 'assignee', title: '指定人员审批', user: String(item?.assigned_to || ''), approvedBy: '',
  }]).map(step => ({
    ...step,
    rejectedBy: '',
    state: isDQL ? dqlStepState(step.key) : (
      item?.status === 'pending' ? 'active' : item?.status === 'rejected' || item?.status === 'canceled' ? 'danger' : 'done'
    ),
  }))
  const approvalCards = snapshotSteps ?? legacySteps
  const workflowSteps = flowOnly ? approvalCards : legacySteps
  const isFlashback = useMemo(() => item?.issue_type === 'flashback', [item])
  const flashbackTaskID = useMemo(() => {
    const m = String(item?.sql_content || '').match(/^flashback\s+([0-9a-fA-F-]{36})/i)
    return m?.[1] || ''
  }, [item])
  const flashbackExecText = useMemo(() => {
    const s = item?.status
    if (s === 'rejected') return '审批已驳回，任务不会执行'
    if (s === 'canceled') return '审批已撤销，任务不会执行'
    return '审批通过后自动执行闪回解析，可在任务页查看进度'
  }, [item])
  const isCDC = useMemo(() => item?.issue_type === 'cdc_sync', [item])
  const cdcTaskID = useMemo(() => {
    const m = String(item?.sql_content || '').match(/^cdc_sync\s+\S+\s+([0-9a-fA-F-]{36})/i)
    return m?.[1] || ''
  }, [item])
  const cdcExecText = useMemo(() => {
    const s = item?.status
    if (s === 'rejected') return '审批已驳回，任务不会执行'
    if (s === 'canceled') return '审批已撤销，任务不会执行'
    return '审批通过后自动执行 CDC 同步，可在任务页查看进度'
  }, [item])
  const isMigration = useMemo(() => item?.issue_type === 'migration', [item])
  const migrationTaskID = useMemo(() => {
    const m = String(item?.sql_content || '').match(/^migration\s+([0-9a-fA-F-]{36})/i)
    return m?.[1] || ''
  }, [item])
  const migrationExecText = useMemo(() => {
    const s = item?.status
    if (s === 'rejected') return '审批已驳回，任务不会执行'
    if (s === 'canceled') return '审批已撤销，任务不会执行'
    return '审批通过后由后端按启动方式自动执行，可在任务页查看进度'
  }, [item])
  const isSubmitter = useMemo(
    () =>
      String(item?.submitter_name || '').toLowerCase() === String(me.username || '').toLowerCase(),
    [item],
  )
  const isCreateDB = useMemo(() => item?.issue_type === 'createdb', [item])

  const execObj = useMemo(() => item?.exec || {}, [item])
  const execSkipped = useMemo(() => Boolean(execObj?.skipped), [execObj])
  const execSummary = useMemo(() => execObj?.summary || execObj?.message || '', [execObj])
  // 失败时优先展示具体错误（message），摘要只是「部分执行后失败」之类的概括
  const execErrorText = useMemo(
    () => String(execObj?.message || execObj?.summary || '').trim(),
    [execObj],
  )
  const sqlStatementCount = useMemo(() => {
    const n = Number(execObj?.statement_count)
    return Number.isFinite(n) && n > 0 ? n : 0
  }, [execObj])
  const sqlLineApprox = useMemo(
    () => (SQL_TYPES.has(item?.issue_type) ? countNonEmptyLines(String(item?.sql_content || '')) : 0),
    [item],
  )
  const execFailed = item?.status === 'failed'
  const execStopped = item?.status === 'stopped'
  const execSuccess = execObj?.success === true ? true : execObj?.success === false ? false : undefined
  const isExecRunning = item?.status === 'running'
  const execRecords = useMemo(
    () => (Array.isArray(execObj?.records) ? execObj.records : []),
    [execObj],
  )
  // running 时隐藏上轮明细，避免「后台执行中」与旧失败/成功结果并读
  const displayExecRecords = useMemo(
    () => (isExecRunning && item?.issue_type !== 'ddl' ? [] : execRecords),
    [isExecRunning, item?.issue_type, execRecords],
  )
  const ddlProgress = useMemo(
    () => (isExecRunning && item?.issue_type === 'ddl' ? ddlProgressView(item?.exec_progress) : null),
    [isExecRunning, item],
  )
  const ddlCurrentLine = useMemo(
    () => (isExecRunning && item?.issue_type === 'ddl' ? currentExecLine(item?.exec_progress) : ''),
    [isExecRunning, item],
  )

  // SR / 通用 DB 集群变更：工单等待变更结束，步骤写在 exec.records
  const isClusterChange = item?.issue_type === 'sr_cluster' || item?.issue_type === 'db_deploy'
  const clusterChangeLink = useMemo(() => {
    const changeId = String(execObj?.change_id || '').trim()
    if (!isClusterChange || !changeId) return ''
    let payload: any = {}
    try {
      payload = JSON.parse(item?.sql_content || '{}') || {}
    } catch {
      /* keep empty */
    }
    const engine = item?.issue_type === 'sr_cluster' ? 'starrocks' : String(payload.engine || '').trim()
    if (!engine) return ''
    const q = new URLSearchParams({ change: changeId })
    if (payload.cluster_id) q.set('cluster', String(payload.cluster_id))
    return `/ops/cluster-deploy/${encodeURIComponent(engine)}?${q.toString()}`
  }, [isClusterChange, execObj, item])

  const ddlDataSourceIds = useMemo(() => {
    const raw = item?.need_rollback
    if (!raw || !SQL_TYPES.has(item?.issue_type)) return [] as string[]
    try {
      const parsed = JSON.parse(raw)
      const ids = Array.isArray(parsed?.data_source_ids) ? parsed.data_source_ids : []
      return ids.map((id: any) => String(id || '').trim()).filter(Boolean)
    } catch {
      return [] as string[]
    }
  }, [item])

  const ddlStopChoices = useMemo(() => {
    const extra = parseDDLApplyExtra(String(item?.need_rollback || ''))
    const labelByID = new Map<string, string>()
    for (const s of extra?.sources || []) {
      if (!s.instance_id || labelByID.has(s.instance_id)) continue
      labelByID.set(
        s.instance_id,
        ddlSourceLabel(s, { domains: accessDomains, envByInstanceId, envByHost }),
      )
    }
    const currentID = String(item?.exec_progress?.instance_id || '').trim()
    const finished = finishedInstanceIDs(execRecords, currentID)
    return ddlDataSourceIds
      .filter((id) => !finished.has(id))
      .map((id) => {
        const base = labelByID.get(id) || id
        const mark = id === currentID ? '执行中' : '未开始'
        return { label: `${base} · ${mark}`, value: id }
      })
  }, [item, ddlDataSourceIds, accessDomains, envByInstanceId, envByHost, execRecords])

  const multiDDLStop = item?.issue_type === 'ddl' && item?.status === 'running' && ddlStopChoices.length > 1

  useEffect(() => {
    const allowed = new Set(ddlStopChoices.map((choice) => choice.value))
    setStopInstanceIDs((prev) => {
      const next = prev.filter((id) => allowed.has(id))
      return next.length === prev.length ? prev : next
    })
  }, [ddlStopChoices])

  const neededInstanceIds = useMemo(() => {
    if (isDqlFlowOnly(item) || item?.issue_type === 'resource_apply' || item?.issue_type === 'dns_change') return [] as string[]
    const set = new Set<string>()
    const primary = String(item?.instance_id || '').trim()
    if (primary) set.add(primary)
    for (const id of ddlDataSourceIds) set.add(id)
    for (const r of execRecords) {
      const id = String(r?.instance_id || '').trim()
      if (id) set.add(id)
    }
    return [...set]
  }, [item, ddlDataSourceIds, execRecords])

  const showExecCard = useMemo(() => {
    const s = item?.status
    if (s === 'pending' || s === 'rejected' || s === 'canceled') return false
    if (isCreateDB) {
      // 建库：执行中 / 失败 / 成功均展示执行区（running 时轮询结果）
      return s === 'running' || s === 'failed' || s === 'executed' || s === 'approved'
    }
    return true
  }, [item, isCreateDB])
  const canStartExport = useMemo(
    () =>
      isDQL &&
      isSubmitter &&
      (item?.status === 'approved' || item?.status === 'executed' || item?.status === 'failed'),
    [isDQL, isSubmitter, item],
  )
  const canPullExportFile = useMemo(
    () =>
      isDQL &&
      isSubmitter &&
      item?.status === 'executed' &&
      Boolean(String(dqlExtra?.export_file || '').trim()),
    [isDQL, isSubmitter, item, dqlExtra],
  )
  const dqlExportStage = useMemo(() => {
    const fromExtra = String(dqlExtra?.export_stage || '').trim()
    const fromProg = String(item?.exec_progress?.phase || '').trim()
    return fromExtra || fromProg
  }, [dqlExtra, item])
  const dqlExportVia = useMemo(() => String(dqlExtra?.export_via || '').trim(), [dqlExtra])
  const showDqlExportPipeline = useMemo(
    () =>
      isDQL &&
      (item?.status === 'running' ||
        item?.status === 'failed' ||
        item?.status === 'executed' ||
        Boolean(dqlExportStage)),
    [isDQL, item, dqlExportStage],
  )
  // 本机路径不展示下发/回传；远程或未知时仍展示全链路
  const dqlExportVisibleSteps = useMemo(() => {
    const remote = String(dqlExportVia || '').toLowerCase() === 'remote'
    if (remote) return [...DQL_EXPORT_PIPELINE]
    return DQL_EXPORT_PIPELINE.filter((s) => s.key !== 'remote_submit' && s.key !== 'transferring')
  }, [dqlExportVia])
  const dqlExportExecutorLine = useMemo(() => {
    const via = String(dqlExportVia || '').toLowerCase()
    const name = String(dqlExtra?.export_executor || item?.exec_progress?.executor || '').trim()
    const url = String(item?.exec_progress?.executor_url || '').trim()
    if (via === 'local') return { kind: 'local' as const, text: '执行方式：本机直连' }
    if (via === 'remote' || name || url) {
      const parts = [name, url].filter(Boolean)
      return {
        kind: 'remote' as const,
        text: parts.length ? `执行器：${parts.join(' · ')}` : '执行器：远程',
      }
    }
    return null
  }, [dqlExportVia, dqlExtra, item])

  const execCardClass = useMemo(() => {
    const s = item?.status
    if (s === 'executed') return 'is-done'
    if (s === 'failed') return 'is-danger'
    if (s === 'stopped') return 'is-danger'
    if (s === 'running') return 'is-active'
    return 'is-wait'
  }, [item])

  const wfExecClass = useMemo(() => {
    const s = item?.status
    if (s === 'approved' || s === 'running') return 'is-current'
    if (s === 'executed') return 'is-ok'
    if (s === 'failed' || s === 'stopped') return 'is-fail'
    return 'is-idle'
  }, [item])

  const wfExecSub = useMemo(() => {
    const s = item?.status
    if (isDqlFlowOnly(item)) {
      if (s === 'pending') return '未开始'
      if (s === 'rejected' || s === 'canceled') return '不执行'
      return dqlFlowStatus(s)
    }
    if (s === 'executed') return isDQL ? '文件就绪' : execSkipped ? '已跳过连库' : '已执行'
    if (s === 'failed') return isDQL ? (dqlExtra?.export_error ? '导出失败' : '执行失败') : '执行失败'
    if (s === 'stopped') return '已终止'
    if (s === 'running') return isDQL ? dqlExportStageLabel(dqlExportStage) : '后台执行中'
    if (s === 'approved')
      return isDQL
        ? '点击导出'
        : item?.issue_type === 'archive'
          ? archiveTicketScheduled(item)
            ? '等待定时执行'
            : '等待执行'
          : isFlashback || isCDC || isMigration || isCreateDB || item?.issue_type === 'redis'
          ? item?.scheduled_at
            ? '等待定时执行'
            : '已自动执行'
          : '等待执行'
    return '未开始'
  }, [item, isDQL, execSkipped, isFlashback, isCDC, isMigration, isCreateDB, dqlExtra, dqlExportStage])

  const scheduledWaitText = useMemo(
    () =>
      item?.issue_type === 'archive' && archiveTicketScheduled(item)
        ? '等待定时执行'
        : item?.scheduled_at
          ? '已预约，等待定时或手动执行'
          : '审批通过后将自动后台执行；若未触发可手动执行',
    [item],
  )

  const execEmptyText = useMemo(() => {
    if (item?.status === 'executed' || item?.status === 'failed' || item?.status === 'stopped') return '暂无数据'
    if (item?.status === 'running') {
      const base = item?.issue_type === 'ddl' ? '已结束的库会显示在这里' : '正在后台执行，完成后自动刷新结果'
      const hint = String(item?.exec_progress?.last_error || '').trim()
      if (!hint) return base
      return `${base}（${hint.length > 180 ? hint.slice(0, 180) + '…' : hint}）`
    }
    return '暂无数据，执行后获取'
  }, [item])

  function clearDetailAccess() {
    setInst(null)
    setNotifyAudits(null)
    setCanApproveFlag(false)
    setCanStop(false)
    setCanTransferFlag(false)
    setComment('')
    setFmtVisible(false)
    setTransferOpen(false)
    setTransferTo(undefined)
    setApproverOptions([])
    setEnvByInstanceId({})
    setEnvByHost({})
    setAccessDomains([])
    envFetchedRef.current.clear()
  }

  function applyDetail(data: any, polling: boolean) {
    const next = data.data
    setItem(next ? { ...next, ddl_match: data.ddl_match, ddl_original_services: data.ddl_original_services } : null)
    if (isDqlFlowOnly(next)) {
      if (!polling || !isDqlFlowOnly(itemRef.current)) clearDetailAccess()
      return
    }
    if (!polling || isDqlFlowOnly(itemRef.current)) {
      setNotifyAudits(Array.isArray(data.notify_audits) ? data.notify_audits : [])
    }
    setCanApproveFlag(data.can_approve === true)
    if (!polling || typeof data.can_stop === 'boolean') setCanStop(Boolean(data.can_stop))
    if (!polling || typeof data.can_transfer === 'boolean') setCanTransferFlag(Boolean(data.can_transfer))
  }

  async function load() {
    const revision = ++detailRevision.current
    const epoch = getAuthEpoch()
    const current = () => detailRevision.current === revision && getAuthEpoch() === epoch
    reloading.current = true
    setLoading(true)
    setLoadError('')
    try {
      const { data } = await api.get('/tickets/' + params.id, { silent: true })
      if (!current()) return
      applyDetail(data, false)
      if (isDqlFlowOnly(data.data)) return
      setInst(null)
      setEnvByInstanceId({})
      envFetchedRef.current = new Set()
      if (data.data?.instance_id) {
        try {
          const instRes = await api.get('/instances/' + data.data.instance_id, { silent: true })
          if (current()) setInst(instRes.data.data || null)
        } catch {
          /* keep empty */
        }
      }
    } catch (err: any) {
      if (!current()) return
      setItem(null)
      clearDetailAccess()
      const status = err?.response?.status
      const msg = err?.response?.data?.message || err?.message || '加载失败'
      const unavailable = impersonating ? '工单不存在或当前租户模式下无权查看' : '工单不存在或已删除'
      setLoadError(status === 404 ? unavailable : msg)
    } finally {
      if (revision === detailRevision.current) {
        reloading.current = false
        setLoading(false)
      }
    }
  }

  async function openTransfer() {
    if (!item) return
    setTransferTo(undefined)
    setApproverOptions([])
    setTransferLoadFailed(false)
    setTransferLoading(true)
    setTransferOpen(true)
    try {
      const snapshot = parseTicketFlow(item.approval_flow)
      if (snapshot) {
        const stage = snapshot.stages[Number(snapshot.current || 0)] || snapshot.stages[0]
        const names = Array.isArray(stage?.approvers) ? stage.approvers : []
        const excluded = new Set([
          String(item.assigned_to || '').toLowerCase(),
          String(item.submitter_name || '').toLowerCase(),
        ])
        setApproverOptions(names.filter((name) => !excluded.has(String(name).toLowerCase())).map((name) => ({ value: name, label: name })))
        return
      }
      const scale = item.issue_type === 'sr_cluster' && ['add_node', 'remove_node', 'restore_node', 'repair_jdk'].includes(JSON.parse(item.sql_content || '{}').action)
      const res = scale ? await api.get('/sr-cluster/approvers')
        : item.issue_type === 'dql' && (dqlPhase === 'dba' || dqlPhase === 'security')
        ? await api.get('/config/dql-approvers')
        : item.issue_type === 'createdb'
        ? await api.get('/create-db/approvers')
        : await api.get('/tickets/target-approvers', {
          params: {
            instance_id: item.instance_id || '',
            db_name: item.db_name || '',
            issue_type: item.issue_type || '',
            ...(item.issue_type === 'redis' ? { domain: item.domain || '' } : {}),
          },
        })
      const payload = res.data
      const dqlSide = item.issue_type === 'dql' && dqlPhase === 'security'
        ? payload?.data?.security
        : item.issue_type === 'dql' && dqlPhase === 'dba'
          ? payload?.data?.dba
          : null
      const list = Array.isArray(dqlSide) ? dqlSide : Array.isArray(payload) ? payload : payload?.data
      if (!Array.isArray(list)) {
        setTransferLoadFailed(true)
        return
      }
      const names: string[] = list
        .map((x: any) => (typeof x === 'string' ? x : x?.name || x?.username))
        .filter(Boolean)
      // 拆分逗号拼接脏数据后并集去重
      const seen = new Set<string>()
      const uniq: string[] = []
      for (const raw of names) {
        for (const part of String(raw).split(/[,，\s]+/)) {
          const n = part.trim()
          if (!n) continue
          const key = n.toLowerCase()
          if (seen.has(key)) continue
          seen.add(key)
          uniq.push(n)
        }
      }
      const excluded = new Set([
        String(item.assigned_to || '').toLowerCase(),
        String(item.submitter_name || '').toLowerCase(),
      ])
      setApproverOptions(
        uniq
          .filter((n) => !excluded.has(n.toLowerCase()))
          .map((n) => ({ value: n, label: n })),
      )
    } catch (e: any) {
      setTransferLoadFailed(true)
      message.error(e?.response?.data?.message || e.message || '加载候选人失败')
    } finally {
      setTransferLoading(false)
    }
  }

  async function submitTransfer() {
    if (!item || !transferTo) {
      message.warning('请选择新审核人')
      return
    }
    setTransferBusy(true)
    try {
      await api.put(`/tickets/${item.id}/assignee`, { assigned_to: transferTo })
      message.success('已更换审核人')
      setTransferOpen(false)
      await load()
    } catch (e: any) {
      message.error(e?.response?.data?.message || e.message)
    } finally {
      setTransferBusy(false)
    }
  }

  function openExport() {
    if (!canStartExport) {
      message.warning(isSubmitter ? '工单通过后才可导出' : '仅限工单发起人可导出')
      return
    }
    if (item?.status === 'running') {
      message.warning('导出进行中，请稍候')
      return
    }
    setFileFormat(String(dqlExtra?.export_format || 'csv'))
    setFmtVisible(true)
  }

  async function doExport() {
    setDownloading(true)
    try {
      const it = itemRef.current
      if (!it?.id) {
        message.error('工单不存在')
        return
      }
      await api.post(`/tickets/${it.id}/export`, { file_format: fileFormat })
      setFmtVisible(false)
      message.success('导出已开始，请查看下载流程进度')
      void load()
    } catch (e: any) {
      if (!e?.response) {
        message.error(e?.message || '导出失败')
      }
    } finally {
      setDownloading(false)
    }
  }

  function pullExportFile() {
    const it = itemRef.current
    if (!it?.id) {
      message.error('工单不存在')
      return
    }
    seedAuthCookie()
    const a = document.createElement('a')
    a.href = dqlExportFileURL(it.id)
    a.rel = 'noopener'
    document.body.appendChild(a)
    a.click()
    a.remove()
    message.success('已交由浏览器下载，刷新页面不影响')
  }

  function promptRejectReason(): Promise<string | null> {
    return new Promise((resolve) => {
      let val = ''
      Modal.confirm({
        title: '驳回',
        content: (
          <div>
            <div style={{ marginBottom: 8 }}>驳回原因</div>
            <Input placeholder="原因" onChange={(e) => (val = e.target.value)} />
          </div>
        ),
        onOk: () => resolve(val || ''),
        onCancel: () => resolve(null),
      })
    })
  }

  function confirmCancel(): Promise<boolean> {
    return new Promise((resolve) => {
      Modal.confirm({
        title: '取消流程',
        content: '确定取消该流程？',
        type: 'warning' as any,
        onOk: () => resolve(true),
        onCancel: () => resolve(false),
      })
    })
  }

  async function act(kind: string) {
    if (!itemRef.current || isDqlFlowOnly(itemRef.current)) return
    setActing(true)
    try {
      const it = itemRef.current
      const stage = it.issue_type === 'client_access_apply' ? { expected_stage: it.exec.flow.current } : {}
      let currentComment = comment
      let okMsg = '已处理'
      if (kind === 'reject') {
        if (!currentComment.trim()) {
          const value = await promptRejectReason()
          if (value === null) {
            return
          }
          currentComment = value || ''
          setComment(currentComment)
        }
        await api.put(`/tickets/${it.id}/reject`, { reason: currentComment, ...stage }, { silent: true })
        if (it.issue_type === 'cdc_sync') {
          message.success('操作成功')
          setComment('')
          goCdcApprovalResult()
          return
        }
      } else if (kind === 'approve') {
        const { data } = await api.put(`/tickets/${it.id}/approve`, stage, { silent: true })
        if (data?.message) okMsg = String(data.message)
        if (it.issue_type === 'cdc_sync') {
          const { data: fresh } = await api.get('/tickets/' + it.id, { silent: true })
          const st = String(fresh?.data?.status || '')
          if (st && st !== 'pending') {
            message.success(okMsg)
            setComment('')
            goCdcApprovalResult()
            return
          }
        }
      } else if (kind === 'cancel') {
        const ok = await confirmCancel()
        if (!ok) {
          return
        }
        await api.put(`/tickets/${it.id}/cancel`, {}, { silent: true })
      } else if (kind === 'execute') {
        await api.post(`/tickets/${it.id}/execute`, {}, { silent: true })
      } else if (kind === 'reopen') {
        okMsg = '已退回待审批'
        await new Promise<void>((resolve, reject) => {
          Modal.confirm({
            title: '重新审批',
            content: '将退回待审批，不会再次执行',
            okText: '重新审批',
            cancelText: '取消',
            onOk: () => resolve(),
            onCancel: () => reject('cancel'),
          })
        })
        await api.put(`/tickets/${it.id}/reopen`, {}, { silent: true })
      } else if (kind === 'stop') {
        let sourceIDs: string[] = []
        try {
          const parsed = JSON.parse(String(it.need_rollback || ''))
          const raw = Array.isArray(parsed?.data_source_ids) ? parsed.data_source_ids : []
          sourceIDs = raw.map((id: any) => String(id || '').trim()).filter(Boolean)
        } catch {
          sourceIDs = []
        }
        const multi = it.issue_type === 'ddl' && sourceIDs.length > 1
        const picked = multi ? stopInstanceIDs.map((id) => String(id || '').trim()).filter(Boolean) : []
        if (multi && picked.length === 0) {
          message.warning('请选择要终止的实例')
          return
        }
        okMsg = multi ? '已终止选中的实例' : '已终止执行'
        await new Promise<void>((resolve, reject) => {
          Modal.confirm({
            title: '终止执行',
            content: multi
              ? '只终止选中的实例。已完成的语句不会回滚，该实例上还没开始的库不再执行。其它实例继续执行。'
              : '已完成的语句不会回滚，将按数据库类型终止当前会话，未开始的步骤不再执行。',
            okText: '终止执行',
            okButtonProps: { danger: true },
            cancelText: '取消',
            onOk: () => resolve(),
            onCancel: () => reject('cancel'),
          })
        })
        const { data } = await api.post(
          `/tickets/${it.id}/stop`,
          multi ? { instance_ids: picked } : {},
          { silent: true },
        )
        if (data?.message) okMsg = String(data.message)
      }
      if (it.issue_type === 'client_access_apply') notifyClientTicketChange('reviewed')
      message.success(okMsg)
      setComment('')
      await load()
    } catch (err: any) {
      if (err !== 'cancel' && err !== 'close') {
        if (['approve', 'reject'].includes(kind) && [403, 404, 409].includes(err.response?.status)) {
          setCanApproveFlag(false)
          await load()
        }
        message.error(err.response?.data?.message || err.message || '操作失败')
      }
    } finally {
      setActing(false)
    }
  }

  const detailTabActive = !!params.id && activeKey.split('?')[0] === `/ops/tickets/${params.id}`
  useEffect(() => {
    if (!detailTabActive) return
    setCanApproveFlag(false)
    void load()
    return () => { detailRevision.current++ }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [detailTabActive, params.id])

  // 待审批、已通过、执行中时静默刷新，终态后停止。页签切走或浏览器在后台时不请求。
  const detailLive = waitingForDelivery(item) || item?.status === 'pending' || item?.status === 'approved' || item?.status === 'running'
  useEffect(() => {
    if (!detailLive || !detailTabActive || !params.id) return
    let timer = 0
    let stopped = false
    let polling = false
    const stillLive = (status: unknown) =>
      status === 'pending' || status === 'approved' || status === 'running'
    const tick = async () => {
      // 审批后的重载优先，旧轮询不得恢复完整详情或覆盖新的权限。
      if (polling || reloading.current) return
      polling = true
      const revision = detailRevision.current
      const epoch = getAuthEpoch()
      const current = () => !stopped && revision === detailRevision.current && epoch === getAuthEpoch()
      try {
        const { data } = await api.get('/tickets/' + params.id, { silent: true })
        if (!current()) return
        const next = data.data
        if (!next) return
        applyDetail(data, true)
        if (!stillLive(next.status) && !waitingForDelivery(next)) {
          window.clearInterval(timer)
          timer = 0
        }
      } catch (err: any) {
        if (current() && [401, 403, 404].includes(err.response?.status)) {
          clearDetailAccess()
          setItem(null)
          setLoadError('工单不存在或已无权查看')
        }
      } finally {
        polling = false
      }
    }
    const start = (immediate: boolean) => {
      window.clearInterval(timer)
      timer = 0
      if (stopped || document.visibilityState === 'hidden') return
      if (immediate) void tick()
      timer = window.setInterval(() => {
        void tick()
      }, 3000)
    }
    start(false)
    const onVis = () => {
      if (document.visibilityState === 'hidden') {
        window.clearInterval(timer)
        timer = 0
        return
      }
      start(true)
    }
    document.addEventListener('visibilitychange', onVis)
    return () => {
      stopped = true
      window.clearInterval(timer)
      document.removeEventListener('visibilitychange', onVis)
    }
  }, [detailLive, detailTabActive, params.id])

  // 切换工单时清空环境映射，避免串单
  useEffect(() => {
    envFetchedRef.current = new Set()
    setEnvByInstanceId({})
    setEnvByHost({})
    setAccessDomains([])
  }, [params.id])

  // 多实例执行结果：优先 access-domain.env_code，其次 instance.idc；禁止用主实例环境冒充其它实例
  useEffect(() => {
    let cancelled = false
    async function fillEnvByInstance() {
      // 平台资源申请执行记录里的 id 可能是库/资源 ID，勿按实例去拉
      if (item?.issue_type === 'resource_apply' || item?.issue_type === 'client_access_apply') return
      const needDomains = SQL_TYPES.has(item?.issue_type)
      if (!neededInstanceIds.length && !needDomains) return

      let domains: AccessDomainRow[] = []
      if (needDomains) {
        try {
          const res = await api.get('/access-domains', { silent: true })
          domains = Array.isArray(res.data?.data) ? res.data.data : []
        } catch {
          domains = []
        }
        if (cancelled) return
        setAccessDomains(domains)
        const hostMap: Record<string, string> = {}
        for (const r of domains) {
          const key = normalizeExecHost(String(r.domain || ''))
          const e = String(r.env_code || '').trim()
          if (key && e) hostMap[key] = e
        }
        setEnvByHost(hostMap)
      }

      const nextSeed: Record<string, string> = {}
      if (inst?.id && inst?.idc) {
        const id = String(inst.id).trim()
        const idc = String(inst.idc).trim()
        if (id && idc) {
          nextSeed[id] = idc
          envFetchedRef.current.add(id)
        }
      }

      const missing = neededInstanceIds.filter((id) => !envFetchedRef.current.has(id))
      for (const id of missing) envFetchedRef.current.add(id)

      const fetched = await Promise.all(
        missing.map(async (id) => {
          try {
            const res = await api.get('/instances/' + id, { silent: true })
            const idc = String(res.data?.data?.idc || '').trim()
            return idc ? ([id, idc] as const) : null
          } catch {
            return null
          }
        }),
      )
      if (cancelled) return

      // access-domain.env_code 覆盖 idc（按提交时的 data_sources）
      const domainOverride: Record<string, string> = {}
      try {
        const parsed = JSON.parse(String(item?.need_rollback || '') || '{}')
        const sources = Array.isArray(parsed?.data_sources) ? parsed.data_sources : []
        for (const s of sources) {
          const iid = String(s?.instance_id || '').trim()
          const e = envCodeForSource(domains, iid, String(s?.domain || ''))
          if (iid && e) domainOverride[iid] = e
        }
      } catch {
        /* ignore */
      }
      for (const id of neededInstanceIds) {
        if (domainOverride[id]) continue
        const hit = domains.find(
          (r) => String(r.instance_id || '').trim() === id && String(r.env_code || '').trim(),
        )
        if (hit) domainOverride[id] = String(hit.env_code).trim()
      }

      setEnvByInstanceId((prev) => {
        let changed = false
        const next = { ...prev }
        for (const [id, idc] of Object.entries(nextSeed)) {
          if (next[id] !== idc) {
            next[id] = idc
            changed = true
          }
        }
        for (const pair of fetched) {
          if (!pair) continue
          const [id, idc] = pair
          if (next[id] !== idc) {
            next[id] = idc
            changed = true
          }
        }
        for (const [id, e] of Object.entries(domainOverride)) {
          if (next[id] !== e) {
            next[id] = e
            changed = true
          }
        }
        return changed ? next : prev
      })
    }
    fillEnvByInstance()
    return () => {
      cancelled = true
    }
  }, [neededInstanceIds, inst, item?.issue_type, item?.need_rollback, params.id])

  return (
    <div className="review-page">
      <div className="back-row">
        <button type="button" className="back-link" onClick={backToTicketList}>
          ← 返回工单列表
        </button>
        {item?.issue_type === 'ddl' && (
          <Button type="link" onClick={() => navigate('/ops/ddl-release?ticket=' + encodeURIComponent(item.ticket_no))}>查看关联版本</Button>
        )}
      </div>
      {item?.ddl_match?.analysis && <PublicationReport key={JSON.stringify([params.id, getAuthEpoch()])} collapsible a={item.ddl_match.analysis} />}
      {item?.ddl_match && <TicketPublicationScope
        key={JSON.stringify([params.id, getAuthEpoch(), detailTabActive])} match={item.ddl_match} />}
      {!item && loading ? (
        <div style={{ padding: '48px 0', textAlign: 'center' }}>
          <Spin />
        </div>
      ) : null}
      {!item && !loading && loadError ? (
        <Alert
          type="warning"
          showIcon
          style={{ margin: '16px 0' }}
          message={loadError}
          action={
            <Button size="small" type="link" onClick={backToTicketList}>
              关闭并返回列表
            </Button>
          }
        />
      ) : null}
      {item?.issue_type === 'client_access_apply' ? (
        <ClientAccessTicket item={item} canApprove={canApproveFlag} acting={acting} act={act} />
      ) : item && (
        <div className="review-split">
          <aside className="review-aside">
            <div className="meta-head">
              <div>
                <div className="meta-label">工作流名称：</div>
                <div className="meta-value">{workflowName}</div>
              </div>
              <Button type="primary" size="small" disabled={flowOnly || !canCancel} onClick={() => act('cancel')}>
                取消流程
              </Button>
            </div>
            <div className="meta-block">
              <div className="meta-label">发起时间：</div>
              <div className="meta-value">{fmtTime(item.created_at)}</div>
            </div>
            <div className="meta-block">
              <div className="meta-label">发起人</div>
              <div className="user-card">
                <Avatar size={36} className="user-avatar">
                  {userInitial(item.submitter_name)}
                </Avatar>
                <div>
                  <div className="user-name">{item.submitter_name || '-'}</div>
                  <div className="user-sub">提交人</div>
                </div>
              </div>
            </div>

            {!flowOnly && (
              <SqlVersionPanel
                issueId={item.id}
                issueType={item.issue_type}
                status={item.status}
                submitter={item.submitter_name || ''}
                me={String(me.username || '')}
                sql={item.sql_content || ''}
                onRevised={() => window.location.reload()}
              />
            )}
            <div className="meta-label">执行流程</div>
            {!flowOnly && item.issue_type === 'dql' && item.approval_flow ? (
              <DqlFlowNotice extra={dqlExtra} />
            ) : null}
            {approvalCards.map((step) => {
              const { state } = step
              const cardClass =
                state === 'active' ? 'is-active' : state === 'danger' ? 'is-danger' : state === 'done' ? 'is-done' : 'is-wait'
              const isCurrent = state === 'active' && item.status === 'pending'
              const displayUser = isCurrent
                ? (item.assigned_to || step.user)
                : (step.rejectedBy || step.approvedBy || step.user)
              const designated = String(step.user || item.assigned_to || '')
              const legacy = [...proxyApprovals].reverse().find((row) => !row.forUser)
              const acted = String(step.approvedBy || step.rejectedBy || '').toLowerCase()
              const proxy = proxyForStep(
                proxyApprovals,
                designated,
                !isDQL || (!!legacy && acted === legacy.actor.toLowerCase()),
              )
              return (
                <div key={step.key} className={`flow-card ${cardClass}`}>
                  <div className="flow-card-head">{step.title}</div>
                  <div className="flow-card-body">
                    {isCurrent && !flowOnly ? (
                      <>
                        <div className="approver-line">
                          审批人员：{item.assigned_to || step.user || '-'}
                          {canTransfer && (
                            <Button type="link" size="small" style={{ padding: '0 0 0 8px' }} onClick={() => { void openTransfer() }}>
                              更换审核人
                            </Button>
                          )}
                        </div>
                        <div className="timeout-hint">提交后超过 8 小时未审核完成，系统将自动取消</div>
                        {execErrorText ? (
                          <div className="user-sub exec-fail-msg" title={execErrorText}>上次执行失败：{execErrorText}</div>
                        ) : null}
                        <div className="remark-box">
                          <div className="remark-label">附言：</div>
                          <Input.TextArea
                            value={comment}
                            onChange={(e) => setComment(e.target.value)}
                            rows={3}
                            placeholder="请输入附言"
                          />
                          <div className="remark-actions">
                            <Button
                              danger
                              size="small"
                              disabled={!canApprove}
                              loading={acting}
                              onClick={() => act('reject')}
                            >
                              驳回
                            </Button>
                            <Button
                              type="primary"
                              size="small"
                              disabled={!canApprove}
                              loading={acting}
                              onClick={() => act('approve')}
                            >
                              通过
                            </Button>
                          </div>
                        </div>
                      </>
                    ) : (
                      <>
                        <div className="approve-result">
                          <div className="user-card compact">
                            <Avatar size={28}>{userInitial(displayUser)}</Avatar>
                            <span>{displayUser || '-'}</span>
                          </div>
                          {state === 'danger' ? (
                            <span className="status-text danger">
                              {item.status === 'canceled' ? '已取消' : '已驳回'}
                            </span>
                          ) : state === 'done' ? (
                            <span className="status-text success">已通过</span>
                          ) : (
                            <span className="status-text muted">{flowOnly && state === 'wait' ? '未开始' : '待审批'}</span>
                          )}
                        </div>
                        {proxy ? <div className="user-sub">{proxyApprovalText(proxy)}</div> : null}
                        {flowOnly && acted && acted !== designated.toLowerCase() && (
                          <div className="user-sub">指定审批人：{designated}</div>
                        )}
                        {state === 'danger' && item.reject_reason && (
                          <div className="remark-text">附言：{item.reject_reason}</div>
                        )}
                      </>
                    )}
                  </div>
                </div>
              )
            })}

            {showExecCard && !flowOnly && (
              <div className={`flow-card ${execCardClass}`}>
                <div className="flow-card-head">执行操作</div>
                {isFlashback ? (
                  <div className="flow-card-body exec-body">
                    <div className="exec-wait">{flashbackExecText}</div>
                    {flashbackTaskID && (
                      <Button
                        type="primary"
                        size="small"
                        onClick={() => navigate('/ops/flashback/history/' + flashbackTaskID)}
                      >
                        查看闪回任务
                      </Button>
                    )}
                  </div>
                ) : isCDC ? (
                  <div className="flow-card-body exec-body">
                    <div className="exec-wait">{cdcExecText}</div>
                    {cdcTaskID && (
                      <Button
                        type="primary"
                        size="small"
                        onClick={() => navigate('/ops/cdc/' + cdcTaskID)}
                      >
                        查看 CDC 任务
                      </Button>
                    )}
                  </div>
                ) : isMigration ? (
                  <div className="flow-card-body exec-body">
                    <div className="exec-wait">{migrationExecText}</div>
                    {migrationTaskID && (
                      <Button
                        type="primary"
                        size="small"
                        onClick={() => navigate('/ops/migration/' + migrationTaskID)}
                      >
                        查看迁移任务
                      </Button>
                    )}
                  </div>
                ) : isDQL ? (
                  <div className="flow-card-body download-body">
                    {showDqlExportPipeline && (
                      <div className="download-pipeline">
                        <div className="download-pipeline-head">
                          <div className="download-pipeline-title">下载流程</div>
                          {dqlExportExecutorLine ? (
                            <div
                              className={`download-pipeline-executor ${dqlExportExecutorLine.kind === 'local' ? 'is-local' : ''}`}
                              title={dqlExportExecutorLine.text}
                            >
                              {dqlExportExecutorLine.text}
                            </div>
                          ) : null}
                        </div>
                        <div className="download-pipeline-list" role="list">
                          {dqlExportVisibleSteps.map((step, idx) => {
                            const st = dqlExportStepStatus(
                              step.key,
                              dqlExportStage,
                              dqlExportVia,
                              String(item.status || ''),
                            )
                            const rowClass =
                              st === 'finish'
                                ? 'is-ok'
                                : st === 'process'
                                  ? 'is-current'
                                  : st === 'error'
                                    ? 'is-fail'
                                    : 'is-wait'
                            return (
                              <div key={step.key} className="download-pipeline-row">
                                {idx > 0 ? (
                                  <div className="download-pipeline-wrap" aria-hidden>
                                    ↓
                                  </div>
                                ) : null}
                                <div role="listitem" className={`download-pipeline-item ${rowClass}`}>
                                  <span className="download-pipeline-dot" aria-hidden>
                                    {st === 'finish' ? '✓' : st === 'error' ? '!' : idx + 1}
                                  </span>
                                  <span className="download-pipeline-label">
                                    {idx === 0 ? (
                                      <>
                                        <span className="download-pipeline-start">起</span>
                                        {step.title}
                                      </>
                                    ) : (
                                      step.title
                                    )}
                                  </span>
                                </div>
                              </div>
                            )
                          })}
                        </div>
                        {item.status === 'running' && (
                          <div className="download-hint">
                            当前：{dqlExportStageLabel(dqlExportStage)}
                            {item.exec_progress?.last_error
                              ? ` · ${String(item.exec_progress.last_error).slice(0, 120)}`
                              : ''}
                          </div>
                        )}
                      </div>
                    )}
                    <div className="download-row">
                      <span
                        className={
                          item.status === 'executed'
                            ? 'status-text success'
                            : item.status === 'failed'
                              ? 'status-text danger'
                              : item.status === 'running'
                                ? 'exec-wait'
                                : 'exec-wait'
                        }
                      >
                        {item.status === 'executed'
                          ? '文件就绪'
                          : item.status === 'failed'
                            ? '导出失败'
                            : item.status === 'running'
                              ? '导出进行中…'
                              : '确认格式后开始导出'}
                      </span>
                      {canPullExportFile && (
                        <Button type="primary" onClick={pullExportFile}>
                          下载文件
                        </Button>
                      )}
                      <Button
                        type={canPullExportFile ? 'default' : 'primary'}
                        disabled={!canStartExport || item.status === 'running'}
                        loading={downloading}
                        onClick={openExport}
                      >
                        {item.status === 'executed' || item.status === 'failed' ? '重新导出' : '导出'}
                      </Button>
                    </div>
                    {item.status === 'failed' && dqlExtra?.export_error ? (
                      <div className="download-err">{String(dqlExtra.export_error)}</div>
                    ) : null}
                    {item.status === 'executed' ? (
                      <div className="download-hint">
                        {dqlExtra?.export_file
                          ? `${dqlExtra.export_file}${dqlExtra.export_bytes ? ` · ${dqlExtra.export_bytes} 字节` : ''}`
                          : fmtTime(item.updated_at)}
                        {' · 可重新导出无需重审 · 下载由浏览器接管，刷新不影响'}
                      </div>
                    ) : item.status === 'running' ? (
                      <div className="download-hint">后台导出中，完成后可下载文件</div>
                    ) : (
                      <div className="download-hint">仅限工单发起人可导出/下载</div>
                    )}
                  </div>
                ) : (
                  <div className="flow-card-body exec-body">
                    {item.status === 'running' && isClusterChange ? (
                      <>
                        <div className="exec-wait">集群变更执行中…</div>
                        <div className="user-sub">{execObj?.summary || '等待变更结束后同步最终状态'}</div>
                        {canStop ? (
                          <Button danger size="small" loading={acting} onClick={() => act('stop')}>
                            终止执行
                          </Button>
                        ) : null}
                      </>
                    ) : item.status === 'running' && multiDDLStop ? (
                      <div className="exec-running">
                        <div className="exec-wait">{ddlProgress?.title || '正在后台执行，请勿重复点击'}</div>
                        {ddlProgress ? (
                          <Progress
                            percent={ddlProgress.percent}
                            status="active"
                            showInfo={!ddlProgress.indeterminate}
                          />
                        ) : null}
                        {ddlCurrentLine ? <div className="user-sub">{ddlCurrentLine}</div> : <div className="user-sub">页面将自动刷新执行结果</div>}
                        {canStop ? (
                          <div className="exec-stop">
                            <Checkbox.Group
                              value={stopInstanceIDs}
                              options={ddlStopChoices}
                              onChange={(values) => setStopInstanceIDs(values.map((v) => String(v)))}
                            />
                            <div className="exec-stop-row">
                              <Button
                                danger
                                size="small"
                                loading={acting}
                                disabled={stopInstanceIDs.length === 0}
                                onClick={() => act('stop')}
                              >
                                终止执行
                              </Button>
                              {stopInstanceIDs.length === 0 ? (
                                <span className="user-sub">勾选要终止的实例</span>
                              ) : null}
                            </div>
                          </div>
                        ) : null}
                      </div>
                    ) : item.status === 'running' ? (
                      <>
                        <div className="exec-wait">{ddlProgress?.title || '正在后台执行，请勿重复点击'}</div>
                        {ddlProgress ? (
                          <Progress
                            percent={ddlProgress.percent}
                            status="active"
                            showInfo={!ddlProgress.indeterminate}
                            style={{ margin: '8px 0' }}
                          />
                        ) : null}
                        {ddlProgress?.sub ? <div className="user-sub">{ddlProgress.sub}</div> : <div className="user-sub">页面将自动刷新执行结果</div>}
                        {canStop ? (
                          <Button danger size="small" loading={acting} onClick={() => act('stop')}>
                            终止执行
                          </Button>
                        ) : null}
                      </>
                    ) : item.status === 'stopped' ? (
                      <>
                        <div className="status-text danger">已终止</div>
                        <div className="user-sub">{execSummary || fmtTime(item.updated_at)}</div>
                        <Button type="primary" size="small" loading={acting} onClick={() => act('reopen')}>
                          重新审批
                        </Button>
                      </>
                    ) : item.status === 'approved' ? (
                      <>
                        <div className="exec-wait">{scheduledWaitText}</div>
                        <Button
                          type="primary"
                          size="small"
                          loading={acting}
                          onClick={() => act('execute')}
                        >
                          立即执行
                        </Button>
                      </>
                    ) : item.status === 'failed' ? (
                      <>
                        <div className="status-text danger">执行失败</div>
                        {execObj?.summary && execObj.summary !== execErrorText ? (
                          <div className="user-sub">{execObj.summary}</div>
                        ) : null}
                        <div className="user-sub exec-fail-msg" title={execErrorText}>
                          {execErrorText || fmtTime(item.updated_at)}
                        </div>
                        <Button
                          type="primary"
                          size="small"
                          loading={acting}
                          onClick={() => act('reopen')}
                        >
                          重新审批
                        </Button>
                      </>
                    ) : item.status === 'executed' ? (
                      <>
                        <div className="status-text success">
                          {execSkipped ? '已跳过连库执行' : '执行完成'}
                        </div>
                        <div className="user-sub">{execSummary || fmtTime(item.updated_at)}</div>
                      </>
                    ) : null}
                    {clusterChangeLink && (
                      <Button size="small" onClick={() => navigate(clusterChangeLink)}>
                        查看变更日志
                      </Button>
                    )}
                  </div>
                )}
              </div>
            )}

            <div className="wf-title">工作流</div>
            <div className="wf-graph">
              {workflowSteps.map((step, idx, arr) => {
                const { state } = step
                const nodeClass =
                  state === 'active' ? 'is-current' : state === 'danger' ? 'is-fail' : state === 'done' ? 'is-ok' : 'is-idle'
                const designated = String(step.user || (!isDQL ? item.assigned_to : '') || '')
                const proxy = state === 'active' ? null : proxyForStep(proxyApprovals, designated, !isDQL)
                const subBase =
                  state === 'active' ? '待审批' : state === 'danger'
                    ? (item.status === 'canceled' ? '已取消' : '已驳回')
                    : state === 'done' ? '已通过' : '未开始'
                const sub = proxy ? `${subBase} · ${proxyApprovalText(proxy)}` : subBase
                return (
                  <React.Fragment key={step.key}>
                    {idx > 0 ? <div className="wf-line" /> : null}
                    <div className={`wf-node ${nodeClass}`}>
                      <div className="wf-dot" />
                      <div>
                        <div className="wf-name">{step.title}</div>
                        <div className="wf-sub">{sub}</div>
                      </div>
                    </div>
                    {idx === arr.length - 1 ? (
                      <>
                        <div className="wf-line" />
                        <div className={`wf-node ${wfExecClass}`}>
                          <div className="wf-dot" />
                          <div>
                            <div className="wf-name">执行操作</div>
                            <div className="wf-sub">{wfExecSub}</div>
                          </div>
                        </div>
                      </>
                    ) : null}
                  </React.Fragment>
                )
              })}
            </div>
          </aside>

          <section className="review-main">
            {notifySummary && (item?.issue_type !== 'sr_cluster' || item.status === 'pending') ? (
              <Alert type={notifySummary.type} showIcon style={{ marginBottom: 12 }} message={notifySummary.text} />
            ) : null}
            <div className="sec-title">申请信息</div>
            <Descriptions column={1} bordered className="apply-desc">
              {applyFields.map((f) => (
                <Descriptions.Item key={f.key} label={f.label} span={f.span}>
                  {f.kind === 'type-tag' ? (
                    <Tag color="processing">{f.value}</Tag>
                  ) : f.kind === 'db-tag' ? (
                    <DatabaseTextBlock value={String(f.value || '')} />
                  ) : f.kind === 'sql' ? (
                    <div>
                      {sqlStatementCount > 0 ? (
                        <div className="user-sub" style={{ marginBottom: 8 }}>
                          共 {sqlStatementCount} 条语句（按分号拆分）
                          {shouldHintLineVsStatement(sqlLineApprox, sqlStatementCount)
                            ? `；${lineVsStatementHint(sqlLineApprox, sqlStatementCount)}`
                            : ''}
                        </div>
                      ) : null}
                      <CollapsibleSqlBlock value={f.value} />
                      {isDQL && item?.id ? <DqlDataPreview ticketId={String(item.id)} /> : null}
                    </div>
                  ) : f.kind === 'dns-diff' ? (
                    <DnsChangeDiff rows={payloadRows(f.value).rows} />
                  ) : f.kind === 'schedule' ? (
                    <Tag color="warning">{f.value}</Tag>
                  ) : f.kind === 'dml-source' ? (
                    <DmlSourceInfo value={f.value} />
                  ) : f.kind === 'ddl-sources' ? (
                    <DDLSourceList sources={Array.isArray(f.value) ? f.value.map(String) : []} />
                  ) : f.kind === 'pre' ? (
                    <div style={{ whiteSpace: 'pre-wrap' }}>{f.value}</div>
                  ) : (
                    <span>{f.value}</span>
                  )}
                </Descriptions.Item>
              ))}
            </Descriptions>

            {isClusterChange && showExecCard && (
              <>
                <div className="sec-title mt">
                  集群变更步骤
                  {execObj?.change_id ? (
                    <span className="user-sub" style={{ marginLeft: 8, fontWeight: 400 }}>
                      change_id {String(execObj.change_id).slice(0, 8)}
                    </span>
                  ) : null}
                </div>
                <div className="impact-card">
                  {execFailed && execErrorText ? (
                    <Alert type="error" showIcon style={{ marginBottom: 8 }} message={execErrorText} />
                  ) : null}
                  <ResponsiveTable
                    dataSource={execRecords}
                    bordered
                    size="small"
                    rowKey={(r: any, i) => String(r?.order ?? i)}
                    pagination={false}
                    locale={{ emptyText: execEmptyText }}
                    columns={[
                      { title: '#', dataIndex: 'order', width: 56 },
                      { title: '步骤', dataIndex: 'sql', onCell: () => ({ style: { minWidth: 220 } }) },
                      {
                        title: '状态',
                        dataIndex: 'status',
                        width: 100,
                        render: (s: string) => (
                          <Tag color={s === 'success' ? 'success' : s === 'failed' ? 'error' : s === 'running' ? 'processing' : 'default'}>
                            {s || '-'}
                          </Tag>
                        ),
                      },
                      { title: '开始', dataIndex: 'started_at', width: 260, render: (v: string) => formatTicketTime(v, true) },
                      { title: '结束', dataIndex: 'ended_at', width: 260, render: (v: string) => formatTicketTime(v, true) },
                      {
                        title: '错误',
                        dataIndex: 'error_message',
                        render: (v: string) => (v ? <pre className="cluster-step-err">{v}</pre> : '-'),
                      },
                    ]}
                  />
                </div>
              </>
            )}

            {showSqlImpact && (
              <>
                {ddlCurrentLine ? <div className="user-sub" style={{ marginTop: 16 }}>{ddlCurrentLine}</div> : null}
                <div className="sec-title mt">执行SQL影响</div>
                <div className="impact-card">
                  <DdlExecImpact
                    records={displayExecRecords}
                    env={dbEnv}
                    envByInstanceId={envByInstanceId}
                    envByHost={envByHost}
                    fallbackDb={item?.db_name}
                    fallbackHost={inst?.host}
                    execMessage={isExecRunning ? '' : execErrorText}
                    execSuccess={isExecRunning || execStopped ? undefined : execSuccess}
                    execFailed={isExecRunning || execStopped ? false : execFailed}
                    bannerTitle={
                      isExecRunning && ddlProgress
                        ? Number(item?.exec_progress?.total || 0) > 1
                          ? `执行中，已完成 ${item.exec_progress?.done || 0}/${item.exec_progress?.total} 个库`
                          : ddlProgress.title
                        : undefined
                    }
                    rollbackSummary={
                      isExecRunning || !execObj?.rolled_back ? '' : String(execObj?.summary || '')
                    }
                    emptyText={execEmptyText}
                    successCount={
                      isExecRunning ? undefined : Number(execObj?.success_count)
                    }
                    statementCount={
                      isExecRunning ? undefined : Number(execObj?.statement_count)
                    }
                    compacted={isExecRunning ? false : Boolean(execObj?.compacted)}
                  />
                </div>
              </>
            )}
          </section>
        </div>
      )}

      <Modal
        open={fmtVisible}
        title="选择下载格式"
        width={420}
        destroyOnClose
        onCancel={() => setFmtVisible(false)}
        footer={[
          <Button key="cancel" onClick={() => setFmtVisible(false)}>
            取消
          </Button>,
          <Button key="ok" type="primary" loading={downloading} onClick={doExport}>
            确认
          </Button>,
        ]}
      >
        <div className="fmt-label">请选择导出格式：</div>
        <Select
          value={fileFormat}
          onChange={(v) => setFileFormat(v)}
          style={{ width: '100%' }}
          options={[
            { label: 'CSV', value: 'csv' },
            { label: 'JSON', value: 'json' },
            { label: 'SQL', value: 'sql' },
          ]}
        />
      </Modal>

      <Modal
        open={transferOpen}
        title="更换审核人"
        destroyOnClose
        confirmLoading={transferBusy}
        onCancel={() => setTransferOpen(false)}
        onOk={() => { void submitTransfer() }}
        okText="确认更换"
        okButtonProps={{ disabled: transferLoading || approverOptions.length === 0 }}
      >
        <div style={{ marginBottom: 8 }}>当前审核人：{item?.assigned_to || '-'}</div>
        {!transferLoading && transferLoadFailed && (
          <Alert
            type="warning"
            showIcon
            style={{ marginBottom: 8 }}
            message="候选人加载失败，请重试"
            action={<Button size="small" type="link" onClick={() => { void openTransfer() }}>重试</Button>}
          />
        )}
        {!transferLoading && !transferLoadFailed && approverOptions.length === 0 && (
          <Alert
            type="info"
            showIcon
            style={{ marginBottom: 8 }}
            message={
              item?.issue_type === 'redis'
                ? '暂无其他候选人，请到「域名管理」为该 Redis 域名配置审核人'
                : '暂无其他候选人，请联系管理员在实例/库上配置审批人'
            }
          />
        )}
        <Select
          showSearch
          allowClear
          loading={transferLoading}
          disabled={transferLoading || approverOptions.length === 0}
          placeholder="选择新审核人"
          style={{ width: '100%' }}
          options={approverOptions}
          value={transferTo}
          onChange={(v) => setTransferTo(v)}
          filterOption={(input, opt) => String(opt?.label || '').toLowerCase().includes(input.toLowerCase())}
        />
      </Modal>
    </div>
  )
}
