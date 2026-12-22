import React from 'react'
import { isRouteErrorResponse, useRouteError } from 'react-router-dom'
import { isChunkLoadError } from './chunkReload'
import { GenericPageErrorFallback, StaleChunkFallback } from './StaleChunkFallback'

export default function RouteErrorPage() {
  const err = useRouteError()
  if (isChunkLoadError(err)) {
    return <StaleChunkFallback error={err} />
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
  return <GenericPageErrorFallback title={title} detail={detail} />
}
