export type CloudEngine = 'postgres' | 'mysql' | 'redis' | 'kafka' | 'host'

export const CLOUD_LIST_PATH: Record<string, string> = {
  postgres: '/ops/cloud/postgres',
  mysql: '/ops/cloud/mysql',
  redis: '/ops/cloud/redis',
  kafka: '/ops/cloud/kafka',
  host: '/ops/cloud/hosts',
}

export const CLOUD_APPLY_ENGINES = [
  { value: 'host', label: '主机' },
  { value: 'postgres', label: 'PostgreSQL' },
  { value: 'redis', label: 'Redis' },
  { value: 'mysql', label: 'MySQL' },
  { value: 'kafka', label: 'Kafka' },
]

export function cloudApplyEngine(raw?: string) {
  const value = String(raw || '').trim()
  return CLOUD_APPLY_ENGINES.some((item) => item.value === value) ? value : 'postgres'
}

export function cloudApplyEntryPath(engine?: string) {
  return `/ops/cloud-apply?engine=${cloudApplyEngine(engine)}`
}

export function cloudApplyPath(engine: string) {
  return cloudApplyEntryPath(engine)
}

export const emptyCatalog = { zones: [], versions: [], vpcs: [], subnets: [], security_groups: [], projects: [], errors: {} as Record<string, string> }

export function memoryText(memoryMB?: number) {
  const mem = Number(memoryMB || 0)
  if (mem >= 1024 && mem % 1024 === 0) return `${mem / 1024}GB`
  return `${mem}MB`
}

export function storageLimitMessage(disk: number, max: number) {
  if (max > 0 && disk > max) return `当前磁盘 ${disk}GB，该规格最大支持 ${max}GB`
  return ''
}

/** 资源申请默认值，与原弹框一致。 */
export function createDefaults(engine: string) {
  return {
    action: 'create',
    vendor: 'tencent',
    engine,
    disk_gb: engine === 'postgres' ? 100 : engine === 'kafka' ? 200 : undefined,
    charge_type: 'POSTPAID_BY_HOUR',
    period: 1,
    charset: 'UTF8',
    sync_mode: 'Semi-sync',
    instance_count: 1,
    need_support_tde: false,
    deletion_protection: false,
    switch_tag: 0,
  }
}

function pgAccountError(v: any) {
  if (!v.account_id) return '请选择已绑定的云账号'
  if (v.charge_type !== 'PREPAID' && v.charge_type !== 'POSTPAID_BY_HOUR') return '请选择计费模式'
  if (v.charge_type === 'PREPAID') {
    const period = Number(v.period || 0)
    if (!((period >= 1 && period <= 12) || period === 24 || period === 36)) return '包年包月时长只支持 1 到 12 个月，或 24、36 个月'
  }
  return ''
}

function pgNetworkError(v: any) {
  if (!v.region) return '请选择地域'
  if (!v.vpc_id || !v.subnet_id) return '请选择私有网络和子网'
  if (!v.zone || !v.standby_zone) return '请选择主可用区和备可用区'
  return ''
}

function pgSpecError(v: any, specs: any[]) {
  if (!v.db_major_version) return '请选择数据库版本'
  if (!v.spec_code || !v.cpu || !v.memory_mb) return '请选择规格'
  const disk = Number(v.disk_gb || 0)
  if (disk < 10 || disk % 10 !== 0) return '磁盘按 10GB 步进，且不能小于 10GB'
  const spec = specs.find((s) => s.spec_code === v.spec_code)
  return storageLimitMessage(disk, Number(spec?.max_storage_gb || 0))
}

