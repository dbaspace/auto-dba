/** 登录、闲置心跳、闲置超时。这些路径的空 body 403 不沿用 axios 英文句。 */
export function isAuthGatewayPath(url: string | undefined): boolean {
  const u = String(url || '')
  return /\/auth\/login(?:\?|$)/.test(u) || /\/auth\/sessions\/touch(?:\?|$)/.test(u) || /\/auth\/idle-timeout(?:\?|$)/.test(u)
}

/** 进入/退出租户模式。 */
export function isImpersonateGatewayPath(url: string | undefined): boolean {
  const u = String(url || '')
  return /\/tenants\/[^/]+\/impersonate(?:\?|$)/.test(u) || /\/tenants\/exit-impersonate(?:\?|$)/.test(u)
}

/** 403 且响应里没有 message 时的提示。不写成网关或运维原因。 */
export const EMPTY_HTTP_403 = '请求失败(403)'

/**
 * 登录、心跳、进入/退出租户模式：有 message 用原文；没有 message 时用「请求失败(403)」。
 * 其它接口仍用调用方传入的 fallback。
 */
export function resolveAuth403Message(
  url: string | undefined,
  status: number | undefined,
  dataMessage: unknown,
  fallback: string,
): string {
  if (status !== 403) return fallback
  const biz = typeof dataMessage === 'string' ? dataMessage.trim() : ''
  if (biz) {
    if (isImpersonateGatewayPath(url) || isAuthGatewayPath(url)) return biz
    return fallback
  }
  if (isImpersonateGatewayPath(url) || isAuthGatewayPath(url)) return EMPTY_HTTP_403
  return fallback
}

/** 没有登录态时不发会话心跳，避免无票 POST 被网关 403。 */
export function shouldReportSessionTouch(token: string | null | undefined): boolean {
  return Boolean(token && token.trim())
}

/** touch 连续 403 后的上报间隔：60s → 120s → 240s → 封顶 5min；成功后 failCount 归零。 */
export function nextTouchReportGapMs(failCount: number, baseMs = 60_000, maxMs = 300_000): number {
  if (failCount <= 0) return baseMs
  return Math.min(baseMs * 2 ** Math.min(failCount, 3), maxMs)
}
