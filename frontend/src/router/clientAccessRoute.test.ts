import { createElement } from 'react'
import { renderToPipeableStream, renderToStaticMarkup } from 'react-dom/server'
import { expect, it, vi } from 'vitest'
import { ClientAccessApply } from './lazyPages'
import { PAGE_ROUTES } from '../constants/routes'

vi.mock('../api/request', () => ({ default: { get: vi.fn(), post: vi.fn() } }))
vi.mock('../store', () => ({
  useAppSelector: (select: (state: unknown) => unknown) =>
    select({ auth: { user: {} }, tabs: { activeKey: '/ops/client-access-apply' } }),
}))

it('loads the client access page through the same lazy route as the ticket menu', async () => {
  expect(PAGE_ROUTES).toContainEqual({ path: '/ops/client-access-apply', title: '客户端访问申请' })
  const page = createElement(ClientAccessApply)
  await new Promise<void>((resolve, reject) => {
    renderToPipeableStream(page, { onAllReady: resolve, onError: reject })
  })
  const html = renderToStaticMarkup(page)
  expect(html).toContain('client-access-apply')
  expect(html).not.toContain('ant-card-head')
  expect(html).toContain('aria-label="客户端访问申请"')
})

it('supports the old clientAccessApply module requested by an already open tab', async () => {
  const previousURL = '/src/views/tickets/clientAccessApply.ts'
  const cached = await import(/* @vite-ignore */ previousURL)
  expect(renderToStaticMarkup(createElement(cached.default))).toContain('client-access-apply')
  expect(cached.clientApplication).toBe((await import('../views/tickets/clientApplication')).clientApplication)
})
