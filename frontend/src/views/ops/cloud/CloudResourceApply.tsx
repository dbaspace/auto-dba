import React, { useEffect, useState } from 'react'
import { Alert, Button, Card, Descriptions, Form, Input, InputNumber, Radio, Result, Select, Space, Steps, Switch, message } from 'antd'
import { useLocation, useNavigate, useSearchParams } from 'react-router-dom'
import api from '../../../api/request'
import { Perm, usePermission } from '../../../hooks/usePermission'
import { useAppDispatch, useAppSelector } from '../../../store'
import { closeTab, openTab, tabKey } from '../../../store/tabsSlice'
import ApprovalFlowFields from '../../tickets/ApprovalFlowFields'
import type { FlowStage } from '../../../utils/approvalFlow'
import {
  CLOUD_APPLY_ENGINES,
  applyCreateError,
  applyStepError,
  applySteps,
  cloudApplyEngine,
  createBody,
  createDefaults,
  emptyCatalog,
  memoryText,
  storageLimitMessage,
} from './cloudCreate'

const titles: Record<string, string> = {
  postgres: '云 PostgreSQL 资源申请',
  mysql: '云 MySQL 资源申请',
  redis: '云 Redis 资源申请',
  kafka: '云 Kafka 资源申请',
  host: '云主机资源申请',
}

const chargeLabel: Record<string, string> = { PREPAID: '包年包月', POSTPAID_BY_HOUR: '按量计费' }

