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
  blocked_code?: string
}

const genericReviewHint = '审核配置不完整，请联系平台管理员。'

// 旧版预览和提交失败可能在文案中包含模版或节点名称。
export function clientFailureMessage(text?: string) {
  if (typeof text !== 'string') return undefined
  if (text === '审核人模版已变更，请刷新后重新确认') return text
  return /审核人模版|没有可用审核人|全局模版/.test(text) ? genericReviewHint : text
}

export function clientBlockMessage({ blocked, blocked_code, preview_version }: ClientOptions) {
  // 新接口只按公开分类显示文案，未知分类不透传服务器细节。
  if (blocked_code) {
    switch (blocked_code) {
      case 'review_not_configured': return '当前租户尚未配置可用的审核流程，请联系平台管理员。'
      case 'review_invalid': return '当前审核配置无效，请联系平台管理员检查模版绑定和审核级别。'
      case 'review_self_only': return '您不能审核自己的申请，请联系管理员在同一级补充其他审核人。'
      case 'review_unavailable': return '当前审核人员不可用，请联系管理员检查人员配置。'
      case 'review_read_failed': return '审核配置读取失败，请稍后重试'
      default: return genericReviewHint
    }
  }
  if (!preview_version && blocked?.startsWith('已有有效授权')) {
    return '当前服务版本还不支持已有授权的用户再次申请，请联系管理员更新后端服务。'
  }
  return clientFailureMessage(blocked)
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
  if (!options?.preview_version || options.blocked || options.blocked_code || !options.destinations?.length || !options.defaults?.source_cidrs ||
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
