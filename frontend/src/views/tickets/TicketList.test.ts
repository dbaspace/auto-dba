import { createElement } from 'react'
import { renderToStaticMarkup } from 'react-dom/server'
import { expect, it, vi } from 'vitest'
import TicketList from './TicketList'
import { formatTicketTime } from './ticketTime'

vi.mock('../../api/request', () => ({ default: { get: vi.fn() } }))
const auth = vi.hoisted(() => ({ user: { impersonating: false, platform_admin: false } }))
vi.mock('../../store', () => ({
  useAppSelector: (select: (state: object) => unknown) => select({ auth, tabs: { activeKey: '/ops/tickets' } }),
}))
vi.mock('react-router-dom', () => ({
  useNavigate: () => vi.fn(), useSearchParams: () => [new URLSearchParams()],
  useLocation: () => ({ pathname: '/ops/tickets', search: '' }),
}))
vi.mock('../../components/ResponsiveTable', () => ({
  default: ({ columns }: { columns: { dataIndex: string; render: (v: string, row: object) => string }[] }) => {
    const column = columns.find((c) => c.dataIndex === 'created_at')!
    return ['2026-12-24T11:33:38Z', '2026-12-24T19:33:38+08:00', '2026-12-24T16:05:00Z',
      '2026-12-24 11:33:38', 'invalidZ', ''].map((v) => column.render(v, { created_at: v })).join('|')
  },
}))

it('formats the shared creation column once, with local offset, preserving legacy and invalid values', () => {
  const html = renderToStaticMarkup(createElement(TicketList))
  const local = formatTicketTime('2026-12-24T11:33:38Z')
  expect(html).toContain([local, local, formatTicketTime('2026-12-24T16:05:00Z'),
    '2026-12-24 11:33:38（未记录时区）', 'invalidZ', '-'].join('|'))
  if (new Date('2026-12-24T11:33:38Z').getTimezoneOffset() === -480) {
    expect(local).toBe('2026-12-24 19:33:38 UTC+08:00')
    expect(html).toContain('2026-12-25 00:05:00 UTC+08:00')
  }
  if (new Date('2026-12-24T11:33:38Z').getTimezoneOffset() === 0) {
    expect(local).toBe('2026-12-24 11:33:38 UTC+00:00')
  }
})

it('仅客户端代审的租户模式保留工单查询并隐藏其他类型提单操作', () => {
  try {
    auth.user.impersonating = true
    const html = renderToStaticMarkup(createElement(TicketList))
    expect(html).toContain('客户端访问申请')
    expect(html).not.toMatch(/DDL 提单|DML 提单|DQL 导出|DDL 版本管理/)
    auth.user.platform_admin = true
    expect(renderToStaticMarkup(createElement(TicketList))).toContain('DDL 提单')
  } finally {
    auth.user.impersonating = false
    auth.user.platform_admin = false
  }
})
