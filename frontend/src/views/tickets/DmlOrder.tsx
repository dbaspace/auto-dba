import React, { useEffect, useMemo, useRef, useState } from 'react'
import { useLocation, useNavigate, useSearchParams } from 'react-router-dom'
import {
  Alert,
  Button,
  Checkbox,
  DatePicker,
  Form,
  Input,
  Select,
  Tooltip,
  message,
} from 'antd'
import type { InputRef } from 'antd/es/input'
import CheckResultFilterBar from '../../components/CheckResultFilterBar'
import ResponsiveTable from '../../components/ResponsiveTable'
import type { ColumnsType } from 'antd/es/table'
import dayjs, { Dayjs } from 'dayjs'
import api from '../../api/request'
import { dbLabel } from '../../utils/db'
import { domainMatchesKeyword, keywordIncludes } from '../../utils/keywordMatch'
import SourceOptionList from './SourceOptionList'
import ApprovalFlowFields from './ApprovalFlowFields'
import { flowAssigneesReady, keptStageAssignees, mergeApproverHits, type FlowStage } from '../../utils/approvalFlow'
import { deselectMatchedKeys, invertMatchedKeys, matchedCheckState, selectMatchedKeys } from '../../utils/matchedSelection'
import {
  approverPairs,
  collapseDbNames,
  commonDatabaseNames,
  commonDatabaseOptions,
  dmlExecutionTargets,
  dmlSelectionProblem,
} from '../../utils/dmlTargets'
import { formatSqlContent } from '../../utils/formatSql'
import {
  filterDbsByDomain,
  parseSourceKey,
  sourceKey,
  sourcePrimaryLabel,
  sourcesFromAccessDomains,
  type AccessDomainRow,
  type DomainSource,
} from '../../utils/instanceSource'
import {
  filterAccessDomainsByGroup,
  loadTicketEnvGroups,
  resolveTicketEnvValue,
  unionApproverNames,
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
import './DmlOrder.css'

const PREFILL_KEY = 'auto-dba-dml-prefill'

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
  instance_id: string
  domain: string
  data_source_ids: string[]
  db_name: string
  db_names: string[]
  assigned_to: string
  description: string
  scheduled_at: string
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
    instance_id: '',
    domain: '',
    data_source_ids: [],
    db_name: '',
    db_names: [],
    assigned_to: '',
    description: '',
    scheduled_at: '',
    sql_content: '',
  }
}

function levelLabel(lv: string): string {
  const x = String(lv || '').toUpperCase()
  if (x === 'ERROR') return '错误'
  if (x === 'WARN' || x === 'WARNING') return '警告'
  if (x === 'INFO' || x === 'OK') return '通过'
  return lv || '—'
}

function levelClass(lv: string): string {
  const x = String(lv || '').toUpperCase()
  if (x === 'ERROR') return 'lv-error'
  if (x === 'WARN' || x === 'WARNING') return 'lv-warn'
  if (x === 'INFO' || x === 'OK') return 'lv-ok'
  return ''
}

function asStringList(value: unknown): string[] {
  if (Array.isArray(value)) return value.map((item) => String(item || '').trim()).filter(Boolean)
  const one = String(value || '').trim()
  return one ? [one] : []
}

function normalizeDmlForm(raw: Record<string, any> | null | undefined): FormState {
  const base = emptyForm()
  if (!raw) return base
  const instanceID = String(raw.instance_id || '').trim()
  const domain = String(raw.domain || '').trim()
  let keys = asStringList(raw.data_source_ids)
  if (!keys.length && instanceID && domain) keys = [sourceKey(instanceID, domain)]
  const first = parseSourceKey(keys[0] || '')
  const dbNames = asStringList(raw.db_names).length ? asStringList(raw.db_names) : asStringList(raw.db_name)
  return {
    ...base,
    ...raw,
    env: String(raw.env || ''),
    instance_type: String(raw.instance_type || ''),
    data_source_ids: keys,
    instance_id: first?.instance_id || instanceID,
    domain: first?.domain || domain,
    db_names: dbNames,
    db_name: dbNames[0] || '',
    assigned_to: String(raw.assigned_to || ''),
    description: String(raw.description || ''),
    scheduled_at: String(raw.scheduled_at || ''),
    sql_content: String(raw.sql_content || raw.sql || ''),
  }
}

