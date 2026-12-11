import React, { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { Link, useNavigate, useSearchParams } from 'react-router-dom'
import { AutoComplete, Button, Card, Checkbox, Input, Select, Space, message } from 'antd'
import api from '../api/request'
import { store, useAppDispatch } from '../store'
import { setUser } from '../store/authSlice'
import { HOME_PATH, hydrateTabs } from '../store/tabsSlice'
import loginBg from '../assets/login-bg.jpg'
import BrandMark, { BrandWordmark } from '../components/BrandMark'
import { clearSystemNoticeDismissals } from '../utils/systemNoticeSession'

const DEFAULT_PUBLIC_IP_ECHO = 'https://api.ipify.org?format=json'

async function lookupPublicIP(echoURL: string): Promise<string> {
  const url = echoURL.trim()
  if (!url) return ''
  const ctrl = new AbortController()
  const timer = window.setTimeout(() => ctrl.abort(), 2000)
  try {
    const res = await fetch(url, { signal: ctrl.signal, cache: 'no-store', credentials: 'omit' })
    if (!res.ok) return ''
    const text = (await res.text()).trim()
    if (!text) return ''
    try {
      const parsed = JSON.parse(text) as { ip?: string; query?: string }
      const ip = String(parsed.ip || parsed.query || '').trim()
      if (ip) return ip
    } catch {
      /* 纯文本回显 */
    }
    return text.split(/\s+/)[0] || ''
  } catch {
    return ''
  } finally {
    window.clearTimeout(timer)
  }
}

function isPrivateIPv4(ip: string): boolean {
  const m = /^(\d{1,3})\.(\d{1,3})\.(\d{1,3})\.(\d{1,3})$/.exec(ip)
  if (!m) return false
  const n = m.slice(1).map((part) => Number(part))
  if (n.some((part) => part > 255)) return false
  const a = n[0]
  const b = n[1]
  if (a === 10) return true
  if (a === 172 && b >= 16 && b <= 31) return true
  return a === 192 && b === 168
}

function hostCandidateAddress(candidate: RTCIceCandidate): string {
  const typed = candidate as RTCIceCandidate & { address?: string; type?: string }
  if (typed.type === 'host' && typed.address && !typed.address.endsWith('.local')) {
    return typed.address
  }
  const raw = candidate.candidate || ''
  const m = /([0-9]{1,3}(?:\.[0-9]{1,3}){3}) \d+ typ host/.exec(raw)
  return m ? m[1] : ''
}

/** 用 WebRTC 收集本机 host 地址，不访问 STUN。最多等 2 秒，只返回第一个私网 IPv4。 */
function lookupLocalIP(): Promise<string> {
  return new Promise((resolve) => {
    let settled = false
    let pc: RTCPeerConnection | null = null
    const finish = (ip: string) => {
      if (settled) return
      settled = true
      window.clearTimeout(timer)
      try { pc?.close() } catch { /* 已关闭 */ }
      resolve(ip)
    }
    const timer = window.setTimeout(() => finish(''), 2000)
    if (typeof window.RTCPeerConnection !== 'function') {
      finish('')
      return
    }
    try {
      pc = new RTCPeerConnection({ iceServers: [] })
    } catch {
      finish('')
      return
    }
    pc.onicecandidate = (ev) => {
      if (!ev.candidate) {
        finish('')
        return
      }
      const addr = hostCandidateAddress(ev.candidate)
      if (isPrivateIPv4(addr)) finish(addr)
    }
    try {
      pc.createDataChannel('lan')
      pc.createOffer()
        .then((offer) => pc?.setLocalDescription(offer))
        .catch(() => finish(''))
    } catch {
      finish('')
    }
  })
}

async function lookupLoginAddrs(echoURL: string): Promise<{ publicIP: string; lanIP: string }> {
  const [publicIP, lanIP] = await Promise.all([lookupPublicIP(echoURL), lookupLocalIP()])
  return { publicIP, lanIP }
}

const MODE_LABEL: Record<string, string> = {
  platform: '平台',
  ldap: 'LDAP',
  sso: 'SSO',
}

const LS_LAST_AUTH_MODE = 'login_last_auth_mode'
const LS_USERNAME_PREFIX = 'login_username_'
const LS_ACCOUNTS_PREFIX = 'login_accounts_'
const MAX_SAVED_ACCOUNTS = 12

type SavedAccount = {
  username: string
  password?: string
  rememberPassword: boolean
  updatedAt: number
}

function usernameStorageKey(mode: string) {
  const m = String(mode || 'platform').trim() || 'platform'
  return `${LS_USERNAME_PREFIX}${m}`
}

function accountsStorageKey(mode: string) {
  const m = String(mode || 'platform').trim() || 'platform'
  return `${LS_ACCOUNTS_PREFIX}${m}`
}

function readAccounts(mode: string): SavedAccount[] {
  try {
    const raw = localStorage.getItem(accountsStorageKey(mode))
    if (raw) {
      const parsed = JSON.parse(raw)
      if (Array.isArray(parsed)) {
        return parsed
          .filter((a) => a && typeof a.username === 'string' && a.username.trim())
          .map((a) => ({
            username: String(a.username).trim(),
            password: typeof a.password === 'string' ? a.password : undefined,
            rememberPassword: !!a.rememberPassword && typeof a.password === 'string' && !!a.password,
            updatedAt: typeof a.updatedAt === 'number' ? a.updatedAt : 0,
          }))
          .sort((a, b) => b.updatedAt - a.updatedAt)
      }
    }
  } catch {
    /* ignore */
  }
  // 兼容旧版仅存用户名
  try {
    const legacy = String(localStorage.getItem(usernameStorageKey(mode)) || '').trim()
    if (legacy) {
      return [{ username: legacy, rememberPassword: false, updatedAt: Date.now() }]
    }
  } catch {
    /* ignore */
  }
  return []
}

function writeAccounts(mode: string, list: SavedAccount[]) {
  try {
    localStorage.setItem(accountsStorageKey(mode), JSON.stringify(list.slice(0, MAX_SAVED_ACCOUNTS)))
    const top = list[0]?.username || ''
    const uk = usernameStorageKey(mode)
    if (top) localStorage.setItem(uk, top)
    else localStorage.removeItem(uk)
  } catch {
    /* ignore */
  }
}

function upsertAccount(
  mode: string,
  username: string,
  password: string,
  rememberPassword: boolean,
) {
  const u = String(username || '').trim()
  if (!u) return
  const prev = readAccounts(mode).filter((a) => a.username.toLowerCase() !== u.toLowerCase())
  const next: SavedAccount = {
    username: u,
    rememberPassword: !!rememberPassword,
    updatedAt: Date.now(),
    ...(rememberPassword ? { password: String(password || '') } : {}),
  }
  writeAccounts(mode, [next, ...prev])
}

function credentialsForMode(mode: string): {
  username: string
  password: string
  rememberPassword: boolean
} {
  const accounts = readAccounts(mode)
  if (accounts.length) {
    const top = accounts[0]
    return {
      username: top.username,
      password: top.rememberPassword && top.password ? top.password : '',
      rememberPassword: !!top.rememberPassword,
    }
  }
  if (mode === 'platform') return { username: 'admin', password: 'admin123', rememberPassword: false }
  return { username: '', password: '', rememberPassword: false }
}

const LOOPBACK_HOSTS = new Set(['localhost', '127.0.0.1', '::1', '[::1]'])

/** 当前页与 SSO 回调配置在 loopback 上混用 localhost / 127.0.0.1 时返回 true */
function isLoopbackHostMismatch(pageOrigin: string, callbackURL: string): boolean {
  try {
    const page = new URL(pageOrigin)
    const cb = new URL(callbackURL)
    const ph = page.hostname.toLowerCase()
    const ch = cb.hostname.toLowerCase()
    if (!LOOPBACK_HOSTS.has(ph) || !LOOPBACK_HOSTS.has(ch)) {
      return false
    }
    return ph !== ch
  } catch {
    return false
  }
}

export default function Login() {
  const navigate = useNavigate()
  const [params] = useSearchParams()
  const dispatch = useAppDispatch()
  const [loading, setLoading] = useState(false)
  const [ssoLoading, setSsoLoading] = useState(false)
  const [authHint, setAuthHint] = useState('')
  const [authModes, setAuthModes] = useState<string[]>(['platform'])
  const [ssoGrantMode, setSsoGrantMode] = useState('')
  const [ssoCallbackURL, setSsoCallbackURL] = useState('')
  const [publicIPEcho, setPublicIPEcho] = useState(DEFAULT_PUBLIC_IP_ECHO)
  const [registerEnabled, setRegisterEnabled] = useState(false)
  const [authMode, setAuthMode] = useState('platform')
  const [error, setError] = useState('')
  const [username, setUsername] = useState('')
  const [password, setPassword] = useState('')
  const [rememberPassword, setRememberPassword] = useState(false)
  const [accountOptions, setAccountOptions] = useState<{ value: string; label: string }[]>([])
  const [requireCaptcha, setRequireCaptcha] = useState(false)
  const [captchaId, setCaptchaId] = useState('')
  const [captchaImg, setCaptchaImg] = useState('')
  const [captchaCode, setCaptchaCode] = useState('')
  const [retryAfter, setRetryAfter] = useState(0)
  const [infoReady, setInfoReady] = useState(false)
  const [allowManualLogin, setAllowManualLogin] = useState(false)
  const [manualLogin, setManualLogin] = useState(false)
  const timerRef = useRef<number>(0)
  const ticketHandled = useRef(false)
  const credentialsTouched = useRef(false)
  const authModeRef = useRef(authMode)
  authModeRef.current = authMode

  function markCredentialsTouched() {
    credentialsTouched.current = true
  }

  const showModeSelect = authModes.length > 1
  const ssoAuthorize = authMode === 'sso' && ssoGrantMode === 'authorization_code'
  const showForm = infoReady || manualLogin

  const modeOptions = useMemo(
    () => authModes.map((m) => ({ value: m, label: MODE_LABEL[m] || m })),
    [authModes],
  )

  function refreshAccountOptions(mode: string) {
    setAccountOptions(
      readAccounts(mode).map((a) => ({
        value: a.username,
        label: a.rememberPassword ? `${a.username}（已记密）` : a.username,
      })),
    )
  }

  function applyAccount(mode: string, uname: string) {
    const u = String(uname || '').trim()
    setUsername(u)
    const hit = readAccounts(mode).find((a) => a.username.toLowerCase() === u.toLowerCase())
    if (hit?.rememberPassword && hit.password) {
      setPassword(hit.password)
      setRememberPassword(true)
    } else {
      setPassword('')
      setRememberPassword(false)
    }
  }

  function finishLogin(data: any, loginUsername?: string, loginMode?: string) {
    const mode = String(loginMode || authMode || 'platform').trim() || 'platform'
    const uname = String(loginUsername || username || data?.user?.username || '').trim()
    try {
      localStorage.setItem(LS_LAST_AUTH_MODE, mode)
      upsertAccount(mode, uname, password, rememberPassword)
    } catch {
      /* ignore */
    }
    // 新登录会话：清掉「本会话已关通知」标记，保证 every_login 能再弹
    clearSystemNoticeDismissals()
    localStorage.setItem('token', data.token)
    localStorage.setItem('user', JSON.stringify(data.user))
    localStorage.setItem('last_activity_at', String(Date.now()))
    dispatch(setUser(data.user))
    dispatch(hydrateTabs({ menus: data.user?.menus || [] }))
    setRequireCaptcha(false)
    startCooldown(0)
    if (data.need_tenant_select) {
      localStorage.setItem('pending_tenants', JSON.stringify(data.tenants || data.user?.tenants || []))
      message.info('请选择要进入的租户')
      navigate('/select-tenant', { replace: true })
      return
    }
    message.success('登录成功')
    const redirect = params.get('redirect')
    if (redirect) {
      navigate(redirect, { replace: true })
      return
    }
    // 优先回到上次打开的 Tab（hydrate 后的 active）
    const tabsState = store.getState().tabs
    const restored = tabsState.tabs.find((t) => t.key === tabsState.activeKey)
    if (restored?.path && restored.path !== HOME_PATH) {
      navigate(restored.path + (restored.search || ''), { replace: true })
      return
    }
    const first = (data.user?.menus || []).flatMap(function walk(n: any): string[] {
      return n.path ? [n.path] : (n.children || []).flatMap(walk)
    })[0]
    // 菜单延后由 /auth/me 加载时 menus 为空，勿落到 /403；进工作台等侧栏刷新
    if (first) {
      navigate(first, { replace: true })
      return
    }
    navigate(HOME_PATH, { replace: true })
  }

  useEffect(() => {
    let cancelled = false
    let ready = false
    let attempt = 0
    let timer = 0
    let seq = 0
    let controller: AbortController | null = null

    const applyInfo = (data: any) => {
      const modes = Array.isArray(data.auth_modes) ? data.auth_modes.filter(Boolean) : ['platform']
      const list = modes.length ? modes : ['platform']
      setAuthModes(list)
      const grant = String(data.sso_grant_mode || '')
      setSsoGrantMode(grant)
      const callbackURL = String(data.sso_callback_url || '').trim()
      setSsoCallbackURL(callbackURL)
      const echo = String(data.public_ip_echo || '').trim()
      if (echo) setPublicIPEcho(echo)
      setRegisterEnabled(!!data.user_register_enabled)
      const priority = Array.isArray(data.auth_priority) ? data.auth_priority : []
      let lastMode = ''
      try {
        lastMode = String(localStorage.getItem(LS_LAST_AUTH_MODE) || '').trim()
      } catch {
        lastMode = ''
      }
      const preferred =
        (lastMode && list.includes(lastMode) ? lastMode : '') ||
        priority.find((m: string) => list.includes(m)) ||
        list.find((m) => m !== 'platform') ||
        list[0]
      if (!credentialsTouched.current) {
        setAuthMode(preferred)
        const creds = credentialsForMode(preferred)
        setUsername(creds.username)
        setPassword(creds.password)
        setRememberPassword(creds.rememberPassword)
        refreshAccountOptions(preferred)
      } else {
        const keepMode = list.includes(authModeRef.current) ? authModeRef.current : preferred
        setAuthMode(keepMode)
        refreshAccountOptions(keepMode)
      }
      if (list.includes('sso') && grant === 'authorization_code') {
        setAuthHint('SSO 可输入账号密码登录，或使用下方跳转授权登录')
        if (callbackURL && isLoopbackHostMismatch(window.location.origin, callbackURL)) {
          message.warning('请统一使用 127.0.0.1 或 localhost 打开页面（与认证配置中的 SSO 回调一致）')
        }
      } else if (list.length > 1) {
        setAuthHint(`可选认证方式：${list.map((m: string) => MODE_LABEL[m] || m).join(' / ')}`)
      } else {
        setAuthHint('')
      }
      setInfoReady(true)
    }

    const load = () => {
      if (cancelled || ready) return
      const my = ++seq
      controller?.abort()
      const ctrl = new AbortController()
      controller = ctrl
      api
        .get('/info', { silent: true, signal: ctrl.signal })
        .then(({ data }) => {
          if (cancelled || my !== seq) return
          ready = true
          window.clearTimeout(timer)
          applyInfo(data)
        })
        .catch(() => {
          if (cancelled || ready || my !== seq) return
          const delay = Math.min(3000, 500 * 2 ** Math.min(attempt, 4))
          attempt += 1
          window.clearTimeout(timer)
          timer = window.setTimeout(load, delay)
        })
    }

    const retryNow = () => {
      if (cancelled || ready || document.visibilityState === 'hidden') return
      window.clearTimeout(timer)
      attempt = 0
      load()
    }

    load()
    const manualTimer = window.setTimeout(() => {
      if (!cancelled && !ready) setAllowManualLogin(true)
    }, 8000)
    window.addEventListener('online', retryNow)
    window.addEventListener('pageshow', retryNow)
    document.addEventListener('visibilitychange', retryNow)
    return () => {
      cancelled = true
      controller?.abort()
      window.clearTimeout(timer)
      window.clearTimeout(manualTimer)
      window.removeEventListener('online', retryNow)
      window.removeEventListener('pageshow', retryNow)
      document.removeEventListener('visibilitychange', retryNow)
    }
    // 只在登录页挂载时拉一次配置，失败由内部定时器重试
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [])

  useEffect(() => {
    const ticket = params.get('sso_ticket')
    if (!ticket || ticketHandled.current) return
    ticketHandled.current = true
    setSsoLoading(true)
    setError('')
    api
      .get('/auth/sso/ticket', { params: { ticket } })
      .then(({ data }) => finishLogin(data, data?.user?.username, 'sso'))
      .catch((e: any) => {
        setError(e?.response?.data?.message || e?.message || 'SSO 登录失败')
      })
      .finally(() => setSsoLoading(false))
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [params])

  useEffect(() => {
    const err = params.get('error')
    if (err && !params.get('sso_ticket')) {
      setError(err)
    }
  }, [params])

  useEffect(() => {
    return () => {
      if (timerRef.current) window.clearInterval(timerRef.current)
    }
  }, [])

  const startCooldown = useCallback((sec: number) => {
    if (timerRef.current) window.clearInterval(timerRef.current)
    const n = Math.max(0, Math.floor(sec || 0))
    setRetryAfter(n)
    if (n <= 0) return
    timerRef.current = window.setInterval(() => {
      setRetryAfter((prev) => {
        if (prev <= 1) {
          window.clearInterval(timerRef.current)
          timerRef.current = 0
          return 0
        }
        return prev - 1
      })
    }, 1000)
  }, [])

  const clearCooldown = useCallback(() => {
    if (timerRef.current) {
      window.clearInterval(timerRef.current)
      timerRef.current = 0
    }
    setRetryAfter(0)
    setError('')
    setRequireCaptcha(false)
    setCaptchaId('')
    setCaptchaImg('')
    setCaptchaCode('')
  }, [])

  async function loadCaptcha() {
    try {
      const { data } = await api.get('/auth/captcha')
      setCaptchaId(data.captcha_id || '')
      setCaptchaImg(data.image_base64 || '')
      setCaptchaCode('')
    } catch {
      message.error('验证码加载失败')
    }
  }

  async function startSSOAuthorize() {
    if (ssoCallbackURL && isLoopbackHostMismatch(window.location.origin, ssoCallbackURL)) {
      try {
        const cb = new URL(ssoCallbackURL)
        const q = new URLSearchParams()
        const redirect = params.get('redirect') || ''
        if (redirect) q.set('redirect', redirect)
        message.info('已切换到与 SSO 回调一致的地址，请再次点击 SSO 登录')
        const qs = q.toString()
        window.location.replace(`${cb.origin}/#/login${qs ? `?${qs}` : ''}`)
        return
      } catch {
        message.warning('请统一使用 127.0.0.1 或 localhost 打开页面（与认证配置中的 SSO 回调一致）')
        return
      }
    }
    const frontend = window.location.origin
    const redirect = params.get('redirect') || ''
    const q = new URLSearchParams()
    q.set('frontend', frontend)
    if (redirect) q.set('redirect', redirect)
    setSsoLoading(true)
    const { publicIP, lanIP } = await lookupLoginAddrs(publicIPEcho)
    if (publicIP) q.set('public_ip', publicIP)
    if (lanIP) q.set('lan_ip', lanIP)
    window.location.href = `/api/v1/auth/sso/login?${q.toString()}`
  }

  async function onSubmit() {
    if (retryAfter > 0) {
      setError(`请等待 ${Math.ceil(retryAfter / 60)} 分钟后再试`)
      return
    }
    if (!username.trim()) {
      setError('请输入用户名')
      return
    }
    if (!password && authMode === 'sso' && ssoAuthorize) {
      // 授权码模式未填密码时，跳转 IdP
      startSSOAuthorize()
      return
    }
    setLoading(true)
    setError('')
    try {
      localStorage.removeItem('token')
      const payload: Record<string, string> = {
        username,
        password,
        auth_mode: authMode || 'platform',
      }
      const { publicIP, lanIP } = await lookupLoginAddrs(publicIPEcho)
      if (publicIP) payload.public_ip = publicIP
      if (lanIP) payload.lan_ip = lanIP
      if (requireCaptcha) {
        payload.captcha_id = captchaId
        payload.captcha_code = captchaCode
      }
      const { data } = await api.post('/auth/login', payload)
      finishLogin(data, username, authMode || 'platform')
    } catch (e: any) {
      const body = e?.response?.data || {}
      // 拦截器已把无业务 message 的 auth 403 改成网关提示，优先用 e.message
      const msg = (typeof body.message === 'string' && body.message.trim()) || e?.message || '登录失败'
      setError(msg)
      if (body.require_captcha || (body.fail_count || 0) >= 3) {
        setRequireCaptcha(true)
        await loadCaptcha()
      }
      if (body.retry_after_sec > 0) {
        startCooldown(body.retry_after_sec)
      }
    } finally {
      setLoading(false)
    }
  }

  const cooldownHint =
    retryAfter > 0
      ? `当前账号认证失败次数过多，请 ${Math.ceil(retryAfter / 60)} 分钟后再试（剩余 ${retryAfter} 秒）。可更换其它账号登录，或联系管理员在用户管理中解锁。`
      : ''

  return (
    <div
      style={{
        minHeight: '100vh',
        display: 'grid',
        placeItems: 'center',
        padding: 24,
        background: `linear-gradient(180deg, rgba(12,24,48,0.38), rgba(12,24,48,0.52)), url(${loginBg}) center / cover no-repeat`,
      }}
    >
      <Card style={{ width: 'min(400px, 100%)', borderRadius: 16 }}>
        <div style={{ display: 'flex', flexDirection: 'column', alignItems: 'center', gap: 8, marginBottom: 16 }}>
          <BrandMark size={56} />
          <h2 style={{ margin: 0, textAlign: 'center' }}>
            <BrandWordmark textOnly className="brand-wordmark-login" />
          </h2>
        </div>
        {showForm ? (
        <form
          onSubmit={(e) => {
            e.preventDefault()
            onSubmit()
          }}
        >
          {showModeSelect ? (
            <Select
              style={{ width: '100%', marginBottom: 12 }}
              value={authMode}
              options={modeOptions}
              onChange={(v) => {
                if (username.trim()) {
                  upsertAccount(authMode, username, password, rememberPassword)
                }
                clearCooldown()
                setAuthMode(v)
                const creds = credentialsForMode(v)
                setUsername(creds.username)
                setPassword(creds.password)
                setRememberPassword(creds.rememberPassword)
                refreshAccountOptions(v)
              }}
              disabled={ssoLoading}
            />
          ) : null}
          <AutoComplete
            style={{ width: '100%', marginBottom: 12 }}
            options={accountOptions}
            value={username}
            onChange={(v) => {
              markCredentialsTouched()
              clearCooldown()
              setUsername(v)
            }}
            onSelect={(v) => {
              markCredentialsTouched()
              clearCooldown()
              applyAccount(authMode, v)
            }}
            disabled={ssoLoading}
            allowClear
            filterOption={(input, option) =>
              String(option?.value || '')
                .toLowerCase()
                .includes(String(input || '').toLowerCase())
            }
          >
            <Input placeholder="用户名（可从历史账号选择）" disabled={ssoLoading} />
          </AutoComplete>
          <Input.Password
            style={{ marginBottom: 8 }}
            value={password}
            onChange={(e) => {
              markCredentialsTouched()
              setPassword(e.target.value)
            }}
            placeholder="密码"
            disabled={ssoLoading}
          />
          <div style={{ marginBottom: 12 }}>
            <Checkbox
              checked={rememberPassword}
              onChange={(e) => {
                markCredentialsTouched()
                setRememberPassword(e.target.checked)
              }}
              disabled={ssoLoading}
            >
              记住密码
            </Checkbox>
          </div>
          {requireCaptcha ? (
            <div style={{ marginBottom: 12 }}>
              <Space.Compact style={{ width: '100%' }}>
                <Input
                  value={captchaCode}
                  onChange={(e) => setCaptchaCode(e.target.value)}
                  placeholder="请输入验证码"
                />
                <Button
                  style={{ width: 150, padding: 0, height: 32 }}
                  onClick={loadCaptcha}
                  title="点击刷新验证码"
                >
                  {captchaImg ? (
                    <img src={captchaImg} alt="captcha" style={{ height: 30, display: 'block', margin: '0 auto' }} />
                  ) : (
                    '获取验证码'
                  )}
                </Button>
              </Space.Compact>
            </div>
          ) : null}
          <Button
            type="primary"
            block
            loading={loading || ssoLoading}
            disabled={retryAfter > 0}
            onClick={onSubmit}
          >
            {retryAfter > 0 ? `请稍候（${retryAfter}s）` : '登录'}
          </Button>
          <div style={{ display: 'flex', justifyContent: 'space-between', marginTop: 8 }}>
            {registerEnabled ? (
              <Link to="/register" style={{ fontSize: 13 }}>
                注册账号
              </Link>
            ) : <span />}
            <Link to="/forgot-password" style={{ fontSize: 13 }}>
              忘记密码？
            </Link>
          </div>
          {ssoAuthorize ? (
            <Button
              type="link"
              block
              style={{ marginTop: 4 }}
              disabled={loading || ssoLoading}
              onClick={startSSOAuthorize}
            >
              跳转 SSO 授权登录
            </Button>
          ) : null}
        </form>
        ) : (
          <div style={{ textAlign: 'center', padding: '8px 0 4px' }}>
            <p style={{ color: '#909399', fontSize: 13, margin: 0 }}>正在连接…</p>
            {allowManualLogin ? (
              <Button type="link" onClick={() => setManualLogin(true)}>
                使用平台账号登录
              </Button>
            ) : null}
          </div>
        )}
        {showForm && (error || cooldownHint) ? (
          <p style={{ color: '#c0352b', fontSize: 13, marginTop: 8, textAlign: 'center' }}>
            {cooldownHint || error}
          </p>
        ) : null}
        {showForm ? (
          <p style={{ color: '#909399', fontSize: 13, textAlign: 'center', marginTop: 8 }}>
            {authHint || '默认账号 admin / admin123'}
          </p>
        ) : null}
      </Card>
    </div>
  )
}
