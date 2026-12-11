import React from 'react'
import { Button, Result, Typography } from 'antd'
import { isRouteErrorResponse, useRouteError } from 'react-router-dom'
import { isChunkLoadError, reloadForStaleChunkManual } from './chunkReload'

export default function RouteErrorPage() {
  const err = useRouteError()
  if (isChunkLoadError(err)) {
    return (
      <div style={{ display: 'grid', placeItems: 'center', minHeight: '100vh', padding: 24 }}>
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
  let title = '页面出错了'
  let detail = ''
  if (isRouteErrorResponse(err)) {
    title = `${err.status} ${err.statusText || ''}`.trim()
    detail = typeof err.data === 'string' ? err.data : ''
  } else if (err instanceof Error) {
    detail = err.message
  } else if (err != null) {
    detail = String(err)
  }
  return (
    <div style={{ display: 'grid', placeItems: 'center', minHeight: '100vh', padding: 24 }}>
      <Result
        status="error"
        title={title}
        subTitle={detail ? <Typography.Paragraph type="secondary" style={{ maxWidth: 520, margin: 0 }}>{detail}</Typography.Paragraph> : undefined}
        extra={
          <Button type="primary" onClick={() => reloadForStaleChunkManual()}>
            刷新页面
          </Button>
        }
      />
    </div>
  )
}