export default function CloudResourceApply({ engine: engineProp = '' }: { engine?: string }) {
  const navigate = useNavigate()
  const location = useLocation()
  const [params, setParams] = useSearchParams()
  const engine = cloudApplyEngine(params.get('engine') || engineProp)
  const dispatch = useAppDispatch()
  const menus = useAppSelector((s) => s.auth.menus)
  const { hasUrn } = usePermission()
  const [form] = Form.useForm()
  const [flowStages, setFlowStages] = useState<FlowStage[]>([])
  const [flowAssignees, setFlowAssignees] = useState<string[]>([])
  const [flowMessage, setFlowMessage] = useState('')
  const [flowLoading, setFlowLoading] = useState(false)
  const [step, setStep] = useState(0)
  const [accounts, setAccounts] = useState<any[]>([])
  const [specs, setSpecs] = useState<any[]>([])
  const [specError, setSpecError] = useState('')
  const [specPick, setSpecPick] = useState<string>()
  const [catalog, setCatalog] = useState<any>(emptyCatalog)
  const [quote, setQuote] = useState<any>(null)
  const [quoting, setQuoting] = useState(false)
  const [submitting, setSubmitting] = useState(false)
  const steps = applySteps(engine)
  const stepKey = steps[step]?.key
  const isPg = engine === 'postgres'
  const isKafka = engine === 'kafka'
  const chargeType = Form.useWatch('charge_type', form)
  const pickedAccount = Form.useWatch('account_id', form)
  const pickedVpc = Form.useWatch('vpc_id', form)
  const targetCPU = Number(Form.useWatch('cpu', form) || 0)
  const targetMem = Number(Form.useWatch('memory_mb', form) || 0)
  const accountRegions: string[] = accounts.find((a) => a.id === pickedAccount)?.regions || []

  useEffect(() => {
    form.resetFields()
    form.setFieldsValue(createDefaults(engine))
    setStep(0)
    setSpecs([])
    setSpecPick(undefined)
    setCatalog(emptyCatalog)
    setQuote(null)
    api.get('/cloud/accounts', { params: { vendor: 'tencent' } })
      .then(({ data }) => setAccounts(data.data || []))
      .catch(() => setAccounts([]))
  }, [engine])

  useEffect(() => {
    if (params.get('engine') === engine) return
    setParams({ engine }, { replace: true })
  }, [engine, params, setParams])

  useEffect(() => {
    let alive = true
    setFlowLoading(true)
    api.get('/tickets/target-approvers', { params: { issue_type: 'cloud_apply' }, silent: true })
      .then(({ data }) => {
        if (!alive) return
        const stages = (Array.isArray(data?.stages) ? data.stages : []).map((stage: FlowStage) => ({
          title: String(stage?.title || ''),
          approvers: (stage?.approvers || []).map((name) => String(name || '').trim()).filter(Boolean),
        }))
        setFlowStages(stages)
        setFlowMessage(String(data?.message || ''))
        setFlowAssignees(stages.map((stage: FlowStage) => (stage.approvers.length === 1 ? stage.approvers[0] : '')))
      })
      .catch(() => {
        if (!alive) return
        setFlowStages([])
        setFlowMessage('')
        setFlowAssignees([])
      })
      .finally(() => {
        if (alive) setFlowLoading(false)
      })
    return () => { alive = false }
  }, [])

  function specMax(cpu: number, mem: number) {
    const spec = specs.find((s) => Number(s.cpu) === Number(cpu) && Number(s.memory_mb) === Number(mem))
    return Number(spec?.max_storage_gb || 0)
  }

  async function loadPurchase(accountId?: string, region?: string, vpcId?: string) {
    if (!isPg || !accountId || !region) {
      setCatalog(emptyCatalog)
      return
    }
    try {
      const { data } = await api.get('/cloud/postgres/purchase-options', { params: { account_id: accountId, region, vpc_id: vpcId || undefined, engine } })
      setCatalog({ ...emptyCatalog, ...(data.data || {}), errors: data.data?.errors || {} })
    } catch (e: any) {
      setCatalog({ ...emptyCatalog, errors: { zones: e?.response?.data?.message || '购买选项加载失败' } })
    }
  }

  async function loadSpecs(accountId?: string, region?: string, zone?: string) {
    if (isKafka || !accountId || !String(zone || '').trim()) {
      setSpecs([])
      setSpecError('')
      return
    }
    try {
      const { data } = await api.get('/cloud/postgres/specs', { params: { account_id: accountId, region, zone, engine }, silent: true })
      setSpecs(data.data || [])
      setSpecError('')
    } catch (e: any) {
      setSpecs([])
      setSpecError(e?.response?.data?.message || '规格加载失败')
    }
  }

  function values() {
    return form.getFieldsValue(true)
  }

  function leaveToTickets() {
    const path = '/ops/tickets'
    dispatch(openTab({ path, menus }))
    dispatch(closeTab(tabKey(location.pathname, location.search)))
    navigate(path)
  }

  function next() {
    const reason = applyStepError(engine, stepKey, values(), specs)
    if (reason) {
      message.error(reason)
      return
    }
    setStep((s) => Math.min(s + 1, steps.length - 1))
  }

  async function runQuote() {
    const v = values()
    const reason = applyCreateError(engine, v, specs)
    if (reason) {
      message.error(reason)
      return
    }
    setQuoting(true)
    try {
      const { data } = await api.post('/cloud/postgres/quote', createBody(engine, v))
      setQuote(data)
    } catch (e: any) {
      message.error(e?.response?.data?.message || '询价失败')
    } finally {
      setQuoting(false)
    }
  }

  async function submit() {
    const v = values()
    const reason = applyCreateError(engine, v, specs)
    if (reason) {
      message.error(reason)
      return
    }
    if (flowStages.length) {
      if (flowMessage) {
        message.error(flowMessage)
        return
      }
      if (flowAssignees.length !== flowStages.length || flowAssignees.some((name) => !String(name || '').trim())) {
        message.error('请为每一级选择审核人')
        return
      }
    }
    setSubmitting(true)
    try {
      const body = createBody(engine, v)
      if (flowStages.length) body.approval_assignees = flowAssignees
      await api.post('/cloud/postgres/tickets', body)
      message.success('已提交工单，审批通过后才会执行')
      leaveToTickets()
    } catch (e: any) {
      message.error(e?.response?.data?.message || '提交失败')
    } finally {
      setSubmitting(false)
    }
  }

  function onAccount(id: string) {
    const acc = accounts.find((a) => a.id === id)
    const region = acc?.regions?.[0] || ''
    form.setFieldsValue({
      region,
      vpc_id: undefined,
      subnet_id: undefined,
      zone: undefined,
      standby_zone: undefined,
      spec_code: undefined,
      cpu: undefined,
      memory_mb: undefined,
      db_major_version: undefined,
    })
    setSpecPick(undefined)
    if (isPg) void loadPurchase(id, region)
    if (!isKafka) void loadSpecs(id, region, '')
  }

  function onSpec(key?: string) {
    setSpecPick(key)
    const spec = specs.find((s) => (isPg ? s.spec_code || `${s.cpu}-${s.memory_mb}` : `${s.cpu}-${s.memory_mb}`) === key)
    if (!spec) {
      form.setFieldsValue({ cpu: undefined, memory_mb: undefined, ...(isPg ? { spec_code: undefined } : {}) })
      return
    }
    form.setFieldsValue({ cpu: spec.cpu, memory_mb: spec.memory_mb, ...(isPg ? { spec_code: spec.spec_code } : {}) })
    const disk = Number(form.getFieldValue('disk_gb') || 0)
    const limit = storageLimitMessage(disk, Number(spec.max_storage_gb || 0))
    if (limit) message.error(limit)
  }

  if (!hasUrn(Perm.cloud.submit)) {
    return <Result status="403" title="没有提交云变更工单的权限" extra={<Button onClick={backToList}>返回列表</Button>} />
  }

  const show = (key: string) => ({ style: { display: stepKey === key ? undefined : 'none' } })
  const accountSelect = (
    <Form.Item name="account_id" label="云账号" rules={[{ required: true, message: '请选择已绑定的云账号' }]}>
      <Select options={accounts.map((a) => ({ value: a.id, label: a.name }))} placeholder="选择已绑定的云账号" onChange={onAccount} />
    </Form.Item>
  )
  const specOptions = specs.map((s) => ({
    value: isPg ? s.spec_code || `${s.cpu}-${s.memory_mb}` : `${s.cpu}-${s.memory_mb}`,
    label: s.label || (isPg ? `${s.cpu}核 ${memoryText(s.memory_mb)}` : `${s.cpu}核 ${s.memory_mb}MB`),
  }))
  const quoteBlock = (
    <>
      <Button loading={quoting} onClick={() => void runQuote()}>询价 / 预检</Button>
      {quote && <p style={{ marginTop: 8 }}>{quote.impact}；费用差额 {quote.data?.amount ?? '—'}；{quote.blip ? '会造成闪断' : '默认不闪断'}</p>}
    </>
  )

  function summary() {
    const v = values()
    const accountName = accounts.find((a) => a.id === v.account_id)?.name || v.account_id || '—'
    const spec = v.cpu && v.memory_mb ? `${v.cpu}核 / ${memoryText(v.memory_mb)}` : '—'
    const items: { label: string; value: React.ReactNode }[] = [
      { label: '云账号', value: accountName },
      { label: '地域', value: v.region || '—' },
      { label: isKafka ? '可用区 ID' : isPg ? '主 / 备可用区' : '可用区', value: isPg ? `${v.zone || '—'} / ${v.standby_zone || '—'}` : v.zone || '—' },
      { label: '实例名', value: v.name || (isPg ? '创建后再命名' : '—') },
    ]
    if (isPg) {
      items.push(
        { label: '计费', value: `${chargeLabel[v.charge_type] || v.charge_type || '—'}${v.charge_type === 'PREPAID' ? ` ${v.period} 个月` : ''}` },
        { label: '网络', value: `${v.vpc_id || '—'} / ${v.subnet_id || '—'}` },
        { label: '版本', value: v.db_major_version || '—' },
        { label: '复制 / 字符集', value: `${v.sync_mode === 'Async' ? '异步' : '半同步'} / ${v.charset || '—'}` },
      )
    }
    if (isKafka) items.push({ label: '网络', value: `${v.vpc_id || '—'} / ${v.subnet_id || '—'}` })
    if (!isKafka) items.push({ label: '规格', value: spec })
    items.push({ label: '磁盘', value: v.disk_gb ? `${v.disk_gb} GB` : '—' })
    if (!isKafka) items.push({ label: '管理员账号', value: v.admin_user || '—' })
    if (isPg) items.push({ label: '购买数量', value: v.instance_count || 1 })
    return (
      <Descriptions size="small" bordered column={2} style={{ marginBottom: 12 }}>
        {items.map((it) => <Descriptions.Item key={it.label} label={it.label}>{it.value}</Descriptions.Item>)}
      </Descriptions>
    )
  }

  return (
    <div style={{ padding: 16, maxWidth: 960 }}>
      <Radio.Group
        optionType="button"
        value={engine}
        options={CLOUD_APPLY_ENGINES}
        style={{ marginBottom: 16 }}
        onChange={(e) => setParams({ engine: String(e.target.value) }, { replace: true })}
      />
      {engine === 'host' ? (
        <Alert type="warning" showIcon style={{ marginBottom: 16 }} message="云主机创建尚未开放，可以填写，提交会被拒绝" />
      ) : null}
      <h2 style={{ marginTop: 0 }}>{titles[engine] || '云资源申请'}</h2>
      <Steps current={step} items={steps.map((s) => ({ title: s.title }))} style={{ marginBottom: 16 }} />
      <Card size="small">
        <Form form={form} layout="vertical">
          <Form.Item name="action" hidden><Input /></Form.Item>
          <Form.Item name="vendor" hidden><Input /></Form.Item>
          <Form.Item name="engine" hidden><Input /></Form.Item>
          {isPg ? (
            <>
              <div {...show('account')}>
                {accountSelect}
                <Form.Item name="charge_type" label="计费模式" rules={[{ required: true, message: '请选择计费模式' }]}>
                  <Radio.Group>
                    <Radio value="PREPAID">包年包月</Radio>
                    <Radio value="POSTPAID_BY_HOUR">按量计费</Radio>
                  </Radio.Group>
                </Form.Item>
                {chargeType === 'PREPAID' && (
                  <Space align="start">
                    <Form.Item name="period" label="购买时长" rules={[{ required: true, message: '请选择购买时长' }]}>
                      <Select
                        style={{ width: 160 }}
                        options={[
                          { value: 1, label: '1 个月' },
                          { value: 2, label: '2 个月' },
                          { value: 5, label: '5 个月' },
                          { value: 12, label: '1 年' },
                          { value: 24, label: '2 年' },
                          { value: 36, label: '3 年' },
                        ]}
                      />
                    </Form.Item>
                    <Form.Item label="其他月数" extra="1 到 12，或 24、36">
                      <InputNumber min={1} max={36} onChange={(n) => { if (n) form.setFieldValue('period', n) }} />
                    </Form.Item>
                  </Space>
                )}
              </div>
              <div {...show('network')}>
                <Form.Item name="region" label="地域" extra={pickedAccount && accountRegions.length === 0 ? '云账号没有配置地域' : undefined} rules={[{ required: true, message: '请选择地域' }]}>
                  <Select
                    options={accountRegions.map((r) => ({ value: r, label: r }))}
                    placeholder="选择云账号已配置的地域"
                    onChange={(region) => {
                      form.setFieldsValue({ vpc_id: undefined, subnet_id: undefined, zone: undefined, standby_zone: undefined, spec_code: undefined, cpu: undefined, memory_mb: undefined })
                      setSpecPick(undefined)
                      void loadPurchase(form.getFieldValue('account_id'), region)
                      void loadSpecs(form.getFieldValue('account_id'), region, '')
                    }}
                  />
                </Form.Item>
                <Form.Item name="vpc_id" label="私有网络" extra={catalog.errors?.vpcs || ((catalog.vpcs || []).length === 0 ? '该地域没有私有网络，请先在云上准备' : undefined)} rules={[{ required: true, message: '请选择私有网络' }]}>
                  <Select
                    options={(catalog.vpcs || []).map((v: any) => ({ value: v.id, label: v.name }))}
                    placeholder="选择私有网络"
                    onChange={(vpc) => {
                      form.setFieldValue('subnet_id', undefined)
                      void loadPurchase(form.getFieldValue('account_id'), form.getFieldValue('region'), vpc)
                    }}
                  />
                </Form.Item>
                <Form.Item name="subnet_id" label="子网" extra={catalog.errors?.subnets || (pickedVpc && (catalog.subnets || []).length === 0 ? '该私有网络没有子网，请先在云上准备' : undefined)} rules={[{ required: true, message: '请选择子网' }]}>
                  <Select
                    options={(catalog.subnets || []).map((s: any) => ({ value: s.id, label: `${s.name}${s.cidr ? ` ${s.cidr}` : ''}${s.zone ? ` ${s.zone}` : ''}${s.available_ip ? ` 可用 ${s.available_ip}` : ''}` }))}
                    placeholder="选择子网"
                  />
                </Form.Item>
                <Space align="start" style={{ display: 'flex' }}>
                  <Form.Item name="zone" label="主可用区" style={{ minWidth: 240 }} rules={[{ required: true, message: '请选择主可用区' }]}>
                    <Select
                      options={(catalog.zones || []).map((z: any) => ({ value: z.id, label: `${z.name} ${z.id}` }))}
                      placeholder={catalog.errors?.zones || '选择主可用区'}
                      onChange={(zone) => {
                        form.setFieldsValue({ spec_code: undefined, cpu: undefined, memory_mb: undefined })
                        setSpecPick(undefined)
                        void loadSpecs(form.getFieldValue('account_id'), form.getFieldValue('region'), zone)
                      }}
                    />
                  </Form.Item>
                  <Form.Item name="standby_zone" label="备可用区" style={{ minWidth: 240 }} rules={[{ required: true, message: '请选择备可用区' }]}>
                    <Select options={(catalog.zones || []).map((z: any) => ({ value: z.id, label: `${z.name} ${z.id}` }))} placeholder="选择备可用区" />
                  </Form.Item>
                </Space>
              </div>
              <div {...show('spec')}>
                <Form.Item label="数据库配置" extra="引擎 PostgreSQL，架构高可用版，硬盘类型本地 SSD">
                  <Input disabled value="PostgreSQL / 高可用版 / 本地 SSD" />
                </Form.Item>
                <Form.Item name="db_major_version" label="数据库版本" extra={catalog.errors?.versions} rules={[{ required: true, message: '请选择数据库版本' }]}>
                  <Select options={(catalog.versions || []).map((v: any) => ({ value: v.major, label: v.label || v.major }))} placeholder="选择数据库版本" />
                </Form.Item>
                <Form.Item name="spec_code" hidden><Input /></Form.Item>
                <Form.Item label="规格" extra={specError || (specMax(targetCPU, targetMem) ? `最大存储 ${specMax(targetCPU, targetMem)}GB` : '只列出云厂商返回的规格')}>
                  <Select value={specPick} placeholder={specs.length ? '选择规格' : '该可用区没有返回规格'} options={specOptions} onChange={onSpec} />
                </Form.Item>
                <Space align="start">
                  <Form.Item name="cpu" label="CPU"><InputNumber disabled /></Form.Item>
                  <Form.Item name="memory_mb" label="内存 MB"><InputNumber disabled /></Form.Item>
                </Space>
                <Form.Item name="disk_gb" label="磁盘 GB" extra="本地 SSD，按 10GB 步进，默认 100GB" rules={[{ required: true, message: '请填写磁盘' }]}>
                  <InputNumber min={10} step={10} max={specMax(targetCPU, targetMem) || undefined} />
                </Form.Item>
                <Form.Item name="name" label="实例名" extra="不填则创建后再命名"><Input /></Form.Item>
              </div>
              <div {...show('admin')}>
                <Form.Item name="sync_mode" label="数据复制方式" rules={[{ required: true, message: '请选择数据复制方式' }]}>
                  <Radio.Group>
                    <Radio value="Async">异步</Radio>
                    <Radio value="Semi-sync">半同步</Radio>
                  </Radio.Group>
                </Form.Item>
                <Form.Item name="charset" label="字符集" rules={[{ required: true, message: '请选择字符集' }]}>
                  <Radio.Group>
                    <Radio value="UTF8">UTF8</Radio>
                    <Radio value="LATIN1">LATIN1</Radio>
                  </Radio.Group>
                </Form.Item>
                <Form.Item name="admin_user" label="管理员账号" rules={[{ required: true, message: '请填写管理员账号' }]}><Input /></Form.Item>
                <Form.Item name="password_enc" label="管理员密码" extra="只在创建时填写，保存前会加密" rules={[{ required: true, message: '请填写管理员密码' }]}><Input.Password autoComplete="new-password" /></Form.Item>
                <Form.Item name="password_confirm" label="确认密码" rules={[{ required: true, message: '请再次填写密码' }]}><Input.Password autoComplete="new-password" /></Form.Item>
              </div>
              <div {...show('confirm')}>
                <Form.Item name="security_group_id" label="安全组" extra={catalog.errors?.security_groups || '不选则使用云上默认安全组'}>
                  <Select allowClear options={(catalog.security_groups || []).map((g: any) => ({ value: g.id, label: `${g.name} ${g.id}` }))} placeholder="选择安全组" />
                </Form.Item>
                <Space align="start">
                  <Form.Item name="tag_key" label="标签键"><Input /></Form.Item>
                  <Form.Item name="tag_value" label="标签值"><Input /></Form.Item>
                </Space>
                <Form.Item name="project_id" label="项目" extra={catalog.errors?.projects}>
                  <Select allowClear options={(catalog.projects || []).map((p: any) => ({ value: p.id, label: p.name }))} placeholder="默认项目" />
                </Form.Item>
                <Space align="start" size="large">
                  <Form.Item name="need_support_tde" label="数据透明加密" valuePropName="checked"><Switch /></Form.Item>
                  <Form.Item name="deletion_protection" label="删除保护" valuePropName="checked"><Switch /></Form.Item>
                  <Form.Item name="instance_count" label="购买数量"><InputNumber min={1} max={10} /></Form.Item>
                </Space>
              </div>
            </>
          ) : (
            <>
              <div {...show('place')}>
                {accountSelect}
                <Form.Item name="region" label="地域"><Input /></Form.Item>
                <Form.Item
                  name="zone"
                  label={isKafka ? '可用区 ID' : '可用区'}
                  extra={isKafka ? '填写腾讯云可用区数字 ID，例如 100003' : undefined}
                  rules={isKafka ? [{ required: true, message: '请填写可用区 ID' }] : undefined}
                >
                  <Input onBlur={() => { if (!isKafka) void loadSpecs(form.getFieldValue('account_id'), form.getFieldValue('region'), form.getFieldValue('zone')) }} />
                </Form.Item>
                <Form.Item name="name" label="实例名" rules={isKafka ? [{ required: true, message: '请填写实例名' }] : undefined}><Input /></Form.Item>
              </div>
              {isKafka ? (
                <div {...show('network')}>
                  <Form.Item name="vpc_id" label="VPC" rules={[{ required: true, message: '请填写 VPC' }]}><Input placeholder="vpc-xxxxxxxx" /></Form.Item>
                  <Form.Item name="subnet_id" label="子网" rules={[{ required: true, message: '请填写子网' }]}><Input placeholder="subnet-xxxxxxxx" /></Form.Item>
                  <Form.Item name="disk_gb" label="磁盘 GB" rules={[{ required: true, message: '请填写磁盘' }]}><InputNumber min={0} /></Form.Item>
                </div>
              ) : (
                <div {...show('spec')}>
                  <Form.Item label="规格" extra={specError || '只列出云厂商返回的规格'}>
                    <Select value={specPick} placeholder={specs.length ? '选择规格' : '该可用区没有返回规格'} options={specOptions} onChange={onSpec} />
                  </Form.Item>
                  <Form.Item name="cpu" label="CPU" rules={[{ required: true, message: '请选择规格' }]}><InputNumber min={1} disabled /></Form.Item>
                  <Form.Item name="memory_mb" label="内存 MB" rules={[{ required: true, message: '请选择规格' }]}><InputNumber min={1} disabled /></Form.Item>
                  <Form.Item name="disk_gb" label="磁盘 GB"><InputNumber min={0} /></Form.Item>
                </div>
              )}
              {!isKafka && (
                <div {...show('confirm')}>
                  <Form.Item name="admin_user" label="管理员账号"><Input /></Form.Item>
                  <Form.Item name="password_enc" label="管理员密码" extra="只在创建时填写，保存前会加密"><Input.Password autoComplete="new-password" /></Form.Item>
                </div>
              )}
            </>
          )}
        </Form>
        {stepKey === 'confirm' && (
          <>
            <Alert type="info" showIcon style={{ marginBottom: 12 }} message="提交后生成云变更工单，审批通过后才会在云上创建" />
            {flowMessage ? <Alert type="error" showIcon style={{ marginBottom: 12 }} message={flowMessage} /> : null}
            <ApprovalFlowFields
              stages={flowStages}
              assignees={flowAssignees}
              loading={flowLoading}
              note={flowStages.length ? '按当前租户的云资产申请模版逐级审批' : ''}
              onChange={(index, value) => setFlowAssignees((prev) => prev.map((item, i) => (i === index ? value : item)))}
            />
            {summary()}
            {quoteBlock}
          </>
        )}
      </Card>
      <Space style={{ marginTop: 16 }}>
        <Button onClick={leaveToTickets}>取消</Button>
        {step > 0 && <Button onClick={() => setStep((s) => Math.max(s - 1, 0))}>上一步</Button>}
        {step < steps.length - 1 ? (
          <Button type="primary" onClick={next}>下一步</Button>
        ) : (
          <Button type="primary" loading={submitting} disabled={flowLoading || !!flowMessage} onClick={() => void submit()}>提交工单</Button>
        )}
      </Space>
    </div>
  )
}
