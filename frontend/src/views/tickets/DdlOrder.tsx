import {useDdlMatch} from './DdlMatch'
import React, { useEffect, useMemo, useRef, useState } from 'react'
import { useLocation, useNavigate } from 'react-router-dom'
import {
  Alert,
  Button,
  Checkbox,
  DatePicker,
  Empty,
  Form,
  Input,
  Radio,
  Select,
  Space,
  Spin,
  Tabs,
  Tooltip,
  message,
} from 'antd'
import type { InputRef } from 'antd/es/input'
import CheckResultFilterBar from '../../components/CheckResultFilterBar'
import ResponsiveTable from '../../components/ResponsiveTable'
import type { ColumnsType } from 'antd/es/table'
import dayjs, { Dayjs } from 'dayjs'
import api from '../../api/request'
import { canPrepare, compareLines, summarize, type Release } from './ddlRelease'
import { dbLabel } from '../../utils/db'
import { domainMatchesKeyword } from '../../utils/keywordMatch'
import SourceOptionList from './SourceOptionList'
import ApprovalFlowFields from './ApprovalFlowFields'
import { flowAssigneesReady, keptStageAssignees, mergeApproverHits, type FlowStage } from '../../utils/approvalFlow'
import { formatSqlContent } from '../../utils/formatSql'
import {
  filterDbsByDomain,
  parseSourceKey,
  sourcePrimaryLabel,
  sourcesFromAccessDomains,
  type AccessDomainRow,
  type DomainSource,
} from '../../utils/instanceSource'
import {
  filterAccessDomainsByGroup,
  resolveDbNameForApprover,
  unionApproverNames,
  loadTicketEnvGroups,
  resolveTicketEnvValue,
  type TicketEnvGroup,
} from '../../utils/ticketEnv'
import DbTypeIcon from '../../components/DbTypeIcon'
import SqlEditor from '../../components/SqlEditor'
import { useCheckResultView } from '../../hooks/useCheckResultView'
import { useTicketSubmitFreeze } from '../../hooks/useTicketSubmitFreeze'
import { useWorkOrderDraft } from '../../hooks/useWorkOrderDraft'
import { useAppDispatch, useAppSelector } from '../../store'
import { goTicketListAndClose } from './goTicketList'
import {
  countNonEmptyLines,
  lineVsStatementHint,
  shouldHintLineVsStatement,
} from './sqlStatementCount'
import SqlSnippetCell from './SqlSnippetCell'
import './DdlOrder.css'

interface DbType {
  value: string
  label: string
}

interface CheckRow {
  stage: string
  error_level: string
  message: string
  sql: string
  affected_rows: string | number
}

interface FormState {
  env: string
  instance_type: string
  data_source_ids: string[]
  db_name: string
  shard_db: boolean
  shard_db_prefix: string
  shard_table: boolean
  shard_table_prefix: string
  assigned_to: string
  description: string
  scheduled_at: string
  is_debug: string
  sql_content: string
}

const DEFAULT_DB_TYPES: DbType[] = [
  { value: 'mysql', label: 'MySQL' },
  { value: 'postgres', label: 'PostgreSQL' },
  { value: 'tidb', label: 'TiDB' },
  { value: 'starrocks', label: 'StarRocks' },
  { value: 'clickhouse', label: 'ClickHouse' },
]

function emptyForm(): FormState {
  return {
    env: '',
    instance_type: '',
    data_source_ids: [],
    db_name: '',
    shard_db: false,
    shard_db_prefix: '',
    shard_table: false,
    shard_table_prefix: '',
    assigned_to: '',
    description: '',
    scheduled_at: '',
    is_debug: 'yes',
    sql_content: '',
  }
}

function longestCommonPrefixLen(a: string, b: string): number {
  const n = Math.min(a.length, b.length)
  let i = 0
  for (; i < n; i++) {
    if (a[i] !== b[i]) break
  }
  return i
}

function getShardDbPrefixHint(database: string, prefix: string): string {
  const db = String(database || '').trim()
  const pre = String(prefix || '').trim()
  if (!db || !pre) return ''
  const dbL = db.toLowerCase()
  const preL = pre.toLowerCase()
  if (dbL.startsWith(preL)) return ''
  const lcp = longestCommonPrefixLen(dbL, preL)
  const maxLen = Math.max(dbL.length, preL.length)
  const ratio = maxLen ? lcp / maxLen : 0
  if (ratio >= 0.72) return '逻辑库名未以分库前缀开头，但两者前缀较相似，请确认分库前缀是否正确'
  return '逻辑库名与分库前缀不一致，建议检查是否选错源库或前缀填写错误'
}

function levelLabel(lv: string): string {
  const x = String(lv || '').toUpperCase()
  if (x === 'ERROR') return '错误'
  if (x === 'WARN' || x === 'WARNING') return '警告'
  if (x === 'INFO' || x === 'OK') return '通过'
  return lv || '—'
}

function splitServiceIds(raw: string): string[] {
  return [...new Set(String(raw || '').split(',').map((it) => it.trim()).filter(Boolean))].sort()
}

function joinServiceIds(ids: string[]): string {
  return splitServiceIds(ids.join(',')).join(',')
}

function ServicePick({
  locked,
  services,
  selected,
  onChange,
}: {
  locked: boolean
  services: { id: string; name: string }[]
  selected: string[]
  onChange: (ids: string[]) => void
}) {
  const filterRef = useRef<InputRef>(null)
  const [filter, setFilter] = useState('')
  const [open, setOpen] = useState(false)
  const keyword = filter.trim().toLowerCase()
  const shown = services.filter((it) => !keyword || String(it.name || '').toLowerCase().includes(keyword))
  const shownIds = shown.map((it) => it.id)
  const selectedShown = shownIds.filter((id) => selected.includes(id))
  const allChecked = shownIds.length > 0 && selectedShown.length === shownIds.length
  const someChecked = selectedShown.length > 0 && !allChecked
  function selectShown(checked: boolean) {
    if (checked) {
      onChange(splitServiceIds([...selected, ...shownIds].join(',')))
      return
    }
    onChange(splitServiceIds(selected.filter((id) => !shownIds.includes(id)).join(',')))
  }
  function invertShown() {
    const keep = selected.filter((id) => !shownIds.includes(id))
    const flipped = shownIds.filter((id) => !selected.includes(id))
    onChange(splitServiceIds([...keep, ...flipped].join(',')))
  }
  function toggle(id: string) {
    const next = selected.includes(id) ? selected.filter((it) => it !== id) : [...selected, id]
    onChange(splitServiceIds(next.join(',')))
  }
  return (
    <Select
      mode="multiple"
      className="ds-select"
      popupClassName="ds-select-dropdown"
      style={{ width: '100%' }}
      disabled={locked}
      open={locked ? false : open}
      showSearch={false}
      suffixIcon={null}
      menuItemSelectedIcon={null}
      placeholder="请选择服务"
      maxTagCount={open ? undefined : 2}
      value={selected}
      options={services.map((it) => ({ value: it.id, label: it.name }))}
      onChange={(ids) => onChange(splitServiceIds((ids as string[]).join(',')))}
      onDropdownVisibleChange={(next) => {
        if (locked) return
        setOpen(next)
        if (!next) setFilter('')
      }}
      dropdownRender={() => (
        <div className="ds-select-dropdown-panel">
          <div
            className="ds-select-dropdown-filter"
            onMouseDown={(e) => {
              e.preventDefault()
              e.stopPropagation()
              queueMicrotask(() => filterRef.current?.focus({ preventScroll: true }))
            }}
          >
            <Input
              ref={filterRef}
              allowClear
              value={filter}
              placeholder="输入关键字过滤服务名称"
              onChange={(e) => setFilter(e.target.value)}
              onMouseDown={(e) => e.stopPropagation()}
              onClick={(e) => e.stopPropagation()}
              onKeyDown={(e) => e.stopPropagation()}
            />
          </div>
          <div
            className="ds-select-match-bar"
            onMouseDown={(e) => e.preventDefault()}
            onKeyDown={(e) => e.stopPropagation()}
          >
            <Checkbox
              checked={allChecked}
              indeterminate={someChecked}
              disabled={!shown.length}
              onChange={(e) => selectShown(e.target.checked)}
            >
              全选
            </Checkbox>
            <Button
              type="link"
              size="small"
              className="ds-select-invert-btn"
              disabled={!shown.length}
              onClick={invertShown}
            >
              反选
            </Button>
          </div>
          {!shown.length ? (
            <div className="ds-select-empty">{services.length ? '没有匹配的服务' : '没有可选服务'}</div>
          ) : (
            <div className="ds-select-options" role="listbox">
              {shown.map((it) => (
                <div
                  key={it.id}
                  className="ds-select-option"
                  role="option"
                  aria-selected={selected.includes(it.id)}
                  onMouseDown={(e) => e.preventDefault()}
                  onClick={() => toggle(it.id)}
                >
                  <Checkbox className="ds-opt-check" checked={selected.includes(it.id)} />
                  <span className="ds-opt-main">{it.name}</span>
                </div>
              ))}
            </div>
          )}
        </div>
      )}
    />
  )
}

