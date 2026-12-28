import React, { useEffect, useState } from 'react'
import { Checkbox, Button, Input, Modal, Select, Space, message } from 'antd'
import api, { getAuthEpoch } from '../../api/request'
import { intentChoices, notifyIntentChange, type IntentPolicy, type IntentPreview } from './ddlIntent'
import HistoryLink from './HistoryLink'
import { ProductionDB, Release } from './ddlRelease'
import { correctionLimit, CorrectionLimitNotice, CorrectionProps, CorrectionRow, ForceCorrection } from './DdlForceStatus'

const names = {
  intent: '设置发布意图',
  version: '关联发布版本',
  map: '设置生产库映射',
  reverse_link: '关联测试工单',
  link: '关联生产工单',
  unlink: '解除关联',
}
type Kind = keyof typeof names

type ReleaseEdit = {
  kind: Kind
  test: string
  prod: string
  targets: string[]
  value?: string
  reason: string
}

export async function saveReleaseEdit(
  edit: ReleaseEdit,
  choices: ReturnType<typeof intentChoices>,
  epoch: number,
  onSaved: () => Promise<void>,
) {
  if (epoch !== getAuthEpoch() || !edit.reason.trim()) return
  const { kind, test, reason, value } = edit
  if (kind === 'intent' && (value === undefined || !choices.values.includes(value))) return
  const proof = kind === 'intent' && choices.proof
  await api.post('/tickets/ddl-release-events', proof ? { kind, test, value, reason, ...proof } : edit, { silent: true })
  if (epoch !== getAuthEpoch()) return
  if (proof) notifyIntentChange()
  await onSaved()
}

