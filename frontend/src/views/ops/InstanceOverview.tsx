import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { Button, Input, Modal, Progress, Select, Space, Table, Tag, Tooltip, message } from 'antd'
import type { ColumnsType } from 'antd/es/table'
import type { EChartsCoreOption } from 'echarts'
import { useNavigate } from 'react-router-dom'
import api from '../../api/request'
import ChartBox from '../dashboard/ChartBox'
import HostDiskAnalysis from './HostDiskAnalysis'
import PgStorageAnalysis from './PgStorageAnalysis'
import { groupInstanceTypes, parseInstanceTypes, type InstanceTypeOption } from '../../utils/instanceTypes'
import './InstanceOverview.css'

type CpuPoint = { t?: number; v?: number }

type Sample = {
  reachable?: boolean
  partial?: boolean
  error_kind?: string
  error?: string
  version?: string
  role?: string
  uptime_sec?: number
  conn_used?: number
  conn_max?: number
  mem_used?: number
  mem_max?: number
  lag_bytes?: number
  lag_known?: boolean
  lag_seconds?: number
  lag_sec_known?: boolean
  hit_rate?: number
  hit_known?: boolean
  data_bytes?: number
  data_known?: boolean
  storage_rate?: number
  storage_rate_known?: boolean
  disk_bytes?: number
  disk_known?: boolean
  disk_used_rate?: number
  disk_used_known?: boolean
  tablet_count?: number
  tablet_known?: boolean
  fe_alive?: number
  fe_total?: number
  be_alive?: number
  be_total?: number
  be_decommissioning?: boolean
  storage_hot_host?: string
  cpu_rate?: number
  cpu_known?: boolean
  cpu_series?: CpuPoint[]
  collected_at?: string
}

type Row = {
  id: string
  name: string
  db_type: string
  host: string
  port: number
  env_id: string
  env_name: string
  collectable: boolean
  domain?: string
  app?: string
  sample?: Sample
  host_info?: HostInfo
}

type HostInfo = {
  disk_source?: string
  disk_match?: string
  disk_attempt?: string
  disk_error?: string
  disk_stale?: boolean
  mounts?: { path: string; device: string; size: number; avail: number }[]
  cloud_matched?: boolean
  cloud_status?: string
  cpu?: number
  memory_mb?: number
  system_disk_gb?: number
  data_disk_gb?: number
  data_disks?: { gb?: number; type?: string }[]
  data_used_rate?: number
  data_used_known?: boolean
  data_used_bytes?: number
  data_size_bytes?: number
  sys_used_rate?: number
  sys_used_known?: boolean
  sys_used_bytes?: number
  sys_size_bytes?: number
  collected_at?: string
}

function isHostEngine(t: string) {
  const n = t.trim().toLowerCase()
  return n === 'host' || n === 'os' || n === '主机'
}

const HOST_STATUS: Record<string, { text: string; cls: string }> = {
  running: { text: '运行中', cls: 'ok' },
  stopped: { text: '已关机', cls: 'danger' },
  offline: { text: '已下线', cls: 'danger' },
  changing: { text: '变更中', cls: 'warn' },
}

function hostStatus(h?: HostInfo) {
  const st = String(h?.cloud_status || '').toLowerCase()
  if (!h?.cloud_matched || !st) return null
  return HOST_STATUS[st] || { text: st, cls: 'muted' }
}

function gbText(gb?: number) {
  return gb ? `${gb} GB` : '—'
}

function dataDisks(h?: HostInfo) {
  return (h?.data_disks || []).filter((d) => (d.gb || 0) > 0)
}

function dataDiskText(h?: HostInfo) {
  const disks = dataDisks(h)
  if (disks.length) return disks.map((d) => `${d.gb} GB`).join('、')
  return gbText(h?.data_disk_gb)
}

function dataDiskTip(h?: HostInfo) {
  const disks = dataDisks(h)
  if (disks.length < 2) return ''
  const total = disks.reduce((n, d) => n + (d.gb || 0), 0)
  const detail = disks.map((d) => (d.type ? `${d.gb} GB ${d.type}` : `${d.gb} GB`)).join('、')
  return `合计 ${total} GB（${detail}）`
}

function memGbText(mb?: number) {
  if (!mb) return '—'
  const gb = Math.round((mb / 1024) * 10) / 10
  return `${Number.isInteger(gb) ? gb : gb.toFixed(1)} GB`
}

function hostStale(h?: HostInfo) {
  return h?.disk_stale || stale(h)
}

function diskStatus(h?: HostInfo) {
  return h?.disk_error || (hostStale(h) ? '采样已过期' : !h?.collected_at ? '未采集' : '')
}

function hostLevel(pct: number) {
  return pct >= 90 ? 'danger' : pct >= 80 ? 'warn' : 'ok'
}

export function HostDiskCell({ h, system = false }: { h?: HostInfo; system?: boolean }) {
  const pct = system ? hostSysPct(h) : hostDiskPct(h)
  const mounts = h?.mounts?.filter((m) => (m.path === '/') === system) || []
  const status = diskStatus(h)
  const known = system ? h?.sys_used_known : h?.data_used_known
  const previous = system ? h?.sys_used_rate : h?.data_used_rate
  const shortStatus = status === '仅发现其他监控，缺少主机指标' ? '缺少主机指标' : status
  const empty = shortStatus || (system ? '缺少根分区指标' : '未发现独立数据盘')
  const detail = (
    <div>
      {status && <div>{status}</div>}
      {h?.disk_source && <div>监控实例 {h.disk_source} · {h.disk_match}</div>}
      {h?.disk_attempt && <div>最近尝试 {new Date(h.disk_attempt).toLocaleString()}</div>}
      {h?.collected_at && <div>采样时间 {new Date(h.collected_at).toLocaleString()}</div>}
      {mounts.map((m) => (
        <div key={m.device}>
          <strong>{m.path} · {m.device}</strong> {((1 - m.avail / m.size) * 100).toFixed(1)}%
          <div>已用 {bytesText(m.size - m.avail)} / 总量 {bytesText(m.size)} · 可用 {bytesText(m.avail)}</div>
        </div>
      ))}
    </div>
  )
  return (
    <Tooltip title={status || mounts.length ? detail : null}>
      <div>
        {pct != null ? <RateCell pct={pct} host /> : (
          <span className="ov-muted">{known ? `历史 ${(previous ?? 0).toFixed(1)}%` : empty}</span>
        )}
        {pct != null && mounts.length > 1 && <div>单盘最高 {Math.max(...mounts.map((m) => (1 - m.avail / m.size) * 100)).toFixed(1)}%</div>}
      </div>
    </Tooltip>
  )
}

