import { describe, expect, it } from 'vitest'
import { currentExecLine, finishedInstanceIDs } from './execProgress'

describe('currentExecLine', () => {
  it('names the instance, database, statement, session and environment', () => {
    expect(currentExecLine({
      phase: 'running',
      current_instance: 'starrocks-etl',
      current_db: 'db_ods',
      stmt_index: 1,
      stmt_total: 1,
      session_id: 1856997,
      env: 'singapore',
    })).toBe('正在执行 starrocks-etl / db_ods · 第 1/1 条 · 会话 1856997 · 环境 singapore')
  })
})

describe('finishedInstanceIDs', () => {
  it('drops succeeded and failed instances and keeps the one still running', () => {
    const done = finishedInstanceIDs([
      { instance_id: 'done-ok', status: 'success' },
      { instance_id: 'done-bad', status: 'failed' },
      { instance_id: 'running', status: 'success' },
      { instance_id: 'partial', status: '' },
    ], 'running')
    expect([...done].sort()).toEqual(['done-bad', 'done-ok'])
  })
})
