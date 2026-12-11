import { describe, expect, it } from 'vitest'
import {
  EMPTY_HTTP_403,
  isAuthGatewayPath,
  isImpersonateGatewayPath,
  nextTouchReportGapMs,
  resolveAuth403Message,
  shouldReportSessionTouch,
} from './authHttpError'

describe('isAuthGatewayPath', () => {
  it('matches login touch idle-timeout', () => {
    expect(isAuthGatewayPath('/auth/login')).toBe(true)
    expect(isAuthGatewayPath('/auth/sessions/touch')).toBe(true)
    expect(isAuthGatewayPath('/auth/idle-timeout')).toBe(true)
    expect(isAuthGatewayPath('/api/v1/auth/login')).toBe(true)
  })

  it('ignores other apis', () => {
    expect(isAuthGatewayPath('/query')).toBe(false)
    expect(isAuthGatewayPath('/auth/me')).toBe(false)
  })
})

describe('resolveAuth403Message', () => {
  it('keeps business gin message', () => {
    expect(resolveAuth403Message('/auth/login', 403, '无权进入该租户', 'Request failed with status code 403')).toBe(
      '无权进入该租户',
    )
  })

  it('rewrites empty 403 on auth paths without naming a gateway', () => {
    expect(resolveAuth403Message('/auth/login', 403, undefined, 'Request failed with status code 403')).toBe(
      EMPTY_HTTP_403,
    )
    expect(resolveAuth403Message('/auth/sessions/touch', 403, '', 'Request failed with status code 403')).toBe(
      EMPTY_HTTP_403,
    )
    expect(EMPTY_HTTP_403).not.toContain('网关')
  })

  it('does not rewrite non-auth or non-403', () => {
    expect(resolveAuth403Message('/query', 403, undefined, 'forbidden')).toBe('forbidden')
    expect(resolveAuth403Message('/auth/login', 401, undefined, 'unauthorized')).toBe('unauthorized')
  })

  it('keeps impersonate business message and rewrites an empty 403', () => {
    expect(isImpersonateGatewayPath('/tenants/tenant-default/impersonate')).toBe(true)
    expect(isImpersonateGatewayPath('/tenants/exit-impersonate')).toBe(true)
    expect(isImpersonateGatewayPath('/tenants')).toBe(false)
    expect(
      resolveAuth403Message('/tenants/t1/impersonate', 403, '无进入租户模式权限', 'Request failed with status code 403'),
    ).toBe('无进入租户模式权限')
    expect(resolveAuth403Message('/tenants/t1/impersonate', 403, '', 'Request failed with status code 403')).toBe(
      EMPTY_HTTP_403,
    )
    expect(resolveAuth403Message('/tenants/exit-impersonate', 403, undefined, 'Request failed with status code 403')).toBe(
      EMPTY_HTTP_403,
    )
  })
})

describe('shouldReportSessionTouch', () => {
  it('skips empty token and reports when present', () => {
    expect(shouldReportSessionTouch(null)).toBe(false)
    expect(shouldReportSessionTouch('')).toBe(false)
    expect(shouldReportSessionTouch('   ')).toBe(false)
    expect(shouldReportSessionTouch('jwt')).toBe(true)
  })
})

describe('nextTouchReportGapMs', () => {
  it('backs off then caps at 5 minutes', () => {
    expect(nextTouchReportGapMs(0)).toBe(60_000)
    expect(nextTouchReportGapMs(1)).toBe(120_000)
    expect(nextTouchReportGapMs(2)).toBe(240_000)
    expect(nextTouchReportGapMs(3)).toBe(300_000)
    expect(nextTouchReportGapMs(8)).toBe(300_000)
  })
})