function readJson(key: string): Record<string, any> | null {
  try {
    const raw = sessionStorage.getItem(key)
    if (!raw) return null
    const d = JSON.parse(raw)
    return d && typeof d === 'object' ? d : null
  } catch {
    sessionStorage.removeItem(key)
    return null
  }
}

function MatchDropdown({
  menu,
  keyword,
  placeholder,
  inputRef,
  onKeyword,
  checked,
  indeterminate,
  disabled,
  onToggleAll,
  onInvert,
}: {
  menu: React.ReactNode
  keyword: string
  placeholder: string
  inputRef: React.RefObject<InputRef>
  onKeyword: (value: string) => void
  checked: boolean
  indeterminate: boolean
  disabled: boolean
  onToggleAll: (checked: boolean) => void
  onInvert: () => void
}) {
  return (
    <div className="ds-select-dropdown-panel">
      <div
        className="ds-select-dropdown-filter"
        onMouseDown={(e) => {
          e.preventDefault()
          e.stopPropagation()
          queueMicrotask(() => inputRef.current?.focus({ preventScroll: true }))
        }}
      >
        <Input
          ref={inputRef}
          allowClear
          value={keyword}
          placeholder={placeholder}
          onChange={(e) => onKeyword(e.target.value)}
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
          checked={checked}
          indeterminate={indeterminate}
          disabled={disabled}
          onChange={(e) => onToggleAll(e.target.checked)}
        >
          全选
        </Checkbox>
        <Button type="link" size="small" className="ds-select-invert-btn" disabled={disabled} onClick={onInvert}>
          反选
        </Button>
      </div>
      {menu}
    </div>
  )
}

