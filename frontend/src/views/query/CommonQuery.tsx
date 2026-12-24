import React, {
  useCallback,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from 'react'
import { createPortal } from 'react-dom'
import {
  useLocation,
  useNavigate } from 'react-router-dom'
import {
  Button,
  Input,
  Drawer,
  Modal,
  Pagination,
  Popover,
  Select,
  Space,
  Spin,
  Switch,
  Tabs,
  Tag,
  Tooltip,
  Tree,
  message,
} from 'antd'
import ResponsiveTable from '../../components/ResponsiveTable'
import type { DataNode } from 'antd/es/tree'
import {
  CaretRightOutlined,
  VerticalAlignMiddleOutlined,
  CloseOutlined,
  CodeOutlined,
  CopyOutlined,
  DoubleLeftOutlined,
  DoubleRightOutlined,
  DownloadOutlined,
  ExpandAltOutlined,
  SearchOutlined,
  StarOutlined,
  StopOutlined,
  TableOutlined,
  UnorderedListOutlined,
} from '@ant-design/icons'
import axios from 'axios'
import api from '../../api/request'
import { useAppSelector } from '../../store'
import { dbTags, matchesQueryTarget, refreshQueryCatalog, resolveDbEnv } from './queryTreeCache'
import FavoriteList, { FavoriteContentModal, FavoriteStatus } from './FavoriteList'
import { favoriteItem, sameTarget, type FavItem } from './queryFavorites'
import { currentFavoriteOwner, markFavoriteKnown } from './localFavorites'
import { useQueryFavorites } from './useQueryFavorites'
import { queryHistoryKey, queryWorkspaceKey, readQueryWorkspace, writeQueryWorkspace } from './querySession'
import { sqlToExecute } from './sqlToExecute'
import DbTypeIcon from '../../components/DbTypeIcon'
import { QueryFontSize, useQueryFontSize } from './QueryFontSize'
import SqlEditor from '../../components/SqlEditor'
import { useQuerySuggest, type SuggestEnv } from './useQuerySuggest'
import { newClientRequestID } from '../../utils/clientRequestId'
import { registeredDbDomains } from '../../utils/instanceSource'
import { formatSqlContent } from '../../utils/formatSql'
import { applySqlLineComment, type SqlCommentMode } from '../../utils/sqlComment'
import {
  buildExportContent,
  downloadPasswordZip,
  downloadTextFile,
  formatJsonKeepBigint,
  tableNameFromSQL,
} from './exportResult'
import './CommonQuery.css'

const DQL_DRAFT_KEY = 'auto-dba-dql-draft'
const PAGE_SIZE_KEY = 'query_result_page_size'

const TYPE_ORDER = [
  'mysql', 'postgres', 'tidb', 'cockroachdb', 'oceanbase', 'cassandra',
  'oracle', 'elasticsearch', 'mongodb', 'sqlserver', 'starrocks', 'clickhouse',
]

interface QueryResult {
  columns?: string[]
  rows?: any[][]
  truncated?: boolean
  notice?: string
  elapsed_ms?: number
  limit?: number
  applied_limit?: number
  valid_sql?: string
}

interface SqlSnap {
  sql: string
  cursor: number
}

interface TabItem {
  key: string
  dbId: string
  dbName: string
  dbType: string
  env: string
  instanceId: string
  tag: string
  table: string
  sql: string
  ts: number
  favId?: string
  favVersion?: string
  localFavorite?: { id: string; name: string }
  /** 未收藏时的页签自定义名；空则显示库名 */
  alias?: string
  /** 最近一次成功执行并写出结果的语句 */
  executedSql?: string
  result: QueryResult | null
  results?: QueryResult[]
  resultIdx?: number
  /** 结果区搜索词，跟页签走，切窗口不丢 */
  resultKeyword?: string
  /** 结果区当前页，跟页签走 */
  resultPage?: number
  error: string
}

interface HistItem {
  id: string
  dbId: string
  dbName: string
  env?: string
  instanceId?: string
  sql: string
  ts: number
}

const tableSvg = (
  <svg viewBox="0 0 16 16" width={16} height={16}>
    <rect x="1.5" y="2.5" width="13" height="11" rx="1.2" fill="#60a5fa" />
    <path d="M1.5 5.5h13M6.5 5.5v8" stroke="#fff" strokeWidth="1.2" />
  </svg>
)

function normalizeType(t: any): string {
  const n = String(t || '').toLowerCase().trim()
  if (n === 'postgresql' || n === 'pg' || n === 'pgsql') return 'postgres'
  if (n === 'cockroach' || n === 'cockroadchdb') return 'cockroachdb'
  if (n === 'mssql' || n === 'sql-server' || n === 'sql_server') return 'sqlserver'
  if (n === 'es' || n === 'elastic') return 'elasticsearch'
  if (n === 'mongo') return 'mongodb'
  if (n === 'ob') return 'oceanbase'
  return n || 'other'
}

function typeRank(t: any): number {
  const i = TYPE_ORDER.indexOf(normalizeType(t))
  return i < 0 ? TYPE_ORDER.length : i
}

function cmpName(a: any, b: any): number {
  return String(a || '').localeCompare(String(b || ''), 'zh-CN', { numeric: true, sensitivity: 'base' })
}

function loadJSON<T>(key: string, fallback: T): T {
  try {
    const v = JSON.parse(localStorage.getItem(key) || 'null')
    return Array.isArray(v) ? (v as unknown as T) : fallback
  } catch {
    return fallback
  }
}

function saveJSON(key: string, val: any) {
  localStorage.setItem(key, JSON.stringify(val))
}

function cellText(v: any): string {
  if (v === null || v === undefined) return 'NULL'
  if (typeof v === 'object') return JSON.stringify(v)
  return String(v)
}

const RESULT_COL_MIN = 72
const RESULT_COL_MAX = 240
const RESULT_CELL_PAD = 20
let measureCanvas: HTMLCanvasElement | null = null

function measureResultText(text: string): number {
  if (typeof document === 'undefined') return text.length * 8
  if (!measureCanvas) measureCanvas = document.createElement('canvas')
  const ctx = measureCanvas.getContext('2d')
  if (!ctx) return text.length * 8
  ctx.font = '12px ui-sans-serif, system-ui, sans-serif'
  return ctx.measureText(text || '').width
}

function highlightText(text: string, keyword: string): React.ReactNode {
  const q = keyword.trim()
  if (!q) return text
  const lower = text.toLowerCase()
  const nq = q.toLowerCase()
  const parts: React.ReactNode[] = []
  let from = 0
  let n = 0
  while (from < text.length) {
    const idx = lower.indexOf(nq, from)
    if (idx < 0) {
      parts.push(text.slice(from))
      break
    }
    if (idx > from) parts.push(text.slice(from, idx))
    parts.push(<span className="result-hit" key={`${idx}-${n}`}>{text.slice(idx, idx + q.length)}</span>)
    n += 1
    from = idx + q.length
  }
  return parts
}

function CellDetailBody({
  raw, index, total, prettyOn, onPretty, onPrev, onNext,
}: {
  raw: string
  index: number
  total: number
  prettyOn: boolean
  onPretty: (v: boolean) => void
  onPrev: () => void
  onNext: () => void
}) {
  const pretty = formatJsonKeepBigint(raw)
  const shown = prettyOn && pretty ? pretty : raw
  return (
    <div className="result-detail">
      <div className="result-detail-bar">
        <span>
          <Button size="small" disabled={index <= 0} onClick={onPrev}>上一条</Button>
          <Button size="small" disabled={index >= total - 1} onClick={onNext} style={{ marginLeft: 8 }}>下一条</Button>
          <span className="result-detail-pos">{total ? index + 1 : 0} / {total} 条记录</span>
        </span>
        <span>
          <Button
            size="small"
            icon={<CopyOutlined />}
            onClick={() => {
              navigator.clipboard.writeText(shown).then(
                () => message.success('已复制'),
                () => message.error('复制失败'),
              )
            }}
          >
            拷贝
          </Button>
          {pretty ? (
            <Button size="small" icon={<CodeOutlined />} style={{ marginLeft: 8 }} onClick={() => onPretty(!prettyOn)}>
              {prettyOn ? '原文本' : '格式化'}
            </Button>
          ) : null}
        </span>
      </div>
      <pre className="result-detail-body">{shown}</pre>
    </div>
  )
}

function ResultCell({ text, keyword, width, onExpand }: { text: string; keyword: string; width: number; onExpand: () => void }) {
  const budget = Math.max(0, width - RESULT_CELL_PAD)
  const overflow = measureResultText(text) > budget
  return (
    <div className="result-cell">
      <span className="result-cell-text" title={text}>{highlightText(text, keyword)}</span>
      {overflow ? (
        <button
          type="button"
          className="result-cell-expand"
          title="查看"
          onClick={(e) => { e.stopPropagation(); onExpand() }}
        >
          <ExpandAltOutlined />
        </button>
      ) : null}
    </div>
  )
}

function resultCellKey(index: number) {
  return `c${index}`
}

function fmtTime(ts: any): string {
  const d = new Date(ts)
  if (Number.isNaN(d.getTime())) return ''
  const p = (n: number) => String(n).padStart(2, '0')
  return `${d.getFullYear()}-${p(d.getMonth() + 1)}-${p(d.getDate())} ${p(d.getHours())}:${p(d.getMinutes())}:${p(d.getSeconds())}`
}

function envTagColor(env: any): string {
  const e = String(env || '').toLowerCase()
  if (['prod', 'production', 'prd', '线上'].includes(e)) return 'red'
  return 'blue'
}

/** 同名库里分开相同环境名：实例 domain=、库域名、实例域名、实例名，取第一个非空值。 */
function peerMark(db: any, inst?: any): string {
  const fromTag = firstTagValue(inst, 'domain')
  if (fromTag) return fromTag
  const domains = Array.isArray(db?.domains) ? db.domains : []
  for (const raw of domains) {
    const v = String(raw || '').trim()
    if (v) return v
  }
  const domainName = String(inst?.domain_name || '').trim()
  if (domainName) return domainName
  return String(inst?.name || '').trim()
}

function firstTagValue(source: any, key: string): string {
  const want = key.toLowerCase()
  for (const raw of dbTags(source)) {
    const i = raw.indexOf('=')
    if (i <= 0) continue
    if (raw.slice(0, i).trim().toLowerCase() !== want) continue
    const v = raw.slice(i + 1).trim()
    if (v) return v
  }
  return ''
}

function peerEnvLabel(db: any, inst: any): { env: string; label: string; title: string } {
  const env = resolveDbEnv(db, inst) || '—'
  const mark = peerMark(db, inst)
  const instName = String(inst?.name || '').trim()
  const label = mark ? `${env} · ${mark}` : env
  const extra = [mark, instName && instName !== mark ? instName : ''].filter(Boolean)
  const title = extra.length ? [env, ...extra].join(' · ') : env
  return { env, label, title }
}

/** 查询树短展示名：优先 alias=，兼容 label=；无则空（不拼接整段 tags）。 */
function dbAliasFromTags(db: any): string {
  let fromLabel = ''
  for (const raw of dbTags(db)) {
    const i = raw.indexOf('=')
    if (i <= 0) continue
    const key = raw.slice(0, i).trim().toLowerCase()
    const val = raw.slice(i + 1).trim()
    if (!val) continue
    if (key === 'alias') return val
    if (key === 'label' && !fromLabel) fromLabel = val
  }
  return fromLabel
}

function normalizeSavedTab(t: any): TabItem | null {
  if (!t || !t.key || !t.dbId) return null
  return {
    key: t.key,
    dbId: t.dbId,
    dbName: t.dbName || '',
    dbType: t.dbType || '',
    env: t.env || '',
    instanceId: t.instanceId || '',
    tag: t.tag || '',
    table: t.table || '',
    sql: t.sql || '',
    ts: t.ts || Date.now(),
    favId: t.favId || '',
    favVersion: t.favVersion || '',
    localFavorite: !t.favId && typeof t.localFavorite?.id === 'string' && typeof t.localFavorite.name === 'string'
      ? { id: t.localFavorite.id, name: t.localFavorite.name } : undefined,
    alias: t.alias || '',
    executedSql: t.executedSql || '',
    result: t.result && Array.isArray(t.result.columns) ? t.result : null,
    results: Array.isArray(t.results) ? t.results : undefined,
    resultIdx: typeof t.resultIdx === 'number' ? t.resultIdx : 0,
    error: t.error || '',
  }
}

interface Workspace {
  tabs: TabItem[]
  activeKey: string
  leftWidth: number
  editorHeight: number
  histWidth: number
}

function findTreeNode(nodes: DataNode[] | undefined, key: React.Key): DataNode | undefined {
  for (const n of nodes || []) {
    if (n.key === key) return n
    const hit = findTreeNode(n.children, key)
    if (hit) return hit
  }
  return undefined
}

function reorderQueryTabs(list: TabItem[], fromKey: string, toKey: string): TabItem[] {
  if (!fromKey || !toKey || fromKey === toKey || list.length < 2) return list
  const fromIdx = list.findIndex((t) => t.key === fromKey)
  const toIdx = list.findIndex((t) => t.key === toKey)
  if (fromIdx < 0 || toIdx < 0) return list
  const next = list.slice()
  const [moved] = next.splice(fromIdx, 1)
  let insertAt = next.findIndex((t) => t.key === toKey)
  if (insertAt < 0) return list
  if (fromIdx < toIdx) insertAt += 1
  next.splice(insertAt, 0, moved)
  return next
}

function queryTabKeyAt(x: number, y: number): string | null {
  const hit = document.elementFromPoint(x, y)
  if (!hit || hit.closest('.ant-tabs-tab-remove')) return null
  const tab = hit.closest('.work-tabs .ant-tabs-tab')
  const lab = tab?.querySelector('[data-tab-key]') as HTMLElement | null
  return lab?.dataset.tabKey || null
}

function emptyWorkspace(): Workspace {
  return { tabs: [], activeKey: '', leftWidth: 280, editorHeight: 320, histWidth: 300 }
}

function loadWorkspace(userId: string, tenantId: string): Workspace {
  const empty = emptyWorkspace()
  try {
    const raw = readQueryWorkspace(userId, tenantId)
    if (!raw) return empty
    const d = JSON.parse(raw)
    const tabs = Array.isArray(d.tabs) ? d.tabs.map(normalizeSavedTab).filter(Boolean) as TabItem[] : []
    const activeKey = tabs.some((t) => t.key === d.activeKey) ? d.activeKey : (tabs[0]?.key || '')
    return {
      tabs,
      activeKey,
      leftWidth: Number(d.leftWidth) || 280,
      editorHeight: Number(d.editorHeight) || 320,
      histWidth: Number(d.histWidth) || 300,
    }
  } catch {
    return empty
  }
}

export default function CommonQuery() {
  const authUser = useAppSelector((s) => s.auth.user) as { id?: string; current_tenant?: { id?: string } }
  const tenantId = String(authUser?.current_tenant?.id || '')
  const userId = String(authUser?.id || '')
  if (!userId || !tenantId) return null
  return <QueryWorkspace key={queryWorkspaceKey(userId, tenantId)} userId={userId} tenantId={tenantId} />
}

// 身份变化即重建工作区，隔离表结构、补全、请求和未提交编辑。
function QueryWorkspace({ userId, tenantId }: { userId: string; tenantId: string }) {
  const navigate = useNavigate()
  const location = useLocation()
  const fontSize = useQueryFontSize(userId)
  const histStoreKey = queryHistoryKey(userId, tenantId)
  const pageActive = useAppSelector(s => s.tabs.tabs.find(t => t.key === s.tabs.activeKey)?.path.split('?')[0] === '/ops/query')

  const username = useMemo(() => {
    try {
      return JSON.parse(localStorage.getItem('user') || '{}').username || ''
    } catch {
      return ''
    }
  }, [])

  const [treeLoading, setTreeLoading] = useState(true)
  const [catalogError, setCatalogError] = useState(false)
  const [keyword, setKeyword] = useState('')
  const [filterKeyword, setFilterKeyword] = useState('')
  const [envFilter, setEnvFilter] = useState('')
  const [envPickOpen, setEnvPickOpen] = useState(false)
  const [envOptions, setEnvOptions] = useState<string[]>([])
  const [databases, setDatabases] = useState<any[]>([])
  const [instances, setInstances] = useState<any[]>([])
  const [tablesMap, setTablesMap] = useState<Record<string, string[]>>({})
  const tableLoads = useRef<Record<string, Promise<{ names: string[]; error: string }>>>({})

  const saved = useMemo(() => loadWorkspace(userId, tenantId), [userId, tenantId])
  const [tabs, setTabs] = useState<TabItem[]>(saved.tabs)
  const [requestedKey, setActiveKey] = useState(saved.activeKey)
  const instMap = useMemo(() => {
    const m: Record<string, any> = {}
    for (const i of instances) m[i.id] = i
    return m
  }, [instances])

  const dbById = useMemo(() => new Map(databases.map(db => [db.id, db])), [databases])
  const allowed = useCallback((item: TabItem | FavItem | HistItem) => {
    const db = dbById.get(item.dbId)
    return matchesQueryTarget(item, db, instMap[db?.instance_id])
  }, [dbById, instMap])
  // 无权限的旧页签不挂载，也不销毁原用户的 SQL 草稿。
  const visibleTabs = useMemo(() => tabs.filter(allowed), [tabs, allowed])
  const activeKey = visibleTabs.some(t => t.key === requestedKey) ? requestedKey : visibleTabs[0]?.key || ''
  const [sqlEpoch, setSqlEpoch] = useState(0)
  const [running, setRunning] = useState(false)
  const queryAbortRef = useRef<AbortController | null>(null)
  const sqlBoxRef = useRef<HTMLTextAreaElement | null>(null)
  const flushSqlRef = useRef<(() => void) | null>(null)
  const sqlLiveRef = useRef<{ key: string; sql: string } | null>(null)
  const sqlUndoRef = useRef<Record<string, { undo: SqlSnap[]; redo: SqlSnap[] }>>({})
  const suggestEnv = useRef<SuggestEnv>({
    sql: '',
    dbId: '',
    dbName: '',
    dbType: '',
    tableNames: [],
    ensureTables: () => {},
    apply: () => {},
  })
  const suggest = useQuerySuggest(suggestEnv, () => sqlBoxRef.current)
  useLayoutEffect(() => suggest.onScroll(), [fontSize.size])
  const clickSelectionRef = useRef<{ start: number; end: number; text: string; sql: string; key: string } | null>(null)
  const runPointerDownRef = useRef(false)
  const selectionRestoreRef = useRef<{ start: number; end: number; sql: string } | null>(null)
  const collapseSelectionRef = useRef(false)
  const revealDbRef = useRef('')
  const pendingRevealRef = useRef(false)
  const filterKwSeenRef = useRef('')
  const treeBoxRef = useRef<HTMLDivElement>(null)
  const treeRef = useRef<any>(null)
  const [treeHeight, setTreeHeight] = useState(0)
  const [selectionEpoch, setSelectionEpoch] = useState(0)
  const tabPointerRef = useRef<{ key: string; x: number; y: number; dragging: boolean; pointerId: number } | null>(null)
  const tabDraggedRef = useRef(false)
  const lastTabClickRef = useRef<{ key: string; at: number } | null>(null)
  const [dragOverKey, setDragOverKey] = useState<string | null>(null)
  const [draggingKey, setDraggingKey] = useState<string | null>(null)
  const [renamingKey, setRenamingKey] = useState<string | null>(null)
  const [renameDraft, setRenameDraft] = useState('')
  const renameLockRef = useRef(false)
  const renameCancelRef = useRef(false)
  const resultTableWrapRef = useRef<HTMLDivElement | null>(null)
  const [resultScrollY, setResultScrollY] = useState(240)
  const [resultPageSize, setResultPageSize] = useState(() => {
    const n = Number(localStorage.getItem(PAGE_SIZE_KEY) || 20)
    return [10, 20, 50, 100].includes(n) ? n : 20
  })
  const [colWidths, setColWidths] = useState<number[]>([])
  const colDragRef = useRef(false)
  const [cellDetail, setCellDetail] = useState<{ row: number; col: number } | null>(null)
  const [cellPretty, setCellPretty] = useState(false)
  const [directExportOpen, setDirectExportOpen] = useState(false)
  const [exportFormat, setExportFormat] = useState<'csv' | 'json' | 'sql'>('csv')
  const [exportEncrypt, setExportEncrypt] = useState(false)
  const [exportPassword, setExportPassword] = useState('')
  const [exporting, setExporting] = useState(false)
  const [tableInfoOpen, setTableInfoOpen] = useState(false)
  const [tableInfoLoading, setTableInfoLoading] = useState(false)
  const [tableInfoMode, setTableInfoMode] = useState<'list' | 'sql'>('list')
  const [tableInfo, setTableInfo] = useState<{
    schema?: string
    table?: string
    columns?: {
      name: string
      data_type: string
      nullable: boolean
      default?: string
      comment?: string
    }[]
    ddl?: string
  } | null>(null)
  const [tableInfoError, setTableInfoError] = useState('')
  const [leftWidth, setLeftWidth] = useState(saved.leftWidth)
  const [leftCollapsed, setLeftCollapsed] = useState(false)
  const [editorHeight, setEditorHeight] = useState(saved.editorHeight)
  const [histWidth, setHistWidth] = useState(saved.histWidth)
  const [storeTab, setStoreTab] = useState(() => {
    const tab = (location.state as { storeTab?: string } | null)?.storeTab
    return tab === 'hist' || tab === 'fav' ? tab : 'fav'
  })
  const [favoriteBusy, setFavoriteBusy] = useState(false)
  const writingFavorite = useRef(false)
  const favorites = useQueryFavorites({
    userId, tenantId, active: pageActive, allowed, catalogError, catalogLoading: treeLoading,
    showStatus: storeTab === 'fav' || !visibleTabs.length,
    showPage: storeTab === 'fav' && (visibleTabs.length > 0 || (treeLoading && !databases.length && tabs.length > 0)),
    boundIds: [tabs.find(t => t.key === activeKey)?.favId, ...tabs.map(t => t.favId)].filter(Boolean),
  })
  const favoriteFor = (tab: TabItem) => {
    const item = tab.favId ? favorites.byId.get(tab.favId) : undefined
    return item && sameTarget(item, tab) ? item : undefined
  }
  // 兼容旧工作区的收藏绑定。已有基准版本的编辑器不会被后台刷新推进版本。
  useEffect(() => {
    if (favorites.state.loading || favorites.state.legacy) return
    setTabs(list => {
      let changed = false
      const next = list.map(t => {
        const item = !t.favVersion && favoriteFor(t)
        if (!item?.version) return t
        changed = true
        return { ...t, favVersion: item.version }
      })
      return changed ? next : list
    })
  }, [favorites.byId, favorites.state.loading, favorites.state.legacy])
  const [history, setHistory] = useState<HistItem[]>(() => loadJSON<HistItem[]>(histStoreKey, []))
  const [favVisible, setFavVisible] = useState(false)
  const favoriteFormTab = useRef<Pick<TabItem, 'key' | 'dbId' | 'localFavorite'>>()
  const [favMode, setFavMode] = useState<'create' | 'saveas'>('create')
  const [favName, setFavName] = useState('')
  const [favSql, setFavSql] = useState('')
  const [treeData, setTreeData] = useState<DataNode[]>([])
  const [manualKeys, setManualKeys] = useState<React.Key[]>([])
  const [searchKeys, setSearchKeys] = useState<React.Key[]>([])
  const filtering = Boolean(filterKeyword.trim() || envFilter)
  const expandedKeys = filtering ? searchKeys : manualKeys
  const setExpandedKeys = filtering ? setSearchKeys : setManualKeys
  const firstRestore = useRef(true)
  const [selectedKeys, setSelectedKeys] = useState<React.Key[]>([])

  useEffect(() => {
    const tab = (location.state as { storeTab?: string } | null)?.storeTab
    if (tab === 'hist' || tab === 'fav') setStoreTab(tab)
  }, [location.state])

  const current = visibleTabs.find(t => t.key === activeKey) || null
  const visibleHistory = useMemo(() => history.filter(allowed), [history, allowed])
  useLayoutEffect(() => {
    suggest.close()
    setTableInfoOpen(false)
    setCellDetail(null)
    setDirectExportOpen(false)
    setFavVisible(false)
  }, [current?.dbId])
  const resultKeyword = current?.resultKeyword || ''
  const resultPage = Math.max(current?.resultPage || 1, 1)

  useLayoutEffect(() => {
    const el = sqlBoxRef.current
    if (!el) return
    if (collapseSelectionRef.current) {
      if (el.value !== (current?.sql || '')) return
      collapseSelectionRef.current = false
      const pos = el.value.length
      el.setSelectionRange(pos, pos)
      return
    }
    const saved = selectionRestoreRef.current
    if (!saved) return
    if (saved.start < 0 || saved.end > el.value.length || el.value !== saved.sql) return
    const active = document.activeElement as HTMLElement | null
    if (active && active !== el && active !== document.body) {
      const tag = active.tagName
      if (tag === 'INPUT' || tag === 'TEXTAREA' || active.isContentEditable) return
    }
    el.focus()
    el.setSelectionRange(saved.start, saved.end)
  }, [selectionEpoch, current?.sql, current?.key])

  const dbTypeOf = useCallback((db: any) => normalizeType(instMap[db.instance_id]?.db_type), [instMap])
  const dbEnv = useCallback((db: any) => resolveDbEnv(db, instMap[db.instance_id]) || '未分组', [instMap])

  const instanceHint = useCallback((db: any) => {
    const inst = instMap[db?.instance_id] || {}
    return inst.name || inst.domain_name || (inst.domains && inst.domains[0]) || inst.host || ''
  }, [instMap])

  const dbTagText = useCallback((db: any) => dbAliasFromTags(db), [])

  const dbTag = useCallback((db: any) => dbTagText(db), [dbTagText])

  const sortDbs = useCallback((dbs: any[]) => {
    return [...dbs].sort((a, b) => {
      const ra = typeRank(dbTypeOf(a))
      const rb = typeRank(dbTypeOf(b))
      if (ra !== rb) return ra - rb
      const ta = dbTypeOf(a)
      const tb = dbTypeOf(b)
      if (ta !== tb) return ta.localeCompare(tb)
      const dispA = dbTagText(a) || a.db_name
      const dispB = dbTagText(b) || b.db_name
      const byDisp = cmpName(dispA, dispB)
      if (byDisp) return byDisp
      return cmpName(a.db_name, b.db_name)
    })
  }, [dbTypeOf, dbTagText])

  const searchIndex = useMemo(() => {
    const map = new Map<string, string>()
    for (const db of databases) {
      const id = String(db?.id || '')
      if (!id) continue
      const hay = [
        String(db.db_name || ''),
        dbTags(db).join(' '),
        instanceHint(db),
      ].join(' ').toLowerCase()
      map.set(id, hay)
    }
    return map
  }, [databases, instanceHint])

  useEffect(() => {
    if (!keyword.trim()) {
      setFilterKeyword(keyword)
      return
    }
    const timer = window.setTimeout(() => setFilterKeyword(keyword), 150)
    return () => window.clearTimeout(timer)
  }, [keyword])

  const matchKeyword = useCallback((db: any) => {
    const kw = filterKeyword.trim().toLowerCase()
    if (!kw) return true
    const hay = searchIndex.get(String(db?.id || ''))
    if (hay != null) return hay.includes(kw)
    const fallback = [
      String(db?.db_name || ''),
      dbTags(db).join(' '),
      instanceHint(db),
    ].join(' ').toLowerCase()
    return fallback.includes(kw)
  }, [filterKeyword, searchIndex, instanceHint])

  const groupedDbs = useCallback(() => {
    const groups = new Map<string, any[]>()
    for (const db of databases) {
      const t = dbTypeOf(db)
      if (t === 'kafka' || t === 'redis') continue
      const envName = dbEnv(db)
      if (envFilter && envName !== envFilter) continue
      if (!matchKeyword(db)) continue
      if (!groups.has(envName)) groups.set(envName, [])
      groups.get(envName)!.push(db)
    }
    for (const [name, list] of groups) {
      groups.set(name, sortDbs(list))
    }
    return groups
  }, [databases, envFilter, matchKeyword, dbEnv, dbTypeOf, sortDbs])

  function highlightLabel(text: any): React.ReactNode {
    const kw = filterKeyword.trim()
    const raw = String(text || '')
    if (!kw) return raw
    const idx = raw.toLowerCase().indexOf(kw.toLowerCase())
    if (idx < 0) return raw
    return (
      <>
        {raw.slice(0, idx)}
        <span className="hit">{raw.slice(idx, idx + kw.length)}</span>
        {raw.slice(idx + kw.length)}
      </>
    )
  }

  const renderNodeTitle = useCallback((node: any): React.ReactNode => {
    const data = node.raw || {}
    if (data.type === 'db') {
      const tip = data.dbName && data.dbName !== data.label
        ? `${data.label}（${data.dbName}）`
        : data.label
      return (
        <span className="tree-node" title={tip}>
          <DbTypeIcon type={data.dbType} size={16} />
          <span className="tree-label">{highlightLabel(data.label)}</span>
          {data.tag ? <span className="tree-tag">{data.tag}</span> : null}
        </span>
      )
    }
    if (data.type === 'table') {
      return (
        <span className="tree-node" title={data.label}>
          <span className="table-ico">{tableSvg}</span>
          <span className="tree-label">{highlightLabel(data.label)}</span>
        </span>
      )
    }
    if (data.type === 'env') {
      return <span className="tree-node"><span className="tree-label">{data.label}</span><span className="tree-tag">({data.count})</span></span>
    }
    if (data.type === 'empty') {
      return <span className="tree-node"><span className="tree-label muted">{data.label}</span></span>
    }
    return <span className="tree-node"><span className="tree-label">{highlightLabel(data.label)}</span></span>
  }, [filterKeyword])

  const buildNode = useCallback((raw: any, isLeaf: boolean, children?: DataNode[]): DataNode => {
    const node: DataNode = {
      key: raw.id,
      isLeaf,
      // @ts-ignore keep raw payload for click / loadData
      raw,
      title: undefined,
    }
    if (children) node.children = children
    return node
  }, [])

  const fetchTables = useCallback((dbId: string): Promise<{ names: string[]; error: string }> => {
    if (Object.prototype.hasOwnProperty.call(tablesMap, dbId)) {
      return Promise.resolve({ names: tablesMap[dbId], error: '' })
    }
    if (tableLoads.current[dbId]) return tableLoads.current[dbId]
    const p = api.get(`/databases/${dbId}/tables`)
      .then((res) => {
        const names: string[] = res.data.data || []
        const hint = String(res.data?.message || '').trim()
        setTablesMap((m) => ({ ...m, [dbId]: names }))
        return { names, error: !names.length && hint ? hint : '' }
      })
      .catch((e: any) => {
        const hint = String(e?.response?.data?.message || e?.message || '加载表失败').trim()
        setTablesMap((m) => ({ ...m, [dbId]: [] }))
        return { names: [] as string[], error: hint }
      })
      .finally(() => {
        delete tableLoads.current[dbId]
      })
    tableLoads.current[dbId] = p
    return p
  }, [tablesMap])

  /** 环境节点直接带上库子节点（库列表已在本地）；表节点仍懒加载 */
  const rootNodes = useCallback((): DataNode[] => {
    const entries = [...groupedDbs().entries()].sort((a, b) => {
      if (a[0] === '未分组') return 1
      if (b[0] === '未分组') return -1
      return cmpName(a[0], b[0])
    })
    return entries.map(([name, dbs]) => {
      const dbChildren = dbs.map((db) => {
        const inst = instMap[db.instance_id] || {}
        const alias = dbTagText(db)
        const dbName = String(db.db_name || '')
        // 主标题为库名；有 alias/label 时 tag 展示短名
        const label = dbName || alias
        return buildNode({
          id: db.id,
          label,
          dbName,
          type: 'db',
          dbId: db.id,
          env: resolveDbEnv(db, inst) || '未分组',
          dbType: inst.db_type,
          tag: alias && alias !== dbName ? alias : '',
        }, false)
      })
      return buildNode(
        { id: `env:${name}`, label: name, count: dbChildren.length, type: 'env', env: name },
        dbChildren.length === 0,
        dbChildren,
      )
    })
  }, [groupedDbs, buildNode, instMap, dbTagText])

  const rebuildTree = useCallback(() => {
    const roots = rootNodes()
    setTreeData((prev) => {
      // 保留已懒加载的表 children，避免 tablesMap 无关更新冲掉展开内容
      const prevTables = new Map<React.Key, DataNode[]>()
      const collect = (nodes: DataNode[] | undefined) => {
        for (const n of nodes || []) {
          const raw = (n as any).raw
          if (raw?.type === 'db' && n.children?.length) prevTables.set(n.key, n.children)
          if (n.children) collect(n.children)
        }
      }
      collect(prev)
      if (!prevTables.size) return roots
      return roots.map((env) => ({
        ...env,
        children: (env.children || []).map((db) => {
          const kept = prevTables.get(db.key)
          return kept ? { ...db, children: kept } : db
        }),
      }))
    })
  }, [rootNodes])

  useLayoutEffect(rebuildTree, [rebuildTree])

  // 搜索展开状态与手动操作分开，清空搜索后恢复原来的展开项。
  useLayoutEffect(() => {
    if (filtering) setSearchKeys(rootNodes().map(r => r.key))
  }, [filterKeyword, envFilter, filtering, rootNodes])

  const onLoadData = useCallback((node: any): Promise<void> => {
    const data = node.raw || {}
    // 环境节点已预置库列表，无需再 load
    if (data.type !== 'db') return Promise.resolve()
    // 已有子节点则跳过
    if (node.children?.length) return Promise.resolve()
    return fetchTables(data.dbId).then(({ names, error }) => {
      let children: DataNode[]
      if (!names.length) {
        children = [buildNode({ id: `${data.dbId}__empty`, label: error || '暂无表', type: 'empty' }, true)]
      } else {
        children = [...names].sort(cmpName).map((name) => buildNode({
          id: `${data.dbId}__${name}`,
          label: name,
          type: 'table',
          dbId: data.dbId,
          table: name,
          env: data.env,
          dbType: data.dbType,
        }, true))
      }
      updateTreeChildren(data.id, children)
    })
  }, [buildNode, fetchTables])

  useEffect(() => {
    const kwChanged = filterKwSeenRef.current !== filterKeyword
    filterKwSeenRef.current = filterKeyword
    const dbId = current?.dbId
    if (!dbId) {
      if (databases.length) firstRestore.current = false
      revealDbRef.current = ''
      pendingRevealRef.current = false
      setSelectedKeys((prev) => (prev.length ? [] : prev))
      return
    }
    const db = databases.find((d) => d.id === dbId)
    if (!db) return
    if (firstRestore.current) {
      firstRestore.current = false
      revealDbRef.current = dbId
      setSelectedKeys([dbId])
      return
    }
    const envName = dbEnv(db)
    const hidden = (envFilter && envName !== envFilter) || !matchKeyword(db)
    if (revealDbRef.current !== dbId) {
      revealDbRef.current = dbId
      pendingRevealRef.current = true
      if (hidden) {
        if (envFilter && envName !== envFilter) setEnvFilter('')
        if (!matchKeyword(db)) {
          setKeyword('')
          setFilterKeyword('')
        }
        return
      }
    }
    // 搜索只改过滤结果。当前页签没换时，不展开库、不拉表。
    if (!pendingRevealRef.current) {
      if (kwChanged && !hidden) {
        setSelectedKeys((prev) => (prev.length === 1 && prev[0] === db.id ? prev : [db.id]))
      }
      return
    }
    if (hidden) return
    setSelectedKeys((prev) => (prev.length === 1 && prev[0] === db.id ? prev : [db.id]))
    if (!findTreeNode(treeData, db.id)) return
    pendingRevealRef.current = false
    // 页签切换、关闭和恢复只定位到库。保留手动展开状态，表由箭头展开时懒加载。
    const envKey = `env:${envName}`
    setExpandedKeys((prev) => prev.includes(envKey) ? prev : [...prev, envKey])
  }, [current?.dbId, databases, filterKeyword, envFilter, treeData, dbEnv, matchKeyword])

  useLayoutEffect(() => {
    const el = treeBoxRef.current
    if (!el) return
    const apply = () => {
      const h = el.clientHeight
      setTreeHeight((prev) => (prev === h ? prev : h))
    }
    apply()
    const ro = new ResizeObserver(apply)
    ro.observe(el)
    return () => ro.disconnect()
  }, [leftCollapsed])

  useEffect(() => {
    if (!selectedKeys.length || treeHeight <= 0) return
    const key = selectedKeys[0]
    const frame = requestAnimationFrame(() => {
      treeRef.current?.scrollTo?.({ key, align: 'auto' })
    })
    return () => cancelAnimationFrame(frame)
  }, [selectedKeys, treeHeight])

  function updateTreeChildren(key: React.Key, children: DataNode[]) {
    setTreeData((list) => {
      const walk = (nodes: DataNode[]): DataNode[] => nodes.map((n) => {
        if (n.key === key) return { ...n, children, isLeaf: false }
        if (n.children) return { ...n, children: walk(n.children) }
        return n
      })
      return walk(list)
    })
  }

  const activeResult = useMemo(() => {
    if (!current) return null
    const list = current.results?.length ? current.results : current.result ? [current.result] : []
    if (!list.length) return null
    const idx = Math.min(Math.max(current.resultIdx || 0, 0), list.length - 1)
    return list[idx]
  }, [current])

  const resultRowsAll = useMemo(() => {
    const res = activeResult
    if (!res) return []
    return (res.rows || []).map((row, ri) => {
      const obj: Record<string, any> = { __k: ri }
      ;(res.columns || []).forEach((_, i) => {
        obj[resultCellKey(i)] = cellText(row[i])
      })
      return obj
    })
  }, [activeResult])

  const resultRowsFiltered = useMemo(() => {
    const q = resultKeyword.trim().toLowerCase()
    if (!q) return resultRowsAll
    return resultRowsAll.filter((row) =>
      Object.keys(row).some((k) => k !== '__k' && String(row[k] ?? '').toLowerCase().includes(q)),
    )
  }, [resultRowsAll, resultKeyword])

  const resultRows = useMemo(() => {
    const start = (Math.max(resultPage, 1) - 1) * resultPageSize
    return resultRowsFiltered.slice(start, start + resultPageSize)
  }, [resultRowsFiltered, resultPage, resultPageSize])

  const resultSig = `${current?.key || ''}|${current?.resultIdx || 0}|${(activeResult?.columns || []).join('\0')}|${activeResult?.elapsed_ms || 0}`
  useEffect(() => {
    colDragRef.current = false
    setCellDetail(null)
    setCellPretty(false)
  }, [resultSig])

  useEffect(() => {
    if (colDragRef.current) return
    const cols = activeResult?.columns || []
    if (!cols.length) {
      setColWidths([])
      return
    }
    const widths = cols.map((name, i) => {
      let w = measureResultText(name) + 36
      for (const row of resultRows) {
        w = Math.max(w, measureResultText(String(row[resultCellKey(i)] ?? '')) + 36)
        if (w >= RESULT_COL_MAX) {
          w = RESULT_COL_MAX
          break
        }
      }
      return Math.max(RESULT_COL_MIN, Math.min(RESULT_COL_MAX, Math.ceil(w)))
    })
    setColWidths(widths)
  }, [activeResult, resultRows, resultSig])

  function startColResize(e: React.MouseEvent, index: number) {
    e.preventDefault()
    e.stopPropagation()
    colDragRef.current = true
    const startX = e.clientX
    const startW = colWidths[index] || 120
    const move = (ev: MouseEvent) => {
      const next = Math.max(RESULT_COL_MIN, startW + ev.clientX - startX)
      setColWidths((list) => {
        const copy = list.slice()
        copy[index] = next
        return copy
      })
    }
    const up = () => {
      document.removeEventListener('mousemove', move)
      document.removeEventListener('mouseup', up)
    }
    document.addEventListener('mousemove', move)
    document.addEventListener('mouseup', up)
  }

  function openCellDetail(pageIndex: number, col: number) {
    const row = (Math.max(resultPage, 1) - 1) * resultPageSize + pageIndex
    setCellPretty(false)
    setCellDetail({ row, col })
  }

  const execSQLText = useMemo(() => {
    const v = String(activeResult?.valid_sql || current?.sql || '').trim()
    return v.replace(/\s+/g, ' ')
  }, [activeResult?.valid_sql, current?.sql])

  const resultTableName = useMemo(() => {
    const sql = String(activeResult?.valid_sql || current?.sql || '')
    const m = /\bfrom\s+(?:([`"\[]?[\w$]+[`"\]]?)\.)?([`"\[]?[\w$]+[`"\]]?)/i.exec(sql)
    if (!m) return current?.table || ''
    const schema = (m[1] || '').replace(/[`"[\]]/g, '')
    const table = (m[2] || '').replace(/[`"[\]]/g, '')
    return schema ? `${schema}.${table}` : table
  }, [activeResult?.valid_sql, current?.sql, current?.table])

  const openTableInfo = async () => {
    if (!current?.dbId) {
      message.warning('请先选择数据库')
      return
    }
    const sql = String(activeResult?.valid_sql || current.sql || '').trim()
    if (!sql) {
      message.warning('请先编写或执行 SQL')
      return
    }
    setTableInfoOpen(true)
    setTableInfoMode('list')
    setTableInfo(null)
    setTableInfoError('')
    setTableInfoLoading(true)
    try {
      const { data } = await api.post('/query/table-info', {
        database_id: current.dbId,
        sql,
      })
      setTableInfo(data?.data || null)
    } catch (e: any) {
      setTableInfoError(e?.response?.data?.message || e?.message || '获取表信息失败')
    } finally {
      setTableInfoLoading(false)
    }
  }

  const copyTableDDL = async () => {
    const text = String(tableInfo?.ddl || '').trim()
    if (!text) {
      message.warning('无可复制的 SQL')
      return
    }
    try {
      await navigator.clipboard.writeText(text)
      message.success('已复制')
    } catch {
      message.error('复制失败')
    }
  }

  // 结果区高度变化时用像素设置 scroll.y；需扣除表头与横向滚动条，否则滚到底最后一行被裁切
  useEffect(() => {
    const el = resultTableWrapRef.current
    if (!el || typeof ResizeObserver === 'undefined') return
    const measure = () => {
      const wrapH = el.clientHeight
      const header =
        el.querySelector('.ant-table-header') ||
        el.querySelector('.ant-table-thead')
      const headerH = header instanceof HTMLElement ? header.offsetHeight : 39
      // scroll.x 时底部会出现横向滚动条，占掉一部分可视高度
      const hScrollReserve = 14
      setResultScrollY(Math.max(120, wrapH - headerH - hScrollReserve))
    }
    measure()
    const ro = new ResizeObserver(measure)
    ro.observe(el)
    // 表头渲染后再量一次，避免初次 header 尚未挂载
    const t = window.setTimeout(measure, 0)
    return () => {
      ro.disconnect()
      window.clearTimeout(t)
    }
  }, [!!activeResult, editorHeight, leftCollapsed, resultPageSize, activeResult?.columns?.length])

  const mergeRemoteHistory = useCallback(async () => {
    try {
      const { data: histRes } = await api.get('/query/history').catch(() => ({ data: { data: [] } }))
      const remoteHist: HistItem[] = (histRes?.data || [])
        .filter((h: any) => h?.statement)
        .map((h: any) => {
          const instanceId = String(h.instance_id || '')
          const inst = instanceId ? instMap[instanceId] : undefined
          const hits = instanceId
            ? databases.filter((d) => d.db_name === (h.target || '') && d.instance_id === instanceId)
            : []
          const db = hits[0]
          const env = db ? resolveDbEnv(db, inst) : String(inst?.idc || '').trim()
          return {
            id: h.id,
            dbId: db?.id || '',
            dbName: h.target || '',
            env,
            instanceId,
            sql: h.statement,
            ts: Date.parse(h.created_at) || Date.now(),
          }
        })
      if (!remoteHist.length) return
      setHistory((local) => {
        const map = new Map<string, HistItem>()
        // 服务端优先（按当前用户审计），再补本地未同步项
        for (const h of [...remoteHist, ...local]) {
          const key = `${h.sql}|${h.dbName}|${h.env || ''}|${h.instanceId || ''}`
          if (!map.has(key)) map.set(key, h)
        }
        const next = Array.from(map.values()).sort((a, b) => b.ts - a.ts).slice(0, 100)
        saveJSON(histStoreKey, next)
        return next
      })
    } catch {
      /* ignore */
    }
  }, [databases, instMap, histStoreKey])

  useEffect(() => {
    if (storeTab === 'hist' && databases.length) void mergeRemoteHistory()
  }, [storeTab, mergeRemoteHistory])

  const envPeers = useMemo(() => {
    if (!current) return []
    const rows = databases.filter((d) => d.db_name === current.dbName)
    rows.sort((a, b) => {
      const ia = instMap[a.instance_id]
      const ib = instMap[b.instance_id]
      const ea = resolveDbEnv(a, ia)
      const eb = resolveDbEnv(b, ib)
      if (!ea && eb) return 1
      if (ea && !eb) return -1
      const byEnv = cmpName(ea, eb)
      if (byEnv) return byEnv
      return cmpName(peerMark(a, ia), peerMark(b, ib))
    })
    return rows
  }, [current, databases, instMap])

  const currentEnvShown = useMemo(() => {
    if (!current) return null
    const db = databases.find((d) => d.id === current.dbId) || {
      id: current.dbId,
      db_name: current.dbName,
      instance_id: current.instanceId,
      tags: current.env ? [`idc=${current.env}`] : [],
    }
    return peerEnvLabel(db, instMap[current.instanceId])
  }, [current, databases, instMap])

  useEffect(() => {
    setEnvPickOpen(false)
  }, [activeKey])

  // persist
  useEffect(() => {
    function persist(list: TabItem[]) {
      try {
        const payload = {
          activeKey: activeKey || requestedKey,
          leftWidth,
          editorHeight,
          histWidth,
          tabs: list.map((t) => ({
            key: t.key,
            dbId: t.dbId,
            dbName: t.dbName,
            dbType: t.dbType,
            env: t.env,
            instanceId: t.instanceId,
            tag: t.tag,
            table: t.table,
            sql: t.sql,
            ts: t.ts,
            favId: t.favId || '',
            favVersion: t.favVersion || '',
            localFavorite: t.localFavorite,
            alias: t.alias || '',
            executedSql: t.executedSql || '',
            error: t.error || '',
            result: t.result && (t.result.rows?.length || 0) <= 200 ? t.result : null,
          })),
        }
        try {
          writeQueryWorkspace(userId, tenantId, JSON.stringify(payload))
        } catch {
          payload.tabs = payload.tabs.map((t) => ({ ...t, result: null }))
          writeQueryWorkspace(userId, tenantId, JSON.stringify(payload))
        }
        return true
      } catch { return false }
    }
    persist(tabs)
    // 页面跳转不会保证 React 执行卸载清理，刷新前同步保存尚未提交的输入。
    function saveBeforeReload(event: Event) {
      const sql = sqlBoxRef.current?.value
      if (event.type === 'pagehide' && !tabs.some(t => t.key === activeKey && sql != null && sql !== t.sql)) return
      const list = tabs.map(t => t.key === activeKey && sql != null ? { ...t, sql } : t)
      if (!persist(list)) event.preventDefault()
    }
    window.addEventListener('keeplus:before-chunk-reload', saveBeforeReload)
    window.addEventListener('pagehide', saveBeforeReload)
    return () => {
      window.removeEventListener('keeplus:before-chunk-reload', saveBeforeReload)
      window.removeEventListener('pagehide', saveBeforeReload)
      const live = sqlLiveRef.current
      if (live && tabs.some(t => t.key === live.key && t.sql !== live.sql)) {
        persist(tabs.map(t => t.key === live.key ? { ...t, sql: live.sql } : t))
      }
    }
  }, [tabs, activeKey, leftWidth, editorHeight, histWidth, requestedKey, userId, tenantId])

  function updateCurrent(patch: Partial<TabItem>) {
    if (Object.prototype.hasOwnProperty.call(patch, 'sql')) setSqlEpoch((n) => n + 1)
    setTabs((list) => list.map((t) => (t.key === activeKey ? { ...t, ...patch } : t)))
  }

  function editorSql(fallback = ''): string {
    return sqlBoxRef.current?.value ?? fallback
  }

  function commitEditorSql(sql: string) {
    const key = activeKey
    if (!key) return
    sqlLiveRef.current = { key, sql }
    setTabs((list) => {
      let changed = false
      const next = list.map((t) => {
        if (t.key !== key || t.sql === sql) return t
        changed = true
        return { ...t, sql }
      })
      return changed ? next : list
    })
  }

  function selectTab(key: string) {
    if (key !== activeKey) flushSqlRef.current?.()
    setActiveKey(key)
  }

  function quoteTable(name: string, dbType: any): string {
    if (!name) return name
    if (name.includes('`') || name.includes('"') || name.includes('[')) return name
    const t = normalizeType(dbType)
    if (t === 'postgres' || t === 'cockroachdb' || t === 'oracle') {
      return name.split('.').map((p) => (/^[a-zA-Z_][a-zA-Z0-9_]*$/.test(p) ? p : `"${p}"`)).join('.')
    }
    if (t === 'sqlserver') {
      return name.split('.').map((p) => (/^[a-zA-Z_][a-zA-Z0-9_]*$/.test(p) ? p : `[${p}]`)).join('.')
    }
    if (name.includes('-') || /[^a-zA-Z0-9_.]/.test(name)) return `\`${name}\``
    return name
  }

  type TabOptions = Pick<TabItem, 'favId' | 'favVersion' | 'localFavorite'> & { sql?: string; table?: string; run?: boolean }
  function newTab(db: any, opt: TabOptions = {}): TabItem {
    const inst = instMap[db.instance_id] || {}
    return {
      key: `${Date.now()}-${Math.random().toString(36).slice(2, 8)}`,
      dbId: db.id,
      dbName: db.db_name,
      dbType: inst.db_type || '',
      env: resolveDbEnv(db, inst),
      instanceId: db.instance_id,
      tag: dbTag(db),
      table: opt.table || '',
      sql: opt.sql || '',
      ts: Date.now(),
      favId: opt.favId || '',
      favVersion: opt.favVersion || '',
      localFavorite: opt.localFavorite,
      result: null,
      error: '',
    }
  }

  function openDB(db: any, opt: TabOptions = {}): TabItem {
    const exist = visibleTabs.find((t) => t.dbId === db.id && !t.table)
    if (exist && !opt.table && opt.sql === undefined) {
      selectTab(exist.key)
      return exist
    }
    const sql = opt.sql ?? (opt.table
      ? `SELECT * FROM ${quoteTable(opt.table, instMap[db.instance_id]?.db_type)} LIMIT 50;`
      : '')
    const tab = newTab(db, { ...opt, sql })
    setTabs((list) => [...list, tab])
    selectTab(tab.key)
    if (opt.run) runSQL(tab)
    return tab
  }

  function onTreeSelect(_: React.Key[], info: any) {
    const data = info?.node?.raw || {}
    if (data.type === 'env') {
      setExpandedKeys((keys) => keys.includes(data.id)
        ? keys.filter((key) => key !== data.id)
        : [...keys, data.id])
      return
    }
    if (data.type === 'empty') return
    const db = databases.find((d) => d.id === data.dbId || d.id === data.id)
    if (!db) return
    if (data.type === 'table') {
      flushSqlRef.current?.()
      const existTab = tabs.find((t) => t.key === activeKey && t.dbId === db.id)
      const targetKey = existTab ? existTab.key : openDB(db).key
      const sql = `SELECT * FROM ${quoteTable(data.table, data.dbType)} LIMIT 50;`
      setSqlEpoch((n) => n + 1)
      setTabs((list) => list.map((t) => (t.key === targetKey ? { ...t, sql, table: data.table } : t)))
      selectTab(targetKey)
      return
    }
    // 从树上选库时节点已经可见，无需再次定位。
    revealDbRef.current = db.id
    pendingRevealRef.current = false
    setSelectedKeys([db.id])
    openDB(db)
  }

  function closeTab(key: string) {
    if (key === activeKey) flushSqlRef.current?.()
    setTabs((list) => {
      const idx = visibleTabs.findIndex((t) => t.key === key)
      if (idx < 0) return list
      const next = list.filter((t) => t.key !== key)
      if (activeKey === key) {
        const fallback = visibleTabs[idx + 1] || visibleTabs[idx - 1]
        setActiveKey(fallback?.key || '')
      }
      return next
    })
  }

  function addTab() {
    const db = databases.find((d) => d.id === current?.dbId)
    if (!db) return
    const tab = newTab(db, { sql: '' })
    setTabs((list) => [...list, tab])
    selectTab(tab.key)
  }

  const switchRequest = useRef(0)
  useEffect(() => {
    return () => { switchRequest.current++ }
  }, [activeKey, current?.dbId, running, pageActive])

  async function switchEnv(target: any) {
    if (!target || !current || running || target.id === current.dbId) return
    const request = ++switchRequest.current
    favorites.cancelDetail()
    const entry = await loadTree(true)
    if (request !== switchRequest.current) return
    const db = entry?.databases.find(d => d.id === target.id)
    const inst = entry?.instances.find(i => i.id === db?.instance_id)
    const expected = {
      dbId: target.id, dbName: current.dbName, instanceId: target.instance_id, env: dbEnv(target),
    }
    if (!matchesQueryTarget(expected, db, inst)) {
      message.warning('目标环境不可用或授权已变更，请重新选择数据库')
      return
    }
    const sql = editorSql(current.sql)
    flushSqlRef.current?.()
    const key = current.key
    sqlLiveRef.current = { key, sql }
    setTabs((list) => list.map((t) => (t.key === key ? {
      ...t,
      dbId: db.id,
      favId: '',
      favVersion: '',
      localFavorite: undefined,
      dbName: db.db_name || t.dbName,
      dbType: inst.db_type || t.dbType,
      env: resolveDbEnv(db, inst),
      instanceId: db.instance_id || '',
      tag: dbTag(db),
      table: '',
      sql,
      result: null,
      results: undefined,
      resultIdx: 0,
      error: '',
      executedSql: '',
      resultKeyword: '',
      resultPage: 1,
    } : t)))
  }

  function cycleEnv() {
    if (!current || envPeers.length < 2) return
    const idx = envPeers.findIndex((d) => d.id === current.dbId)
    const next = envPeers[(idx + 1) % envPeers.length]
    switchEnv(next)
  }

  function sqlUndoBucket(key: string) {
    const all = sqlUndoRef.current
    if (!all[key]) all[key] = { undo: [], redo: [] }
    return all[key]
  }

  function noteSqlEdit(key: string, snap: SqlSnap) {
    if (!key) return
    const bucket = sqlUndoBucket(key)
    const top = bucket.undo[bucket.undo.length - 1]
    if (top && top.sql === snap.sql && top.cursor === snap.cursor) return
    bucket.undo.push(snap)
    if (bucket.undo.length > 100) bucket.undo.shift()
    bucket.redo = []
  }

  function noteSqlBeforeInput(e: React.FormEvent<HTMLTextAreaElement>) {
    if (!current) return
    const el = e.currentTarget
    noteSqlEdit(current.key, { sql: el.value, cursor: el.selectionStart ?? 0 })
  }

  function placeSqlCursor(cursor: number, sql: string) {
    placeSqlRange(cursor, cursor, sql)
  }

  function placeSqlRange(start: number, end: number, sql: string) {
    setTimeout(() => {
      const el = sqlBoxRef.current
      if (!el) return
      const a = Math.max(0, Math.min(start, sql.length))
      const b = Math.max(0, Math.min(end, sql.length))
      el.focus()
      el.setSelectionRange(a, b)
    }, 0)
  }

  function undoSql() {
    if (!current) return
    flushSqlRef.current?.()
    const live = editorSql(current.sql || '')
    const bucket = sqlUndoBucket(current.key)
    const prev = bucket.undo.pop()
    if (!prev) return
    const el = sqlBoxRef.current
    bucket.redo.push({
      sql: live,
      cursor: el ? el.selectionStart ?? live.length : live.length,
    })
    if (bucket.redo.length > 100) bucket.redo.shift()
    suggest.close()
    updateCurrent({ sql: prev.sql })
    placeSqlCursor(prev.cursor, prev.sql)
  }

  function redoSql() {
    if (!current) return
    flushSqlRef.current?.()
    const live = editorSql(current.sql || '')
    const bucket = sqlUndoBucket(current.key)
    const next = bucket.redo.pop()
    if (!next) return
    const el = sqlBoxRef.current
    bucket.undo.push({
      sql: live,
      cursor: el ? el.selectionStart ?? live.length : live.length,
    })
    if (bucket.undo.length > 100) bucket.undo.shift()
    suggest.close()
    updateCurrent({ sql: next.sql })
    placeSqlCursor(next.cursor, next.sql)
  }

  function formatSQL() {
    if (!current) return
    flushSqlRef.current?.()
    const source = editorSql(current.sql || '')
    const result = formatSqlContent(source)
    if (!result.ok) {
      message.warning(result.error || 'SQL 美化失败')
      return
    }
    if (result.unchanged) {
      message.info('SQL 已是规范格式')
      return
    }
    noteSqlEdit(current.key, { sql: source, cursor: sqlBoxRef.current?.selectionStart ?? 0 })
    updateCurrent({ sql: result.text })
  }

  function onSqlKey(e: React.KeyboardEvent<HTMLTextAreaElement>) {
    if (favorites.view) return
    if (suggest.onKeyDown(e)) return
    if ((e.ctrlKey || e.metaKey) && !e.altKey && e.key.toLowerCase() === 'z' && !e.nativeEvent.isComposing) {
      e.preventDefault()
      if (e.shiftKey) redoSql()
      else undoSql()
      return
    }
    const el = e.currentTarget
    const plain = !e.metaKey && !e.shiftKey && !e.altKey && !e.nativeEvent.isComposing
    if (plain && e.ctrlKey && e.key.toLowerCase() === 'a') {
      e.preventDefault()
      el.setSelectionRange(0, el.value.length)
      return
    }
    if (plain && !e.ctrlKey && e.key === 'Escape' && el.selectionStart !== el.selectionEnd) {
      e.preventDefault()
      const end = el.selectionEnd
      el.setSelectionRange(end, end)
      return
    }
    if ((e.ctrlKey || e.metaKey) && !e.altKey && !e.nativeEvent.isComposing && (e.key === '/' || e.key === '?')) {
      e.preventDefault()
      applyLineComment(e.shiftKey || e.key === '?' ? 'uncomment' : 'comment')
      return
    }
    if ((e.ctrlKey || e.metaKey) && e.key === 'Enter' && !e.shiftKey) {
      e.preventDefault()
      suggest.close()
      runSQL()
    }
  }

  function applyLineComment(mode: SqlCommentMode) {
    if (!current) return
    flushSqlRef.current?.()
    const el = sqlBoxRef.current
    const sql = el?.value ?? current.sql ?? ''
    const start = el?.selectionStart ?? sql.length
    const end = el?.selectionEnd ?? start
    const next = applySqlLineComment(sql, start, end, mode)
    if (next.text === sql) {
      placeSqlRange(next.start, next.end, sql)
      return
    }
    noteSqlEdit(current.key, { sql, cursor: start })
    suggest.close()
    updateCurrent({ sql: next.text })
    placeSqlRange(next.start, next.end, next.text)
  }

  function pushHistory(tab: TabItem) {
    setHistory((list) => {
      const next = [
        { id: `${Date.now()}`, dbId: tab.dbId, dbName: tab.dbName, sql: tab.sql, ts: Date.now() },
        ...list.filter((h) => h.sql !== tab.sql || h.dbId !== tab.dbId),
      ].slice(0, 100)
      saveJSON(histStoreKey, next)
      return next
    })
  }

  function stopQuery() {
    queryAbortRef.current?.abort()
  }

  function liveSelection(sql: string): { start: number; end: number; text: string } | null {
    const el = sqlBoxRef.current
    if (!el || document.activeElement !== el || el.value !== sql || el.selectionEnd <= el.selectionStart) return null
    const text = sql.slice(el.selectionStart, el.selectionEnd)
    if (!text.trim()) return null
    return { start: el.selectionStart, end: el.selectionEnd, text }
  }

  function rememberSelectionRestore(picked: { start: number; end: number }, sql: string) {
    selectionRestoreRef.current = { start: picked.start, end: picked.end, sql }
    setSelectionEpoch((n) => n + 1)
  }

  function armCollapseSelection() {
    clickSelectionRef.current = null
    selectionRestoreRef.current = null
    collapseSelectionRef.current = true
    setSelectionEpoch((n) => n + 1)
  }

  async function runSQL(tab: TabItem | null = current, opt: { onlySelection?: boolean; fromClick?: boolean } = {}) {
    if (tab && tab.key === activeKey) {
      flushSqlRef.current?.()
      const live = sqlBoxRef.current?.value
      if (live != null && live !== tab.sql) tab = { ...tab, sql: live }
    }
    const fromClick = !!opt.fromClick
    const clicked = fromClick ? clickSelectionRef.current : null
    if (fromClick) clickSelectionRef.current = null
    if (!tab?.sql?.trim()) {
      message.warning('请先输入 SQL')
      return
    }
    if (!allowed(tab)) {
      message.warning('请先选择数据库')
      return
    }
    if (opt.onlySelection && running) return
    const pickedNow = fromClick
      ? (clicked && clicked.key === tab.key && clicked.sql === tab.sql
        ? { start: clicked.start, end: clicked.end, text: clicked.text }
        : null)
      : liveSelection(tab.sql)
    if (opt.onlySelection && !pickedNow) {
      message.warning('请先选中要执行的 SQL')
      return
    }
    const decided = sqlToExecute(tab.sql, pickedNow?.text)
    const picked = decided.fromSelection ? pickedNow : null
    const sql = decided.sql
    if (!sql) {
      message.warning('请先输入 SQL')
      return
    }
    if (picked) rememberSelectionRestore(picked, tab.sql)
    else selectionRestoreRef.current = null
    queryAbortRef.current?.abort()
    const ac = new AbortController()
    queryAbortRef.current = ac
    const clientRequestID = newClientRequestID()
    const started = Date.now()
    setRunning(true)
    if (picked) setSelectionEpoch((n) => n + 1)
    setTabs((list) => list.map((t) => (t.key === tab.key ? { ...t, error: '' } : t)))
    try {
      const { data } = await api.post(
        '/query',
        { database_id: tab.dbId, sql, client_request_id: clientRequestID },
        { signal: ac.signal, timeout: 90000 },
      )
      if (data?.canceled) {
        message.info(data.message || '查询已终止')
        return
      }
      const result = data.data || { columns: [], rows: [] }
      const results: QueryResult[] = Array.isArray(data.results) && data.results.length
        ? data.results
        : [result]
      setTabs((list) => list.map((t) => (
        t.key === tab.key ? { ...t, result: results[0], results, resultIdx: 0, error: '', executedSql: sql, resultKeyword: '', resultPage: 1 } : t
      )))
      pushHistory({ ...tab, sql })
      void mergeRemoteHistory()
    } catch (err: any) {
      if (axios.isCancel(err) || err?.code === 'ERR_CANCELED' || err?.name === 'CanceledError') {
        message.info('查询已终止')
        return
      }
      if (err?.code === 'ECONNABORTED') {
        api.post(
          '/query/client-timeout',
          { client_request_id: clientRequestID, elapsed_ms: Date.now() - started },
          { timeout: 8000, silent: true },
        ).catch(() => { /* 补记失败不影响页面 */ })
      }
      const errMsg = err.response?.data?.message || err.message || '查询失败'
      setTabs((list) => list.map((t) => (t.key === tab.key ? { ...t, result: null, results: undefined, error: errMsg, resultKeyword: '', resultPage: 1 } : t)))
    } finally {
      if (queryAbortRef.current === ac) queryAbortRef.current = null
      setRunning(false)
      if (picked) setSelectionEpoch((n) => n + 1)
    }
  }

  function filteredRawRows(): any[][] {
    const rows = activeResult?.rows || []
    const q = resultKeyword.trim().toLowerCase()
    if (!q) return rows
    return rows.filter((row) => (row || []).some((cell) => cellText(cell).toLowerCase().includes(q)))
  }

  async function downloadDirectExport() {
    const tab = current
    const columns = activeResult?.columns || []
    if (!tab?.dbId || !columns.length) {
      message.warning('请先运行查询')
      return
    }
    if (exportEncrypt && !exportPassword.trim()) {
      message.warning('请填写压缩密码')
      return
    }
    const rows = filteredRawRows()
    const table = tableNameFromSQL(execSQLText || tab.sql || '')
    const content = buildExportContent(exportFormat, columns, rows, table)
    const stamp = new Date().toISOString().replace(/[-:]/g, '').slice(0, 15)
    const base = `${table}_${stamp}`
    setExporting(true)
    try {
      if (exportEncrypt) {
        await downloadPasswordZip(`${base}.zip`, `${base}.${exportFormat}`, content, exportPassword.trim())
      } else {
        downloadTextFile(`${base}.${exportFormat}`, content)
      }
      api.post('/query/export-record', {
        database_id: tab.dbId,
        format: exportFormat,
        row_count: rows.length,
        encrypted: exportEncrypt,
      }).catch(() => undefined)
      message.success('已导出')
      setDirectExportOpen(false)
    } catch (e: any) {
      message.error(e?.message || '导出失败')
    } finally {
      setExporting(false)
    }
  }

  async function exportDQL() {
    const tab = current
    flushSqlRef.current?.()
    const liveSql = editorSql(tab?.sql || '')
    if (!tab?.dbId || !liveSql.trim()) {
      message.warning('请先选择数据库并填写 SQL')
      return
    }
    try {
      const { data } = await api.get('/export-whitelist/check', { params: { database_id: tab.dbId } })
      if (data?.allowed && (activeResult?.rows || []).length) {
        setExportFormat('csv')
        setExportEncrypt(false)
        setExportPassword('')
        setDirectExportOpen(true)
        return
      }
    } catch {
      /* 判断失败时走导出工单 */
    }
    const exportSql = tab.result && tab.executedSql?.trim() ? tab.executedSql : liveSql
    Modal.confirm({
      title: '数据导出',
      content: '导出表数据需发起导出数据工单，是否继续？',
      okText: '发起导出数据工单',
      cancelText: '取消',
      onOk: () => {
        // row_count 仅审批参考：取 SQL 中 LIMIT，勿用查询预览行数（常被 query_default_limit=1000 截断）
        const limMatch = String(exportSql || '').match(/\blimit\s+(\d+)(?:\s*,\s*(\d+))?/i)
        const sqlLimit = limMatch
          ? Number(limMatch[2] != null ? limMatch[2] : limMatch[1])
          : 0
        const db = databases.find((d) => d.id === tab.dbId)
        const bound = registeredDbDomains(db, instMap[tab.instanceId] || instMap[db?.instance_id])
        sessionStorage.setItem(DQL_DRAFT_KEY, JSON.stringify({
          database_id: tab.dbId,
          instance_id: tab.instanceId,
          db_name: tab.dbName,
          env: tab.env,
          db_type: tab.dbType,
          // 多条域名留给导出页按当前环境的域名管理选项再选；没有绑定域名则留空
          domain: bound.length === 1 ? bound[0] : '',
          sql: exportSql,
          row_count: Number.isFinite(sqlLimit) && sqlLimit > 0 ? sqlLimit : 0,
          columns: tab.result?.columns || [],
        }))
        navigate('/ops/dql')
      },
    })
  }

  function openFavorite() {
    const sql = editorSql(current?.sql || '')
    if (!sql.trim()) {
      message.warning('请先输入 SQL')
      return
    }
    flushSqlRef.current?.()
    setFavMode('create')
    favoriteFormTab.current = current && { key: current.key, dbId: current.dbId, localFavorite: current.localFavorite }
    setFavName(current?.localFavorite?.name || '')
    setFavSql(sql)
    setFavVisible(true)
  }

  function openSaveAs() {
    const sql = editorSql(current?.sql || '')
    if (!sql.trim()) {
      message.warning('请先输入 SQL')
      return
    }
    flushSqlRef.current?.()
    setFavMode('saveas')
    favoriteFormTab.current = current && { key: current.key, dbId: current.dbId, localFavorite: current.localFavorite }
    setFavName('')
    setFavSql(sql)
    setFavVisible(true)
  }

  async function mutateFavorite(action: () => Promise<void>) {
    if (writingFavorite.current) return
    writingFavorite.current = true
    setFavoriteBusy(true)
    favorites.cancelDetail()
    try {
      await action()
      favorites.refresh()
    } catch (error: any) {
      message.error(error?.response?.data?.message || error?.message || '收藏操作失败')
      if (!error.response || [403, 404, 409].includes(error.response.status)) favorites.refresh()
    } finally {
      writingFavorite.current = false
      setFavoriteBusy(false)
    }
  }

  function bindSaved(tab: TabItem, item: FavItem) {
    setTabs(list => list.map(t => t.key === tab.key && t.dbId === tab.dbId && t.favId === tab.favId &&
      t.localFavorite?.id === tab.localFavorite?.id
      ? { ...t, favId: item.id, favVersion: item.version, localFavorite: undefined } : t))
  }

  function writeFavorite(name: string, sql: string) {
    const tab = current
    const origin = favoriteFormTab.current
    if (!tab || !origin || tab.key !== origin.key || tab.dbId !== origin.dbId ||
      tab.localFavorite?.id !== origin.localFavorite?.id) {
      return message.warning('收藏目标已变化，请取消后重新打开收藏')
    }
    const trimmed = name.trim()
    if (!trimmed) return message.warning('请输入名称')
    if (!sql.trim()) return message.warning('请先输入 SQL')
    const body = {
      name: trimmed, database_id: tab.dbId, db_name: tab.dbName, env: tab.env || '', sql: sql.trim(),
      operation: favMode === 'saveas' ? 'saveas' : 'save',
    }
    if (favorites.state.legacy) {
      const same = [...favorites.byId.values()].filter(f => sameTarget(f, tab) && f.name.trim() === trimmed)
      if (same.length) return message.warning('旧接口无法确认同名目标，请打开原收藏更新或换名')
    }
    void mutateFavorite(async () => {
      const local = tab.localFavorite
      if (local && !currentFavoriteOwner(userId, tenantId)) throw new Error('账号或租户已变化，请重新进入页面')
      const { data } = local
        ? await api.post('/query/favorites/local/save', {
          user_id: userId, tenant_id: tenantId, source_id: local.id, database_id: tab.dbId,
          db_name: tab.dbName, env: tab.env || '未分组', name: trimmed, sql,
        }, { silent: true })
        : await api.post('/query/favorites', body, { silent: true })
      if (local && (data?.data?.user_id !== userId || data.data.tenant_id !== tenantId || !data.data.id ||
        !data.data.version || !currentFavoriteOwner(userId, tenantId))) throw new Error('无法确认收藏结果，请重新核对')
      const item = favoriteItem(data.data)
      if (local) markFavoriteKnown(userId, tenantId, [local.id])
      bindSaved(tab, item)
      setFavVisible(false)
      message.success('收藏已保存')
    })
  }

  function updateBoundFavorite() {
    const tab = current
    const fav = tab && favoriteFor(tab)
    if (!fav) return message.warning('收藏暂不可用，请重新核对')
    flushSqlRef.current?.()
    const sql = editorSql(tab.sql || '').trim()
    if (!sql) return message.warning('请先输入 SQL')
    void mutateFavorite(async () => {
      const { data } = await api.put('/query/favorites/' + fav.id, {
        operation: 'update', version: tab.favVersion || fav.version, name: fav.name,
        database_id: tab.dbId, db_name: tab.dbName, env: tab.env || '', sql,
      }, { silent: true })
      bindSaved(tab, favoriteItem(data.data))
      message.success('已更新收藏')
    })
  }

  function saveFavorite() {
    void writeFavorite(favName, favSql)
  }

  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      const meta = e.metaKey || e.ctrlKey
      if (!meta) return
      if (!pageActive || favorites.view) {
        if (favorites.view && (e.key.toLowerCase() === 's' || e.key === 'Enter')) e.preventDefault()
        return
      }
      if (e.key === 'Enter' && e.shiftKey) {
        if (favVisible) return
        const target = e.target as HTMLElement | null
        const inField = !!target && target !== sqlBoxRef.current && (
          target.tagName === 'INPUT' || target.tagName === 'TEXTAREA' || target.isContentEditable
        )
        if (inField) return
        e.preventDefault()
        if (running) return
        void runSQL(current, { onlySelection: true })
        return
      }
      if (e.key.toLowerCase() !== 's' || e.shiftKey || e.altKey) return
      if (favVisible) return
      const bound = current?.favId
        ? favoriteFor(current)
        : undefined
      if (!bound) return
      e.preventDefault()
      void updateBoundFavorite()
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [favVisible, current, favorites, running, pageActive])

  function removeFav(item: FavItem) {
    if (item.local) return
    void mutateFavorite(async () => {
      await api.delete('/query/favorites/' + item.id, { params: { version: item.version }, silent: true })
      setTabs(list => list.map(t => t.favId === item.id ? { ...t, favId: '', favVersion: '' } : t))
    })
  }

  function openOrSwitchDB(db: any, sql: string, favId = '', favVersion = '') {
    armCollapseSelection()
    flushSqlRef.current?.()
    const exist = visibleTabs.find((t) => t.dbId === db.id && !t.table)
    const cleared = {
      sql,
      favId,
      favVersion,
      localFavorite: undefined,
      result: null as TabItem['result'],
      results: undefined as TabItem['results'],
      resultIdx: 0,
      error: '',
      executedSql: '',
    }
    if (exist) {
      sqlLiveRef.current = { key: exist.key, sql }
      setSqlEpoch((n) => n + 1)
      setTabs((list) => list.map((t) => (t.key === exist.key ? { ...t, ...cleared } : t)))
      selectTab(exist.key)
      return
    }
    openDB(db, { sql, favId, favVersion })
  }

  function applyHistory(item: HistItem) {
    switchRequest.current++
    favorites.cancelDetail()
    const db = dbById.get(item.dbId)
    if (!db || !allowed(item)) return message.warning('当前数据库不可用或未授权')
    openOrSwitchDB(db, item.sql)
  }

  const latestEditor = useRef({ activeKey, allowed, sqlEpoch, dbById, favorites })
  latestEditor.current = { activeKey, allowed, sqlEpoch, dbById, favorites }
  async function applyFavorite(item: FavItem) {
    const request = ++switchRequest.current
    if (item.local) {
      // 保留已有编辑器草稿，本机记录既不绑定旧编号，也不自动执行。
      if (!item.sql || !allowed(item) || !currentFavoriteOwner(userId, tenantId)) {
        return message.warning('本机收藏或原数据库暂不可用')
      }
      favorites.cancelDetail()
      const entry = await refreshQueryCatalog(userId, tenantId)
      const latest = latestEditor.current
      if (request !== switchRequest.current || latest.favorites.view || !latest.favorites.rows.includes(item) ||
          !currentFavoriteOwner(userId, tenantId)) return
      const db = entry?.databases.find(d => d.id === item.dbId)
      const inst = entry?.instances.find(i => i.id === db?.instance_id)
      if (!latest.allowed(item) || db?.instance_id !== latest.dbById.get(item.dbId)?.instance_id ||
          !matchesQueryTarget(item, db, inst)) {
        message.warning('原数据库权限或登记信息已变化，请重新核对')
        void loadTree(true)
        return
      }
      flushSqlRef.current?.()
      const opened = visibleTabs.find(t => t.localFavorite?.id === item.id && t.dbId === item.dbId)
      if (opened) selectTab(opened.key)
      else openDB(db, { sql: item.sql, localFavorite: { id: item.id, name: item.name } })
      return
    }
    const before = editorSql()
    const draft = sqlLiveRef.current
    try {
      const result = await favorites.detail(item)
      if (!result) return
      const latest = latestEditor.current
      if (latest.activeKey !== activeKey || latest.sqlEpoch !== sqlEpoch ||
        draft !== sqlLiveRef.current || editorSql() !== before) return
      if (!latest.allowed(result) || !result.sql) {
        message.warning('当前数据库不可用或未授权')
        favorites.refresh()
        return
      }
      openOrSwitchDB(latest.dbById.get(result.dbId), result.sql, result.id, result.version)
    } catch (err: any) {
      message.error(err?.response?.data?.message || err?.message || '收藏加载失败')
      favorites.refresh()
    }
  }

  // drag
  const dragRef = useRef<(() => void) | null>(null)
  function startDrag(kind: 'left' | 'hist' | 'editor', e: React.MouseEvent) {
    e.preventDefault()
    if (dragRef.current) dragRef.current()
    const sx = e.clientX
    const sy = e.clientY
    const startLeft = leftWidth
    const startHist = histWidth
    const startEditor = editorHeight
    const move = (ev: MouseEvent) => {
      if (kind === 'left') setLeftWidth(Math.min(520, Math.max(200, startLeft + ev.clientX - sx)))
      if (kind === 'hist') setHistWidth(Math.min(480, Math.max(180, startHist - (ev.clientX - sx))))
      if (kind === 'editor') setEditorHeight(Math.min(640, Math.max(200, startEditor + ev.clientY - sy)))
    }
    const up = () => { if (dragRef.current) dragRef.current() }
    window.addEventListener('mousemove', move)
    window.addEventListener('mouseup', up)
    window.addEventListener('blur', up)
    dragRef.current = () => {
      window.removeEventListener('mousemove', move)
      window.removeEventListener('mouseup', up)
      window.removeEventListener('blur', up)
      dragRef.current = null
    }
  }

  const catalogSnapshot = useRef('')
  const loadTree = useCallback(async (refreshOnChange = false) => {
    setTreeLoading(true)
    const entry = await refreshQueryCatalog(userId, tenantId)
    const snapshot = JSON.stringify(entry)
    // 焦点切回后若权限及目录不变，保留展开状态，不重复加载收藏和历史。
    if (catalogSnapshot.current !== snapshot) {
      catalogSnapshot.current = snapshot
      if (refreshOnChange) favorites.refresh()
      flushSqlRef.current?.()
      setDatabases(entry?.databases || [])
      setInstances(entry?.instances || [])
      setEnvOptions(entry?.envOptions || [])
      setEnvFilter(prev => entry?.envOptions.includes(prev) ? prev : '')
    }
    setCatalogError(!entry)
    setTreeLoading(false)
    return entry
  }, [userId, tenantId, favorites.refresh])

  useEffect(() => {
    if (!pageActive) return
    void loadTree()
    const onFocus = () => {
      favorites.refresh()
      void loadTree()
    }
    window.addEventListener('focus', onFocus)
    return () => window.removeEventListener('focus', onFocus)
  }, [pageActive, loadTree, favorites.refresh])

  useEffect(() => () => { dragRef.current?.() }, [])

  function moveQueryTab(fromKey: string, toKey: string) {
    setTabs((list) => reorderQueryTabs(list, fromKey, toKey))
  }

  function onTabPointerDown(e: React.PointerEvent<HTMLElement>, key: string) {
    if (e.button !== 0 || renamingKey === key) return
    if ((e.target as HTMLElement).closest('input, textarea')) return
    tabPointerRef.current = { key, x: e.clientX, y: e.clientY, dragging: false, pointerId: e.pointerId }
  }

  function onTabPointerMove(e: React.PointerEvent<HTMLElement>) {
    const p = tabPointerRef.current
    if (!p || p.pointerId !== e.pointerId) return
    const dist = Math.hypot(e.clientX - p.x, e.clientY - p.y)
    if (!p.dragging && dist <= 4) return
    if (!p.dragging) {
      p.dragging = true
      tabDraggedRef.current = true
      setDraggingKey(p.key)
      try { e.currentTarget.setPointerCapture(e.pointerId) } catch { /* 已经松开时忽略 */ }
    }
    const over = queryTabKeyAt(e.clientX, e.clientY)
    const next = over && over !== p.key ? over : null
    setDragOverKey((cur) => (cur === next ? cur : next))
  }

  function onTabPointerUp(e: React.PointerEvent<HTMLElement>) {
    const p = tabPointerRef.current
    if (!p || p.pointerId !== e.pointerId) return
    tabPointerRef.current = null
    if (p.dragging) {
      const over = queryTabKeyAt(e.clientX, e.clientY)
      if (over && over !== p.key) moveQueryTab(p.key, over)
      setDragOverKey(null)
      setDraggingKey(null)
      window.setTimeout(() => { tabDraggedRef.current = false }, 0)
    }
  }

  function tabLabelOf(t: TabItem): { text: string; showTag: boolean } {
    const fav = t.favId ? favoriteFor(t) : undefined
    if (fav?.name) return { text: fav.name, showTag: false }
    const alias = String(t.alias || '').trim()
    if (alias) return { text: alias, showTag: false }
    return { text: t.dbName, showTag: !!t.tag }
  }

  function beginRename(t: TabItem) {
    const label = tabLabelOf(t)
    setRenamingKey(t.key)
    setRenameDraft(label.text)
  }

  async function commitRename(t: TabItem) {
    if (renameCancelRef.current) {
      renameCancelRef.current = false
      return
    }
    if (renameLockRef.current || renamingKey !== t.key) return
    renameLockRef.current = true
    const name = renameDraft.trim()
    const fav = t.favId ? favoriteFor(t) : undefined
    setRenamingKey(null)
    try {
      if (fav) {
        if (!name || name === fav.name) return
        await mutateFavorite(async () => {
          const { data } = await api.put('/query/favorites/' + fav.id, {
            operation: 'rename', version: t.favVersion || fav.version,
            name, database_id: t.dbId, db_name: t.dbName, env: t.env || '',
            ...(favorites.state.legacy ? { sql: fav.sql } : {}),
          }, { silent: true })
          bindSaved(t, favoriteItem(data.data))
        })
        return
      }
      setTabs((list) => list.map((tab) => (tab.key === t.key ? { ...tab, alias: name } : tab)))
    } catch (e: any) {
      message.error(e?.response?.data?.message || '改名失败')
    } finally {
      renameLockRef.current = false
    }
  }

  suggestEnv.current = {
    sql: (sqlLiveRef.current?.key === activeKey ? sqlLiveRef.current.sql : current?.sql) || '',
    dbId: current?.dbId || '',
    dbName: current?.dbName || '',
    dbType: current?.dbType || '',
    tableNames: current?.dbId ? tablesMap[current.dbId] || [] : [],
    ensureTables: () => {
      if (current?.dbId) void fetchTables(current.dbId)
    },
    apply: (sql, cursor) => {
      const el = sqlBoxRef.current
      if (current) {
        noteSqlEdit(current.key, { sql: el?.value ?? current.sql ?? '', cursor: el?.selectionStart ?? 0 })
      }
      flushSqlRef.current?.()
      updateCurrent({ sql })
      setTimeout(() => {
        const el = sqlBoxRef.current
        if (!el) return
        el.focus()
        el.setSelectionRange(cursor, cursor)
      }, 0)
    },
  }

  const hasTreeData = treeData.length > 0
  const boundFav = current && favoriteFor(current)

  return (
    <div className="query-page">
      <div className="query-body">
        <div className="query-wm" aria-hidden="true">
          {Array.from({ length: 30 }).map((_, n) => <span key={n}>{username}</span>)}
        </div>
        <div
          className={`pane-left${leftCollapsed ? ' is-collapsed' : ''}`}
          style={{ width: leftCollapsed ? 0 : leftWidth }}
        >
          <div className="tree-search">
            <Input
              value={keyword}
              allowClear
              placeholder="搜索数据库"
              prefix={<SearchOutlined />}
              onChange={(e) => setKeyword(e.target.value)}
              addonAfter={
                <Select
                  value={envFilter}
                  style={{ width: 118 }}
                  onChange={setEnvFilter}
                  options={[{ label: '全部环境', value: '' }, ...envOptions.map((e) => ({ label: e, value: e }))]}
                  placeholder="筛选环境"
                />
              }
            />
            <Tooltip title="全部折叠">
              <Button type="text" aria-label="全部折叠" icon={<VerticalAlignMiddleOutlined />} onClick={() => {
                setManualKeys([])
                setSearchKeys([])
              }} />
            </Tooltip>
          </div>
          <Spin spinning={treeLoading} wrapperClassName="tree-wrap">
            <div ref={treeBoxRef} className="tree-box">
              {hasTreeData && treeHeight > 0 ? (
                <Tree
                  ref={treeRef}
                  virtual
                  height={treeHeight}
                  treeData={treeData}
                  loadData={onLoadData}
                  expandedKeys={expandedKeys}
                  selectedKeys={selectedKeys}
                  onExpand={(keys) => setExpandedKeys(keys)}
                  expandAction={false}
                  titleRender={renderNodeTitle}
                  onSelect={onTreeSelect}
                  blockNode
                />
              ) : (!treeLoading && !hasTreeData ? <div className="tree-empty">
                {catalogError ? <Button type="link" onClick={() => { favorites.refresh(); void loadTree() }}>目录加载失败，点击重试</Button> : filtering ? '无匹配数据库' : '暂无授权资源'}
              </div> : null)}
            </div>
          </Spin>
        </div>
        <div
          className={`gutter-x${leftCollapsed ? ' is-collapsed' : ''}`}
          onMouseDown={(e) => { if (!leftCollapsed) startDrag('left', e) }}
        >
          <Tooltip title={leftCollapsed ? '展开库树' : '收起库树'} placement="right">
            <button
              type="button"
              className="pane-collapse-btn"
              aria-label={leftCollapsed ? '展开库树' : '收起库树'}
              onMouseDown={(e) => e.stopPropagation()}
              onClick={() => setLeftCollapsed((v) => !v)}
            >
              {leftCollapsed ? <DoubleRightOutlined /> : <DoubleLeftOutlined />}
            </button>
          </Tooltip>
        </div>
        <div className="pane-right">
          {!visibleTabs.length ? (
            <div className="empty-main">
              <svg className="bolt" viewBox="0 0 24 24" fill="none">
                <path d="M13 2 4 14h7l-1 8 10-14h-7l0-6Z" fill="#2563eb" />
              </svg>
              <div className="favorite-placeholder">先从左侧选择一个数据库进行操作
                <FavoriteStatus favorites={favorites} formatTime={fmtTime} />
              </div>
            </div>
          ) : (
            <>
              <div className="work-tabs">
                <Tabs
                  type="editable-card"
                  hideAdd
                  activeKey={activeKey}
                  onChange={selectTab}
                  onEdit={(targetKey, action) => { if (action === 'remove') closeTab(String(targetKey)) }}
                  items={visibleTabs.map((t) => {
                    const label = tabLabelOf(t)
                    const renaming = renamingKey === t.key
                    return {
                      key: t.key,
                      label: (
                        <span
                          className={`tab-lab${dragOverKey === t.key ? ' drag-over' : ''}${renaming ? ' is-renaming' : ''}${draggingKey === t.key ? ' is-dragging' : ''}`}
                          data-tab-key={t.key}
                          onPointerDown={(ev) => onTabPointerDown(ev, t.key)}
                          onPointerMove={onTabPointerMove}
                          onPointerUp={onTabPointerUp}
                          onPointerCancel={onTabPointerUp}
                          onClick={(ev) => {
                            if (tabDraggedRef.current) {
                              ev.stopPropagation()
                              ev.preventDefault()
                              tabDraggedRef.current = false
                              lastTabClickRef.current = null
                              return
                            }
                            if (renaming || (ev.target as HTMLElement).closest('input, textarea')) return
                            const now = Date.now()
                            const prev = lastTabClickRef.current
                            if (prev && prev.key === t.key && now - prev.at <= 500) {
                              lastTabClickRef.current = null
                              ev.preventDefault()
                              ev.stopPropagation()
                              beginRename(t)
                              return
                            }
                            lastTabClickRef.current = { key: t.key, at: now }
                          }}
                          onDoubleClick={(ev) => {
                            if (renaming || tabDraggedRef.current) return
                            if ((ev.target as HTMLElement).closest('input, textarea')) return
                            ev.preventDefault()
                            ev.stopPropagation()
                            beginRename(t)
                          }}
                        >
                          <DbTypeIcon type={t.dbType} size={14} />
                          {renaming ? (
                            <Input
                              className="tab-rename-input"
                              size="small"
                              autoFocus
                              value={renameDraft}
                              onChange={(ev) => setRenameDraft(ev.target.value)}
                              onMouseDown={(ev) => ev.stopPropagation()}
                              onClick={(ev) => ev.stopPropagation()}
                              onDoubleClick={(ev) => ev.stopPropagation()}
                              onKeyDown={(ev) => {
                                ev.stopPropagation()
                                if (ev.key === 'Enter') {
                                  ev.preventDefault()
                                  void commitRename(t)
                                } else if (ev.key === 'Escape') {
                                  ev.preventDefault()
                                  renameCancelRef.current = true
                                  setRenamingKey(null)
                                }
                              }}
                              onBlur={() => { void commitRename(t) }}
                            />
                          ) : (
                            <span className="tab-name">{label.text}</span>
                          )}
                          {label.showTag && t.tag ? <span className="tab-tag">[{t.tag}]</span> : null}
                        </span>
                      ),
                    }
                  })}
                />
                <Button className="tab-add" type="text" onClick={addTab}>+</Button>
              </div>
              <div className="editor-split" style={{ height: editorHeight }}>
                <div className="editor-col">
                  <div className="tool-bar">
                    <div className="tool-left">
                      <Tooltip title={`${/Mac/i.test(navigator.userAgent) ? '⌘' : 'Ctrl'}+Enter：有选中时只执行选中，否则执行全部。${/Mac/i.test(navigator.userAgent) ? '⌘' : 'Ctrl'}+Shift+Enter 只执行选中`}>
                        <span
                          onPointerDown={(e) => {
                            runPointerDownRef.current = true
                            const tab = current
                            const sqlNow = tab ? editorSql(tab.sql || '') : ''
                            const sel = tab ? liveSelection(sqlNow) : null
                            clickSelectionRef.current = tab && sel
                              ? { ...sel, sql: sqlNow, key: tab.key }
                              : null
                            const span = e.currentTarget
                            const up = (ev: PointerEvent) => {
                              window.removeEventListener('pointerup', up)
                              if (!span.contains(ev.target as Node)) {
                                runPointerDownRef.current = false
                                clickSelectionRef.current = null
                              }
                            }
                            window.addEventListener('pointerup', up)
                          }}
                        >
                          <Button
                            type="primary"
                            loading={running}
                            icon={<CaretRightOutlined />}
                            onClick={() => {
                              const fromClick = runPointerDownRef.current
                              runPointerDownRef.current = false
                              runSQL(current, { fromClick })
                            }}
                          >
                            运行
                          </Button>
                        </span>
                      </Tooltip>
                      <Button
                        danger
                        disabled={!running}
                        icon={<StopOutlined />}
                        onClick={stopQuery}
                      >
                        终止
                      </Button>
                      <Button onClick={formatSQL}>格式化</Button>
                    </div>
                    <Space>
                      {boundFav ? (
                        <>
                          <Button disabled={favoriteBusy} onClick={() => void updateBoundFavorite()}>更新收藏 ({/Mac/i.test(navigator.userAgent) ? '⌘+S' : 'Ctrl+S'})</Button>
                          <Button onClick={openSaveAs}>另存为</Button>
                          <span className="fav-bound-name" title={boundFav.name}>
                            <StarOutlined />
                            <span>{boundFav.name}</span>
                          </span>
                        </>
                      ) : (
                        <Button icon={<StarOutlined />} onClick={openFavorite}>收藏</Button>
                      )}
                    </Space>
                  </div>
                  <div className="db-meta">
                    {envPeers.length > 1 ? (
                      <Popover
                        open={envPickOpen}
                        onOpenChange={setEnvPickOpen}
                        trigger="click"
                        placement="bottomLeft"
                        overlayClassName="env-pick-popover"
                        content={(
                          <div className="env-pick" role="menu">
                            {envPeers.filter((d) => d.id !== current?.dbId).map((d) => {
                              const shown = peerEnvLabel(d, instMap[d.instance_id])
                              return (
                                <button
                                  key={d.id}
                                  type="button"
                                  role="menuitem"
                                  title={shown.title}
                                  className="env-pick-item"
                                  onClick={() => {
                                    switchEnv(d)
                                    setEnvPickOpen(false)
                                  }}
                                >
                                  <Tag color={envTagColor(shown.env)}>{shown.label}</Tag>
                                </button>
                              )
                            })}
                          </div>
                        )}
                      >
                        <Tag color={envTagColor(current?.env)} className="env-tag-btn" title={currentEnvShown?.title}>
                          {currentEnvShown?.label || current?.env || '—'}
                        </Tag>
                      </Popover>
                    ) : (
                      <Tag color={envTagColor(current?.env)}>{current?.env || '—'}</Tag>
                    )}
                    {envPeers.length > 1 ? (
                      <span className="env-swap" onClick={cycleEnv} title="切换到下一个环境">⇄</span>
                    ) : null}
                    <DbTypeIcon type={current?.dbType} size={16} />
                    <span className="db-name" title={[current?.dbName, current?.tag].filter(Boolean).join(' · ')}>
                      {current?.dbName}
                      {current?.tag ? <span>({current.tag})</span> : null}
                    </span>
                    <QueryFontSize {...fontSize} />
                  </div>
                  <SqlEditor
                    fontSize={fontSize.size}
                    ref={sqlBoxRef}
                    flushRef={flushSqlRef}
                    deferCommit
                    syncKey={`${activeKey}:${sqlEpoch}`}
                    value={current?.sql || ''}
                    className="sql-box-hl"
                    spellCheck={false}
                    minRows={8}
                    placeholder="输入 SQL，Ctrl / ⌘ + Enter 运行；有选中时只执行选中。Ctrl+A 全选，Esc 取消选中。Ctrl / ⌘ + / 注释，Ctrl / ⌘ + Shift + / 取消注释"
                    onDraft={(v) => {
                      sqlLiveRef.current = { key: activeKey, sql: v }
                      suggestEnv.current.sql = v
                      suggest.onInput()
                    }}
                    onChange={commitEditorSql}
                    onKeyDown={onSqlKey}
                    onBeforeInput={noteSqlBeforeInput}
                    onKeyUp={(e) => {
                      if (['ArrowLeft', 'ArrowRight', 'Home', 'End'].includes(e.key)) suggest.onInput()
                    }}
                    onClick={() => suggest.onInput()}
                    onScroll={() => suggest.onScroll()}
                  />
                  {suggest.open ? createPortal(
                    <div className="sql-suggest" style={{ top: suggest.pos.top, left: suggest.pos.left }}>
                      {suggest.loading ? <div className="sql-suggest-loading">读取字段</div> : null}
                      {suggest.items.map((item, i) => (
                        <div
                          key={item.group + item.insert + i}
                          className={i === suggest.active ? 'sql-suggest-item on' : 'sql-suggest-item'}
                          onMouseDown={(e) => {
                            e.preventDefault()
                            suggest.accept(i)
                          }}
                          onMouseEnter={() => suggest.setActive(i)}
                        >
                          <span>{item.label}</span>
                          {item.detail ? <span className="sql-suggest-detail">{item.detail}</span> : null}
                        </div>
                      ))}
                    </div>,
                    document.body,
                  ) : null}
                </div>
                <div className="gutter-x inner" onMouseDown={(e) => startDrag('hist', e)} />
                <div className="hist-col" style={{ width: histWidth }}>
                  <Tabs
                    activeKey={storeTab}
                    onChange={(k) => setStoreTab(k)}
                    destroyInactiveTabPane
                    className="store-tabs"
                    items={[
                      {
                        key: 'fav',
                        label: '我的收藏',
                        children: (
                          <FavoriteList favorites={favorites} busy={favoriteBusy} formatTime={fmtTime}
                            open={applyFavorite} remove={removeFav} />
                        ),
                      },
                      {
                        key: 'hist',
                        label: '查询历史',
                        children: (
                          <div className="store-list">
                            {visibleHistory.map((item) => (
                              <div key={item.id} className="store-item" onClick={() => applyHistory(item)}>
                                <div className="store-title">
                                  <span>{item.dbName}</span>
                                  <span className="store-sub">{fmtTime(item.ts)}</span>
                                </div>
                                <div className="store-sql">{item.sql}</div>
                              </div>
                            ))}
                            {!visibleHistory.length ? <div className="store-empty">暂无历史</div> : null}
                          </div>
                        ),
                      },
                    ]}
                  />
                </div>
              </div>
              <div className="gutter-y" onMouseDown={(e) => startDrag('editor', e)} />
              <Spin spinning={running} wrapperClassName="result-col">
                {current?.error ? (
                  <div className="result-err">{current.error}</div>
                ) : activeResult ? (
                  <>
                    {(current?.results?.length || 0) > 1 ? (
                      <Tabs
                        size="small"
                        activeKey={String(current?.resultIdx || 0)}
                        onChange={(k) => updateCurrent({ resultIdx: Number(k) || 0, resultKeyword: '', resultPage: 1 })}
                        items={(current?.results || []).map((_, i) => ({
                          key: String(i),
                          label: `查询 #${i + 1}`,
                        }))}
                      />
                    ) : null}
                    <div className="result-toolbar-1">
                      <div className="result-exec">
                        <span className="result-label">执行SQL:</span>
                        <Input
                          size="small"
                          readOnly
                          className="result-sql-input"
                          value={execSQLText}
                          title={execSQLText}
                        />
                        <span className="result-label">执行时间:</span>
                        <span className="result-elapsed">{activeResult.elapsed_ms ?? 0}ms</span>
                      </div>
                      <div className="result-actions">
                        <Button size="small" icon={<TableOutlined />} onClick={() => void openTableInfo()}>
                          表信息
                        </Button>
                        <Button type="primary" size="small" icon={<DownloadOutlined />} onClick={() => exportDQL()}>
                          导出
                        </Button>
                      </div>
                    </div>
                    <div className="result-toolbar-2">
                      <Input
                        allowClear
                        size="small"
                        className="result-search"
                        placeholder="搜索"
                        prefix={<SearchOutlined />}
                        value={resultKeyword}
                        onChange={(e) => updateCurrent({ resultKeyword: e.target.value, resultPage: 1 })}
                      />
                      <div className="result-pagination">
                        <span className="result-count">
                          共 {resultRowsFiltered.length} 条记录【最大查询{activeResult.limit || activeResult.applied_limit || '—'}条】
                          {activeResult.notice ? `（${activeResult.notice}）` : activeResult.truncated ? '（已达上限）' : ''}
                        </span>
                        <Pagination
                          size="small"
                          current={resultPage}
                          pageSize={resultPageSize}
                          total={resultRowsFiltered.length}
                          showSizeChanger={{ getPopupContainer: () => document.body }}
                          showQuickJumper={false}
                          pageSizeOptions={['10', '20', '50', '100']}
                          onChange={(page, size) => {
                            updateCurrent({ resultPage: page })
                            if (size && size !== resultPageSize) {
                              setResultPageSize(size)
                              localStorage.setItem(PAGE_SIZE_KEY, String(size))
                            }
                          }}
                        />
                      </div>
                    </div>
                    <div className="result-table-wrap" ref={resultTableWrapRef}>
                      <ResponsiveTable
                        dataSource={resultRows}
                        rowKey="__k"
                        bordered
                        size="small"
                        pagination={false}
                        tableLayout="fixed"
                        scroll={{
                          y: resultScrollY,
                          x: 56 + (activeResult.columns || []).reduce((sum, _col, i) => sum + (colWidths[i] || 120), 0),
                        }}
                        columns={[
                          {
                            title: '#',
                            key: '__rowno',
                            width: 56,
                            fixed: 'left' as const,
                            className: 'result-rowno-col',
                            // 仅展示用序号；导出走 result.columns，不会带上此列
                            render: (_: unknown, __: unknown, index: number) => {
                              const start = (Math.max(resultPage, 1) - 1) * resultPageSize
                              return <span className="result-rowno">{start + index + 1}</span>
                            },
                          },
                          ...(activeResult.columns || []).map((col, i) => ({
                            title: (
                              <div className="result-col-head">
                                <span className="result-col-title">{col}</span>
                                <span
                                  className="result-col-resize"
                                  onMouseDown={(e) => startColResize(e, i)}
                                />
                              </div>
                            ),
                            dataIndex: resultCellKey(i),
                            key: resultCellKey(i),
                            width: colWidths[i] || 120,
                            render: (value: string, _: unknown, index: number) => (
                              <ResultCell
                                text={String(value ?? '')}
                                width={colWidths[i] || 120}
                                keyword={resultKeyword}
                                onExpand={() => openCellDetail(index, i)}
                              />
                            ),
                          })),
                        ]}
                      />
                    </div>
                  </>
                ) : (
                  <div className="result-placeholder">运行查询后在此展示结果</div>
                )}
              </Spin>
            </>
          )}
        </div>
      </div>

      <Modal
        title={cellDetail ? String(activeResult?.columns?.[cellDetail.col] || '详情') : '详情'}
        open={!!cellDetail}
        width={720}
        centered
        footer={null}
        destroyOnClose
        onCancel={() => { setCellDetail(null); setCellPretty(false) }}
      >
        {cellDetail ? (
          <CellDetailBody
            raw={String(resultRowsFiltered[cellDetail.row]?.[resultCellKey(cellDetail.col)] ?? '')}
            index={cellDetail.row}
            total={resultRowsFiltered.length}
            prettyOn={cellPretty}
            onPretty={setCellPretty}
            onPrev={() => {
              setCellPretty(false)
              setCellDetail((cur) => cur && cur.row > 0 ? { ...cur, row: cur.row - 1 } : cur)
            }}
            onNext={() => {
              setCellPretty(false)
              setCellDetail((cur) => cur && cur.row < resultRowsFiltered.length - 1 ? { ...cur, row: cur.row + 1 } : cur)
            }}
          />
        ) : null}
      </Modal>

      <Drawer
        title="导出表数据"
        width={480}
        open={directExportOpen}
        onClose={() => setDirectExportOpen(false)}
        destroyOnClose
      >
        <div className="result-export-form">
          <div>
            <div className="result-export-label">格式</div>
            <Select
              style={{ width: '100%' }}
              value={exportFormat}
              onChange={(v) => setExportFormat(v)}
              options={[
                { value: 'csv', label: 'CSV' },
                { value: 'json', label: 'JSON' },
                { value: 'sql', label: 'SQL' },
              ]}
            />
          </div>
          <div className="result-export-row">
            <span>密码压缩</span>
            <Switch checked={exportEncrypt} onChange={setExportEncrypt} />
          </div>
          {exportEncrypt ? (
            <Input.Password
              placeholder="压缩密码"
              value={exportPassword}
              onChange={(e) => setExportPassword(e.target.value)}
            />
          ) : null}
          <div className="result-export-tip">导出当前查询结果{resultKeyword.trim() ? '中符合搜索条件的行' : ''}，共 {filteredRawRows().length} 行。</div>
          <Button type="primary" icon={<DownloadOutlined />} loading={exporting} onClick={() => void downloadDirectExport()}>
            下载
          </Button>
        </div>
      </Drawer>

      <FavoriteContentModal view={favorites.view} formatTime={fmtTime} onClose={() => {
        const restored = favorites.view?.content?.reason === 'restored'
        const failed = !!favorites.view?.error
        favorites.closeContent()
        if (restored || failed) favorites.refresh()
        if (restored) void loadTree()
      }} />

      <Modal
        open={favVisible}
        title={favMode === 'saveas' ? '另存为' : '创建收藏'}
        width={640}
        onCancel={() => setFavVisible(false)}
        onOk={saveFavorite}
        confirmLoading={favoriteBusy}
        okText="确定"
        cancelText="取消"
        destroyOnClose
      >
        {current?.localFavorite && <p className="favorite-status">仅本机收藏。确认后新增到服务端，不会覆盖已有收藏。</p>}
        <div style={{ marginBottom: 12 }}>
          <div style={{ marginBottom: 6 }}>SQL 语句</div>
          <Input.TextArea value={favSql} readOnly autoSize={{ minRows: 4, maxRows: 10 }} />
        </div>
        <div style={{ marginBottom: 12 }}>
          <div style={{ marginBottom: 6 }}><span style={{ color: '#ff4d4f' }}>* </span>名称</div>
          <Input value={favName} placeholder="请输入名称" onChange={(e) => setFavName(e.target.value)} />
        </div>
        <div>
          <div style={{ marginBottom: 6 }}>数据库名称</div>
          <Input value={current?.dbName || ''} disabled />
        </div>
      </Modal>

      <Modal
        open={tableInfoOpen}
        width={880}
        footer={null}
        onCancel={() => setTableInfoOpen(false)}
        destroyOnClose
        className="table-info-modal"
        title={
          <div className="table-info-header">
            <div className="table-info-title">
              <TableOutlined />
              <span>
                查看表结构
                {tableInfo?.table || resultTableName
                  ? ` (${tableInfo?.table || resultTableName})`
                  : ''}
              </span>
            </div>
            {tableInfoMode === 'list' ? (
              <Button
                type="primary"
                size="small"
                icon={<CodeOutlined />}
                disabled={!tableInfo?.ddl}
                onClick={() => setTableInfoMode('sql')}
              >
                查看SQL
              </Button>
            ) : (
              <div className="table-info-actions">
                <Button
                  type="primary"
                  size="small"
                  icon={<UnorderedListOutlined />}
                  onClick={() => setTableInfoMode('list')}
                >
                  列表展示
                </Button>
                <Button type="primary" size="small" icon={<CopyOutlined />} onClick={() => void copyTableDDL()}>
                  复制
                </Button>
              </div>
            )}
          </div>
        }
      >
        <Spin spinning={tableInfoLoading}>
          {tableInfoError ? (
            <div className="table-info-error">{tableInfoError}</div>
          ) : tableInfoMode === 'sql' ? (
            <pre className="table-info-ddl">
              {String(tableInfo?.ddl || '')
                .replace(/\s+$/, '')
                .split('\n')
                .map((line, i) => (
                  <div key={i} className="table-info-ddl-line">
                    <span className="table-info-ddl-no">{i + 1}</span>
                    <span className="table-info-ddl-code">{line || ' '}</span>
                  </div>
                ))}
            </pre>
          ) : (
            <ResponsiveTable
              size="small"
              bordered
              pagination={false}
              rowKey={(r) => r.name}
              scroll={{ x: 'max-content' }}
              dataSource={tableInfo?.columns || []}
              columns={[
                { title: '字段名', dataIndex: 'name', key: 'name', width: 160 },
                {
                  title: '数据类型',
                  dataIndex: 'data_type',
                  key: 'data_type',
                  width: 160,
                  render: (v: string) => <Tag className="table-info-type">{v}</Tag>,
                },
                {
                  title: '可为空',
                  dataIndex: 'nullable',
                  key: 'nullable',
                  width: 80,
                  render: (v: boolean) =>
                    v ? <Tag>是</Tag> : <Tag color="gold">否</Tag>,
                },
                {
                  title: '默认值',
                  dataIndex: 'default',
                  key: 'default',
                  width: 220,
                  ellipsis: true,
                  render: (v: string) => v || '-',
                },
                {
                  title: '注释',
                  dataIndex: 'comment',
                  key: 'comment',
                  width: 160,
                  ellipsis: true,
                  render: (v: string) => v || '-',
                },
              ]}
            />
          )}
        </Spin>
      </Modal>
    </div>
  )
}
