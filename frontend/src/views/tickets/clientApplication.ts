import type { FlowStage } from '../../utils/approvalFlow'

export interface ClientDefaults {
  scopes: string
  source_cidrs: string
  query_concurrency: number
  query_timeout_sec: number
}

export interface ClientOptions {
  username: string
  tenant: string
  defaults: ClientDefaults
  template_name?: string
  stages?: FlowStage[]
  destinations?: string[]
  active_pat_count?: number | null
  existing_grant_count?: number
  current_expires_at?: string
  preview_version?: string
  blocked?: string
}

export interface ClientDraft {
  days: number | null
  reason: string
  customSources: string
}

export type ClientRequest = NonNullable<ReturnType<typeof clientApplication>>

export function sourceList(raw = '') {
  return [...new Set(raw.split(/[,，\r\n]/).map((value) => value.trim()).filter(Boolean))]
}

function validAddress(ip: string) {
  if (!ip.includes(':')) {
    const parts = ip.split('.')
    return parts.length === 4 && parts.every((part) => /^(0|[1-9]\d{0,2})$/.test(part) && Number(part) <= 255)
  }
  if (!/^[\da-f:.]+$/i.test(ip)) return false
  try {
    // 用浏览器的 IPv6 解析器校验字面量，不发起请求。
    return !!new URL('http://[' + ip + ']/').hostname
  } catch {
    return false
  }
}

export function sourceError(raw = '') {
  if (!raw.trim()) return ''
  const sources = sourceList(raw)
  const invalid = '请填写有效的 IP 地址或 CIDR 网段，多个地址用逗号或换行分隔。'
  if (!sources.length) return invalid
  for (const value of sources) {
    const [ip, prefix, extra] = value.split('/')
    if (extra !== undefined || !validAddress(ip)) return invalid
    if (prefix !== undefined && (!/^\d+$/.test(prefix) || Number(prefix) > (ip.includes(':') ? 128 : 32))) return invalid
    if (value === '0.0.0.0' || Number(prefix) === 0) return '不能放行任意来源，请填写具体 IP 或网段。'
  }
  return ''
}

export function clientApplication(options: ClientOptions | undefined, reason: string, days: number | null, customSources = '') {
  if (!options?.preview_version || options.blocked || !options.destinations?.length || !options.defaults?.source_cidrs ||
      !days || !Number.isInteger(days) || days < 1 || days > 90 || !reason.trim() || reason.length > 1000 ||
      sourceError(customSources)) return null
  const extra = sourceList(customSources).join('\n')
  return {
    days, reason: reason.trim(), preview_version: options.preview_version,
    ...(extra ? { custom_source_cidrs: extra } : {}),
  }
}

export function waitingForDelivery(item: { issue_type?: string; exec?: { result?: { delivery: string } } } | null) {
  return item?.issue_type === 'client_access_apply' && ['pending', 'unknown'].includes(item.exec?.result?.delivery || '')
}