function hostDiskPct(h?: HostInfo) {
  return !hostStale(h) && h?.data_used_known ? h.data_used_rate ?? 0 : null
}

function hostSysPct(h?: HostInfo) {
  return !hostStale(h) && h?.sys_used_known ? h.sys_used_rate ?? 0 : null
}

const HOST_DISK_TAGS = ['数据盘偏高', '系统盘偏高']

function hostTags(row: Row) {
  const h = row.host_info
  const tags: string[] = []
  const st = String(h?.cloud_status || '').toLowerCase()
  if (st === 'stopped' || st === 'offline') tags.push(HOST_STATUS[st].text)
  const pct = hostDiskPct(h)
  if (pct != null && pct >= 80) tags.push('数据盘偏高')
  const sys = hostSysPct(h)
  if (sys != null && sys >= 80) tags.push('系统盘偏高')
  return tags
}

type CollectState = { host_total?: number; host_failed?: number; finished_at?: string; status?: string; done?: number; total?: number; message?: string }

export function hostSampleResult({ host_failed = 0, host_total = 0, finished_at }: CollectState) {
  const result = host_failed === host_total ? '磁盘采样失败' : `磁盘采样 ${host_total - host_failed}/${host_total}`
  const failures = host_failed ? ` · ${host_failed} 台异常` : ''
  const time = finished_at ? ` · ${new Date(finished_at).toLocaleTimeString()}` : ''
  return result + failures + time
}

type EnvOpt = { id: string; name?: string; code?: string }

const STALE_MS = 5 * 60 * 1000
const LAG_BYTES = 16 * 1024 * 1024

function roleText(role?: string) {
  if (role === 'primary') return '主库'
  if (role === 'replica') return '从库'
  return '—'
}

function ratio(used?: number, max?: number) {
  if (used == null && max == null) return '—'
  const u = used ?? 0
  if (!max) return `${u}/不限`
  return `${u}/${max}`
}

function bytesText(n?: number) {
  if (n == null) return '—'
  if (n < 1024) return `${n} B`
  if (n < 1024 * 1024) return `${(n / 1024).toFixed(1)} KB`
  if (n < 1024 * 1024 * 1024) return `${(n / 1024 / 1024).toFixed(1)} MB`
  return `${(n / 1024 / 1024 / 1024).toFixed(2)} GB`
}

function uptimeText(sec?: number) {
  if (!sec) return '—'
  const d = Math.floor(sec / 86400)
  const h = Math.floor((sec % 86400) / 3600)
  if (d > 0) return `${d}天${h}小时`
  const m = Math.floor((sec % 3600) / 60)
  if (h > 0) return `${h}小时${m}分`
  return `${m}分`
}

function memSizeGb(max?: number) {
  if (!max) return '—'
  const gb = max / 1024 ** 3
  const rounded = Math.round(gb * 100) / 100
  return Number.isInteger(rounded) ? String(rounded) : rounded.toFixed(2)
}

function usedStorage(s?: Sample) {
  if (!s?.data_known) return '—'
  return bytesText(s.data_bytes || 0)
}

function storageRateText(s?: Sample) {
  if (!s?.storage_rate_known) return '—'
  return (s.storage_rate || 0).toFixed(2)
}

function approxTotal(s?: Sample) {
  if (s?.disk_known && (s.disk_bytes || 0) > 0) return bytesText(s.disk_bytes)
  return '—'
}

function usagePct(used?: number, max?: number) {
  if (!max || used == null) return null
  return (used / max) * 100
}

function rateLevel(pct: number): 'ok' | 'warn' | 'danger' {
  if (pct >= 80) return 'danger'
  if (pct >= 60) return 'warn'
  return 'ok'
}

function formatRatePct(pct: number, preciseBelowOne?: boolean) {
  if (preciseBelowOne && pct > 0 && pct < 1) return `${pct.toFixed(1)}%`
  return `${Math.round(pct)}%`
}

function RateCell({ pct, extra, preciseBelowOne, host }: { host?: boolean; pct: number | null; extra?: string; preciseBelowOne?: boolean }) {
  if (pct == null || !Number.isFinite(pct)) return <span className="ov-muted">{extra || '—'}</span>
  const lv = host ? hostLevel(pct) : rateLevel(pct)
  const width = Math.max(0, Math.min(100, pct))
  return (
    <div className={`ov-metric ov-metric-${lv}`}>
      <div className="ov-bar" aria-hidden>
        <span style={{ width: `${width}%` }} />
      </div>
      <span className="ov-metric-num">{formatRatePct(pct, preciseBelowOne)}</span>
      {extra ? <span className="ov-metric-extra">{extra}</span> : null}
    </div>
  )
}

