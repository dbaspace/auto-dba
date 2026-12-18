import { expect, it } from 'vitest'
import { draftSelection, serviceEdits } from './logicalSelection'
const dbs = ['a', 'b', 'c'].map((id) => ({ id, db: 'orders_' + id, env: 'test', engine: 'postgres', name: 'pg' }))
const group = {
  id: 'one',
  engine: 'postgres',
  name: 'orders',
  services: ['s', 'other'],
  members: ['a', 'b'],
  revision: 2,
}
const second = { ...group, id: 'two', members: ['c'], services: ['other'] }
it('预选多个同类型库并保留原有成员和服务', () => {
  expect(draftSelection(dbs, [group], ['a', 'c'])).toEqual({ ...group, members: ['a', 'b', 'c'] })
  expect(draftSelection(dbs, [], ['a', 'b'])).toMatchObject({ members: ['a', 'b'], services: [] })
})
it('拒绝失效、混合类型和已分属不同逻辑库的选择', () => {
  expect(typeof draftSelection(dbs, [], ['missing'])).toBe('string')
  expect(typeof draftSelection([dbs[0], { ...dbs[1], engine: 'mysql' }], [], ['a', 'b'])).toBe('string')
  expect(typeof draftSelection(dbs, [group, second], ['a', 'c'])).toBe('string')
})
it('仅提交目标服务发生变化的关联及原始版本', () => {
  expect(serviceEdits([group, second], 's', ['one'])).toEqual([])
  expect(serviceEdits([group, second], 's', ['two'])).toEqual([
    { id: 'one', revision: 2, linked: false },
    { id: 'two', revision: 2, linked: true },
  ])
})
