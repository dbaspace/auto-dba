import React from 'react'
import { renderToStaticMarkup } from 'react-dom/server'
import { describe, expect, it } from 'vitest'
import AlterProgress from './AlterProgress'

describe('CDC 加列进度', () => {
  it('历史任务没有检查记录时不显示虚假的进度', () => {
    expect(renderToStaticMarkup(React.createElement(AlterProgress, { extra: {}, failed: false }))).toBe('')
  })

  it('区分保持暂停和修改失败，并提示保留期限', () => {
    const jobs = {
      rl1: { Stage: 'SUCCESS', Original: 'PAUSED', Verified: '{"0":"10"}' },
      rl2: { Stage: 'FAILED_ALTER_RL', Original: 'RUNNING', Owned: true, PausedAt: '2026-01-01T00:00:00Z' },
    }
    const html = renderToStaticMarkup(
      React.createElement(AlterProgress, { extra: { alter_rl_records: JSON.stringify(jobs) }, failed: true }),
    )
    for (const label of ['部分完成', '保持暂停', '暂停位点一致', '更新列映射失败', 'Kafka 保留期限']) {
      expect(html).toContain(label)
    }
  })
})
