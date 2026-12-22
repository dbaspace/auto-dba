import React from 'react'
import { Button, Result, Typography } from 'antd'
import { errorSummary, reloadForStaleChunkManual } from './chunkReload'

export function StaleChunkFallback({ error, fullViewport = true }: { error: unknown; fullViewport?: boolean }) {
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
        title="页面资源加载失败"
        subTitle={
          <>
            请检查网络后重试。刷新会重新加载整个页面，请先保存其他页签的工作。
            <Typography.Paragraph type="secondary" style={{ maxWidth: 520, overflowWrap: 'anywhere' }}>
              {errorSummary(error)}
            </Typography.Paragraph>
          </>
        }
        extra={
          <Button type="primary" onClick={() => reloadForStaleChunkManual()}>
            刷新页面重试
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
            刷新页面重试
          </Button>
        }
      />
    </div>
  )
}
