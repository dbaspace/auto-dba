import { useState } from 'react'
import { Alert, Button, Form, Input, InputNumber, Space, Tag, Typography, theme } from 'antd'
import { ApartmentOutlined, MailOutlined, MessageOutlined, SafetyCertificateOutlined, UserOutlined } from '@ant-design/icons'
import { clientApplication, sourceError, sourceList, type ClientDraft, type ClientOptions, type ClientRequest } from './clientApplication'
import './ClientAccessForm.css'

export default function ClientAccessForm({ options, draft, onChange, submitting, onSubmit }: {
  options: ClientOptions
  draft: ClientDraft
  onChange: (draft: ClientDraft) => void
  submitting: boolean
  onSubmit: (request: ClientRequest) => void
}) {
  const { token } = theme.useToken()
  const { days, reason, customSources } = draft
  const { defaults, destinations, active_pat_count: count } = options
  const [touched, setTouched] = useState(false)
  const blocked = !options.preview_version && options.blocked?.startsWith('已有有效授权')
    ? '当前服务版本还不支持已有授权的用户再次申请，请联系管理员更新后端服务。'
    : /审核人模版|没有可用审核人|全局模版/.test(options.blocked || '')
      ? '审核配置不完整，请联系平台管理员。' : options.blocked
  const request = clientApplication(options, reason, days, customSources)
  const invalidSource = sourceError(customSources)
  const base = sourceList(defaults?.source_cidrs)
  const extra = invalidSource ? [] : sourceList(customSources).filter((s) => !base.includes(s))
  return (
    <Form className="client-access-form" layout="vertical" disabled={submitting}
      onFinish={() => { if (request && !submitting) onSubmit(request) }}>
      <div className="ca-identity">
        <Space><Typography.Text type="secondary"><UserOutlined /> 申请人</Typography.Text><strong>{options.username || '-'}</strong></Space>
        <Space><Typography.Text type="secondary"><ApartmentOutlined /> 申请租户</Typography.Text><strong>{options.tenant || '-'}</strong></Space>
      </div>
      <div className="ca-body">
        <div className="ca-inputs">
          <Form.Item required label="申请原因" htmlFor="client-apply-reason">
            <Input.TextArea id="client-apply-reason" showCount rows={3} maxLength={1000} value={reason}
              onChange={(e) => onChange({ ...draft, reason: e.target.value })}
              placeholder="请说明使用本地 AI、CLI 或 MCP 查询的具体场景。请勿填写密码、密钥或令牌。" />
          </Form.Item>
          <Form.Item required label="有效天数" htmlFor="client-apply-days"
            extra="从开通时起算，授权与新令牌同时到期。">
            <Space wrap>
              <InputNumber<number> id="client-apply-days" min={1} max={90} step={1} value={days}
                onChange={(value) => onChange({ ...draft, days: value })} />
              <span>天</span>
              <Typography.Text type="secondary">可申请 1 至 90 天</Typography.Text>
            </Space>
          </Form.Item>
          <Form.Item label="自定义来源地址（选填）" htmlFor="client-apply-sources"
            validateStatus={touched && invalidSource ? 'error' : undefined}
            help={touched && invalidSource ? invalidSource : undefined}
            extra="多个 IP 或 CIDR 网段用逗号或换行分隔。默认地址始终保留。">
            <Input.TextArea id="client-apply-sources" rows={2} value={customSources} spellCheck={false}
              onBlur={() => setTouched(true)} onChange={(e) => onChange({ ...draft, customSources: e.target.value })}
              placeholder="例如 192.0.2.15，10.20.0.0/16" />
          </Form.Item>
        </div>
        {defaults?.scopes && (
          <aside className="ca-access" style={{ background: token.colorFillQuaternary, borderColor: token.colorBorderSecondary }}>
            <h3><SafetyCertificateOutlined style={{ color: token.colorPrimary }} />访问权限</h3>
            <dl>
              <div><dt>访问范围</dt><dd><Tag color="blue">查询</Tag>{defaults.scopes}</dd></div>
              <div><dt>查询配额</dt><dd>同时 {defaults.query_concurrency} 条，单条超时 {defaults.query_timeout_sec} 秒</dd></div>
              <div><dt>来源地址</dt><dd className="ca-sources">
                {extra.map((source) => <div key={source}>{source} <Tag color="blue">自定义</Tag></div>)}
                {base.map((source) => <div key={source}>{source} <Tag>默认</Tag></div>)}
              </dd></div>
              <div><dt>可访问数据</dt><dd>仅可查询本人在各有效租户中已有权限的资源，不增加库表权限。</dd></div>
            </dl>
          </aside>
        )}
        <div className="ca-notify">
          {!!destinations?.length && (
            <Form.Item label="令牌通知" extra="终审通过后，系统会向每个已核实的个人渠道发送个人访问令牌和 MCP 配置模板。聊天记录或邮件可能保留副本，请妥善保管，勿转发。">
              <Space wrap size={[18, 6]}>
                {destinations.map((route) => (
                  <span key={route}>{route.startsWith('邮件') ? <MailOutlined /> : <MessageOutlined />} {route}</span>
                ))}
              </Space>
            </Form.Item>
          )}
          {count != null && count > 0 && (
            <Alert type="warning" showIcon
              message={`你还有 ${count} 枚有效的个人访问令牌`}
              description={`为避免多枚令牌同时有效，建议先到「我的访问令牌」吊销不再使用的令牌。${blocked ? '' : '你仍可继续提交，'}系统不会自动吊销旧令牌。`} />
          )}
          {count === null && !blocked && <Typography.Text type="secondary">暂时无法确认令牌状态，可在「我的访问令牌」中核对。</Typography.Text>}
        </div>
      </div>
      <div className="ca-actions">
        <Button type="primary" htmlType="submit" disabled={!request} loading={submitting}>提交</Button>
        {blocked && <Typography.Text type={blocked.startsWith('已有待审工单') ? 'secondary' : 'danger'} role="status">{blocked}</Typography.Text>}
      </div>
    </Form>
  )
}
