/** textarea 的 value 和选区偏移始终按 LF 计算。只转换编辑视图，保留载入的原文。 */
export function queryEditorText(sql: string): string {
  return sql.replace(/\r\n?/g, '\n')
}

export type QueryEditorSelection = { key: string; sql: string } & (
  | { kind: 'load' }
  | { kind: 'run'; request: AbortController; start: number; end: number }
)

/** 只处理本次载入或点运行引起的失焦。结果返回后由浏览器保留用户的最新选区。 */
export function applyQuerySelection(
  slot: { current: QueryEditorSelection | null },
  el: HTMLTextAreaElement | null,
  activeKey: string,
  request: AbortController | null,
) {
  const pending = slot.current
  if (!pending) return
  slot.current = null
  if (!el || activeKey !== pending.key || el.value !== pending.sql) return
  if (pending.kind === 'load') {
    el.setSelectionRange(el.value.length, el.value.length)
    return
  }
  if (pending.request !== request || pending.request.signal.aborted) return
  const active = el.ownerDocument.activeElement as HTMLElement | null
  if (active && active !== el && (active.tagName === 'INPUT' || active.tagName === 'TEXTAREA' || active.isContentEditable)) return
  if (active !== el) el.focus()
  if (el.selectionStart !== pending.start || el.selectionEnd !== pending.end) {
    el.setSelectionRange(pending.start, pending.end)
  }
}
