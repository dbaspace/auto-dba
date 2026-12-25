import React, { useEffect, useState } from 'react'
import { Alert, Button, Input, InputNumber, Modal, Pagination, Popconfirm, Select, Space, Tag, Typography, message } from 'antd'
import { useAppSelector } from '../../store'
import { collectPaths } from '../../constants/routes'
import ResponsiveTable from '../../components/ResponsiveTable'
import api from '../../api/request'
import { KEEPLUS_FILES, matchKeeplusName } from './keeplusDownload'
import './LoginLogs.css'

interface StatusData {
  enabled?: boolean
  enforce_machine_pat?: boolean
  has_grant?: boolean
  grant?: { scopes?: string; expires_at?: string; status?: string }
}

interface PatRow {
  id?: string
  user_id?: string
  username?: string
  name?: string
  token_prefix?: string
  scopes?: string
  client_type?: string
  status?: string
  expires_at?: string
  last_used_at?: string
  revoked_at?: string
  created_at?: string
}

const PAT_PAGE_SIZES = [10, 20, 30, 50, 100]

function currentUserId(): string {
  try {
    return String(JSON.parse(localStorage.getItem('user') || '{}').id || '').trim()
  } catch {
    return ''
  }
}

function rowStatus(r: PatRow): string {
  if (r.status) return r.status
  return r.revoked_at ? 'revoked' : 'active'
}

function fmtTime(v?: string) {
  if (!v) return '-'
  const d = new Date(v)
  if (Number.isNaN(d.getTime())) return v
  const p = (n: number) => String(n).padStart(2, '0')
  return `${d.getFullYear()}-${p(d.getMonth() + 1)}-${p(d.getDate())} ${p(d.getHours())}:${p(d.getMinutes())}:${p(d.getSeconds())}`
}

