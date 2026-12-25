import { useEffect, useRef } from 'react'

const clientTicketChanged = 'client-access-ticket-changed'

export function notifyClientTicketChange(action: 'submitted' | 'reviewed') {
  window.dispatchEvent(new CustomEvent(clientTicketChanged, { detail: action }))
}

// 保活的列表与工作台在激活时读最新数据。新单回到第一页，审批后保留页码。
export function useTicketRefresh(active: boolean, refresh: (firstPage: boolean) => void) {
  const submitted = useRef(false)
  const callback = useRef(refresh)
  callback.current = refresh
  useEffect(() => {
    function reload() {
      if (!active) return
      callback.current(submitted.current)
      submitted.current = false
    }
    function changed(e: Event) {
      if ((e as CustomEvent).detail === 'submitted') submitted.current = true
      reload()
    }
    window.addEventListener(clientTicketChanged, changed)
    reload()
    return () => window.removeEventListener(clientTicketChanged, changed)
  }, [active])
}
