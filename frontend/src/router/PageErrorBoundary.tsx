import React from 'react'
import { isChunkLoadError } from './chunkReload'
import { GenericPageErrorFallback, StaleChunkFallback } from './StaleChunkFallback'

export type PageErrorKind = 'chunk' | 'generic'

export function pageErrorKind(error: unknown): PageErrorKind {
  return isChunkLoadError(error) ? 'chunk' : 'generic'
}

type State = { error: unknown | null }

/** 接住 Tab 内 React.lazy 分包失败；createHashRouter 的 errorElement 罩不住嵌套 Routes。 */
export default class PageErrorBoundary extends React.Component<
  { children: React.ReactNode; fullViewport?: boolean },
  State
> {
  state: State = { error: null }

  static getDerivedStateFromError(error: unknown): State {
    return { error }
  }

  render() {
    const { error } = this.state
    if (error == null) return this.props.children
    const fullViewport = this.props.fullViewport !== false
    if (pageErrorKind(error) === 'chunk') {
      return <StaleChunkFallback fullViewport={fullViewport} />
    }
    let title = '页面出错了'
    let detail = ''
    if (error instanceof Error) detail = error.message
    else if (error != null) detail = String(error)
    return <GenericPageErrorFallback title={title} detail={detail} fullViewport={fullViewport} />
  }
}