export default function ReleaseActions({
  row,
  manage,
  targets,
  handling,
  reload,
}: {
  row: Release
  manage: boolean
  targets: ProductionDB[]
  handling?: React.ReactNode
  reload: () => Promise<void>
}) {
  const [kind, choose] = useState<Kind>()
  const [value, setValue] = useState<string | undefined>('')
  const [prod, setProd] = useState('')
  const [test, setTest] = useState(row.test_ticket_id)
  const [ids, setIds] = useState<string[]>([])
  const [reason, setReason] = useState('')
  const [saving, setSaving] = useState(false)
  const [preview, setPreview] = useState<IntentPreview>()
  const epoch = getAuthEpoch()
  const needsCheck = (id: string) => row.test_tickets.find(t => t.ticket_id === id)?.check_intent
  const checkedTest = kind === 'intent' && needsCheck(test) ? test : ''
  const choices = intentChoices(row, checkedTest, epoch, preview)
  useEffect(() => {
    if (!checkedTest) return
    const ctrl = new AbortController()
    const accept = (policy: IntentPolicy) => {
      if (ctrl.signal.aborted || epoch !== getAuthEpoch()) return
      const request = policy.basis
        ? Array.from(crypto.getRandomValues(new Uint8Array(16)), v => v.toString(16).padStart(2, '0')).join('')
        : ''
      setPreview({ row, test: checkedTest, epoch, policy, request })
    }
    api.get<IntentPolicy>('/tickets/' + encodeURIComponent(checkedTest) + '/ddl-history-link', {
      params: { kind: 'intent' }, signal: ctrl.signal, silent: true,
    }).then(({ data }) => accept(data || {}))
      .catch(e => accept({ notice: e.response?.data?.message || '核实失败，请重新打开弹窗。' }))
    return () => ctrl.abort()
  }, [row, checkedTest, epoch])
  function open(k: Kind, candidate = '') {
    setPreview(undefined)
    const initialIntent = needsCheck(row.test_ticket_id) ? undefined : row.intent || ''
    setValue(k === 'intent' ? initialIntent : row.release_version || '')
    setProd(candidate)
    setReason('')
    setIds(row.mapping || [])
    setTest(row.test_ticket_id)
    choose(k)
  }
  const disabled = !reason.trim() || !kind || (['link', 'unlink', 'reverse_link'].includes(kind) && !prod.trim()) ||
    (kind === 'intent' && (value === undefined || !choices.values.includes(value)))
  async function save() {
    if (!kind || disabled || saving) return
    setSaving(true)
    try {
      await saveReleaseEdit({ kind, test, prod, targets: ids, reason, value }, choices, epoch, () => {
        setPreview(undefined)
        choose(undefined)
        message.success('已保存，正在重新核对变更')
        return reload()
      })
    } catch (e: any) {
      if (epoch !== getAuthEpoch()) return
      const notice = e.response?.data?.message || '保存失败'
      if (checkedTest && [400, 403, 409].includes(e.response?.status)) {
        setPreview({ row, test, epoch, policy: { notice }, request: '' })
      }
      message.error(notice)
    } finally {
      setSaving(false)
    }
  }
  return (
    <>
      {row.history_switch && <div>请先切换到工单所属租户「{row.tenant}」再关联或解除。</div>}
      {(row.history_link || !!row.history_undo?.length) && <HistoryLink row={row} reload={reload} />}
      {manage && (
        <Space wrap>
          {row.prod_tickets
            ?.filter((t) => t.ambiguous)
            .map((t) => (
              <Button key={t.ticket_id} onClick={() => open('link', t.ticket_no)}>
                确认关联 {t.ticket_no}
              </Button>
            ))}
          {(Object.keys(names) as Kind[])
            .filter((k) => !(k === 'link' && row.history_link) && !(k === 'unlink' && row.history_undo?.length && row.history_undo.length === row.prod_tickets?.length))
            .filter(k=>(!row.change && !row.statement_total) || !['link','unlink','reverse_link'].includes(k))
            .filter((k) => (row.kind === 'prod' ? k === 'reverse_link' : k !== 'reverse_link'))
            .map((k) => (
              <Button key={k} onClick={() => open(k)}>
                {names[k]}
              </Button>
            ))}
          {handling}
        </Space>
      )}
      {!manage && handling}
      {kind && (
        <Modal
          title={names[kind]}
          open
          onCancel={() => {
            if (saving) return
            setPreview(undefined)
            choose(undefined)
          }}
          onOk={save}
          confirmLoading={saving}
          okButtonProps={{ disabled }}
        >
          <Space direction="vertical" style={{ width: '100%' }}>
            {kind === 'reverse_link' ? (
              <div>生产工单 {row.prod_tickets?.[0]?.ticket_no} · 请选择同租户已执行的测试单</div>
            ) : (
              <Select
                value={test}
                style={{ width: '100%' }}
                disabled={saving}
                onChange={id => {
                  setPreview(undefined)
                  if (kind === 'intent' && (checkedTest || needsCheck(id))) setValue(undefined)
                  setTest(id)
                }}
                options={row.test_tickets.map((t) => ({ value: t.ticket_id, label: t.ticket_no }))}
              />
            )}
            {kind === 'intent' ? (
              <Select
                style={{ width: '100%' }}
                disabled={saving || !choices.values.length}
                placeholder="选择发布意图"
                value={value}
                onChange={setValue}
                options={choices.values.map((v) => ({
                  value: v,
                  label: v || '恢复正常',
                }))}
              />
            ) : kind === 'version' ? (
              <Input
                placeholder="应用发布版本，清空解除"
                maxLength={30}
                value={value}
                onChange={(e) => setValue(e.target.value)}
              />
            ) : kind === 'map' ? (
              <>
                <div>适用于当前租户该测试实例的 {row.test_db} 库下所有变更。清空后恢复自动匹配。</div>
                <Select
                  mode="multiple"
                  style={{ width: '100%' }}
                  placeholder="选择生产实例和库"
                  optionFilterProp="label"
                  value={ids}
                  onChange={setIds}
                  options={targets
                    .filter((t) => t.engine === row.engine)
                    .map((t) => ({ value: t.id, label: [t.env, t.name, t.db].filter(Boolean).join(' / ') }))}
                />
              </>
            ) : (
              <Input
                placeholder={kind === 'reverse_link' ? '测试 DDL 工单号' : '生产 DDL 工单号'}
                value={prod}
                onChange={(e) => setProd(e.target.value)}
              />
            )}
            <Input.TextArea
              placeholder="操作原因（必填）"
              maxLength={250}
              value={reason}
              onChange={(e) => setReason(e.target.value)}
            />
            {kind === 'link' && (
              <div>
                请核对测试工单 {row.test_tickets.map((t) => t.ticket_no).join('、')}{' '}
                和生产工单。明确关联后将重新判定状态。
              </div>
            )}
            <div role="status">{choices.notice}</div>
          </Space>
        </Modal>
      )}
      {!!row.events?.length && (
        <details>
          <summary>操作记录（{row.events.length}）</summary>
          {row.events.map((e, i) => (
            <p key={i}>
              {e.at} · {e.actor} ·{' '}
              {names[e.kind] ||
                {
                  status_override: e.force_status ? '强制修正状态' : '修正状态',
                  status_reset: e.force_status ? '强制修正后恢复自动判定' : '恢复自动判定',
                  scope_snapshot: '发布范围快照',
                  create: '创建生产工单',
                  publish_statements: row.referenced ? '已引用跨租户测试单' : '关联测试语句',
                  services: '提交时关联服务',
                  service_edit: '维护关联服务',
                  transfer_review: '划转处理',
                  wrong_database: '错库处理',
                }[e.kind] ||
                e.kind}{' '}
              {Object.values(e.services || {}).join('、')}{' '}
              {e.targets?.map((id) => targets.find((t) => t.id === id)?.db || id).join('、')}{' '}
              {e.previous && e.previous + ' → '}
              {e.value} {e.reason}
              {e.force_status && <span>
                {e.force_status.batch && ' · 本页核查'} · 测试版本 {e.force_status.version} · 系统判定 {e.force_status.auto}
                {' · 当时覆盖 '}{e.done || 0}/{e.force_status.total}
                {e.force_status.evidence && ' · 依据 ' + e.force_status.evidence}
                {e.force_status.completed && ' · 已完成范围 ' + e.force_status.completed}
              </span>}
              {e.history_versions && <span> · 测试版本 {e.history_versions[0]} · 生产版本 {e.history_versions[1]}</span>}
              {e.tickets?.length ? (
                <span>
                  {' '}
                  · 工单 {e.tickets.join('、')} · 范围 {e.scope?.join('、') || '未识别'}
                </span>
              ) : null}
            </p>
          ))}
        </details>
      )}
    </>
  )
}

