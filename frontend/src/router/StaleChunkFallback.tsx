import React from 'react'
import { Button, Result, Typography } from 'antd'
import { reloadForStaleChunkManual } from './chunkReload'

/** 发版后分包失效：中文说明 + 手动刷新（只清 CHUNK_RELOAD_KEY）。 */
export function StaleChunkFallback({ fullViewport = true }: { fullViewport?: boolean }) {
  return (
    <div
      style={{
        display: 'grid',
        placeItems: 'center',
        minHeight: fullViewport ? '100vh' : '60vh',
        padding: 24,
      }}
    >
      <Result
        status="warning"
        title="页面资源已更新"
        subTitle="请刷新后再打开。不会清理查询窗口、已打开的页签和登录状态。"
        extra={
          <Button type="primary" onClick={() => reloadForStaleChunkManual()}>
            刷新页面
          </Button>
        }
      />
    </div>
  )
}

export function GenericPageErrorFallback({
  title = '页面出错了',
  detail,
  fullViewport = true,
}: {
  title?: string
  detail?: string
  fullViewport?: boolean
}) {
  return (
    <div
      style={{
        display: 'grid',
        placeItems: 'center',
        minHeight: fullViewport ? '100vh' : '60vh',
        padding: 24,
      }}
    >
      <Result
        status="error"
        title={title}
        subTitle={
          detail ? (
            <Typography.Paragraph type="secondary" style={{ maxWidth: 520, margin: 0 }}>
              {detail}
            </Typography.Paragraph>
          ) : undefined
        }
        extra={
          <Button type="primary" onClick={() => reloadForStaleChunkManual()}>
            刷新页面
          </Button>
        }
      />
    </div>
  )
}