function pgAdminError(v: any) {
  if (v.charset !== 'UTF8' && v.charset !== 'LATIN1') return '字符集只支持 UTF8 或 LATIN1'
  if (v.sync_mode !== 'Async' && v.sync_mode !== 'Semi-sync') return '请选择数据复制方式'
  const admin = String(v.admin_user || '')
  if (!/^[A-Za-z_][A-Za-z0-9_]{0,15}$/.test(admin) || admin.toLowerCase() === 'postgres' || admin.toLowerCase().startsWith('pg_')) {
    return '管理员账号需要 1-16 位字母、数字或下划线，不能以数字或 pg_ 开头，也不能是 postgres'
  }
  const password = String(v.password_enc || '')
  if (password !== String(v.password_confirm || '')) return '两次输入的密码不一致'
  if (password.length < 8 || password.length > 32 || password.startsWith('/') || !/[a-z]/.test(password) || !/[A-Z]/.test(password) || !/[0-9]/.test(password) || !/[`()~!@#$%^&*\-+=_|{}\[\]:;'<>,.?/]/.test(password)) {
    return '管理员密码需要 8-32 位，包含大写、小写、数字和特殊字符，且不能以 / 开头'
  }
  return ''
}

export function pgCreateError(v: any, specs: any[]) {
  return pgAccountError(v) || pgNetworkError(v) || pgSpecError(v, specs) || pgAdminError(v)
}

function kafkaPlaceError(v: any) {
  if (!v.account_id) return '请选择已绑定的云账号'
  if (!String(v.name || '').trim()) return '请填写实例名'
  if (!String(v.zone || '').trim()) return '请填写可用区 ID'
  return ''
}

function kafkaNetworkError(v: any) {
  if (!String(v.vpc_id || '').trim() || !String(v.subnet_id || '').trim()) return '请填写 VPC 和子网'
  if (Number(v.disk_gb || 0) <= 0) return '请填写磁盘'
  return ''
}

function shortPlaceError(v: any) {
  return v.account_id ? '' : '请选择已绑定的云账号'
}

function shortSpecError(v: any) {
  return v.cpu && v.memory_mb ? '' : '请选择规格'
}

export type ApplyStep = { key: string; title: string }

export function applySteps(engine: string): ApplyStep[] {
  if (engine === 'postgres') {
    return [
      { key: 'account', title: '账号与计费' },
      { key: 'network', title: '网络' },
      { key: 'spec', title: '规格' },
      { key: 'admin', title: '数据库账号' },
      { key: 'confirm', title: '高级与确认' },
    ]
  }
  if (engine === 'kafka') {
    return [
      { key: 'place', title: '账号与位置' },
      { key: 'network', title: '网络与磁盘' },
      { key: 'confirm', title: '确认' },
    ]
  }
  return [
    { key: 'place', title: '账号与位置' },
    { key: 'spec', title: '规格与磁盘' },
    { key: 'confirm', title: '管理员与确认' },
  ]
}

/** 「下一步」只核对当前步。 */
export function applyStepError(engine: string, step: string, v: any, specs: any[]): string {
  if (engine === 'postgres') {
    if (step === 'account') return pgAccountError(v)
    if (step === 'network') return pgNetworkError(v)
    if (step === 'spec') return pgSpecError(v, specs)
    if (step === 'admin') return pgAdminError(v)
    return ''
  }
  if (engine === 'kafka') {
    if (step === 'place') return kafkaPlaceError(v)
    if (step === 'network') return kafkaNetworkError(v)
    return ''
  }
  if (step === 'place') return shortPlaceError(v)
  if (step === 'spec') return shortSpecError(v)
  return ''
}

/** 提交前的整单核对，与原弹框一致。 */
export function applyCreateError(engine: string, v: any, specs: any[]): string {
  if (engine === 'postgres') return pgCreateError(v, specs)
  if (engine === 'kafka') {
    if (!String(v.name || '').trim() || !String(v.zone || '').trim() || !String(v.vpc_id || '').trim() || !String(v.subnet_id || '').trim() || Number(v.disk_gb || 0) <= 0) {
      return '请填写名称、可用区 ID、磁盘、VPC 和子网'
    }
    return v.account_id ? '' : '请选择已绑定的云账号'
  }
  return shortPlaceError(v) || shortSpecError(v)
}

/** 提交与询价的请求体：去掉确认密码，PostgreSQL 标签转成 tags。 */
export function createBody(engine: string, v: any) {
  const body: any = { ...v, params: undefined }
  delete body.password_confirm
  delete body.tag_key
  delete body.tag_value
  if (engine === 'postgres' && String(v.tag_key || '').trim()) {
    body.tags = [{ key: String(v.tag_key).trim(), value: String(v.tag_value || '').trim() }]
  }
  return body
}