export default function DmlOrder() {
  const navigate = useNavigate()
  const location = useLocation()
  const dispatch = useAppDispatch()
  const menus = useAppSelector((s) => s.auth.menus)
  const ticketFreeze = useTicketSubmitFreeze()
  const [searchParams] = useSearchParams()
  const [form, setForm] = useState<FormState>(emptyForm())
  const formRef = useRef(form)
  formRef.current = form
  const [antdForm] = Form.useForm()

  const [accessDomains, setAccessDomains] = useState<AccessDomainRow[]>([])
  const [envGroups, setEnvGroups] = useState<TicketEnvGroup[]>([])
  const envGroupsRef = useRef<TicketEnvGroup[]>([])
  const [dbTypes, setDbTypes] = useState<DbType[]>(DEFAULT_DB_TYPES)
  const [dbRecords, setDbRecords] = useState<any[]>([])
  const dbRecordsRef = useRef<any[]>([])
  const [approvers, setApprovers] = useState<string[]>([])
  const [flowStages, setFlowStages] = useState<FlowStage[]>([])
  const [flowName, setFlowName] = useState('')
  const [stageAssignees, setStageAssignees] = useState<string[]>([])
  const [flowMismatch, setFlowMismatch] = useState('')
  const [checkRows, setCheckRows] = useState<CheckRow[]>([])
  const [statementCount, setStatementCount] = useState(0)
  const [lastCheckFp, setLastCheckFp] = useState<string | null>(null)

  const [dsLoading, setDsLoading] = useState(false)
  const [dbLoading, setDbLoading] = useState(false)
  const [dsSearch, setDsSearch] = useState('')
  const [dsDropdownOpen, setDsDropdownOpen] = useState(false)
  const [dbSearch, setDbSearch] = useState('')
  const [dbDropdownOpen, setDbDropdownOpen] = useState(false)
  const dsFilterInputRef = useRef<InputRef>(null)
  const dbFilterInputRef = useRef<InputRef>(null)
  const [reviewerLoading, setReviewerLoading] = useState(false)
  const [checkLoading, setCheckLoading] = useState(false)
  const [submitting, setSubmitting] = useState(false)

  function patchForm(patch: Partial<FormState>) {
    setForm((f) => ({ ...f, ...patch }))
  }

  const dataSourceOptions = useMemo((): DomainSource[] => {
    return sourcesFromAccessDomains(
      filterAccessDomainsByGroup(accessDomains, {
        groupCode: form.env,
        groups: envGroups,
        dbType: form.instance_type,
      }),
    )
  }, [accessDomains, form.env, form.instance_type, envGroups])

  const selectedSources = useMemo(
    () =>
      (form.data_source_ids || [])
        .map((key) => parseSourceKey(key))
        .filter((item): item is { instance_id: string; domain: string } => Boolean(item)),
    [form.data_source_ids],
  )
  const multiSource = selectedSources.length > 1

  const filteredDbRecords = useMemo(() => {
    if (multiSource || !form.domain) return dbRecords
    const scoped = filterDbsByDomain(dbRecords, form.domain)
    // 同实例多域名：库只绑定了其它域名时，避免下拉被滤空（接口已按 instance 返回）
    if (scoped.length === 0 && dbRecords.length > 0) return dbRecords
    return scoped
  }, [dbRecords, form.domain, multiSource])

  const dbNameOptions = useMemo(() => {
    if (multiSource) return commonDatabaseOptions(dbRecords, selectedSources)
    const seen = new Set<string>()
    const out: { value: string; label: string }[] = []
    for (const d of filteredDbRecords) {
      const name = d.db_name || ''
      if (!name || seen.has(name)) continue
      seen.add(name)
      out.push({ value: name, label: dbLabel({ ...d, domains: [form.domain].filter(Boolean) }) })
    }
    return out
  }, [dbRecords, filteredDbRecords, form.domain, multiSource, selectedSources])

  const matchedDataSources = useMemo(() => {
    if (!dsSearch.trim()) return dataSourceOptions
    return dataSourceOptions.filter((source) => domainMatchesKeyword(source, dsSearch))
  }, [dataSourceOptions, dsSearch])

  const matchedDbOptions = useMemo(() => {
    if (!dbSearch.trim()) return dbNameOptions
    // 只匹配库名。标签里的域名不参与过滤。
    return dbNameOptions.filter((item) => keywordIncludes(item.value, dbSearch))
  }, [dbNameOptions, dbSearch])

  const dsMatchState = useMemo(
    () =>
      matchedCheckState(
        form.data_source_ids,
        matchedDataSources.map((source) => source.key),
      ),
    [form.data_source_ids, matchedDataSources],
  )
  const dbMatchState = useMemo(
    () =>
      matchedCheckState(
        form.db_names,
        matchedDbOptions.map((item) => item.value),
      ),
    [form.db_names, matchedDbOptions],
  )
  const selectedDsKeys = useMemo(() => new Set(form.data_source_ids || []), [form.data_source_ids])
  const selectedDbNames = useMemo(() => new Set(form.db_names || []), [form.db_names])

  /** 仅环境 / 类型 / 数据源 / 库 / SQL 参与指纹，改审核人/描述/定时不失效 */
  const checkFp = useMemo(
    () =>
      JSON.stringify({
        env: form.env,
        instance_type: form.instance_type,
        data_source_ids: form.data_source_ids,
        db_names: form.db_names,
        sql: String(form.sql_content || '').trim(),
      }),
    [form],
  )

  const checkHasError = checkRows.some((r) => String(r.error_level || '').toUpperCase() === 'ERROR')
  const fingerprintMatches = lastCheckFp != null && lastCheckFp === checkFp
  const flowBlocked =
    Boolean(flowMismatch) || (flowStages.length > 0 && !flowAssigneesReady(flowStages, stageAssignees))
  const submitAllowed = fingerprintMatches && !checkHasError && !flowBlocked

  const submitDisabledReason = useMemo(() => {
    if (flowMismatch) return flowMismatch
    if (flowStages.length > 0 && !flowAssigneesReady(flowStages, stageAssignees)) return '请为每一级选择审核人'
    if (lastCheckFp == null) return '请先点击「SQL检测」'
    if (!fingerprintMatches) return 'SQL 或表单与上次检测不一致，请重新检测后再提交'
    if (checkHasError) return 'SQL 检测存在错误，请修复后再提交'
    return ''
  }, [lastCheckFp, fingerprintMatches, checkHasError, flowMismatch, flowStages, stageAssignees])

  const dsPlaceholder = !form.env
    ? '请先选择环境'
    : !form.instance_type
      ? '请先选择实例类型'
      : '请选择数据源'

  const dbPlaceholder = !form.data_source_ids.length
    ? '请先选择数据源'
    : dbLoading
      ? '加载逻辑库…'
      : multiSource && !dbNameOptions.length
        ? '所选数据源没有已登记的库'
        : '请选择，可多选'

  const reviewerPlaceholder = !form.db_names.length || !form.data_source_ids.length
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
    patchForm({
      ...patch,
      instance_id: '',
      domain: '',
      data_source_ids: [],
      db_name: '',
      db_names: [],
      assigned_to: '',
    })
    setDbRecords([])
    setApprovers([])
    resetCheck()
  }

  function sourcesFromKeys(keys: string[]) {
    return keys
      .map((key) => parseSourceKey(key))
      .filter((item): item is { instance_id: string; domain: string } => Boolean(item))
  }

  async function onDataSourcesChange(keys: string[]) {
    const parsed = sourcesFromKeys(keys)
    const first = parsed[0]
    if (!parsed.length) {
      patchForm({ instance_id: '', domain: '', data_source_ids: [], db_name: '', db_names: [], assigned_to: '' })
      dbRecordsRef.current = []
      setDbRecords([])
      setApprovers([])
      resetCheck()
      return
    }
    patchForm({
      data_source_ids: keys,
      instance_id: first.instance_id,
      domain: first.domain,
      assigned_to: '',
    })
    resetCheck()
    const records = await loadDatabases(parsed.map((item) => item.instance_id))
    const allowed =
      parsed.length > 1
        ? commonDatabaseNames(records, parsed)
        : records.map((row) => String(row.db_name || '').trim()).filter(Boolean)
    const dbNames = collapseDbNames(parsed.length, formRef.current.db_names, allowed)
    patchForm({
      db_names: dbNames,
      db_name: dbNames[0] || '',
      assigned_to: '',
    })
    await loadApprovers(keys, dbNames, records)
  }

  function keepCommonDatabase(records: any[], sources: { instance_id: string; domain: string }[]) {
    if (sources.length <= 1) return formRef.current.db_names
    const current = sourcesFromKeys(formRef.current.data_source_ids)
    const sourceKeyOf = (item: { instance_id: string; domain: string }) => `${item.instance_id}\n${item.domain}`
    const currentKeys = new Set(current.map(sourceKeyOf))
    const stillSelected =
      current.length === sources.length && sources.every((item) => currentKeys.has(sourceKeyOf(item)))
    if (!stillSelected) return formRef.current.db_names
    const next = collapseDbNames(sources.length, formRef.current.db_names, commonDatabaseNames(records, sources))
    const cur = formRef.current.db_names || []
    const same = next.length === cur.length && next.every((name, index) => name === cur[index])
    if (!same) {
      patchForm({ db_names: next, db_name: next[0] || '', assigned_to: '' })
      resetCheck()
    }
    return next
  }

  async function onDatabaseChange(value: string | string[]) {
    const dbNames = asStringList(value)
    patchForm({ db_names: dbNames, db_name: dbNames[0] || '', assigned_to: '' })
    resetCheck()
    await loadApprovers(formRef.current.data_source_ids, dbNames)
  }

  function selectMatchedDataSources() {
    const keys = matchedDataSources.map((source) => source.key)
    void onDataSourcesChange(selectMatchedKeys(formRef.current.data_source_ids || [], keys))
  }

  function deselectMatchedDataSources() {
    const keys = matchedDataSources.map((source) => source.key)
    void onDataSourcesChange(deselectMatchedKeys(formRef.current.data_source_ids || [], keys))
  }

  function invertMatchedDataSources() {
    const keys = matchedDataSources.map((source) => source.key)
    void onDataSourcesChange(invertMatchedKeys(formRef.current.data_source_ids || [], keys))
  }

  function toggleDataSource(key: string) {
    const cur = formRef.current.data_source_ids || []
    void onDataSourcesChange(cur.includes(key) ? cur.filter((id) => id !== key) : [...cur, key])
  }

  function selectMatchedDatabases() {
    const keys = matchedDbOptions.map((item) => item.value)
    void onDatabaseChange(selectMatchedKeys(formRef.current.db_names || [], keys))
  }

  function deselectMatchedDatabases() {
    const keys = matchedDbOptions.map((item) => item.value)
    void onDatabaseChange(deselectMatchedKeys(formRef.current.db_names || [], keys))
  }

  function invertMatchedDatabases() {
    const keys = matchedDbOptions.map((item) => item.value)
    void onDatabaseChange(invertMatchedKeys(formRef.current.db_names || [], keys))
  }

  async function loadDatabases(ids: string[]) {
    const unique = [...new Set(ids.map((id) => String(id || '').trim()).filter(Boolean))]
    if (!unique.length) {
      setDbRecords([])
      return [] as any[]
    }
    setDbLoading(true)
    try {
      const lists = await Promise.all(
        unique.map(async (id) => {
          const { data } = await api.get(`/tickets/instances/${id}/databases`)
          return (data.data || []).map((row: any) => ({ ...row, instance_id: row.instance_id || id }))
        }),
      )
      const records = lists.flat()
      dbRecordsRef.current = records
      setDbRecords(records)
      return records
    } catch (e: any) {
      dbRecordsRef.current = []
      setDbRecords([])
      message.error(e.response?.data?.message || '加载逻辑库失败')
      return [] as any[]
    } finally {
      setDbLoading(false)
    }
  }

  async function loadApprovers(keys: string[], dbNames: string[], records?: any[]) {
    const pairs = approverPairs(records ?? dbRecordsRef.current, sourcesFromKeys(keys), dbNames)
    if (!pairs.length) {
      setApprovers([])
      setFlowStages([])
      setFlowMismatch('')
      return
    }
    setReviewerLoading(true)
    try {
      const hits = await Promise.all(
        pairs.map(async (pair) => {
          const { data } = await api.get('/tickets/target-approvers', {
            params: { instance_id: pair.instance_id, db_name: pair.db_name, issue_type: 'dml' },
          })
          const names = (data.data || []).map((item: any) => item.name || item).filter(Boolean) as string[]
          const hint = String(data.message || '').trim()
          if (!names.length && hint && pairs.length === 1 && !data.template_id) message.warning(hint)
          return { names, raw: data }
        }),
      )
      const merged = mergeApproverHits(hits.map((item) => item.raw))
      setFlowMismatch(merged.mismatch)
      setFlowStages(merged.active && !merged.mismatch ? merged.stages : [])
      setFlowName(merged.templateName)
      setStageAssignees((prev) => keptStageAssignees(prev, merged.stages))
      if (merged.mismatch) message.warning(merged.mismatch)
      else if (merged.message) message.warning(merged.message)
      const lists = hits.map((item) => item.names)
      const uniq = unionApproverNames(lists)
      setApprovers(uniq)
      const cur = formRef.current
      if (cur.assigned_to && !uniq.includes(cur.assigned_to)) patchForm({ assigned_to: '' })
    } catch {
      setApprovers([])
      message.error('加载审核人失败')
    } finally {
      setReviewerLoading(false)
    }
  }

  function pickPrimary() {
    const f = formRef.current
    const sources = sourcesFromKeys(f.data_source_ids)
    const targets = dmlExecutionTargets(dbRecordsRef.current, sources, f.db_names)
    const firstTarget = targets[0]
    const first = firstTarget || sources[0]
    const dbName = firstTarget?.db_name || f.db_names[0] || ''
    const instanceID = first?.instance_id || ''
    const hit =
      dbRecordsRef.current.find((row) => row.instance_id === instanceID && row.db_name === dbName) ||
      dbRecordsRef.current.find((row) => row.db_name === dbName)
    return {
      instance_id: instanceID,
      domain: first?.domain || '',
      database_id: hit?.id || '',
      db_name: dbName,
      sources,
      db_names: f.db_names,
    }
  }

  async function check() {
    const f = formRef.current
    const sql = String(f.sql_content || '').trim()
    const sources = sourcesFromKeys(f.data_source_ids)
    const dbNames = f.db_names
    if (!sql) {
      message.error('请填写 SQL')
      return
    }
    if (!f.env || !f.instance_type || !sources.length || !dbNames.length) {
      message.warning('检测前请先选择环境、实例类型、数据源（域名）与数据库')
      return
    }
    if (sources.length > 1) {
      const problem = dmlSelectionProblem(dbRecordsRef.current, sources, dbNames)
      if (problem) {
        message.warning(problem)
        return
      }
    }
    const fp = checkFp
    setCheckLoading(true)
    try {
      const body: Record<string, unknown> = {
        sql_content: sql,
        type: 'dml',
        db_type: f.instance_type,
        instance_id: sources[0].instance_id,
        db_name: dbNames[0],
        domain: sources[0].domain,
      }
      if (sources.length > 1 || dbNames.length > 1) {
        body.data_sources = sources
        body.db_names = dbNames
      }
      const { data } = await api.post('/tickets/check-sql', body)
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
      if (data.ok) message.success(n > 0 ? `检测通过，将按 ${n} 条语句执行` : '检测通过')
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

  const { restoreDraft, saveNow: saveDraft, clearOnSubmitSuccess, schedulePersist } = useWorkOrderDraft({
    type: 'dml',
    label: 'DML工单',
    path: '/ops/dml',
    getValues: () => ({ ...formRef.current }),
    applyValues: (d) => {
      const next = normalizeDmlForm(d)
      formRef.current = next
      setForm(next)
      antdForm.setFieldsValue({
        ...next,
        data_source_ids: next.data_source_ids,
        db_names: next.db_names,
      })
      if (next.data_source_ids.length) {
        const sources = sourcesFromKeys(next.data_source_ids)
        void loadDatabases(sources.map((item) => item.instance_id)).then((records) => {
          keepCommonDatabase(records, sources)
        })
      }
    },
    enabled: true,
  })

  useEffect(() => {
    schedulePersist()
  }, [form, schedulePersist])

  async function submit() {
    if (ticketFreeze.enabled) {
      message.warning(ticketFreeze.message)
      return
    }
    try {
      await antdForm.validateFields()
    } catch {
      message.warning('请完善表单必填项后再提交')
      return
    }
    const f = formRef.current
    const sql = String(f.sql_content || '').trim()
    if (!sql) {
      message.error('请填写 SQL')
      return
    }
    if (!submitAllowed) {
      message.warning(submitDisabledReason)
      return
    }
    const rec = pickPrimary()
    if (!rec.instance_id) {
      message.warning('未解析到有效数据源，请重新选择数据源后再提交')
      return
    }
    setSubmitting(true)
    try {
      const { data } = await api.post('/tickets', {
        type: 'dml',
        db_type: f.instance_type,
        instance_id: rec.instance_id,
        domain: rec.domain,
        database_id: rec.database_id,
        db_name: rec.db_name,
        sql_content: sql,
        description: f.description,
        assigned_to: flowStages.length ? stageAssignees[0] || '' : f.assigned_to,
        approval_assignees: flowStages.length ? stageAssignees : undefined,
        scheduled_at: f.scheduled_at || '',
        need_rollback: JSON.stringify({
          env: f.env,
          instance_type: f.instance_type,
          domain: rec.domain,
          data_sources: rec.sources,
          db_names: rec.db_names,
        }),
      })
      message.success(data.data?.ticket_no ? `提交成功，工单号 ${data.data.ticket_no}` : '提交成功')
      clearOnSubmitSuccess()
      goTicketListAndClose(dispatch, navigate, location, menus)
    } catch {
      // 请求拦截器已经提示过这一次响应
    } finally {
      setSubmitting(false)
    }
  }

  function applyIncoming(): boolean {
    const q = searchParams
    const fromQuery: Record<string, string> = {
      env: String(q.get('env') || '').trim(),
      instance_type: String(q.get('instance_type') || q.get('db_type') || '').trim(),
      instance_id: String(q.get('instance_id') || '').trim(),
      db_name: String(q.get('db_name') || q.get('database') || '').trim(),
      description: String(q.get('description') || '').trim(),
      sql_content: String(q.get('sql') || q.get('sql_content') || '').trim(),
    }
    const hasQuery = Object.values(fromQuery).some(Boolean)
    const prefill = readJson(PREFILL_KEY)
    const src = hasQuery ? fromQuery : prefill
    if (!src) return false
    const next = normalizeDmlForm(src)
    formRef.current = next
    setForm(next)
    antdForm.setFieldsValue({
      ...next,
      data_source_ids: next.data_source_ids,
      db_names: next.db_names,
    })
    if (prefill) sessionStorage.removeItem(PREFILL_KEY)
    return true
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
      const incoming = applyIncoming()
      if (!incoming) restoreDraft()
      const domains = (await loadMeta()) || []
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
      const kept = (cur.data_source_ids || []).filter((key) => validKeys.has(key))
      if (kept.length !== (cur.data_source_ids || []).length) {
        const first = parseSourceKey(kept[0] || '')
        patchForm({
          data_source_ids: kept,
          instance_id: first?.instance_id || '',
          domain: first?.domain || '',
          db_name: kept.length ? cur.db_name : '',
          db_names: kept.length ? cur.db_names : [],
          assigned_to: kept.length ? cur.assigned_to : '',
        })
      }
      const sources = sourcesFromKeys(formRef.current.data_source_ids)
      const records = await loadDatabases(sources.map((item) => item.instance_id))
      const dbNames = keepCommonDatabase(records, sources)
      await loadApprovers(formRef.current.data_source_ids, dbNames, records)
    })()
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [])

  useEffect(() => {
      antdForm.setFieldsValue({
      ...form,
      data_source_ids: form.data_source_ids,
      db_names: form.db_names,
    })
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

  return (
    <div className="order-page dml-order">
      {ticketFreeze.enabled ? (
        <Alert type="warning" showIcon style={{ marginBottom: 12 }} message={ticketFreeze.message} />
      ) : null}
      <div className="order-split">
        <aside className="order-aside">
          <Form form={antdForm} layout="vertical" initialValues={form} onSubmitCapture={(e) => e.preventDefault()}>
            <div className="ticket-form-scroll">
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

            <Form.Item label="数据源" name="data_source_ids" rules={[{ required: true, message: '请选择数据源（域名）' }]}>
              <Select
                mode="multiple"
                showSearch={false}
                allowClear
                className="ds-select"
                disabled={!form.env || !form.instance_type}
                loading={dsLoading}
                placeholder={dsPlaceholder}
                style={{ width: '100%' }}
                maxTagCount={dsDropdownOpen ? undefined : 2}
                onDropdownVisibleChange={(open) => {
                  setDsDropdownOpen(open)
                  if (!open) setDsSearch('')
                }}
                value={form.data_source_ids}
                onChange={(v) => void onDataSourcesChange(v || [])}
                popupClassName="ds-select-dropdown"
                menuItemSelectedIcon={null}
                dropdownRender={() => (
                  <MatchDropdown
                    menu={<SourceOptionList sources={matchedDataSources} selected={selectedDsKeys} onToggle={toggleDataSource} />}
                    keyword={dsSearch}
                    placeholder="输入关键字过滤域名"
                    inputRef={dsFilterInputRef}
                    onKeyword={setDsSearch}
                    checked={dsMatchState.checked}
                    indeterminate={dsMatchState.indeterminate}
                    disabled={!form.env || !form.instance_type || matchedDataSources.length === 0}
                    onToggleAll={(checked) => (checked ? selectMatchedDataSources() : deselectMatchedDataSources())}
                    onInvert={invertMatchedDataSources}
                  />
                )}
                options={dataSourceOptions.map((i) => ({
                  value: i.key,
                  label: sourcePrimaryLabel(i),
                }))}
              />
            </Form.Item>

            <Form.Item label="数据库" name="db_names" rules={[{ required: true, message: '请选择数据库' }]}>
              <Select
                mode="multiple"
                showSearch={false}
                allowClear
                className="ds-select"
                disabled={!form.data_source_ids.length}
                loading={dbLoading}
                placeholder={dbPlaceholder}
                style={{ width: '100%' }}
                maxTagCount={dbDropdownOpen ? undefined : 2}
                onDropdownVisibleChange={(open) => {
                  setDbDropdownOpen(open)
                  if (!open) setDbSearch('')
                }}
                value={form.db_names}
                onChange={(v) => void onDatabaseChange(v || [])}
                popupClassName="ds-select-dropdown"
                menuItemSelectedIcon={null}
                dropdownRender={(menu) => (
                  <MatchDropdown
                    menu={menu}
                    keyword={dbSearch}
                    placeholder="输入关键字过滤库名"
                    inputRef={dbFilterInputRef}
                    onKeyword={setDbSearch}
                    checked={dbMatchState.checked}
                    indeterminate={dbMatchState.indeterminate}
                    disabled={!form.data_source_ids.length || matchedDbOptions.length === 0}
                    onToggleAll={(checked) => (checked ? selectMatchedDatabases() : deselectMatchedDatabases())}
                    onInvert={invertMatchedDatabases}
                  />
                )}
                options={matchedDbOptions.map((d) => ({
                  value: d.value,
                  label: d.label,
                  search: d.value,
                }))}
                optionRender={(opt) => (
                  <div className="ds-opt">
                    <Checkbox className="ds-opt-check" checked={selectedDbNames.has(String(opt.value ?? ''))} />
                    <span className="ds-opt-main">{opt.label}</span>
                  </div>
                )}
              />
            </Form.Item>

            {flowStages.length ? (
              <Form.Item label="审批流程">
                <ApprovalFlowFields
                  stages={flowStages}
                  templateName={flowName}
                  assignees={stageAssignees}
                  loading={reviewerLoading}
                  disabled={!form.db_names.length || !form.data_source_ids.length}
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
                disabled={!form.db_names.length || !form.data_source_ids.length}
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
                placeholder="如：业务数据修复"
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
            </div>

            <div className="ticket-form-actions">
            <p className="hint">提交后超过 8 小时未审核完成，系统将自动取消。</p>
            {statementCount > 0 ? (
              <p className="hint">将按 {statementCount} 条语句执行（按分号拆分）</p>
            ) : null}
            <Form.Item>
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
                    style={{ width: '100%' }}
                    loading={submitting}
                    disabled={ticketFreeze.enabled || !submitAllowed}
                    onClick={submit}
                  >
                    提交
                  </Button>
                </span>
              </Tooltip>
            </Form.Item>
            <Form.Item className="draft-item">
              <Button style={{ width: '100%' }} onClick={() => saveDraft()}>
                保存草稿
              </Button>
            </Form.Item>
            </div>
          </Form>
        </aside>

        <main className="order-main">
          <div className="sql-title">填写 SQL</div>
          <SqlEditor
            className="sql-editor"
            minRows={16}
            placeholder="UPDATE t SET c=1 WHERE id=1;"
            value={form.sql_content}
            onChange={(v) => patchForm({ sql_content: v })}
          />
          <div className="sql-actions">
            <Button type="primary" loading={checkLoading} disabled={checkLoading} onClick={check}>
              SQL检测
            </Button>
            <Button onClick={beautify}>SQL美化</Button>
          </div>
          <p className="hint">编辑框内可检测、美化 SQL</p>
          {statementCount > 0 ? (
            <Alert
              type="info"
              showIcon
              style={{ marginBottom: 12 }}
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
        </main>
      </div>
    </div>
  )
}
