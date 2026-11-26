import { useEffect, useMemo, useState } from 'react'
import { useCheckResultPagination } from './useCheckResultPagination'

export type CheckLevelFilter = 'all' | 'ok' | 'warn' | 'error'

export function normalizeCheckLevel(lv: string): 'ok' | 'warn' | 'error' | 'other' {
  const x = String(lv || '').toUpperCase()
  if (x === 'ERROR') return 'error'
  if (x === 'WARN' || x === 'WARNING') return 'warn'
  if (x === 'INFO' || x === 'OK' || x === 'PASS') return 'ok'
  return 'other'
}

/** 语句较多且已有错误时，先看错误行。不足阈值时仍看全部。 */
export function initialCheckLevelFilter(rowCount: number, errorCount: number): CheckLevelFilter {
  if (rowCount > 20 && errorCount > 0) return 'error'
  return 'all'
}

/**
 * SQL 检测结果：按错误等级过滤 + 视口分页。
 * 新检测结果写入时，超过 20 行且含错误则停在「错误」，否则为「全部」。
 */
export function useCheckResultView<T extends { error_level?: string }>(rows: T[], reservePx = 400) {
  const [levelFilter, setLevelFilter] = useState<CheckLevelFilter>('all')

  const errorCount = useMemo(() => {
    let n = 0
    for (const row of rows) {
      if (normalizeCheckLevel(String(row.error_level || '')) === 'error') n++
    }
    return n
  }, [rows])

  // 新的检测结果才重置筛选，避免用户点开「通过」后又被盖回去。
  const rowsSig = `${rows.length}:${errorCount}:${String(rows[0]?.error_level || '')}:${String((rows[0] as { message?: string })?.message || '').slice(0, 40)}`
  useEffect(() => {
    setLevelFilter(initialCheckLevelFilter(rows.length, errorCount))
    // rowsSig 变化才代表换了一批结果。
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [rowsSig])

  const counts = useMemo(() => {
    let ok = 0
    let warn = 0
    let error = 0
    for (const r of rows) {
      const n = normalizeCheckLevel(String(r.error_level || ''))
      if (n === 'ok') ok++
      else if (n === 'warn') warn++
      else if (n === 'error') error++
    }
    return { ok, warn, error, total: rows.length }
  }, [rows])

  const filteredRows = useMemo(() => {
    if (levelFilter === 'all') return rows
    return rows.filter((r) => normalizeCheckLevel(String(r.error_level || '')) === levelFilter)
  }, [rows, levelFilter])

  const { pagination, rowNo, pageSize, current } = useCheckResultPagination(filteredRows.length, reservePx)

  return {
    filteredRows,
    levelFilter,
    setLevelFilter,
    counts,
    pagination,
    rowNo,
    pageSize,
    current,
  }
}
