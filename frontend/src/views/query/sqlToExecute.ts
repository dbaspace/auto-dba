/** 有选区就只跑选中文本；没有选区时跑编辑器里的全部 SQL。 */
export function sqlToExecute(full: string, selection?: string | null): { sql: string; fromSelection: boolean } {
  const picked = (selection || '').trim()
  if (picked) return { sql: picked, fromSelection: true }
  return { sql: (full || '').trim(), fromSelection: false }
}
