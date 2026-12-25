import { useEffect, useRef } from 'react'
import { Alert, Button, Card, Descriptions, Space, Tag, Typography, theme } from 'antd'
import { ArrowRightOutlined } from '@ant-design/icons'
import './ClientAccessTicket.css'
import type { ClientDefaults } from './clientApplication'
import { formatTicketTime } from './ticketTime'

interface ClientTicket {
  ticket_no: string
  status: string
  created_at: string
  tenant_name?: string
  tenant_id: string
  submitter_name: string
  reject_reason?: string
  exec: {
    defaults: ClientDefaults
    existing_grant_count?: number
    self_review_stages?: boolean[]
    custom_source_cidrs?: string
    days: number
    reason: string
    can_cancel: boolean
    read_only?: boolean
    reviewed_at: string[]
    flow: {
      template_name: string
      current: number
      rejected_by?: string
      stages: { title: string; assignee: string; approved_by?: string }[]
    }
    grant_status: string
    token_status: string
    result?: {
      issued_at: string
      expires_at: string
      delivery: string
      attempts?: { at: string; channel?: string; code: string }[]
    }
  }
}

const status: Record<string, string> = {
  pending: '待审批', rejected: '已驳回', canceled: '已撤销', executed: '已开通 · 令牌已签发',
  active: '有效', revoked: '已吊销', expired: '已过期', inactive: '已失效',
}
const delivery: Record<string, string> = {
  pending: '待发送', sent: '已发送（渠道已受理）', failed: '通知失败 · 本次令牌已吊销', unknown: '发送结果待确认',
}
const attemptLabel: Record<string, string> = {
  sender_panic: '投递异常', queue_timeout: '投递等待超时',
  sent: '已受理', failed: '未受理', unknown: '结果待确认',
  recipient_or_token_inactive: '收件身份或令牌不可用', confirmation_timeout: '确认超时',
}

function ReviewLine({ view, ticketStatus }: { view: ClientTicket['exec']; ticketStatus: string }) {
  const { token } = theme.useToken()
  const { flow } = view
  const line = useRef<HTMLOListElement>(null)
  const geometry = useRef('')
  useEffect(() => {
    const container = line.current
    const current = container?.querySelector<HTMLElement>('[aria-current="step"]')
    if (!container || !current) return
    const reveal = () => {
      const left = current.offsetLeft
      // 保活页签切换、容器缩放及上一级补入时间都会改变位置。轮询内容未变时保留手动滚动位置。
      const next = [flow.current, container.clientWidth, left, current.offsetWidth].join(':')
      if (geometry.current === next) return
      geometry.current = next
      if (left < container.scrollLeft || left + current.offsetWidth > container.scrollLeft + container.clientWidth) {
        container.scrollLeft = Math.max(0, left - Math.max(0, (container.clientWidth - current.offsetWidth) / 2))
      }
    }
    reveal()
    if (typeof ResizeObserver === 'undefined') return
    const observer = new ResizeObserver(reveal)
    observer.observe(container)
    observer.observe(current)
    return () => observer.disconnect()
  }, [flow, ticketStatus])

  return (
    <ol className="client-review-line" ref={line} aria-label="审核流程">
      {flow.stages.map((s, i) => {
        const current = flow.current === i
        const pending = current && ticketStatus === 'pending'
        const rejected = current && ticketStatus === 'rejected'
        const actual = rejected ? flow.rejected_by : s.approved_by
        const proxy = actual && actual !== s.assignee
        const label = rejected ? '已驳回' : s.approved_by ? '已通过' : pending ? '待审批' : '未审批'
        const color = rejected ? token.colorError : s.approved_by ? token.colorSuccess : pending ? token.colorPrimary : token.colorTextSecondary
        return (
          <li key={i} aria-current={pending ? 'step' : undefined}>
            {i > 0 && <ArrowRightOutlined aria-hidden style={{ color: token.colorTextQuaternary }} />}
            <span className="client-review-dot" style={{ color }} />
            <strong>{s.title}</strong>
            <span>{proxy ? `指定 ${s.assignee}` : s.assignee}</span>
            {proxy && <span>实际审批 {actual}</span>}
            {view.self_review_stages?.[i] && !proxy && <Tag color="blue" style={{ marginInlineEnd: 0 }}>本人审批</Tag>}
            <span style={{ color }}>{label}</span>
            {view.reviewed_at[i] && <Typography.Text type="secondary">{formatTicketTime(view.reviewed_at[i])}</Typography.Text>}
          </li>
        )
      })}
    </ol>
  )
}

