/** 登录闲置心跳与登录接口：用于区分业务 403 与网关空壳 403。 */
export function isAuthGatewayPath(url: string | undefined): boolean {
  const u = String(url || '')
  return /\/auth\/login(?:\?|$)/.test(u) || /\/auth\/sessions\/touch(?:\?|$)/.test(u) || /\/auth\/idle-timeout(?:\?|$)/.test(u)
}

/**
 * auth 路径 403：有 Gin message 用业务文案；否则视为网关/WAF 间歇拒绝。
 * 保留已有业务 message，避免盖住「无权进入该租户」等。
 */
export function resolveAuth403Message(
  url: string | undefined,
  status: number | undefined,
  dataMessage: unknown,
  fallback: string,
): string {
  if (status !== 403 || !isAuthGatewayPath(url)) return fallback
  const biz = typeof dataMessage === 'string' ? dataMessage.trim() : ''
  if (biz) return biz
  return '请求被网关拒绝(403)，请稍后重试；若持续出现请联系运维'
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