function cpuSparkOption(series?: CpuPoint[]): EChartsCoreOption | null {
  const pts = (series || []).filter((p) => p.t != null && p.v != null && Number.isFinite(p.v))
  if (!pts.length) return null
  const xs = pts.map((p) => (p.t as number) * 1000)
  const ys = pts.map((p) => Math.round((p.v as number) * 10) / 10)
  const last = ys[ys.length - 1] ?? 0
  const color = last >= 80 ? '#cf1322' : last >= 60 ? '#d48806' : '#389e0d'
  return {
    animation: false,
    grid: { left: 2, right: 2, top: 4, bottom: 2 },
    xAxis: { type: 'time', show: false },
    yAxis: { type: 'value', show: false, min: 0, max: Math.max(100, ...ys) },
    tooltip: {
      trigger: 'axis',
      appendToBody: true,
      formatter: (params: unknown) => {
        const arr = Array.isArray(params) ? params : [params]
        const p = arr[0] as { value?: [number, number] }
        const pair = p?.value
        if (!pair || pair.length < 2) return ''
        const d = new Date(pair[0])
        const hh = String(d.getHours()).padStart(2, '0')
        const mm = String(d.getMinutes()).padStart(2, '0')
        const ss = String(d.getSeconds()).padStart(2, '0')
        return `${hh}:${mm}:${ss}<br/>CPU ${pair[1]}%`
      },
    },
    series: [
      {
        type: 'line',
        data: xs.map((t, i) => [t, ys[i]]),
        showSymbol: false,
        smooth: true,
        lineStyle: { width: 1.5, color },
        areaStyle: { color, opacity: 0.18 },
      },
    ],
  }
}

function CpuSparkCell({ sample }: { sample?: Sample }) {
  const option = useMemo(() => cpuSparkOption(sample?.cpu_series), [sample?.cpu_series])
  if (!sample?.cpu_known || !option) return <span className="ov-muted">—</span>
  const last = sample.cpu_rate
  const lv = last != null && Number.isFinite(last) ? rateLevel(last) : 'ok'
  return (
    <div className={`ov-cpu ov-cpu-${lv}`}>
      <div className="ov-cpu-chart">
        <ChartBox option={option} height="36px" />
      </div>
      <span className="ov-cpu-num">{last != null && Number.isFinite(last) ? `${Math.round(last)}%` : ''}</span>
    </div>
  )
}

function lagText(s?: Sample) {
  if (!s || s.role !== 'replica') return '—'
  const parts: string[] = []
  if (s.lag_known) parts.push(bytesText(s.lag_bytes || 0))
  if (s.lag_sec_known) parts.push(`${s.lag_seconds || 0}s`)
  return parts.length ? parts.join(' / ') : '—'
}

function stale(s?: { collected_at?: string }) {
  if (!s?.collected_at) return false
  const t = Date.parse(s.collected_at)
  return Number.isFinite(t) && Date.now() - t > STALE_MS
}

function anomalyTags(row: Row) {
  if (isHostEngine(row.db_type)) return hostTags(row)
  const s = row.sample
  const tags: string[] = []
  if (!s) return tags
  if (s.error_kind === 'skip') return ['暂不采集']
  if (!s.reachable) tags.push(s.error || '不可达')
  else if (s.error_kind === 'permission') tags.push('权限不足')
  if (s.conn_max && s.conn_used != null && s.conn_used / s.conn_max >= 0.8) tags.push('连接偏高')
  if (s.mem_max && s.mem_used != null && s.mem_used / s.mem_max >= 0.8) tags.push('内存偏高')
  if (s.storage_rate_known && (s.storage_rate || 0) >= 80) tags.push('存储偏高')
  if (normEngine(row.db_type) === 'starrocks' && s.reachable) {
    if ((s.fe_total || 0) > 0 && (s.fe_alive || 0) < (s.fe_total || 0)) tags.push('FE失联')
    if ((s.be_total || 0) > 0 && (s.be_alive || 0) < (s.be_total || 0)) tags.push('BE失联')
    if (s.be_decommissioning) tags.push('下线中')
  }
  if (s.cpu_known && (s.cpu_rate || 0) >= 80) tags.push('CPU偏高')
  if ((s.lag_known && (s.lag_bytes || 0) >= LAG_BYTES) || (s.lag_sec_known && (s.lag_seconds || 0) >= 10)) {
    tags.push('复制延迟')
  }
  return tags
}

function normEngine(t: string) {
  const n = t.trim().toLowerCase()
  if (n === 'postgresql' || n === 'pg' || n === 'pgsql') return 'postgres'
  return n
}

const FALLBACK_TYPES: InstanceTypeOption[] = [
  { value: 'postgres', label: 'PostgreSQL' },
  { value: 'redis', label: 'Redis' },
]