function levelClass(lv: string): string {
  const x = String(lv || '').toUpperCase()
  if (x === 'ERROR') return 'lv-error'
  if (x === 'WARN' || x === 'WARNING') return 'lv-warn'
  if (x === 'INFO' || x === 'OK') return 'lv-ok'
  return ''
}

export default function DdlOrder() {
  const navigate = useNavigate()
  const location = useLocation()
  const params = new URLSearchParams(location.search)
  const source = params.get('source') || ''
  const targetInstance = params.get('instance') || ''
  const targetDB = params.get('db') || ''
  const continuing = params.get('continue') || ''
  const [choice, setChoice] = useState<Release>()
  const [candidates,setCandidates] = useState<Release[]>([])
  const [changeName,setChangeName] = useState('')
  const [planned,setPlanned] = useState<string[]>([])
  const [remaining,setRemaining]=useState('')
  const [serviceFilter,filterService]=useState<string>()
  const [reason,setReason] = useState('')
  const [origin, setOrigin] = useState<Release>()
  const [sourceError, setSourceError] = useState('')
  const [confirmedSQL, confirmSQL] = useState('')
  const dispatch = useAppDispatch()
  const menus = useAppSelector((s) => s.auth.menus)
  const ticketFreeze = useTicketSubmitFreeze()
  const [form, setForm] = useState<FormState>(emptyForm())
  const formRef = useRef(form)
  formRef.current = form
  const [antdForm] = Form.useForm()

  const [accessDomains, setAccessDomains] = useState<AccessDomainRow[]>([])
  const [envGroups, setEnvGroups] = useState<TicketEnvGroup[]>([])
  const envGroupsRef = useRef<TicketEnvGroup[]>([])
  const [approverHint, setApproverHint] = useState('')
  const [dbTypes, setDbTypes] = useState<DbType[]>(DEFAULT_DB_TYPES)
  const [dbRecords, setDbRecords] = useState<any[]>([])
  const [approvers, setApprovers] = useState<string[]>([])
  const [flowStages, setFlowStages] = useState<FlowStage[]>([])
  const [flowName, setFlowName] = useState('')
  const [stageAssignees, setStageAssignees] = useState<string[]>([])
  const [flowMismatch, setFlowMismatch] = useState('')
  const [checkRows, setCheckRows] = useState<CheckRow[]>([])
  const [statementCount, setStatementCount] = useState(0)
  const [lastCheckFp, setLastCheckFp] = useState<string | null>(null)
  const [mainTab, setMainTab] = useState('sql')

  const [dsLoading, setDsLoading] = useState(false)
  const [dsSearch, setDsSearch] = useState('')
  const [dsDropdownOpen, setDsDropdownOpen] = useState(false)
  const dsFilterInputRef = useRef<InputRef>(null)
  const [dbLoading, setDbLoading] = useState(false)
  const [reviewerLoading, setReviewerLoading] = useState(false)
  const [checkLoading, setCheckLoading] = useState(false)
  const [submitting, setSubmitting] = useState(false)
  const [bizServiceIds, setBizServiceIds] = useState<string[]>([])
  const [serviceView, setServiceView] = useState<{
    suggested?: string[]
    required?: boolean
    split?: boolean
    locked?: boolean
    message?: string
    service_id?: string
    service_name?: string
    services?: { id: string; name: string }[]
  } | null>(null)
  const [structureLoading, setStructureLoading] = useState(false)
  const [structureRows, setStructureRows] = useState<{ name: string }[]>([])
  const [structureHint, setStructureHint] = useState('')

  function patchForm(patch: Partial<FormState>) {
    setForm((f) => ({ ...f, ...patch }))
  }

  const isStarRocks = form.instance_type === 'starrocks'

  const dataSourceOptions = useMemo((): DomainSource[] => {
    return sourcesFromAccessDomains(
      filterAccessDomainsByGroup(accessDomains, {
        groupCode: form.env,
        groups: envGroups,
        dbType: form.instance_type,
      }),
    )
  }, [accessDomains, form.env, form.instance_type, envGroups])

  const matchedDataSources = useMemo(() => {
    if (!dsSearch.trim()) return dataSourceOptions
    return dataSourceOptions.filter((s) => domainMatchesKeyword(s, dsSearch))
  }, [dataSourceOptions, dsSearch])

  const selectedDsKeys = useMemo(() => new Set(form.data_source_ids || []), [form.data_source_ids])
  const matchedSelectedCount = matchedDataSources.filter((s) => selectedDsKeys.has(s.key)).length
  const matchedAllChecked =
    matchedDataSources.length > 0 && matchedSelectedCount === matchedDataSources.length
  const matchedIndeterminate = matchedSelectedCount > 0 && matchedSelectedCount < matchedDataSources.length

  const selectedDomainSources = useMemo(
    () =>
      form.data_source_ids
        .map((k) => parseSourceKey(k))
        .filter((p): p is { instance_id: string; domain: string } => Boolean(p)),
    [form.data_source_ids],
  )

  const relatedServices = useMemo(()=>Array.from(new Map<string,string>(dbRecords.flatMap(d=>(d.bindings||[]).map(s=>[s.id,s.name])))).map(([value,label])=>({value,label})),[dbRecords])
  useEffect(()=>{filterService(undefined)},[dbRecords])
  const dbNameOptions = useMemo(() => {
    const domainsByInst = new Map<string, string[]>()
    for (const p of selectedDomainSources) {
      const list = domainsByInst.get(p.instance_id) || []
      list.push(p.domain)
      domainsByInst.set(p.instance_id, list)
    }
    const matched: { value: string; label: string }[] = []
    const fallback: { value: string; label: string }[] = []
    const seen = new Set<string>()
    const seenFb = new Set<string>()
    for (const d of dbRecords) {
      if(serviceFilter && !d.bindings?.some(s=>s.id===serviceFilter))continue
      const name = d.db_name || ''
      if (!name) continue
      const domains = domainsByInst.get(d.instance_id) || []
      const hit =
        !domains.length || domains.some((dom) => filterDbsByDomain([d], dom).length > 0)
      if (!seenFb.has(name)) {
        seenFb.add(name)
        fallback.push({ value: name, label: dbLabel(d) })
      }
      if (!hit) continue
      if (seen.has(name)) continue
      seen.add(name)
      matched.push({ value: name, label: dbLabel(d) })
    }
    // 同实例多域名：库只绑了其它域名时，避免下拉被滤空
    return matched.length > 0 ? matched : fallback
  }, [dbRecords, selectedDomainSources,serviceFilter])

  const shardDbPrefixHint = getShardDbPrefixHint(form.db_name, form.shard_db_prefix)

  const checkFp = useMemo(
    () =>
      JSON.stringify({
        env: form.env,
        instance_type: form.instance_type,
        data_source_ids: [...form.data_source_ids].sort(),
        db_name: form.db_name,
        shard_db: form.shard_db,
        shard_db_prefix: String(form.shard_db_prefix || '').trim(),
        shard_table: form.shard_table,
        shard_table_prefix: String(form.shard_table_prefix || '').trim(),
        sql: String(form.sql_content || '').trim(),
      }),
    [form],
  )

  const checkHasError = checkRows.some((r) => String(r.error_level || '').toUpperCase() === 'ERROR')
  const fingerprintMatches = lastCheckFp != null && lastCheckFp === checkFp
  const submitBlockedByApprover =
    Boolean(flowMismatch) ||
    (flowStages.length > 0
      ? !flowAssigneesReady(flowStages, stageAssignees)
      : Boolean(approverHint) && approvers.length === 0)
  const submitAllowed = fingerprintMatches && !checkHasError && !submitBlockedByApprover

  const submitDisabledReason = useMemo(() => {
    if (flowMismatch) return flowMismatch
    if (flowStages.length > 0 && !flowAssigneesReady(flowStages, stageAssignees)) return '请为每一级选择审核人'
    if (submitBlockedByApprover) return '所选数据源没有可用审核人，无法提交'
    if (lastCheckFp == null) return '请先点击「SQL检测」'
    if (!fingerprintMatches) return 'SQL 或表单与上次检测不一致，请重新检测后再提交'
    if (checkHasError) return 'SQL 检测存在错误，请修复后再提交'
    return ''
  }, [submitBlockedByApprover, lastCheckFp, fingerprintMatches, checkHasError, flowMismatch, flowStages, stageAssignees])

  const dsPlaceholder = !form.env
    ? '请先选择环境'
    : !form.instance_type
      ? '请先选择实例类型'
      : '选择数据源(支持选多实例) 或搜索...'

  const dbPlaceholder = !form.data_source_ids.length
    ? '请先选择数据源(支持选多实例)'
    : dbLoading
      ? '加载逻辑库…'
      : '请选择'

  const reviewerPlaceholder = !form.db_name || !form.data_source_ids.length
    ? '请先选择数据源与数据库'
    : reviewerLoading
      ? '加载审核人…'
      : '请选择（可选）'

  function resetCheck() {
    setLastCheckFp(null)
    setCheckRows([])
    setStatementCount(0)
  }

  function onEnvOrTypeChange(patch: Partial<FormState>) {
    setChangeName('')
    setBizServiceIds([])
    patchForm({
      ...patch,
      data_source_ids: [],
      db_name: '',
      assigned_to: '',
      shard_db: false,
      shard_table: false,
      shard_db_prefix: '',
      shard_table_prefix: '',
    })
    setDbRecords([])
    setApprovers([])
    setStructureRows([])
    setStructureHint('')
    resetCheck()
  }

  async function onDataSourcesChange(ids: string[]) {
    patchForm({ data_source_ids: ids, db_name: '', assigned_to: '' })
    setApprovers([])
    resetCheck()
    await loadDatabases(ids)
  }

  function selectMatchedDataSources() {
    const keys = matchedDataSources.map((s) => s.key)
    void onDataSourcesChange([...new Set([...(formRef.current.data_source_ids || []), ...keys])])
  }

  function deselectMatchedDataSources() {
    const remove = new Set(matchedDataSources.map((s) => s.key))
    void onDataSourcesChange((formRef.current.data_source_ids || []).filter((k) => !remove.has(k)))
  }

  function invertMatchedDataSources() {
    const matched = matchedDataSources.map((s) => s.key)
    if (!matched.length) return
    const next = new Set(formRef.current.data_source_ids || [])
    for (const k of matched) {
      if (next.has(k)) next.delete(k)
      else next.add(k)
    }
    void onDataSourcesChange([...next])
  }

  function toggleDataSource(key: string) {
    const cur = formRef.current.data_source_ids || []
    if (cur.includes(key)) void onDataSourcesChange(cur.filter((id) => id !== key))
    else void onDataSourcesChange([...cur, key])
  }

  async function onDatabaseChange(v: string) {
    patchForm({ db_name: v, assigned_to: '' })
    resetCheck()
    // dbRecords 已在选数据源时加载；显式传入避免闭包陈旧
    await loadApprovers(formRef.current.data_source_ids, v, dbRecords)
  }

  async function loadDatabases(keys: string[]) {
    if (!keys.length) {
      setDbRecords([])
      return [] as any[]
    }
    setDbLoading(true)
    try {
      const parsed = keys.map((k) => parseSourceKey(k)).filter(Boolean) as { instance_id: string; domain: string }[]
      const instIds = [...new Set(parsed.map((p) => p.instance_id))]
      const lists = await Promise.all(
        instIds.map(async (id) => {
          const { data } = await api.get(`/tickets/instances/${id}/databases?ddl_services=1`)
          return (data.data || []).map((d: any) => ({ ...d, bindings:data.bindings?.[d.id],instance_id: d.instance_id || id }))
        }),
      )
      const records = lists.flat()
      setDbRecords(records)
      const names = new Set<string>()
      for (const d of records) {
        if (d.db_name) names.add(d.db_name)
      }
      const cur = formRef.current
      if (cur.db_name && !names.has(cur.db_name)) {
        patchForm({ db_name: '', assigned_to: '' })
        setApprovers([])
      }
      return records
    } catch (e: any) {
      setDbRecords([])
      message.error(e.response?.data?.message || '加载逻辑库失败')
      return [] as any[]
    } finally {
      setDbLoading(false)
    }
  }

  async function loadApprovers(keys: string[], dbNameRaw: string, recordsOverride?: any[]) {
    const dbName = String(dbNameRaw || '').trim()
    const instIds = [
      ...new Set(
        keys
          .map((k) => parseSourceKey(k)?.instance_id)
          .filter((id): id is string => Boolean(id)),
      ),
    ]
    if (!instIds.length || !dbName) {
      setApprovers([])
      setApproverHint('')
      setFlowStages([])
      setFlowMismatch('')
      return
    }
    const f = formRef.current
    const shardOpts = {
      shardDb: Boolean(f.shard_db),
      shardDbPrefix: String(f.shard_db_prefix || '').trim(),
    }
    const records = recordsOverride ?? dbRecords
    setReviewerLoading(true)
    try {
      const results = await Promise.all(
        instIds.map(async (id) => {
          // 分库多实例：各实例用本机登记库名查审核人，避免共用逻辑库名导致回退成实例 admin
          const lookupDb = resolveDbNameForApprover(id, dbName, records, shardOpts)
          const { data } = await api.get('/tickets/target-approvers', {
            params: { instance_id: id, db_name: lookupDb, issue_type: 'ddl' },
          })
          const names = (data.data || []).map((a: any) => a.name || a).filter(Boolean) as string[]
          const hint = String(data.message || '').trim()
          return { id, names, hint, raw: data }
        }),
      )
      const merged = mergeApproverHits(results.map((item) => item.raw))
      setFlowMismatch(merged.mismatch)
      setFlowStages(merged.active && !merged.mismatch ? merged.stages : [])
      setFlowName(merged.templateName)
      setStageAssignees((prev) => keptStageAssignees(prev, merged.stages))
      const lists = results.map((r) => r.names)
      const out = unionApproverNames(lists)
      setApprovers(out)
      if (merged.mismatch) {
        setApproverHint(merged.mismatch)
      } else if (merged.active) {
        setApproverHint(merged.message)
      } else if (instIds.length > 1) {
        const lines = results.map((r) => {
          const dom = keys.map((k) => parseSourceKey(k)).find((p) => p?.instance_id === r.id)?.domain || r.id
          const names = r.names.length ? r.names.join('、') : r.hint || '未配置审核人'
          return `${dom}：${names}`
        })
        const same =
          lists.length > 0 &&
          lists.every((l) => {
            const a = [...l].map((s) => s.trim().toLowerCase()).filter(Boolean).sort().join('\0')
            const b = [...lists[0]].map((s) => s.trim().toLowerCase()).filter(Boolean).sort().join('\0')
            return a === b
          })
        if (out.length === 0) {
          setApproverHint('所选数据源没有可用审核人。\n' + lines.join('\n'))
        } else if (!same) {
          setApproverHint('以下为各数据源审核人（可选并集中任意一人）：\n' + lines.join('\n'))
        } else {
          setApproverHint('')
        }
      } else {
        setApproverHint(out.length === 0 ? results[0]?.hint || '该库未配置可用审核人' : '')
      }
      const cur = formRef.current
      if (cur.assigned_to && !out.includes(cur.assigned_to)) patchForm({ assigned_to: '' })
    } catch {
      setApprovers([])
      setApproverHint('')
      message.error('加载审核人失败')
    } finally {
      setReviewerLoading(false)
    }
  }

  function pickPrimary() {
    const f = formRef.current
    const dbName = String(f.db_name || '').trim()
    const sources = selectedDomainSources.length
      ? selectedDomainSources
      : f.data_source_ids.map((k) => parseSourceKey(k)).filter(Boolean) as {
          instance_id: string
          domain: string
        }[]
    const primary = sources[0]
    const hit =
      (primary &&
        dbRecords.find(
          (d) =>
            d.db_name === dbName &&
            d.instance_id === primary.instance_id &&
            filterDbsByDomain([d], primary.domain).length > 0,
        )) ||
      (primary && dbRecords.find((d) => d.db_name === dbName && d.instance_id === primary.instance_id)) ||
      dbRecords.find((d) => d.db_name === dbName)
    const instanceId = hit?.instance_id || primary?.instance_id || ''
    return {
      instance_id: instanceId,
      database_id: hit?.id || '',
      db_name: dbName,
      domain: primary?.domain || '',
    }
  }

  async function check() {
    setMainTab('sql')
    const f = formRef.current
    const sql = String(f.sql_content || '').trim()
    if (!sql) {
      message.error('请填写 SQL')
      return
    }
    if (!f.env || !f.instance_type || !f.data_source_ids.length || !f.db_name) {
      message.warning('检测前请先选择环境、实例类型、数据源与数据库')
      return
    }
    if (f.shard_db && !String(f.shard_db_prefix || '').trim()) {
      message.warning('已勾选分库时请填写分库前缀后再检测')
      return
    }
    if (f.shard_table && !String(f.shard_table_prefix || '').trim()) {
      message.warning('已勾选分表时请填写分表前缀后再检测')
      return
    }
    const fp = checkFp
    setCheckLoading(true)
    try {
      const primary = pickPrimary()
      const dataSources = (
        selectedDomainSources.length
          ? selectedDomainSources
          : (f.data_source_ids.map((k) => parseSourceKey(k)).filter(Boolean) as {
              instance_id: string
              domain: string
            }[])
      ).map((p) => ({ instance_id: p.instance_id, domain: p.domain }))
      const { data } = await api.post('/tickets/check-sql', {
        sql_content: sql,
        type: 'ddl',
        db_type: f.instance_type,
        instance_id: primary.instance_id || '',
        db_name: f.db_name,
        domain: primary.domain || '',
        shard_db: f.shard_db,
        shard_table: f.shard_table,
        data_sources: dataSources,
      })
      const parsed = Number(data.statement_count)
      const n = Number.isFinite(parsed) && parsed > 0 ? parsed : (data.statements || []).length
      setStatementCount(n)
      setCheckRows(
        (data.statements || []).map((r: any) => ({
          stage: r.stage || 'parse',
          error_level: r.error_level || '',
          message: r.message || '',
          sql: r.sql || sql,
          affected_rows: r.affected_rows ?? '—',
        })),
      )
      if (data.constraint_check_skipped) message.warning('平台已关闭 DDL 约束检查，仅做提交门禁')
      else if (data.ok) message.success(n > 0 ? `检测通过，将按 ${n} 条语句执行` : '检测通过')
      else message.warning('检测未通过')
    } catch (e: any) {
      const msg = e.response?.data?.message || e.message || 'SQL 检测请求失败'
      message.error(msg)
      setStatementCount(0)
      setCheckRows([{ stage: '—', error_level: 'ERROR', message: msg, sql, affected_rows: '—' }])
    } finally {
      setCheckLoading(false)
      setLastCheckFp(fp)
    }
  }

  function beautify() {
    setMainTab('sql')
    const sql = String(formRef.current.sql_content || '').trim()
    const result = formatSqlContent(sql)
    if (!result.ok) {
      message.warning(result.error || 'SQL 美化失败')
      return
    }
    if (result.unchanged) {
      message.info('SQL 已是规范格式')
      return
    }
    patchForm({ sql_content: result.text })
  }

  async function fetchStructure() {
    setMainTab('structure')
    setStructureRows([])
    setStructureHint('')
    const f = formRef.current
    if (!f.data_source_ids.length || !f.db_name) {
      setStructureHint('请先选择数据源与数据库')
      return
    }
    const rec = pickPrimary()
    if (!rec.database_id) {
      setStructureHint('未找到已登记库，无法拉取表结构')
      return
    }
    setStructureLoading(true)
    try {
      const { data } = await api.get(`/databases/${rec.database_id}/tables`)
      const tables = data.data || []
      const rows = tables.map((name: string) => ({ name }))
      setStructureRows(rows)
      if (!rows.length) setStructureHint(data.message || '暂无表结构数据')
    } catch (e: any) {
      setStructureHint(e.response?.data?.message || '拉取表结构失败')
    } finally {
      setStructureLoading(false)
    }
  }

  const { restoreDraft, saveNow: saveDraft, clearOnSubmitSuccess, schedulePersist } = useWorkOrderDraft({
    type: source || continuing ? 'ddl-' + location.search : 'ddl',
    label: source ? '生产 DDL · ' + targetDB : 'DDL工单',
    path: '/ops/ddl' + location.search,
    getValues: () => source && !origin ? null : ({ ...formRef.current }),
    applyValues: (d) => {
      const next: FormState = {
        ...emptyForm(),
        ...d,
        data_source_ids: Array.isArray(d.data_source_ids) ? d.data_source_ids : [],
      } as FormState
      formRef.current = next
      setForm(next)
      antdForm.setFieldsValue(next)
    },
    enabled: true,
  })

  useEffect(() => {
    schedulePersist()
  }, [form, schedulePersist])

  useEffect(() => {
    let active=true
    const timer = window.setTimeout(() => {
      const f = formRef.current
      if (!f.data_source_ids.length || !f.db_name) {
        setServiceView(null)
        if(!source&&!continuing)setBizServiceIds([])
        return
      }
      const picked = (
        selectedDomainSources.length
          ? selectedDomainSources
          : (f.data_source_ids.map((k) => parseSourceKey(k)).filter(Boolean) as { instance_id: string; domain: string }[])
      ).map((p) => ({ instance_id: p.instance_id, domain: p.domain }))
      const instanceIds = [...new Set(picked.map((d) => d.instance_id))]
      const primary = picked[0]
      api.post('/tickets/ddl-service', {
        type: 'ddl',
        instance_id: primary?.instance_id || '',
        db_name: f.db_name,
        sql_content: String(f.sql_content || ''),
        need_rollback: JSON.stringify({
          data_source_ids: instanceIds,
          data_sources: picked,
          domain: primary?.domain || '',
          shard_db: f.shard_db,
          shard_db_prefix: String(f.shard_db_prefix || '').trim(),
          shard_table: f.shard_table,
          shard_table_prefix: String(f.shard_table_prefix || '').trim(),
        }),
      }, { silent: true }).then(({ data }) => {
        if(!active)return
        const view = data.data || null
        setServiceView(view)
        if (view?.locked && view.service_id) setBizServiceIds(splitServiceIds(view.service_id))
        else if (!view?.required) setBizServiceIds([])
        else setBizServiceIds(old=>{
          const keep=old.filter(id=>view.services?.some((s:{id:string})=>s.id===id))
          return keep.length?keep:serviceFilter && view.suggested?.includes(serviceFilter)?[serviceFilter]:view.suggested?.length===1?view.suggested:[]
        })
      }).catch(() => {if(active)setServiceView(null)})
    }, 400)
    return () => {active=false;window.clearTimeout(timer)}
  }, [
    form.data_source_ids, form.db_name, form.sql_content, form.shard_db, form.shard_db_prefix,
    form.shard_table, form.shard_table_prefix, selectedDomainSources,
  ])

  useEffect(()=>{
    if(source || continuing) return
    setChoice(undefined)
    setChangeName('');setNewGroup(false)
    setCandidates([])
    const instance=selectedDomainSources[0]?.instance_id
    if(!instance || !form.db_name || !['prod','test'].includes(form.env))return
    const controller=new AbortController()
    api.get('/tickets/ddl-release-check',{silent:true,signal:controller.signal,params:{
      candidate:form.env,instance,db:form.db_name,
    }}).then(({data})=>{if(!controller.signal.aborted)setCandidates(data.data||[])}).catch(()=>{})
    return ()=>controller.abort()
  },[form.env,form.db_name,form.data_source_ids,source,continuing])

  const recommendedChanges=useMemo(()=>{
    const object=summarize(form.sql_content||'').object
    return candidates.map(r=>{
      const sameObject=object!=='—'&&summarize(r.sql_snippet).object===object
      const sameService=r.change_services&&bizServiceIds.some(id=>splitServiceIds(r.change_services!).includes(id))
      return {value:r.change?.id,label:(sameObject?'同一对象 · ':'')+r.change?.name+' · '+r.change?.id,score:(sameObject?2:0)+(sameService?1:0)}
    }).sort((a,b)=>b.score-a.score)
  },[candidates,form.sql_content,bizServiceIds])
  const [newGroup,setNewGroup]=useState(false)
  const primaryMatch=pickPrimary()
  const matching=!source&&!continuing&&!choice&&!changeName.trim()&&!!primaryMatch.database_id&&selectedDomainSources.length===1&&!form.shard_db&&!form.shard_table&&['test','prod'].includes(form.env)&&!!form.sql_content.trim()
  const match=useDdlMatch(matching?{
    ...primaryMatch,sql_content:form.sql_content.trim(),need_rollback:'{}',
    biz_service_id:serviceView?.required?(serviceView.locked?serviceView.service_id||joinServiceIds(bizServiceIds):joinServiceIds(bizServiceIds)):'',
  }:undefined,form.sql_content.trim())
  async function submit() {
    if(match.invalid){message.warning('请填写关联依据或取消关联');return}
    if(continuing && form.env!=='test'){message.warning('继续变更仅支持测试环境');return}
    if(continuing&&!choice){message.warning('请重新打开变更组');return}
    if(origin?.change && (!planned.length||!planned.includes(origin.databases?.find(db=>db.instance_id===targetInstance && db.db_name===targetDB)?.registered_id||''))){message.warning('请将当前生产库纳入发布范围');return}
    if(origin?.change && !reason.trim()){message.warning('请填写发布依据');return}
    try {
      await antdForm.validateFields()
    } catch {
      message.warning('请完善表单必填项（含分库/分表前缀）后再提交')
      return
    }
    const f = formRef.current
    const sql = String(f.sql_content || '').trim()
    if (!sql) {
      message.error('请填写 SQL')
      return
    }
    if (ticketFreeze.enabled) {
      message.warning(ticketFreeze.message)
      return
    }
    if (submitBlockedByApprover) {
      message.warning('所选数据源没有可用审核人，无法提交')
      return
    }
    if (!submitAllowed) {
      message.warning(submitDisabledReason)
      return
    }
    if (serviceView?.required && serviceView.message) {
      message.warning(serviceView.message)
      return
    }
    if (serviceView?.required && !serviceView.locked && !bizServiceIds.length) {
      message.warning('请选择服务')
      return
    }
    const rec = pickPrimary()
    if (!rec.instance_id || !rec.domain) {
      message.warning('未解析到有效数据源，请重新选择数据源后再提交')
      return
    }
    const dataSources = (
      selectedDomainSources.length
        ? selectedDomainSources
        : (f.data_source_ids.map((k) => parseSourceKey(k)).filter(Boolean) as {
            instance_id: string
            domain: string
          }[])
    ).map((p) => ({ instance_id: p.instance_id, domain: p.domain }))
    const instanceIds = [...new Set(dataSources.map((d) => d.instance_id))]
    if (source && (!origin || f.env !== 'prod' || instanceIds.length !== 1 || instanceIds[0] !== targetInstance ||
      rec.db_name !== targetDB || f.shard_db || !rec.database_id)) {
      message.warning('请核对来源指定的生产实例和数据库，按单库提交')
      return
    }
    if (origin && sql !== origin.sql_snippet && confirmedSQL !== sql) {
      message.warning('请先确认与测试版本的 SQL 差异')
      return
    }
    const extra = {
      env: f.env,
      instance_type: f.instance_type,
      data_source_ids: instanceIds,
      data_sources: dataSources,
      domain: rec.domain,
      shard_db: f.shard_db,
      shard_db_prefix: String(f.shard_db_prefix || '').trim(),
      shard_table: f.shard_table,
      shard_table_prefix: String(f.shard_table_prefix || '').trim(),
      is_debug: f.is_debug,
    }
    setSubmitting(true)
    try {
      const { data } = await api.post(
        '/tickets',
        {
          type: 'ddl',
          release_source: source || undefined,
          ddl_match: matching ? match.decision : undefined,
          change_id: (origin||choice)?.change?.id,
          change_revision: (origin||choice)?.change?.revision,
          change_name: !choice && form.env==='test' ? changeName.trim() || undefined : undefined,
          change_targets: origin?.change ? planned : undefined,
          change_reason: origin?.change ? reason : undefined,
          change_remaining: origin?.change ? remaining : undefined,
          release_changed: source ? confirmedSQL === sql : undefined,
          db_type: f.instance_type,
          instance_id: rec.instance_id,
          database_id: rec.database_id,
          db_name: rec.db_name,
          domain: rec.domain,
          sql_content: sql,
          description: origin?.change ? [f.description,origin.change.id,reason,remaining?'剩余待发布 '+remaining:''].join('\n') : f.description,
          assigned_to: flowStages.length ? stageAssignees[0] || '' : f.assigned_to,
          approval_assignees: flowStages.length ? stageAssignees : undefined,
          scheduled_at: f.scheduled_at || '',
          need_rollback: JSON.stringify(extra),
          biz_service_id: serviceView?.required ? (serviceView.locked ? serviceView.service_id || joinServiceIds(bizServiceIds) : joinServiceIds(bizServiceIds)) : '',
        },
        { silent: true },
      )
      message.success(data.data?.ticket_no ? `提交成功，工单号 ${data.data.ticket_no}` : '提交成功')
      clearOnSubmitSuccess()
      goTicketListAndClose(dispatch, navigate, location, menus)
    } catch (e: any) {
      message.error(e.response?.data?.message || '提交失败')
    } finally {
      setSubmitting(false)
    }
  }

  async function loadMeta() {
    setDsLoading(true)
    try {
      const [domRes, argRes] = await Promise.all([
        api.get('/access-domains'),
        api.get('/global-args').catch(() => ({ data: { data: [] } })),
      ])
      const domains: AccessDomainRow[] = domRes.data.data || []
      setAccessDomains(domains)
      const groups = await loadTicketEnvGroups()
      envGroupsRef.current = groups
      setEnvGroups(groups)
      const mapped = resolveTicketEnvValue(formRef.current.env, groups)
      if (mapped !== formRef.current.env) {
        formRef.current = { ...formRef.current, env: mapped }
        patchForm({ env: mapped })
      }
      const args = argRes.data.data || argRes.data || []
      const raw =
        (Array.isArray(args) ? args : []).find((a: any) => a.key === 'ticket_instance_types')?.value || ''
      let nextTypes = DEFAULT_DB_TYPES
      try {
        const parsed = JSON.parse(raw)
        if (Array.isArray(parsed) && parsed.length) {
          nextTypes = parsed
            .filter(
              (t: any) =>
                t.value && !['kafka', 'redis', 'mongodb', 'elasticsearch', 'cassandra'].includes(t.value),
            )
            .map((t: any) => ({ value: t.value, label: t.label || t.value }))
        }
      } catch {
        /* keep default */
      }
      setDbTypes(nextTypes)
      const cur = formRef.current
      if (cur.instance_type && !nextTypes.some((t) => t.value === cur.instance_type)) {
        patchForm({ instance_type: '' })
      }
      return domains
    } finally {
      setDsLoading(false)
    }
  }

  useEffect(() => {
    ;(async () => {
      if (!source && !continuing) restoreDraft()
      const domains = (await loadMeta()) || []
      if (continuing && !source) {
        const {data}=await api.get('/tickets/ddl-release-check',{params:{source:continuing}})
        const r:Release=data.data?.[0]
        if(!r?.can_create || !r.change)throw Error()
        setChoice(r)
        setBizServiceIds(splitServiceIds(r.change_services||''))
        const sources=sourcesFromAccessDomains(filterAccessDomainsByGroup(domains,{
          groupCode:'test',groups:envGroupsRef.current,dbType:r.engine,
        })).filter(s=>s.instance_id===r.change_instance)
        if(!restoreDraft()){
          const next={...emptyForm(),env:'test',instance_type:r.engine,db_name:r.test_db,description:r.change.name,
            shard_db:!!r.prefix,shard_db_prefix:r.prefix||'',data_source_ids:sources.length===1?[sources[0].key]:[]}
          formRef.current=next
          setForm(next)
        }
      }
      if (source) {
        const { data } = await api.get('/tickets/ddl-release-check', { silent: true,params:{source} })
        const row: Release | undefined = data.data?.find((r: Release) => r.test_ticket_id === source)
        const db = row?.databases?.find(t => t.instance_id === targetInstance && t.db_name === targetDB)
        if (!row || !db || !canPrepare(row, db)) {
          setSourceError('该目标已处理或不在可申请范围，请返回版本管理刷新。')
          return
        }
        setOrigin(row)
        setRemaining(row.change?.remaining||'')
        setPlanned(row.change?.targets || (db.registered_id ? [db.registered_id] : []))
        setBizServiceIds(splitServiceIds(row.change_services||''))
        if (!restoreDraft()) {
          const sources = sourcesFromAccessDomains(filterAccessDomainsByGroup(domains, {
            groupCode: 'prod', groups: envGroupsRef.current, dbType: row.engine,
          })).filter(s => s.instance_id === targetInstance)
          const next = { ...emptyForm(), env: 'prod', instance_type: row.engine, db_name: targetDB,
            data_source_ids: sources.length === 1 ? [sources[0].key] : [],
            sql_content: row.sql_snippet, description: '关联测试工单 ' + row.test_tickets.map(t=>t.ticket_no).join(', ') }
          formRef.current = next
          setForm(next)
        }
      }
      const cur = formRef.current
      const validKeys = new Set(
        sourcesFromAccessDomains(
          filterAccessDomainsByGroup(domains, {
            groupCode: cur.env,
            groups: envGroupsRef.current,
            dbType: cur.instance_type,
          }),
        ).map((s) => s.key),
      )
      const nextKeys = (cur.data_source_ids || []).filter((k) => validKeys.has(k))
      if (nextKeys.length !== (cur.data_source_ids || []).length) {
        patchForm({ data_source_ids: nextKeys })
      }
      const records = await loadDatabases(nextKeys)
      await loadApprovers(nextKeys, formRef.current.db_name, records)
    })().catch(() => {
      if (source) setSourceError('加载生产变更失败，请重新打开工单。')
      else message.error('加载 DDL 工单信息失败')
    })
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [])

  useEffect(() => {
    antdForm.setFieldsValue(form)
  }, [form, antdForm])

  const {
    filteredRows: checkViewRows,
    levelFilter,
    setLevelFilter,
    counts: checkCounts,
    pagination: checkPagination,
    rowNo: checkRowNo,
  } = useCheckResultView(checkRows)

  const sqlLineApprox = useMemo(() => countNonEmptyLines(form.sql_content), [form.sql_content])
  const showStmtHint =
    statementCount > 0 && shouldHintLineVsStatement(sqlLineApprox, statementCount)

  const checkColumns: ColumnsType<CheckRow> = [
    { title: '序号', width: 64, render: (_: unknown, __: unknown, index: number) => checkRowNo(index) },
    { title: '阶段', dataIndex: 'stage', width: 100 },
    {
      title: '错误等级',
      width: 100,
      render: (_, row) => <span className={levelClass(row.error_level)}>{levelLabel(row.error_level)}</span>,
    },
    { title: '错误信息', dataIndex: 'message', ellipsis: true },
    { title: 'SQL语句', dataIndex: 'sql', width: 360, render: (v: string) => <SqlSnippetCell sql={v} /> },
    { title: '影响行数', dataIndex: 'affected_rows', width: 90 },
    { title: '操作', width: 70, render: () => '—' },
  ]

  const structureColumns: ColumnsType<{ name: string }> = [{ title: '表名', dataIndex: 'name' }]

  return (
    <div className="order-page">
      {source && <Alert type={sourceError ? 'error' : 'info'} showIcon message={sourceError || (origin
        ? '测试工单 ' + origin.test_tickets[0].ticket_no + ' → ' + origin.databases?.find(t => t.instance_id === targetInstance)?.instance_name + ' / ' + targetDB + '，请核对生产数据源、SQL 和审批人'
        : '正在核对测试工单及生产目标…')} />}
      {origin && form.sql_content.trim() !== origin.sql_snippet && <Alert type="warning" message={
        <Checkbox checked={confirmedSQL === form.sql_content.trim()} onChange={e => confirmSQL(e.target.checked ? form.sql_content.trim() : '')}>
          SQL 与测试版本不同，我已核对差异并确认提交修改后的版本
        </Checkbox>} />}
      {ticketFreeze.enabled ? (
        <Alert type="warning" showIcon style={{ marginBottom: 12 }} message={ticketFreeze.message} />
      ) : null}
      <div className="order-split">
        <aside className="order-aside">
          <Form form={antdForm} layout="vertical" initialValues={form} onSubmitCapture={(e) => e.preventDefault()}>
            <Form.Item label="环境" name="env" rules={[{ required: true, message: '请选择环境' }]}>
              <Select
                showSearch
                allowClear
                placeholder="请选择"
                style={{ width: '100%' }}
                optionFilterProp="label"
                value={form.env || undefined}
                onChange={(v) => onEnvOrTypeChange({ env: v || '' })}
                options={envGroups.map((e) => ({ value: e.code, label: e.label }))}
              />
            </Form.Item>

            <Form.Item label="实例类型" name="instance_type" rules={[{ required: true, message: '请选择实例类型' }]}>
              <Select
                showSearch
                allowClear
                disabled={!form.env}
                placeholder={form.env ? '请选择' : '请先选择环境'}
                style={{ width: '100%' }}
                optionFilterProp="label"
                value={form.instance_type || undefined}
                onChange={(v) => onEnvOrTypeChange({ instance_type: v || '' })}
                options={dbTypes.map((t) => ({
                  value: t.value,
                  label: (
                    <span className="type-opt">
                      <DbTypeIcon type={t.value} size={16} />
                      <span>{t.label}</span>
                    </span>
                  ),
                  title: t.label,
                }))}
              />
            </Form.Item>

            <Form.Item
              label="数据源(支持选多实例)"
              name="data_source_ids"
              rules={[{ type: 'array', required: true, min: 1, message: '请选择数据源' }]}
              validateTrigger={['onSubmit']}
            >
              <Select
                mode="multiple"
                showSearch={false}
                autoClearSearchValue
                className="ds-select"
                disabled={!form.env || !form.instance_type}
                loading={dsLoading}
                placeholder={dsPlaceholder}
                style={{ width: '100%' }}
                suffixIcon={null}
                maxTagCount={dsDropdownOpen ? undefined : 2}
                onDropdownVisibleChange={(open) => {
                  setDsDropdownOpen(open)
                  if (!open) setDsSearch('')
                }}
                value={form.data_source_ids}
                onChange={(v) => onDataSourcesChange(v as string[])}
                popupClassName="ds-select-dropdown"
                menuItemSelectedIcon={null}
                dropdownRender={() => (
                  <div className="ds-select-dropdown-panel">
                    <div
                      className="ds-select-dropdown-filter"
                      onMouseDown={(e) => {
                        // 阻止 Select 失焦关下拉；随后手动聚焦 Input（preventDefault 会挡住默认获焦）
                        e.preventDefault()
                        e.stopPropagation()
                        queueMicrotask(() => dsFilterInputRef.current?.focus({ preventScroll: true }))
                      }}
                    >
                      <Input
                        ref={dsFilterInputRef}
                        allowClear
                        value={dsSearch}
                        placeholder="输入关键字过滤域名"
                        onChange={(e) => setDsSearch(e.target.value)}
                        onMouseDown={(e) => e.stopPropagation()}
                        onClick={(e) => e.stopPropagation()}
                        onKeyDown={(e) => e.stopPropagation()}
                      />
                    </div>
                    <div
                      className="ds-select-match-bar"
                      onMouseDown={(e) => e.preventDefault()}
                      onKeyDown={(e) => e.stopPropagation()}
                    >
                      <Checkbox
                        checked={matchedAllChecked}
                        indeterminate={matchedIndeterminate}
                        disabled={!form.env || !form.instance_type || matchedDataSources.length === 0}
                        onChange={(e) => {
                          if (e.target.checked) selectMatchedDataSources()
                          else deselectMatchedDataSources()
                        }}
                      >
                        全选
                      </Checkbox>
                      <Button
                        type="link"
                        size="small"
                        className="ds-select-invert-btn"
                        disabled={!form.env || !form.instance_type || matchedDataSources.length === 0}
                        onClick={invertMatchedDataSources}
                      >
                        反选
                      </Button>
                    </div>
                    <SourceOptionList sources={matchedDataSources} selected={selectedDsKeys} onToggle={toggleDataSource} />
                  </div>
                )}
                options={dataSourceOptions.map((s) => ({
                  value: s.key,
                  label: sourcePrimaryLabel(s),
                }))}
              />
            </Form.Item>

            {!!relatedServices.length && !source && !continuing && <Form.Item label="按服务筛选库">
              <Select allowClear showSearch optionFilterProp="label" placeholder="全部可见库" options={relatedServices}
                value={serviceFilter} onChange={v=>{filterService(v);setBizServiceIds(v?[v]:[]);void onDatabaseChange('')}}/>
            </Form.Item>}
            <Form.Item label="数据库" name="db_name" rules={[{ required: true, message: '请选择数据库' }]}>
              <Select
                showSearch
                allowClear
                disabled={!form.data_source_ids.length}
                loading={dbLoading}
                placeholder={dbPlaceholder}
                style={{ width: '100%' }}
                optionFilterProp="search"
                value={form.db_name || undefined}
                onChange={(v) => onDatabaseChange(v || '')}
                options={dbNameOptions.map((d) => ({ value: d.value, label: d.label, search: d.value }))}
              />
            </Form.Item>

            {form.env==='test' && form.db_name && <Form.Item label="变更组（可选）">
              <Select allowClear disabled={!!continuing} placeholder="独立提交或选择已有变更组" value={choice?.change?.id}
                options={continuing&&choice?[{value:choice.change?.id,label:choice.change?.name,score:0}]:recommendedChanges}
                onChange={id=>{const r=candidates.find(r=>r.change?.id===id);setChoice(r);setChangeName('');setNewGroup(false);if(r)setBizServiceIds(splitServiceIds(r.change_services||''))}}/>
              {!choice && <Button type="link" onClick={()=>{setNewGroup(!newGroup);setChangeName('')}}>{newGroup?'取消新建':'+ 新建变更组'}</Button>}
              {!choice && newGroup && <Input value={changeName} onChange={e=>setChangeName(e.target.value)} placeholder="用于多次测试、合并发布"/>}
            </Form.Item>}
            {match.panel && <Form.Item label="相关测试工单">{match.panel}</Form.Item>}
            {form.env==='prod' && !source && !!candidates.length && <Form.Item label="可关联的测试变更">
              {candidates.map(r=><Button type="link" key={r.test_ticket_id} onClick={()=>navigate('/ops/ddl?'+new URLSearchParams({
                source:r.test_ticket_id,instance:selectedDomainSources[0].instance_id,db:form.db_name,
              }))}>从 {r.change?.name} 创建生产工单</Button>)}
            </Form.Item>}
            {origin?.change && <Form.Item label={'发布范围 · '+origin.change.name} required extra="范围用于统计，当前工单仅执行所选单库。其他库需逐库提交。">
              <Select mode="multiple" disabled={!!origin.change.targets?.length} value={planned} onChange={setPlanned}
                options={origin.databases?.filter(d=>d.registered_id).map(d=>({value:d.registered_id,label:[d.env,d.instance_name,d.db_name].join(' / ')}))}/>
              <Input.TextArea value={reason} onChange={e=>setReason(e.target.value)} placeholder="填写测试结果及 SQL 整理依据"/>
              {!origin.change.targets?.length && <Input.TextArea value={remaining} onChange={e=>setRemaining(e.target.value)} placeholder="若仅发布部分 SQL，填写剩余工单号、语句和待发布内容"/>}
              <details><summary>查看测试 SQL（{origin.test_tickets.length} 张工单）</summary>
                <pre style={{whiteSpace:'pre-wrap',overflowWrap:'anywhere'}}>{origin.sql_snippet}</pre></details>
              {form.sql_content.trim()!==origin.sql_snippet && <details><summary>查看 SQL 差异（− 测试，+ 生产）</summary>
                <pre style={{whiteSpace:'pre-wrap',overflowWrap:'anywhere'}}>{compareLines(origin.sql_snippet,form.sql_content.trim())}</pre>
                <Alert type="warning" message="请核对字段、约束、索引及数据转换风险。文本对比不能证明最终结构一致。"/></details>}
            </Form.Item>}
            {serviceView?.required && (
              <Form.Item label="服务" required extra={serviceView.message || '只列出已授权给该库所属租户、并且在用的服务'}>
                <ServicePick
                  locked={!!serviceView.locked}
                  services={(serviceView.services || []).map(s=>serviceView.suggested?.includes(s.id)?{...s,name:s.name+'（关联库）'}:s)}
                  selected={serviceView.locked ? splitServiceIds(serviceView.service_id || '') : bizServiceIds}
                  onChange={setBizServiceIds}
                />
              </Form.Item>
            )}

            {!isStarRocks && (
              <>
                <Form.Item label="是否批量">
                  <div className="batch-row">
                    <Checkbox
                      checked={form.shard_db}
                      onChange={(e) => {
                        const checked = e.target.checked
                        patchForm({ shard_db: checked, ...(checked ? {} : { shard_db_prefix: '' }) })
                        // patchForm 同步写 formRef；下一拍再用最新 shard 标志拉审核人
                        queueMicrotask(() => {
                          void loadApprovers(formRef.current.data_source_ids, formRef.current.db_name)
                        })
                      }}
                    >
                      分库
                    </Checkbox>
                    <Checkbox
                      checked={form.shard_table}
                      onChange={(e) =>
                        patchForm({
                          shard_table: e.target.checked,
                          ...(e.target.checked ? {} : { shard_table_prefix: '' }),
                        })
                      }
                    >
                      分表
                    </Checkbox>
                  </div>
                </Form.Item>

                {form.shard_db && shardDbPrefixHint && (
                  <Alert type="warning" showIcon className="hint-alert" message={shardDbPrefixHint} />
                )}

                {form.shard_db && (
                  <Form.Item
                    label="分库前缀"
                    name="shard_db_prefix"
                    rules={[
                      {
                        validator: (_, v) =>
                          formRef.current.shard_db && !String(v || '').trim()
                            ? Promise.reject(new Error('勾选分库时请填写分库前缀'))
                            : Promise.resolve(),
                      },
                    ]}
                  >
                    <Input
                      allowClear
                      placeholder="库名前缀匹配如 db_pay_0"
                      value={form.shard_db_prefix}
                      onChange={(e) => {
                        patchForm({ shard_db_prefix: e.target.value })
                        queueMicrotask(() => {
                          void loadApprovers(formRef.current.data_source_ids, formRef.current.db_name)
                        })
                      }}
                    />
                  </Form.Item>
                )}
                {form.shard_table && (
                  <Form.Item
                    label="分表前缀"
                    name="shard_table_prefix"
                    rules={[
                      {
                        validator: (_, v) =>
                          formRef.current.shard_table && !String(v || '').trim()
                            ? Promise.reject(new Error('勾选分表时请填写分表前缀'))
                            : Promise.resolve(),
                      },
                    ]}
                  >
                    <Input
                      allowClear
                      placeholder="表名前缀，如 tbl_order_"
                      value={form.shard_table_prefix}
                      onChange={(e) => patchForm({ shard_table_prefix: e.target.value })}
                    />
                  </Form.Item>
                )}
              </>
            )}

            {flowStages.length ? (
              <Form.Item label="审批流程">
                <ApprovalFlowFields
                  stages={flowStages}
                  templateName={flowName}
                  assignees={stageAssignees}
                  loading={reviewerLoading}
                  disabled={!form.db_name || !form.data_source_ids.length}
                  onChange={(index, value) =>
                    setStageAssignees((list) => list.map((item, i) => (i === index ? value : item)))
                  }
                />
              </Form.Item>
            ) : (
            <Form.Item
              label={
                <span>
                  审核人 <span className="optional">(可选)</span>
                </span>
              }
            >
              <Select
                showSearch
                allowClear
                disabled={!form.db_name || !form.data_source_ids.length}
                loading={reviewerLoading}
                placeholder={flowMismatch || reviewerPlaceholder}
                style={{ width: '100%' }}
                optionFilterProp="label"
                value={form.assigned_to || undefined}
                onChange={(v) => patchForm({ assigned_to: v || '' })}
                options={approvers.map((a) => ({ value: a, label: a }))}
              />
            </Form.Item>
            )}

            <Form.Item label="描述" name="description" rules={[{ required: true, message: '请输入描述' }]}>
              <Input
                allowClear
                placeholder="如：业务上线"
                value={form.description}
                onChange={(e) => patchForm({ description: e.target.value })}
              />
            </Form.Item>

            <Form.Item label="定时执行">
              <DatePicker
                showTime={{ format: 'HH:mm' }}
                format="YYYY-MM-DD HH:mm"
                placeholder="年/月/日 --:--"
                style={{ width: '100%' }}
                value={form.scheduled_at ? dayjs(form.scheduled_at) : null}
                onChange={(d: Dayjs | null) =>
                  patchForm({ scheduled_at: d ? d.format('YYYY-MM-DD HH:mm:ss') : '' })
                }
              />
            </Form.Item>

            <Form.Item label="是否调测" name="is_debug" rules={[{ required: true, message: '请选择' }]}>
              <Radio.Group value={form.is_debug} onChange={(e) => patchForm({ is_debug: e.target.value })}>
                <Radio value="yes">是</Radio>
                <Radio value="no">否</Radio>
              </Radio.Group>
            </Form.Item>

            <p className="hint">提交后超过 8 小时未审核完成，系统将自动取消。</p>
            {statementCount > 0 ? (
              <p className="hint">将按 {statementCount} 条语句执行（按分号拆分）</p>
            ) : null}
            <Form.Item className="aside-actions">
              <Space wrap>
                <Button onClick={fetchStructure}>获取表结构</Button>
                <Tooltip
                  title={
                    ticketFreeze.enabled
                      ? ticketFreeze.message
                      : submitting || submitAllowed
                        ? ''
                        : submitDisabledReason
                  }
                  placement="top"
                >
                  <span className="submit-wrap">
                    <Button
                      type="primary"
                      loading={submitting}
                      disabled={ticketFreeze.enabled || !submitAllowed || !!source && (!origin || !!sourceError)}
                      onClick={submit}
                    >
                      提交
                    </Button>
                  </span>
                </Tooltip>
                <Button onClick={() => saveDraft()}>保存草稿</Button>
              </Space>
            </Form.Item>
          </Form>
        </aside>

        <main className="order-main">
          <Tabs
            activeKey={mainTab}
            onChange={setMainTab}
            items={[
              {
                key: 'sql',
                label: '填写SQL',
                children: (
                  <>
                    <SqlEditor
                      className="sql-editor"
                      minRows={16}
                      placeholder="ALTER TABLE t ADD COLUMN c varchar(32);"
                      value={form.sql_content}
                      onChange={(v) => patchForm({ sql_content: v })}
                    />
                    <div className="sql-actions">
                      <Button type="primary" loading={checkLoading} disabled={checkLoading} onClick={check}>
                        SQL检测
                      </Button>
                      <Button onClick={beautify}>SQL美化</Button>
                    </div>
                    <p className="hint">
                      编辑框内可检测、美化 SQL
                      {isStarRocks ? '；StarRocks 使用 MySQL 兼容语法' : ''}
                    </p>
                    {!isStarRocks && (form.shard_db || form.shard_table) && (
                      <Alert
                        type="info"
                        showIcon
                        className="hint-alert"
                        message="分库/分表模式下仅做语法与规范校验，不校验表是否存在于单个库"
                      />
                    )}
                    {statementCount > 0 ? (
                      <Alert
                        type="info"
                        showIcon
                        className="hint-alert"
                        message={`将按 ${statementCount} 条语句执行（按分号拆分，与检测结果行数可能不同）`}
                        description={showStmtHint ? lineVsStatementHint(sqlLineApprox, statementCount) : undefined}
                      />
                    ) : null}
                    <CheckResultFilterBar
                      value={levelFilter}
                      onChange={setLevelFilter}
                      counts={checkCounts}
                    />
                    <ResponsiveTable
                      dataSource={checkViewRows}
                      columns={checkColumns}
                      size="small"
                      bordered
                      rowKey={(_, i) => String(i)}
                      pagination={checkPagination}
                      locale={{ emptyText: levelFilter === 'all' ? '暂无检测结果' : '当前状态下无记录' }}
                    />
                  </>
                ),
              },
              {
                key: 'structure',
                label: '表结构详情',
                children: (
                  <Spin spinning={structureLoading}>
                    {structureRows.length ? (
                      <ResponsiveTable
                        dataSource={structureRows}
                        columns={structureColumns}
                        size="small"
                        bordered
                        rowKey="name"
                        pagination={false}
                      />
                    ) : (
                      <Empty description={structureHint || '暂无表结构数据'} />
                    )}
                  </Spin>
                ),
              },
              {
                key: 'index',
                label: '索引详情',
                children: <Empty description="暂无索引数据" />,
              },
            ]}
          />
        </main>
      </div>
    </div>
  )
}
