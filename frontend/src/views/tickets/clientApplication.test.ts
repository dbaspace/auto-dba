import { describe, expect, it } from 'vitest'
import { createElement } from 'react'
import { renderToStaticMarkup } from 'react-dom/server'
import { pathAllowed } from '../../constants/routes'
import { clientApplication, clientFailureMessage, waitingForDelivery, type ClientOptions } from './clientApplication'
import ClientAccessTicket from './ClientAccessTicket'
import ClientAccessForm from './ClientAccessForm'

const options: ClientOptions = {
  username: 'requester', tenant: 'A', preview_version: 'preview', template_name: '全局审核',
  stages: [{ title: '负责人', approvers: ['reviewer'] }], destinations: ['Lark ***'],
  defaults: { scopes: 'query', source_cidrs: '61.49.49.50\n10.110.0.0/16', query_concurrency: 2, query_timeout_sec: 18 },
}

describe('客户端访问申请', () => {
  it('requires the exact menu path and preserves existing menus', () => {
    const path = '/ops/client-access-apply'
    expect(pathAllowed(path, [])).toBe(false)
    expect(pathAllowed(path, ['/ops', '/ops/tickets', '/ops/cloud-apply'])).toBe(false)
    expect(pathAllowed(path, [path])).toBe(true)
    expect(pathAllowed('/ops/cloud-apply', [])).toBe(true)
  })
  describe('reapplication', () => {
    const current = { ...options, username: 'admin', existing_grant_count: 1, current_expires_at: '2027-02-07T11:26:54Z' }
    const draft = { days: 30, reason: '本地查询', customSources: '' }
    const form = (opts: ClientOptions) => renderToStaticMarkup(createElement(ClientAccessForm, {
      options: opts, draft, submitting: false, onChange: () => {}, onSubmit: () => {},
    }))
    it('shows all verified destinations for the token and MCP template', () => {
      const destinations = ['Lark 私聊 ***1234', '邮件 ***@example.invalid']
      for (const routes of [destinations, destinations.slice(0, 1), destinations.slice(1)]) {
        const html = form({ ...current, destinations: routes })
        for (const destination of destinations) expect(html.includes(destination)).toBe(routes.includes(destination))
        expect(html).toContain('个人访问令牌和 MCP 配置模板')
        expect(html).not.toMatch(/备用|mcpServers|X-Keeplus-Token|<button[^>]+disabled/)
      }
    })
    it('warns about usable personal tokens without blocking or changing the submission', () => {
      const active = { ...current, active_pat_count: 2 }
      const html = form(active)
      expect(html).toContain('2 枚有效的个人访问令牌')
      expect(html).toContain('先到「我的访问令牌」吊销')
      expect(html).toContain('仍可继续提交')
      expect(html).not.toMatch(/reviewer|审核流程|全局审核|审批流程|combobox/)
      expect(html).toContain('本地查询')
      expect(html).toContain('client-apply-days')
      expect(html).toMatch(/<button[^>]+type="submit"/)
      expect(html).not.toMatch(/<button[^>]+disabled/)
      expect(clientApplication(active, draft.reason, draft.days, draft.customSources)).toEqual({
        days: 30, reason: '本地查询', preview_version: 'preview',
      })
    })
    it('removes the warning after the last PAT is revoked even though the grant remains active', () => {
      for (const count of [0, undefined]) {
        const after = { ...current, active_pat_count: count }
        const html = form(after)
        expect(html).not.toMatch(/吊销|有效授权|2027-02-07|有效的个人访问令牌/)
        expect(html).toContain('<textarea')
        expect(html).not.toMatch(/<button[^>]+disabled/)
        expect(clientApplication(after, draft.reason, draft.days, draft.customSources)).toEqual(
          clientApplication({ ...current, active_pat_count: 1 }, draft.reason, draft.days, draft.customSources),
        )
      }
    })
    it('allows submission if the optional token count is unavailable', () => {
      const html = form({ ...current, active_pat_count: null })
      expect(html).toContain('暂时无法确认令牌状态')
      expect(html).not.toMatch(/<button[^>]+disabled/)
    })
    it('keeps the form visible for pending tickets and explains a legacy server response', () => {
      const blocked = form({ ...current, active_pat_count: 1, blocked: '已有待审工单 T2' })
      expect(blocked).toContain('已有待审工单 T2')
      expect(blocked).toContain('<textarea')
      expect(blocked).not.toContain('仍可继续提交')
      expect(blocked).toMatch(/<button[^>]+disabled/)
      const legacy = form({ ...current, blocked: '已有有效授权，到期时间为 2027-02-07T11:26:54Z。', preview_version: undefined })
      expect(legacy).toContain('更新后端服务')
      expect(legacy).toContain('<textarea')
      expect(legacy).not.toContain('2027-02-07')
    })
  })
  it('requires no reviewer data and never submits a manual assignment', () => {
    const multi = { ...options, stages: [...options.stages!, { title: '复核', approvers: ['alice', 'bob'] }] }
    const draft = { days: 90, reason: ' 查询 ', customSources: '' }
    for (const opts of [multi, { ...options, stages: undefined, template_name: undefined }]) {
      expect(clientApplication(opts, draft.reason, 90)).toEqual({ days: 90, reason: '查询', preview_version: 'preview' })
      const html = renderToStaticMarkup(createElement(ClientAccessForm, {
        options: opts, draft, submitting: false, onChange: () => {}, onSubmit: () => {},
      }))
      expect(html).not.toMatch(/审核流程|审批流程|全局审核|负责人|复核|alice|bob|combobox|<button[^>]+disabled/)
    }
    for (const n of [null, 0, 91, 1.5]) expect(clientApplication(options, '查询', n)).toBeNull()
    expect(clientApplication(options, ' ', 1)).toBeNull()
    expect(clientApplication({ ...options, blocked: '待审' }, '查询', 1)).toBeNull()
    expect(clientApplication({ ...options, destinations: [] }, '查询', 1)).toBeNull()
  })
  it('hides incomplete approval configuration and keeps a concise blocking reason', () => {
    expect(clientFailureMessage('「一级审批」没有可用审核人，请联系平台管理员')).toBe('审核配置不完整，请联系平台管理员。')
    expect(clientFailureMessage('审核人模版已变更，请刷新后重新确认')).toContain('刷新后重新确认')
    expect(clientFailureMessage('您不能审核自己的申请，请联系管理员在同一级补充其他审核人。')).toContain('同一级')
    const html = renderToStaticMarkup(createElement(ClientAccessForm, {
      options: { ...options, blocked: '「dba」没有可用审核人，请联系平台管理员' },
      draft: { reason: '查询', days: 10, customSources: '' }, submitting: false, onChange: () => {}, onSubmit: () => {},
    }))
    expect(html).toContain('审核配置不完整')
    expect(html).not.toMatch(/dba|reviewer|全局审核|ant-alert-warning/)
    expect(html).toMatch(/<button[^>]+disabled/)
  })
  it.each([
    ['review_self_only', '您不能审核自己的申请，请联系管理员在同一级补充其他审核人'],
    ['review_unavailable', '当前审核人员不可用'],
    ['review_not_configured', '当前租户尚未配置可用的审核流程'],
    ['review_invalid', '请联系平台管理员检查模版绑定和审核级别'],
    ['review_read_failed', '审核配置读取失败，请稍后重试'],
    ['future_code', '审核配置不完整'],
  ])('only renders the safe hint for %s and blocks stale previews', (blocked_code, hint) => {
    const draft = { reason: '查询数据库', days: 90, customSources: '192.0.2.8' }
    const render = (opts: ClientOptions) => renderToStaticMarkup(createElement(ClientAccessForm, {
      options: opts, draft, submitting: false, onChange: () => {}, onSubmit: () => {},
    }))
    for (const blocked of ['「一级审批」没有可用审核人，ai-supply', undefined]) {
      const opts = { ...options, blocked_code, blocked }
      const html = render(opts)
      expect(html).toContain(hint)
      expect(html).not.toMatch(/一级审批|ai-supply|全局审核|reviewer|负责人|审批流程/)
      expect(html).toMatch(/<button[^>]+disabled/)
      expect(clientApplication(opts, draft.reason, draft.days)).toBeNull()
    }
    const html = render(options)
    expect(html).toContain(draft.reason)
    expect(html).toContain(draft.customSources)
    expect(html).not.toMatch(/<button[^>]+disabled/)
  })
  it('previews added and fixed addresses while posting only the optional user input', () => {
    const customSources = ' 192.0.2.7，2001:db8::/32\n192.0.2.7 '
    const draft = { days: 14, reason: '查询', customSources }
    const html = renderToStaticMarkup(createElement(ClientAccessForm, {
      options, draft, submitting: false, onChange: () => {}, onSubmit: () => {},
    }))
    const summary = html.split('<aside')[1].split('</aside>')[0]
    for (const ip of ['192.0.2.7', '2001:db8::/32', '61.49.49.50', '10.110.0.0/16']) expect(summary.split(ip)).toHaveLength(2)
    expect(clientApplication(options, '查询', 14, customSources)).toEqual({
      days: 14, reason: '查询', preview_version: 'preview', custom_source_cidrs: '192.0.2.7\n2001:db8::/32',
    })
    for (const invalid of ['bad', '192.0.2.1,abc', '256.0.1.1', ',,', '0.0.0.0', '10.0.0.0/0', '::/0', '::1/129', '192.0.2.1/33']) {
      expect(clientApplication(options, '查询', 14, invalid)).toBeNull()
    }
  })
  it('keeps all four stages on a single ordered track and removes write actions in tenant mode', () => {
    const stages = ['安全员', 'dba', '运维', '主管'].map((title, i) =>
      ({ title, assignee: i ? 'admin' : 'chenjiachi', approved_by: i ? '' : 'chenjiachi' }))
    const render = (status: string) => renderToStaticMarkup(createElement(ClientAccessTicket, {
      item: {
        status, ticket_no: 'T1', created_at: '', tenant_id: 'A', submitter_name: 'admin',
        exec: {
          defaults: options.defaults, days: 90, reason: '测试', read_only: true, can_cancel: true,
          reviewed_at: ['2026-12-24T11:33:38Z', '', '', ''], self_review_stages: [false, true, true, true],
          flow: { template_name: 'ai', current: 1, stages }, grant_status: '', token_status: '',
        },
      }, canApprove: true, acting: false, act: () => {},
    }))
    const html = render('pending')
    expect(html).toContain('租户模式下仅可查看')
    expect(html).not.toMatch(/<button|ant-timeline/)
    expect(html.match(/client-review-line/g)).toHaveLength(1)
    expect(html.match(/<li[ >]/g)).toHaveLength(4)
    expect(html.match(/本人审批/g)).toHaveLength(3)
    expect(html.match(/aria-current="step"/g)).toHaveLength(1)
    expect(html).toMatch(/安全员.*chenjiachi.*已通过.*UTC.*dba.*待审批.*运维.*未审批.*主管/)
    expect(render('rejected')).toContain('已驳回')
    for (const status of ['executed', 'rejected', 'canceled']) expect(render(status)).not.toContain('aria-current="step"')
  })
  it('保留原指派并区分实际通过人和驳回人', () => {
    const render = (status: string) => renderToStaticMarkup(createElement(ClientAccessTicket, {
      item: {
        status, ticket_no: 'T1', created_at: '', tenant_id: 'A', submitter_name: 'admin',
        exec: {
          defaults: options.defaults, days: 7, reason: '查询', can_cancel: false,
          reviewed_at: ['then', ''], self_review_stages: [true, false],
          flow: { template_name: 'ai', current: 1, rejected_by: status === 'rejected' ? 'admin' : '',
            stages: [{ title: '安全员', assignee: 'admin', approved_by: 'alice' }, { title: '复核', assignee: 'bob' }] },
          grant_status: '', token_status: '',
        },
      }, canApprove: true, acting: false, act: () => {},
    }))
    expect(render('pending')).toMatch(/指定 admin.*实际审批 alice.*已通过/)
    expect(render('pending')).not.toContain('本人审批')
    expect(render('pending').match(/<button/g)).toHaveLength(2)
    expect(render('rejected')).toMatch(/指定 bob.*实际审批 admin.*已驳回/)
    expect(render('rejected')).not.toContain('<button')
  })
  it('displays grant and PAT outcomes separately, without SQL or execution controls', () => {
    const item = {
      status: 'executed', issue_type: 'client_access_apply', ticket_no: 'T1', created_at: '', tenant_id: 'A', submitter_name: 'requester',
      exec: {
        defaults: { ...options.defaults, source_cidrs: '192.0.2.7\n' + options.defaults.source_cidrs },
        custom_source_cidrs: '192.0.2.7', self_review_stages: [true], existing_grant_count: 1, days: 30, reason: '测试查询', can_cancel: false, reviewed_at: [''],
        flow: { template_name: '流程', current: 0, stages: [{ title: '负责人', assignee: 'reviewer', approved_by: 'reviewer' }] },
        grant_status: 'active', token_status: 'revoked', result: { issued_at: '', expires_at: '', delivery: 'failed' },
      },
    }
    const html = renderToStaticMarkup(createElement(ClientAccessTicket, { item, canApprove: true, acting: false, act: () => {} }))
    const pending = { ...item, status: 'pending', exec: { ...item.exec, can_cancel: true, result: undefined } }
    const self = renderToStaticMarkup(createElement(ClientAccessTicket, {
      item: pending, canApprove: true, acting: false, act: () => {},
    }))
    expect(self.match(/<button/g)).toHaveLength(3)
    expect(self).toContain('MCP 配置模板')
    const partial = renderToStaticMarkup(createElement(ClientAccessTicket, {
      item: { ...item, exec: { ...item.exec, token_status: 'active', result: {
        ...item.exec.result, delivery: 'sent',
        attempts: [{ at: '', channel: 'lark', code: 'sent' }, { at: '', channel: 'email', code: 'failed' }],
      } } },
      canApprove: false, acting: false, act: () => {},
    }))
    expect(partial).toMatch(/Lark 私聊 已受理.*邮件 未受理/)
    expect(partial).not.toMatch(/已吊销|mcpServers|X-Keeplus-Token/)
    const otherStage = renderToStaticMarkup(createElement(ClientAccessTicket, {
      item: pending, canApprove: false, acting: false, act: () => {},
    }))
    expect(otherStage.match(/<button/g)).toHaveLength(1)
    expect(html).toContain('本人审批')
    expect(html).toContain('自定义')
    expect(html).toContain('192.0.2.7')
    expect(html).toContain('61.49.49.50')
    expect(html).toContain('申请时已有授权')
    expect(html).toContain('授权仍然有效')
    expect(html).toContain('本次令牌已吊销')
    expect(html).not.toMatch(/SQL|执行|<button/)
    expect(waitingForDelivery(item)).toBe(false)
    item.exec.result.delivery = 'unknown'
    expect(waitingForDelivery(item)).toBe(true)
  })
})