function csvCell(v: string) {
  if (/[",\n]/.test(v)) return `"${v.replace(/"/g, '""')}"`
  return v
}

export default function InstanceOverview() {
  const navigate = useNavigate()
  const [dbType, setDbType] = useState('postgres')
  const [env, setEnv] = useState<string | undefined>()
  const [q, setQ] = useState('')
  const [page, setPage] = useState(1)
  const [pageSize, setPageSize] = useState(10)
  const tableWrapRef = useRef<HTMLDivElement>(null)
  const [tableScrollY, setTableScrollY] = useState(320)
  const [analysisOpen, setAnalysisOpen] = useState(false)
  const [pgAnalysisOpen, setPgAnalysisOpen] = useState(false)
  const [typeOptions, setTypeOptions] = useState<InstanceTypeOption[]>(FALLBACK_TYPES)
  const [envs, setEnvs] = useState<EnvOpt[]>([])
  const [rows, setRows] = useState<Row[]>([])
  const [collect, setCollect] = useState<CollectState>({})
  const [loading, setLoading] = useState(false)
  const [sampledAt, setSampledAt] = useState('')
  const wasRunning = useRef(false)

  const requestId = useRef(0)
  const load = useCallback(async () => {
    const id = ++requestId.current
    setLoading(true)
    try {
      const { data } = await api.get('/instance-overview', {
        params: { db_type: dbType, env: env || '', q },
      })
      if (id !== requestId.current) return
      setRows((data?.data || []) as Row[])
      setCollect((data?.collect || {}) as CollectState)
    } catch {
      /* 拦截器已提示 */
    } finally {
      if (id === requestId.current) setLoading(false)
    }
  }, [dbType, env, q])

  useEffect(() => {
    api
      .get('/environments')
      .then(({ data }) => setEnvs((data?.data || []) as EnvOpt[]))
      .catch(() => setEnvs([]))
    api
      .get('/global-args')
      .then(({ data }) => {
        const raw = ((data?.data || []) as { key?: string; value?: string }[]).find((a) => a.key === 'ticket_instance_types')?.value || ''
        const opts = parseInstanceTypes(raw)
        if (!opts.length) return
        setTypeOptions(opts)
        setDbType((cur) => opts.find((o) => o.value === cur || normEngine(o.value) === normEngine(cur))?.value || opts[0].value)
      })
      .catch(() => {})
  }, [])

  useEffect(() => {
    void load()
  }, [load])

  useEffect(() => {
    if (collect.status !== 'running') return
    if (loading) return
    const timer = window.setTimeout(() => void load(), 1000)
    return () => window.clearTimeout(timer)
  }, [collect.status, load, loading])

  useEffect(() => {
    if (collect.status === 'running') {
      wasRunning.current = true
      return
    }
    if (!wasRunning.current || collect.status !== 'done') return
    wasRunning.current = false
    const now = new Date()
    const hh = String(now.getHours()).padStart(2, '0')
    const mm = String(now.getMinutes()).padStart(2, '0')
    setSampledAt(`${hh}:${mm}`)
  }, [collect.status])

  const [diagnosing, setDiagnosing] = useState(false)
  const refresh = async (failedOnly = false) => {
    try {
      const { data } = await api.post('/instance-overview/collect', { db_type: dbType, env: env || '', q, failed_only: failedOnly })
      setCollect((data?.collect || {}) as CollectState)
      if (data?.collect?.message) message.info(data.collect.message)
      void load()
    } catch {
      /* 拦截器已提示 */
    }
  }

  // Re-evaluate the five-minute freshness limit even when polling has stopped.
  const [freshnessTick, setFreshnessTick] = useState(0)
  useEffect(() => {
    if (!isHostEngine(dbType)) return
    const timer = window.setInterval(() => setFreshnessTick((n) => n + 1), 30000)
    return () => window.clearInterval(timer)
  }, [dbType])

  const sorted = useMemo(() => {
    return [...rows].sort((a, b) => {
      const da = anomalyTags(a).filter((t) => t !== '暂不采集').length
      const db = anomalyTags(b).filter((t) => t !== '暂不采集').length
      if (da !== db) return db - da
      return (a.name || a.host).localeCompare(b.name || b.host)
    })
  }, [rows, freshnessTick])

  const summary = useMemo(() => {
    let alert = 0
    let ok = 0
    let primary = 0
    let replica = 0
    let feBad = 0
    let beBad = 0
    let diskHigh = 0
    let missing = 0
    let dataKnown = 0
    let unmatched = 0
    const versions = new Set<string>()
    for (const row of rows) {
      const s = row.sample
      const tags = anomalyTags(row).filter((t) => t !== '暂不采集')
      if (tags.length) alert++
      if (isHostEngine(row.db_type)) {
        const h = row.host_info
        if (String(h?.cloud_status || '').toLowerCase() === 'running') ok++
        if (!h?.cloud_matched) unmatched++
        const pct = hostDiskPct(h)
        if (diskStatus(h)) missing++
        if (pct != null) dataKnown++
        if (pct != null && pct >= 80) diskHigh++
        continue
      }
      if (s?.reachable) ok++
      if (s?.role === 'primary') primary++
      if (s?.role === 'replica') replica++
      if (s?.version) versions.add(s.version)
      if (normEngine(row.db_type) === 'starrocks' && s && s.error_kind !== 'skip') {
        if (!s.reachable || ((s.fe_total || 0) > 0 && (s.fe_alive || 0) < (s.fe_total || 0))) feBad++
        if (s.reachable && (((s.be_total || 0) > 0 && (s.be_alive || 0) < (s.be_total || 0)) || s.be_decommissioning)) beBad++
      }
    }
    return { total: rows.length, alert, ok, primary, replica, feBad, beBad, diskHigh, dataKnown, missing, unmatched, versions: versions.size }
  }, [rows, freshnessTick])

  const engine = normEngine(dbType)
  const showRedis = engine === 'redis'
  const showStarRocks = engine === 'starrocks'
  const showRuntime = engine === 'postgres' || engine === 'redis'
  const showHost = isHostEngine(engine)
  const hostResult = showHost && collect.host_total ? hostSampleResult(collect) : ''

  useEffect(() => {
    setPage(1)
  }, [q, env, dbType])

  useEffect(() => {
    setPage(1)
    setPageSize(showHost ? 10 : 20)
  }, [showHost])

  useEffect(() => {
    const el = tableWrapRef.current
    if (!el) return
    const measure = () => {
      const header = el.querySelector('.ant-table-header')?.getBoundingClientRect().height || 39
      const pager = el.querySelector('.ant-pagination')?.getBoundingClientRect().height || 32
      const next = Math.max(160, Math.floor(el.clientHeight - header - pager - 24))
      setTableScrollY((prev) => (prev === next ? prev : next))
    }
    measure()
    const ro = new ResizeObserver(measure)
    ro.observe(el)
    return () => ro.disconnect()
  }, [showHost])

  const typeGroups = useMemo(
    () =>
      groupInstanceTypes(typeOptions).map((g) => ({
        label: g.title,
        options: g.items.map((t) => ({ value: t.value, label: t.label })),
      })),
    [typeOptions],
  )

  const hostColumns: ColumnsType<Row> = [
    { title: '实例名', dataIndex: 'name', width: 160, ellipsis: true },
    { title: '应用', dataIndex: 'app', width: 140, ellipsis: true, render: (v: string) => v || '—' },
    {
      title: '域名',
      dataIndex: 'domain',
      width: 220,
      ellipsis: true,
      render: (v: string) => v || '—',
    },
    { title: '地址', width: 170, ellipsis: true, render: (_, row) => `${row.host || '—'}:${row.port || ''}` },
    { title: '环境', dataIndex: 'env_name', width: 120, ellipsis: true },
    {
      title: '状态',
      width: 170,
      render: (_, row) => {
        const st = hostStatus(row.host_info)
        const extra = hostTags(row).filter((t) => HOST_DISK_TAGS.includes(t))
        if (!row.host_info?.cloud_matched) return <span className="ov-status muted">未关联云主机</span>
        if (!st && !extra.length) return <span className="ov-muted">—</span>
        return (
          <Space size={4} wrap>
            {st ? <span className={`ov-status ${st.cls}`}>{st.text}</span> : null}
            {extra.map((t) => (
              <span key={t} className="ov-status warn">{t}</span>
            ))}
          </Space>
        )
      },
    },
    { title: 'CPU', width: 80, render: (_, row) => (row.host_info?.cpu ? `${row.host_info.cpu} 核` : '—') },
    { title: '内存', width: 90, render: (_, row) => memGbText(row.host_info?.memory_mb) },
    { title: '系统盘', width: 90, render: (_, row) => gbText(row.host_info?.system_disk_gb) },
    {
      title: '数据盘总大小',
      width: 180,
      ellipsis: true,
      render: (_, row) => {
        const text = dataDiskText(row.host_info)
        const tip = dataDiskTip(row.host_info)
        return tip ? <Tooltip title={tip}>{text}</Tooltip> : text
      },
    },
    {
      title: '数据盘使用率',
      width: 190,
      onCell: (row) => {
        const pct = hostDiskPct(row.host_info)
        return { className: pct == null ? '' : `ov-cell ov-cell-${hostLevel(pct)}` }
      },
      render: (_, row) => <HostDiskCell h={row.host_info} />,
    },
    {
      title: '系统盘使用率',
      width: 190,
      onCell: (row) => {
        const pct = hostSysPct(row.host_info)
        return { className: pct == null ? '' : `ov-cell ov-cell-${hostLevel(pct)}` }
      },
      render: (_, row) => <HostDiskCell h={row.host_info} system />,
    },
  ]

  const columns: ColumnsType<Row> = showHost ? hostColumns : [
    { title: '实例名', dataIndex: 'name', width: 180, ellipsis: true },
    {
      title: '地址',
      width: 200,
      ellipsis: true,
      render: (_, row) => `${row.host || '—'}:${row.port || ''}`,
    },
    { title: '环境', dataIndex: 'env_name', width: 140, ellipsis: true },
    {
      title: '版本',
      width: 140,
      render: (_, row) => row.sample?.version || '—',
    },
    {
      title: '角色',
      width: showStarRocks ? 168 : 88,
      render: (_, row) => {
        if (showStarRocks) {
          const s = row.sample
          if (!s?.reachable) return '—'
          return `FE ${s.fe_alive ?? 0}/${s.fe_total ?? 0} · BE ${s.be_alive ?? 0}/${s.be_total ?? 0}`
        }
        const role = row.sample?.role
        if (role === 'primary') return <Tag className="ov-role ov-role-primary">主库</Tag>
        if (role === 'replica') return <Tag className="ov-role ov-role-replica">从库</Tag>
        return '—'
      },
    },
    {
      title: '状态',
      width: 180,
      render: (_, row) => {
        const tags = anomalyTags(row)
        if (!row.sample) return <span className="ov-status muted">未采集</span>
        if (!tags.length) return <span className="ov-status ok">正常</span>
        return (
          <Space size={4} wrap>
            {tags.map((t) => (
              <span key={t} className={`ov-status ${t === '暂不采集' ? 'muted' : !row.sample?.reachable ? 'danger' : 'warn'}`}>
                {t}
              </span>
            ))}
          </Space>
        )
      },
    },
  ]
  if (showRuntime) {
    columns.push(
      { title: '运行时间', width: 110, render: (_, row) => uptimeText(row.sample?.uptime_sec) },
      {
        title: '连接',
        width: 200,
        onCell: (row) => {
          const pct = usagePct(row.sample?.conn_used, row.sample?.conn_max)
          return { className: pct == null ? '' : `ov-cell ov-cell-${rateLevel(pct)}` }
        },
        render: (_, row) => (
          <RateCell
            pct={usagePct(row.sample?.conn_used, row.sample?.conn_max)}
            extra={row.sample ? ratio(row.sample.conn_used, row.sample.conn_max) : undefined}
          />
        ),
      },
    )
  }
  if (showRedis) {
    columns.push(
      { title: '内存大小GB', width: 110, render: (_, row) => memSizeGb(row.sample?.mem_max) },
      {
        title: '使用率',
        width: 170,
        onCell: (row) => {
          const pct = usagePct(row.sample?.mem_used, row.sample?.mem_max)
          return { className: pct == null ? '' : `ov-cell ov-cell-${rateLevel(pct)}` }
        },
        render: (_, row) => <RateCell pct={usagePct(row.sample?.mem_used, row.sample?.mem_max)} />,
      },
      {
        title: 'CPU',
        width: 160,
        onCell: (row) => {
          const pct = row.sample?.cpu_known ? row.sample.cpu_rate ?? 0 : null
          return { className: pct == null ? '' : `ov-cell ov-cell-${rateLevel(pct)}` }
        },
        render: (_, row) => <CpuSparkCell sample={row.sample} />,
      },
      {
        title: '命中率',
        width: 90,
        render: (_, row) => (row.sample?.hit_known ? `${Math.round((row.sample.hit_rate || 0) * 1000) / 10}%` : '—'),
      },
    )
  }
  if (engine === 'postgres') {
    columns.push(
      { title: '已用存储', width: 110, render: (_, row) => usedStorage(row.sample) },
      {
        title: '使用率',
        width: 170,
        onCell: (row) => {
          const pct = row.sample?.storage_rate_known ? row.sample.storage_rate ?? 0 : null
          return { className: pct == null ? '' : `ov-cell ov-cell-${rateLevel(pct)}` }
        },
        render: (_, row) => <RateCell pct={row.sample?.storage_rate_known ? row.sample.storage_rate ?? 0 : null} />,
      },
      { title: '大约总量', width: 110, render: (_, row) => approxTotal(row.sample) },
    )
  }
  if (showRuntime) {
    columns.push({ title: '从库延迟', width: 140, render: (_, row) => lagText(row.sample) })
  }
  if (showStarRocks) {
    columns.push(
      {
        title: '数据盘总大小',
        width: 120,
        render: (_, row) => (row.sample?.disk_known ? bytesText(row.sample.disk_bytes || 0) : '—'),
      },
      { title: '数据存储', width: 110, render: (_, row) => usedStorage(row.sample) },
      {
        title: '数据使用率',
        width: 170,
        onCell: (row) => {
          const pct = row.sample?.storage_rate_known ? row.sample.storage_rate ?? 0 : null
          return { className: pct == null ? '' : `ov-cell ov-cell-${rateLevel(pct)}` }
        },
        render: (_, row) => {
          const cell = (
            <RateCell
              pct={row.sample?.storage_rate_known ? row.sample.storage_rate ?? 0 : null}
              preciseBelowOne
            />
          )
          if (!row.sample?.disk_used_known) return cell
          const disk = row.sample.disk_used_rate ?? 0
          const hot = row.sample.storage_hot_host
          const diskText = Number.isInteger(disk) ? `${disk}%` : `${disk.toFixed(1)}%`
          const tip = hot ? `整盘最高 ${diskText} · ${hot}` : `整盘最高 ${diskText}`
          return <Tooltip title={tip}>{cell}</Tooltip>
        },
      },
      {
        title: 'Tablet 数',
        width: 100,
        render: (_, row) => (row.sample?.tablet_known ? String(row.sample.tablet_count ?? 0) : '—'),
      },
    )
  }
  if (!showHost) {
    columns.push({
      title: '操作',
      width: 150,
      fixed: 'right',
      render: (_, row) => (
        <Space size={4}>
          {row.collectable ? (
            <Button
              type="link"
              size="small"
              onClick={() => navigate(`/ops/db-monitor/${row.db_type}?instance=${encodeURIComponent(row.id)}`)}
            >
              监控
            </Button>
          ) : null}
          <Button type="link" size="small" onClick={() => navigate(`/config/instances?db_type=${encodeURIComponent(row.db_type)}`)}>
            配置
          </Button>
        </Space>
      ),
    })
  }

  const downloadCsv = (lines: string[], latest: string) => {
    const stamp = latest ? latest.replace('T', ' ').slice(0, 19) : '未采集'
    lines.push('')
    lines.push(['采集时间', stamp].map((v) => csvCell(v)).join(','))
    const blob = new Blob([`\uFEFF${lines.join('\n')}`], { type: 'text/csv;charset=utf-8' })
    const a = document.createElement('a')
    a.href = URL.createObjectURL(blob)
    a.download = 'instance-overview.csv'
    a.click()
    URL.revokeObjectURL(a.href)
  }

  const exportHostCsv = () => {
    const header = ['实例名', '应用', '域名', '地址', '环境', '状态', 'CPU核', '内存GB', '系统盘GB', '数据盘总大小', '数据盘使用率', '系统盘使用率', '磁盘采样状态', '采样时间']
    const lines = [header.join(',')]
    let latest = ''
    for (const row of sorted) {
      const h = row.host_info
      const st = hostStatus(h)
      const pct = hostDiskPct(h)
      const sys = hostSysPct(h)
      const tags = hostTags(row).filter((t) => HOST_DISK_TAGS.includes(t))
      const status = !h?.cloud_matched ? '未关联云主机' : [st?.text || '', ...tags].filter(Boolean).join(' ')
      if ((h?.collected_at || '') > latest) latest = h?.collected_at || ''
      lines.push(
        [
          row.name,
          row.app || '',
          row.domain || '',
          `${row.host}:${row.port}`,
          row.env_name,
          status,
          h?.cpu ? String(h.cpu) : '',
          h?.memory_mb ? String(Math.round((h.memory_mb / 1024) * 10) / 10) : '',
          h?.system_disk_gb ? String(h.system_disk_gb) : '',
          dataDiskText(h) === '—' ? '' : dataDiskText(h),
          pct == null ? '' : `${Math.round(pct)}%`,
          sys == null ? '' : `${Math.round(sys)}%`,
          diskStatus(h) || '正常',
          h?.collected_at || '',
        ]
          .map((v) => csvCell(String(v)))
          .join(','),
      )
    }
    downloadCsv(lines, latest)
  }

  const exportCsv = () => {
    if (showHost) {
      exportHostCsv()
      return
    }
    const header = [
      '实例名',
      '地址',
      '环境',
      '类型',
      '版本',
      '角色',
      '状态',
      '连接',
      '已用存储',
      '存储使用率',
      '大约总量',
      '内存大小GB',
      '使用率',
      'CPU',
      '从库延迟',
    ]
    if (showStarRocks) {
      header.push('数据盘总大小', '数据存储', '数据使用率', 'Tablet 数', 'FE 存活', 'BE 存活')
    }
    const lines = [header.join(',')]
    for (const row of sorted) {
      const tags = anomalyTags(row)
      lines.push(
        [
          row.name,
          `${row.host}:${row.port}`,
          row.env_name,
          row.db_type,
          row.sample?.version || '',
          showStarRocks && row.sample?.reachable
            ? `FE ${row.sample.fe_alive ?? 0}/${row.sample.fe_total ?? 0} · BE ${row.sample.be_alive ?? 0}/${row.sample.be_total ?? 0}`
            : roleText(row.sample?.role),
          tags.join(' ') || (row.sample ? '正常' : '未采集'),
          row.sample ? ratio(row.sample.conn_used, row.sample.conn_max) : '',
          usedStorage(row.sample),
          storageRateText(row.sample),
          approxTotal(row.sample),
          memSizeGb(row.sample?.mem_max),
          (() => {
            const pct = usagePct(row.sample?.mem_used, row.sample?.mem_max)
            return pct == null ? '' : `${Math.round(pct)}%`
          })(),
          row.sample?.cpu_known && row.sample.cpu_rate != null ? `${Math.round(row.sample.cpu_rate)}%` : '',
          lagText(row.sample),
          ...(showStarRocks
            ? [
                row.sample?.disk_known ? bytesText(row.sample.disk_bytes || 0) : '',
                usedStorage(row.sample),
                storageRateText(row.sample),
                row.sample?.tablet_known ? String(row.sample.tablet_count ?? 0) : '',
                row.sample?.reachable ? `${row.sample.fe_alive ?? 0}/${row.sample.fe_total ?? 0}` : '',
                row.sample?.reachable ? `${row.sample.be_alive ?? 0}/${row.sample.be_total ?? 0}` : '',
              ]
            : []),
        ]
          .map((v) => csvCell(String(v)))
          .join(','),
      )
    }
    let latest = ''
    for (const row of sorted) {
      const t = row.sample?.collected_at || ''
      if (t > latest) latest = t
    }
    downloadCsv(lines, latest)
  }

  const running = collect.status === 'running'
  const issues = showHost && diagnosing ? rows.filter(row => diskStatus(row.host_info)) : []
  const sampleDone = collect.done || 0
  const sampleTotal = collect.total || 0
  const samplePercent = sampleTotal ? Math.round((sampleDone / sampleTotal) * 100) : 0

  return (
    <div className="ops-page instance-overview">
      {showHost && <Modal title="主机磁盘采样诊断" open={diagnosing} width={1060} onCancel={() => setDiagnosing(false)}
        footer={<Space>
          <Button onClick={() => setDiagnosing(false)}>关闭</Button>
          <Button type="primary" loading={running} disabled={!issues.some(row => row.host_info?.disk_attempt || row.host_info?.collected_at)}
            onClick={() => void refresh(true)}>仅重试异常主机</Button>
        </Space>}>
        <p>仅显示当前筛选下的异常和未采集主机。首次采集请使用刷新。重试会跳过正常主机。</p>
        {issues.some(row => /未发现监控实例|缺少主机指标|未采集磁盘指标/.test(diskStatus(row.host_info))) &&
          <p>请确认监控数据源已接入主机的 node_exporter，并采集 node_filesystem_size_bytes 和 node_filesystem_avail_bytes。应用监控无法提供整机使用率。</p>}
        <Table<Row> size="small" rowKey="id" dataSource={issues} pagination={{ pageSize: 8, showSizeChanger: false }}
          scroll={{ x: 940 }} locale={{ emptyText: '当前没有采样异常' }} columns={[
            { title: '主机', render: (_, r) => r.host },
            { title: '环境', dataIndex: 'env_name' },
            { title: '异常原因', width: 210, render: (_, r) => diskStatus(r.host_info) },
            { title: '监控实例 / 匹配依据', render: (_, r) => r.host_info?.disk_source ?
              <>{r.host_info.disk_stale && '历史 '}{r.host_info.disk_source}<br/>{r.host_info.disk_match}</> : '—' },
            { title: '最近尝试', render: (_, r) => r.host_info?.disk_attempt ? new Date(r.host_info.disk_attempt).toLocaleString() : '—' },
            { title: '最近采样', render: (_, r) => r.host_info?.collected_at ? new Date(r.host_info.collected_at).toLocaleString() : '—' },
          ]}/>
      </Modal>}
      <div className="ops-filters">
        <div className="filter-item">
          <span className="label">类型</span>
          <Select
            style={{ width: 180 }}
            popupMatchSelectWidth={false}
            value={dbType}
            onChange={setDbType}
            options={typeGroups}
          />
        </div>
        <div className="filter-item">
          <span className="label">环境</span>
          <Select
            allowClear
            placeholder="全部环境"
            style={{ width: 180 }}
            value={env}
            onChange={setEnv}
            options={[
              { value: 'unset', label: '未设置环境' },
              ...envs.map((e) => ({ value: e.id, label: e.name || e.code || e.id })),
            ]}
          />
        </div>
        <div className="filter-item">
          <span className="label">名称或地址</span>
          <Input allowClear style={{ width: 220 }} value={q} onChange={(e) => setQ(e.target.value)} placeholder="实例名 / 主机" />
        </div>
        <Space>
          <Button type="primary" loading={running} disabled={running} onClick={() => void refresh()}>
            刷新
          </Button>
          {running ? (
            <span className="ov-collect">
              <Progress percent={samplePercent} size="small" showInfo={false} />
              <span>
                正在采样 {sampleDone}/{sampleTotal}
              </span>
            </span>
          ) : hostResult ? (
            <span className="ov-collect-done" role="status">{hostResult}</span>
          ) : !showHost && sampledAt ? (
            <span className="ov-collect-done">采样完成 {sampledAt}</span>
          ) : null}
          <Button onClick={exportCsv}>导出</Button>
        </Space>
      </div>
      <div className={showHost ? "instance-overview-cards ov-host-cards" : "instance-overview-cards"}>
        <div className="ov-card">
          <div className="label">实例总数</div>
          <div className="value">{summary.total}<span className="unit">个</span></div>
        </div>
        <div className="ov-card ok">
          <div className="label">{showHost ? '运行中' : '运行正常'}</div>
          <div className="value">{summary.ok}</div>
        </div>
        <div className="ov-card warn">
          <div className="label">告警中</div>
          <div className="value">{showHost && summary.total && summary.missing === summary.total && !summary.alert ? '—' : summary.alert}</div>
        </div>
        {showHost ? (
          <>
            <div className="ov-card">
              <div className="label">数据盘使用率 ≥80%</div>
              <div className="value">{summary.dataKnown ? summary.diskHigh : '—'}<span className="unit"> / {summary.dataKnown} 台有数据</span></div>
            </div>
            <button type="button" className="ov-card ov-card-action" onClick={() => setDiagnosing(true)}>
              <span className="label">磁盘异常或未采集 · 查看详情</span>
              <span className="value">{summary.missing}<span className="unit">台</span></span>
            </button>
            <div className="ov-card">
              <div className="label">未关联云主机</div>
              <div className="value">{summary.unmatched}<span className="unit">台</span></div>
            </div>
            <button type="button" className="ov-card ov-card-action" onClick={() => setAnalysisOpen(true)}>
              <span className="ov-card-action-title">智能分析</span>
              <span className="label">磁盘增长，以及网络、连接数、CPU、IO</span>
            </button>
          </>
        ) : showStarRocks ? (
          <>
            <div className="ov-card">
              <div className="label">FE 异常</div>
              <div className="value">{summary.feBad}</div>
            </div>
            <div className="ov-card">
              <div className="label">BE 异常</div>
              <div className="value">{summary.beBad}</div>
            </div>
          </>
        ) : engine === 'postgres' ? (
          <div className="ov-card">
            <div className="label">主库 / 从库</div>
            <div className="value">{summary.primary} / {summary.replica}</div>
          </div>
        ) : (
          <>
            <div className="ov-card">
              <div className="label">主库</div>
              <div className="value">{summary.primary}</div>
            </div>
            <div className="ov-card">
              <div className="label">从库</div>
              <div className="value">{summary.replica}</div>
            </div>
          </>
        )}
        {showHost ? null : (
          <div className="ov-card">
            <div className="label">版本种类</div>
            <div className="value">{summary.versions}<span className="unit">种</span></div>
          </div>
        )}
        {engine === 'postgres' ? (
          <button type="button" className="ov-card ov-card-action" onClick={() => setPgAnalysisOpen(true)}>
            <span className="ov-card-action-title">智能分析</span>
            <span className="label">库增长、QPS/TPS、锁与 CPU</span>
          </button>
        ) : null}
      </div>
      {showHost ? null : (
        <div className="instance-overview-note">
          {running
            ? '正在采样，汇总和表格会随结果更新，完成后才是本轮最终数字'
            : `数字是当前一次采样，不是监控图里的区间平均。超过约 5 分钟会变淡。低于 60% 为绿色，60% 起为黄色，80% 起为红色。${
              engine === 'postgres'
                ? ' 已用存储是各库文件合计，再加当前最大复制槽保留的 WAL（不足 8GiB 按 8GiB）。大约总量是已关联云资产的磁盘容量。使用率是已用存储除以这块容量；没有云磁盘时才用云监控最近值。'
                : engine === 'redis'
                  ? ' Redis CPU 为近 5 分钟 Prometheus 曲线（redis_exporter），旁注为末点占用。'
                  : engine === 'starrocks'
                    ? ' 数据盘、数据存储与 Grafana 的 Total / Used Capacity 相同，是各存储路径之和。idc 与主机按标签管理中的候选值对齐。没有监控指标时才用 SHOW BACKENDS。数据使用率是数据存储除以数据盘总大小，悬停可见整盘最高使用率。'
                    : ''
            }`}
        </div>
      )}
      <div className="instance-overview-table" ref={tableWrapRef}>
        <Table
          key={showHost ? 'host' : 'db'}
          rowKey="id"
          size="small"
          loading={loading && !running}
          dataSource={sorted}
          columns={columns}
          scroll={{ x: showStarRocks ? 1960 : showHost ? 1820 : 1560, y: tableScrollY }}
          pagination={{
            current: page,
            pageSize,
            hideOnSinglePage: false,
            showSizeChanger: { getPopupContainer: () => document.body },
            pageSizeOptions: showHost ? ['10', '20', '30', '50', '100'] : ['20', '50', '100'],
            showTotal: (n) => `共 ${n} 条`,
            onChange: (next, size) => {
              setPage(next)
              setPageSize(size)
            },
          }}
          rowClassName={(row) => (stale(row.sample) ? 'instance-overview-stale' : '')}
        />
      </div>
      {showHost ? (
        <HostDiskAnalysis
          open={analysisOpen}
          onClose={() => setAnalysisOpen(false)}
          hosts={rows.map((r) => ({ host: r.host, domain: r.domain }))}
          envs={envs}
        />
      ) : null}
      {engine === 'postgres' ? (
        <PgStorageAnalysis
          open={pgAnalysisOpen}
          onClose={() => setPgAnalysisOpen(false)}
          hosts={rows.map((r) => ({ host: r.host, domain: r.domain }))}
          envs={envs}
        />
      ) : null}
    </div>
  )
}
