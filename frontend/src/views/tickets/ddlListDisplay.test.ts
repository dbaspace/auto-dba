import { afterEach, expect, it, vi } from 'vitest'
import { ddlPageSizeKey, ddlPageSizes, ddlStatusOptions, readDdlPageSize, saveDdlPageSize } from './ddlListDisplay'

afterEach(() => vi.unstubAllGlobals())

it('按用户和工作租户保存主表条数，不向其他账号、租户或缺少身份的会话复用', () => {
  const storage = new Map<string, string>()
  vi.stubGlobal('window', { localStorage: {
    getItem: (key: string) => storage.get(key) ?? null,
    setItem: (key: string, value: string) => storage.set(key, value),
  } })
  const user = { id: 'u1', tenant_id: 'A', current_tenant: { id: 'B' } }
  const key = ddlPageSizeKey(user)
  expect(readDdlPageSize(key)).toBe(10)
  expect(ddlPageSizes).toEqual([10, 30, 50, 100, 200])
  for (const size of ddlPageSizes) {
    saveDdlPageSize(key, size)
    expect(readDdlPageSize(ddlPageSizeKey({ id: 'u1', tenant_id: 'B' }))).toBe(size)
  }
  saveDdlPageSize(key, 20)
  saveDdlPageSize(ddlPageSizeKey({ id: 'u1' }), 50)
  saveDdlPageSize(ddlPageSizeKey({ tenant_id: 'A' }), 50)
  expect([...storage.values()]).toEqual(['200'])
  expect(readDdlPageSize(ddlPageSizeKey({ ...user, id: 'u2' }))).toBe(10)
  expect(readDdlPageSize(ddlPageSizeKey({ ...user, current_tenant: undefined }))).toBe(10)
  for (const bad of ['20', '0', '050', '30.0', '300', 'abc']) {
    storage.set(key!, bad)
    expect(readDdlPageSize(key)).toBe(10)
  }
})

it('浏览器禁用存储时以 10 条启动，保存偏好失败也不抛出异常', () => {
  vi.stubGlobal('window', { get localStorage() { throw new Error('denied') } })
  expect(readDdlPageSize('test')).toBe(10)
  expect(() => saveDdlPageSize('test', 200)).not.toThrow()
})

it('优先展示待处理状态，并保留人工结论、新状态与已选零结果状态', () => {
  const counts = { 已上线: 200, 未上线: 4, 待核实: 2, 待提交生产单: 74, 执行失败: 10, 新状态: 1 }
  const expected = ['', '待提交生产单', '待核实', '待审批', '执行失败', '已上线', '新状态', '未上线']
  expect(ddlStatusOptions(counts, '待审批')).toEqual(expected)
  expect(ddlStatusOptions(Object.fromEntries(Object.entries(counts).reverse()), '待审批')).toEqual(expected)
  expect(ddlStatusOptions({ 待核实: 0 }, '待核实')).toEqual(['', '待核实'])
  expect(ddlStatusOptions({}, '')).toEqual([''])
})