export function StatusCorrection(props: CorrectionProps) {
  const forced = props.rows.filter(row => row.force_status_protected)
  const ordinary = props.rows.filter(row => !row.force_status_protected)
  const [force, setForce] = useState(forced.length > 0)
  const mode = !!forced.length && !!ordinary.length && (
    <Select aria-label="本页核查类型" style={{ width: '100%' }} value={force ? 'force' : 'ordinary'}
      onChange={v => setForce(v === 'force')} options={[
        { value: 'force', label: '强制修正 · ' + forced.length + ' 条（单独提交）' },
        { value: 'ordinary', label: '普通修正 · ' + ordinary.length + ' 条（单独提交）' },
      ]} />
  )
  return force
    ? <ForceCorrection {...props} rows={forced} mode={mode} />
    : <OrdinaryCorrection {...props} rows={ordinary} mode={mode} />
}

function OrdinaryCorrection({ rows, initial, close, reload, mode, batch = false }: CorrectionProps) {
  const [selected, setSelected] = useState<string[]>(batch ? [] : [rows[0].test_ticket_id])
  const [page, setPage] = useState(0)
  const [value, setValue] = useState(initial)
  const [reason, setReason] = useState('')
  const [note, setNote] = useState('')
  const [saving, setSaving] = useState(false)
  const reset = value === '恢复自动判定'
  const valid = selected.length > 0 && selected.length <= correctionLimit && !!value && !!(reason || note.trim())
  async function save() {
    if (!valid || saving) return
    setSaving(true)
    let saved = 0
    try {
      for (const row of rows) {
        if (!selected.includes(row.test_ticket_id)) continue
        await api.post(
          '/tickets/ddl-release-events',
          {
            test: row.test_ticket_id,
            kind: reset ? 'status_reset' : 'status_override',
            basis: row.basis,
            value,
            reason: [reason, note.trim()].filter(Boolean).join(' · '),
          },
          { silent: true },
        )
        saved++
      }
      close()
      message.success('已保存 ' + saved + ' 条状态修正记录')
      await reload()
    } catch (e: any) {
      message.error('已保存 ' + saved + ' 条，剩余未处理。' + (e.response?.data?.message || '保存失败'))
      if (saved || e.response?.status === 409) {
        close()
        await reload()
      }
    } finally {
      setSaving(false)
    }
  }
  return (
    <Modal
      open
      title={batch ? '逐项核查并修正 · 已选 ' + selected.length + ' / ' + rows.length : '修正上线状态'}
      width={batch ? 780 : 520}
      onCancel={() => {
        if (!saving) close()
      }}
      confirmLoading={saving}
      onOk={save}
      okText={reset ? value : '确认修正'}
      okButtonProps={{ disabled: !valid || saving }}
    >
      <Space direction="vertical" style={{ width: '100%' }}>
        {!saving && mode}
        {batch && <CorrectionLimitNotice count={selected.length} />}
        {rows.slice(page * 5, page * 5 + 5).map((row) => (
          <div key={row.test_ticket_id} style={{ borderBottom: '1px solid #ddd', paddingBottom: 8 }}>
            {batch && (
              <Checkbox
                disabled={saving || (selected.length >= correctionLimit && !selected.includes(row.test_ticket_id))}
                checked={selected.includes(row.test_ticket_id)}
                onChange={(e) =>
                  setSelected((prev) =>
                    e.target.checked ? [...prev, row.test_ticket_id] : prev.filter((id) => id !== row.test_ticket_id),
                  )
                }
              >
                已核对
              </Checkbox>
            )}
            <CorrectionRow row={row} />
          </div>
        ))}
        {rows.length > 5 && (
          <Space>
            <Button disabled={page === 0} onClick={() => setPage(page - 1)}>
              上一页
            </Button>
            {page + 1}/{Math.ceil(rows.length / 5)}
            <Button disabled={(page + 1) * 5 >= rows.length} onClick={() => setPage(page + 1)}>
              下一页
            </Button>
          </Space>
        )}
        <div>仅更新看板状态，保留原始执行记录和自动判定。工单或目标变化后需重新核实。</div>
        <Select
          aria-label="修正状态"
          style={{ width: '100%' }}
          placeholder="请选择修正状态"
          options={['已上线', '部分执行', '未上线', '待核实', '恢复自动判定'].map((value) => ({ value }))}
          value={value || undefined}
          onChange={setValue}
        />
        <Select
          aria-label="常用原因"
          style={{ width: '100%' }}
          allowClear
          placeholder="选择常用原因或在下方填写"
          options={[
            '生产工单已成功执行',
            '历史工单缺少执行明细',
            '生产库未登记',
            '数据库映射异常',
            '分库匹配异常',
            '生产工单关联错误',
            '线下已完成变更',
            '恢复系统判断',
          ].map((value) => ({ value }))}
          value={reason || undefined}
          onChange={(v) => setReason(v || '')}
        />
        <Input.TextArea
          maxLength={220}
          placeholder="自定义原因或补充说明"
          value={note}
          onChange={(e) => setNote(e.target.value)}
        />
        <div>
          请核对全部生产目标。修正仅影响版本看板，保留原始执行记录与覆盖统计，不执行
          SQL。人工修正期间暂停从本条变更补单。
        </div>
      </Space>
    </Modal>
  )
}