export default function MyAccessTokens() {
  const canApply = useAppSelector((s) => collectPaths(s.auth.menus).includes('/ops/client-access-apply'))
  const [status, setStatus] = useState<StatusData>({})
  const [rows, setRows] = useState<PatRow[]>([])
  const [total, setTotal] = useState(0)
  const [page, setPage] = useState(1)
  const [pageSize, setPageSize] = useState(PAT_PAGE_SIZES[0])
  const [keyword, setKeyword] = useState('')
  const [appliedKeyword, setAppliedKeyword] = useState('')
  const [statusFilter, setStatusFilter] = useState('')
  const [isAdmin, setIsAdmin] = useState(false)
  const [loading, setLoading] = useState(false)
  const [open, setOpen] = useState(false)
  const [name, setName] = useState('mcp')
  const [clientType, setClientType] = useState('mcp')
  const [days, setDays] = useState<number | null>(90)
  const [createdToken, setCreatedToken] = useState('')
  const [keeplus, setKeeplus] = useState<Record<string, { exists?: boolean }>>({})
  const [matched, setMatched] = useState('')

  async function load(nextPage = page, override?: { q?: string; status?: string; pageSize?: number }) {
    const q = override?.q !== undefined ? override.q : appliedKeyword
    const stFilter = override?.status !== undefined ? override.status : statusFilter
    const size = override?.pageSize ?? pageSize
    setLoading(true)
    try {
      const [st, list] = await Promise.all([
        api.get('/client-access/me'),
        api.get('/client-access/pats', {
          params: {
            q: String(q || '').trim() || undefined,
            status: String(stFilter || '').trim() || undefined,
            page: nextPage,
            page_size: size,
          },
        }),
      ])
      setStatus(st.data || {})
      setRows(list.data?.data || [])
      setTotal(list.data?.total || 0)
      setIsAdmin(!!list.data?.is_admin)
    } catch (e: any) {
      message.error(e?.response?.data?.message || '加载失败')
    } finally {
      setLoading(false)
    }
  }

  useEffect(() => {
    load()
    api.get('/client-access/keeplus', { silent: true }).then(({ data }) => {
      const map: Record<string, { exists?: boolean }> = {}
      for (const it of data?.data || []) map[it.name] = it
      setKeeplus(map)
    }).catch(() => setKeeplus({}))
    const nav = navigator as Navigator & {
      userAgentData?: { platform?: string; getHighEntropyValues?: (hints: string[]) => Promise<{ architecture?: string; platform?: string }> }
    }
    const platform = nav.userAgentData?.platform || navigator.platform || ''
    if (!nav.userAgentData?.getHighEntropyValues) {
      setMatched(matchKeeplusName(platform, ''))
      return
    }
    nav.userAgentData.getHighEntropyValues(['architecture', 'platform']).then((v) => {
      setMatched(matchKeeplusName(v.platform || platform, v.architecture || ''))
    }).catch(() => setMatched(''))
  }, [])

  const loginCmd = `keeplus auth login --url ${window.location.origin}`
  const anyKeeplus = Object.values(keeplus).some((it) => it.exists)

  async function downloadKeeplus(name: string) {
    try {
      const res = await api.get('/client-access/keeplus/' + name, { responseType: 'blob' })
      const url = URL.createObjectURL(res.data)
      const a = document.createElement('a')
      a.href = url
      a.download = name
      a.click()
      URL.revokeObjectURL(url)
    } catch {
      /* 拦截器已提示 */
    }
  }

  async function createPAT() {
    try {
      const { data } = await api.post('/client-access/pats', {
        name: name.trim() || 'default',
        client_type: clientType,
        days: days || 0,
      })
      setCreatedToken(data.token || '')
      setOpen(false)
      message.success('已创建，请立即复制保存令牌')
      load()
    } catch (e: any) {
      message.error(e?.response?.data?.message || '创建失败')
    }
  }

  async function revoke(id?: string) {
    if (!id) return
    try {
      await api.delete('/client-access/pats/' + id)
      message.success('已吊销')
      load()
    } catch (e: any) {
      message.error(e?.response?.data?.message || '吊销失败')
    }
  }

  return (
    <div className="ops-page">
      <p className="hint">
        个人访问令牌（PAT）供本地 AI 工具、CLI、MCP 调用平台查询接口。请求头使用{' '}
        <Typography.Text code>Authorization: Bearer &lt;token&gt;</Typography.Text>
        ，建议带 <Typography.Text code>X-Client-Type: mcp|cli|local_ai</Typography.Text>。
      </p>
      {!status.has_grant ? (
        <Alert type="warning" showIcon message={canApply ? '尚未开通客户端访问授权，请在「工单申请 → 客户端访问申请」中提交。' : '尚未开通客户端访问授权，请联系管理员在「客户端访问授权」中开通。'} />
      ) : (
        <Alert
          type="success"
          showIcon
          message={`已授权（scopes=${status.grant?.scopes || 'query'}）`}
          description={status.grant?.expires_at ? `过期时间：${fmtTime(status.grant.expires_at)}` : '授权不过期'}
          style={{ marginBottom: 12 }}
        />
      )}
      <div style={{ margin: '12px 0 16px', padding: 12, border: '1px solid var(--ant-color-border, #f0f0f0)', borderRadius: 8 }}>
        <Typography.Title level={5} style={{ marginTop: 0 }}>使用 keeplus</Typography.Title>
        <p className="hint">
          签发时类型选 cli。下载的是当前这台平台附带的命令，和这台平台的接口一致。下载后执行 chmod +x，并放到 PATH，例如 $HOME/bin。
        </p>
        <Space wrap>
          {KEEPLUS_FILES.map((f) => (
            <Button
              key={f.name}
              type={matched === f.name ? 'primary' : 'default'}
              disabled={Object.keys(keeplus).length > 0 && !keeplus[f.name]?.exists}
              onClick={() => downloadKeeplus(f.name)}
            >
              下载 {f.label}{matched === f.name ? '（本机）' : ''}
            </Button>
          ))}
        </Space>
        {!anyKeeplus ? (
          <p className="hint">本机平台未附带各系统的 keeplus。在本仓库执行 go build -o "$HOME/bin/keeplus" ./cmd/keeplus。</p>
        ) : null}
        {!matched ? <p className="hint">未能识别本机芯片时，请按自己的系统选择上面的文件。</p> : null}
        <p className="hint">在自己的项目目录执行：</p>
        <Typography.Paragraph copyable={{ text: loginCmd }} code>{loginCmd}</Typography.Paragraph>
        <p className="hint">
          命令会提示粘贴刚签发的令牌。验证成功后，令牌保存在本机 ~/.keeplus/config.yaml。Cursor 读取 .cursor/rules/keeplus-query.mdc，Codex 读取项目根目录 AGENTS.md 里的 keeplus 段落。之后在该项目窗口用自然语言提问，两个工具都会按这份说明执行只读查询。SELECT 和 WITH 末尾必须自带 LIMIT。
        </p>
        <p className="hint">
          也可直接使用 keeplus catalog、tables、query、instances、redis、kafka、shell。停用时在本页吊销令牌；管理员在「客户端访问授权」吊销授权后，该用户的全部令牌失效。
        </p>
      </div>
      <div className="toolbar">
        <Input
          allowClear
          placeholder={isAdmin ? '名称、前缀、类型或用户名' : '名称、前缀或类型'}
          value={keyword}
          onChange={(e) => {
            const v = e.target.value
            setKeyword(v)
            if (!v.trim() && appliedKeyword) {
              setAppliedKeyword('')
              setPage(1)
              void load(1, { q: '' })
            }
          }}
          onPressEnter={() => {
            const q = keyword.trim()
            setAppliedKeyword(q)
            setPage(1)
            void load(1, { q })
          }}
          style={{ width: 240 }}
        />
        <Select
          value={statusFilter}
          onChange={(v) => {
            const next = v || ''
            setStatusFilter(next)
            setPage(1)
            void load(1, { status: next })
          }}
          style={{ width: 120 }}
          options={[
            { value: '', label: '全部' },
            { value: 'active', label: '有效' },
            { value: 'expired', label: '已过期' },
            { value: 'revoked', label: '已吊销' },
          ]}
        />
        <Button
          onClick={() => {
            const q = keyword.trim()
            setAppliedKeyword(q)
            setPage(1)
            void load(1, { q })
          }}
        >
          查询
        </Button>
        <Button type="primary" disabled={!status.has_grant} onClick={() => setOpen(true)}>
          签发令牌
        </Button>
        <Button onClick={() => load()}>刷新</Button>
      </div>
      <ResponsiveTable
        rowKey="id"
        loading={loading}
        dataSource={rows}
        pagination={false}
        columns={[
          ...(isAdmin ? [{ title: '用户', dataIndex: 'username', width: 120 }] : []),
          { title: '名称', dataIndex: 'name', width: 120 },
          { title: '前缀', dataIndex: 'token_prefix', width: 160 },
          { title: '类型', dataIndex: 'client_type', width: 100 },
          { title: '范围', dataIndex: 'scopes', width: 100 },
          {
            title: '状态',
            width: 90,
            render: (_: any, r: PatRow) => {
              const st = rowStatus(r)
              if (st === 'revoked') return <Tag>已吊销</Tag>
              if (st === 'expired') return <Tag>已过期</Tag>
              return <Tag color="green">有效</Tag>
            },
          },
          {
            title: '过期',
            dataIndex: 'expires_at',
            width: 220,
            render: (v: string, r: PatRow) => (
              <span>
                {fmtTime(v)}
                {rowStatus(r) === 'expired' ? <Tag style={{ marginLeft: 6 }}>已过期</Tag> : null}
              </span>
            ),
          },
          { title: '最近使用', dataIndex: 'last_used_at', width: 170, render: fmtTime },
          { title: '创建', dataIndex: 'created_at', width: 170, render: fmtTime },
          {
            title: '操作',
            width: 90,
            render: (_: any, r: PatRow) => {
              const mine = !isAdmin || (!!r.user_id && r.user_id === currentUserId())
              if (rowStatus(r) === 'revoked' || !mine) return '-'
              return (
                <Popconfirm title="确认吊销该令牌？" onConfirm={() => revoke(r.id)}>
                  <Button type="link" danger size="small">
                    吊销
                  </Button>
                </Popconfirm>
              )
            },
          },
        ]}
      />
      <Pagination
        style={{ marginTop: 12, textAlign: 'right' }}
        current={page}
        pageSize={pageSize}
        total={total}
        showSizeChanger
        pageSizeOptions={PAT_PAGE_SIZES.map(String)}
        showTotal={(n) => `共 ${n} 条`}
        onChange={(p, ps) => {
          const size = PAT_PAGE_SIZES.includes(ps) ? ps : pageSize
          const next = size === pageSize ? p : 1
          setPageSize(size)
          setPage(next)
          void load(next, { pageSize: size })
        }}
      />
      <Modal title="签发个人访问令牌" open={open} onCancel={() => setOpen(false)} onOk={createPAT} okText="签发">
        <Space direction="vertical" style={{ width: '100%' }} size="middle">
          <Input placeholder="名称" value={name} onChange={(e) => setName(e.target.value)} />
          <Select
            style={{ width: '100%' }}
            value={clientType}
            onChange={setClientType}
            options={[
              { value: 'mcp', label: 'mcp' },
              { value: 'cli', label: 'cli' },
              { value: 'local_ai', label: 'local_ai' },
            ]}
          />
          <InputNumber style={{ width: '100%' }} min={0} placeholder="有效天数" value={days as any} onChange={(v) => setDays(v)} />
        </Space>
      </Modal>
      <Modal
        title="请保存令牌"
        open={!!createdToken}
        onCancel={() => setCreatedToken('')}
        onOk={() => {
          navigator.clipboard?.writeText(createdToken)
          message.success('已复制')
          setCreatedToken('')
        }}
        okText="复制并关闭"
      >
        <Alert type="warning" showIcon message="仅显示一次，关闭后无法再查看明文" style={{ marginBottom: 12 }} />
        <Typography.Paragraph copyable>{createdToken}</Typography.Paragraph>
      </Modal>
    </div>
  )
}