export default function ClientAccessTicket({ item, canApprove, acting, act }: {
  item: ClientTicket
  canApprove: boolean
  acting: boolean
  act: (action: string) => void
}) {
  const view = item.exec
  if (!view?.flow) return <Alert type="warning" message="申请详情暂不可用，请刷新后重试。" />
  const { defaults, flow, result } = view
  const customSources = new Set(view.custom_source_cidrs?.split('\n'))
  const pending = item.status === 'pending'
  return (
    <Card title={`客户端访问申请 · ${item.ticket_no}`} extra={<Tag color={pending ? 'processing' : result ? 'success' : 'default'}>{status[item.status]}</Tag>}>
      {view.read_only && (
        <Alert type="info" showIcon style={{ marginBottom: 16 }} message="当前租户模式下仅可查看。" />
      )}
      <Descriptions bordered size="small" column={{ xs: 1, md: 2 }}>
        <Descriptions.Item label="申请人">{item.submitter_name}</Descriptions.Item>
        <Descriptions.Item label="申请租户">{item.tenant_name || item.tenant_id}</Descriptions.Item>
        <Descriptions.Item label="提交时间">{formatTicketTime(item.created_at)}</Descriptions.Item>
        <Descriptions.Item label="有效天数">开通后 {view.days} 天</Descriptions.Item>
        {!!view.existing_grant_count && (
          <Descriptions.Item label="申请时已有授权" span="filled">
            {view.existing_grant_count} 份。本单通过后单独开通并签发新令牌，不会自动吊销其他令牌。
          </Descriptions.Item>
        )}
        <Descriptions.Item label="申请原因" span="filled"><span style={{ whiteSpace: 'pre-wrap', overflowWrap: 'anywhere' }}>{view.reason}</span></Descriptions.Item>
        <Descriptions.Item label="来源地址">
          {defaults.source_cidrs.split('\n').map((source) => (
            <div key={source} style={{ overflowWrap: 'anywhere' }}>
              {source}{customSources.has(source) && <Tag color="blue" style={{ marginLeft: 8 }}>自定义</Tag>}
            </div>
          ))}
        </Descriptions.Item>
        <Descriptions.Item label="默认配额">同时 {defaults.query_concurrency} 条，单条超时 {defaults.query_timeout_sec} 秒</Descriptions.Item>
        <Descriptions.Item label="访问范围" span="filled">查询（{defaults.scopes}），限本人在各有效租户中已有权限的资源。</Descriptions.Item>
        {item.reject_reason && <Descriptions.Item label={item.status === 'canceled' ? '撤销原因' : '驳回原因'} span="filled">{item.reject_reason}</Descriptions.Item>}
      </Descriptions>
      <Typography.Title level={5} style={{ marginTop: 24 }}>审核流程 · {flow.template_name}</Typography.Title>
      <ReviewLine view={view} ticketStatus={item.status} />
      {pending && !view.read_only && (
        <>
          <Alert showIcon type="info" message="终审通过后，系统会自动开通授权并签发个人访问令牌，再通过申请人已核实的 Lark 私聊和邮箱发送令牌及 MCP 配置模板。" />
          <Space style={{ marginTop: 16 }}>
            {view.can_cancel && <Button loading={acting} onClick={() => act('cancel')}>取消流程</Button>}
            {canApprove && <>
              <Button danger loading={acting} onClick={() => act('reject')}>驳回</Button>
              <Button type="primary" loading={acting} onClick={() => act('approve')}>通过</Button>
            </>}
          </Space>
        </>
      )}
      {result && (
        <>
          <Descriptions title="开通与通知" column={{ xs: 1, md: 2 }} bordered size="small">
            <Descriptions.Item label="签发时间">{formatTicketTime(result.issued_at)}</Descriptions.Item>
            <Descriptions.Item label="到期时间">{formatTicketTime(result.expires_at)}</Descriptions.Item>
            <Descriptions.Item label="当前授权">{status[view.grant_status] || '暂不可用'}</Descriptions.Item>
            <Descriptions.Item label="自动签发的令牌">{status[view.token_status] || '暂不可用'}</Descriptions.Item>
            <Descriptions.Item label="个人通知" span="filled">
              {delivery[result.delivery] || '待处理'}
              {result.attempts?.map((a, i) => (
                <div key={i}>{formatTicketTime(a.at)}　{a.channel === 'lark' ? 'Lark 私聊' : a.channel === 'email' ? '邮件' : ''} {attemptLabel[a.code]}</div>
              ))}
            </Descriptions.Item>
          </Descriptions>
          {result.delivery === 'failed' && view.grant_status === 'active' && (
            <Alert type="warning" showIcon message="授权仍然有效。申请人可在「我的访问令牌」重新签发，无需重新申请。" />
          )}
          {result.delivery === 'unknown' && <Alert type="info" message="签发后 10 分钟仍未确认受理，系统将吊销本次令牌。" />}
        </>
      )}
    </Card>
  )
}
